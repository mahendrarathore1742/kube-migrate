package analyzer

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// SnippetRedirect captures an HTTP redirect directive parsed from an NGINX snippet.
type SnippetRedirect struct {
	StatusCode int
	URL        string
}

// SnippetRewrite captures an internal rewrite directive parsed from an NGINX snippet.
type SnippetRewrite struct {
	Regex       string
	Replacement string
}

// SnippetAnalysis summarizes decomposed vs unhandled NGINX snippet directives.
type SnippetAnalysis struct {
	RequestHeaders        map[string]string
	ResponseHeaders       map[string]string
	RemoveResponseHeaders []string
	BodySize              string
	ReadTimeout           string
	ConnectTimeout        string
	SendTimeout           string
	RedirectToHTTPS       bool
	Redirect              *SnippetRedirect
	Rewrite               *SnippetRewrite
	Decomposed            []string
	UnhandledLines        []string
}

// IsSnippetAnnotation reports whether an NGINX annotation key holds raw snippet config.
func IsSnippetAnnotation(key string) bool {
	return key == "configuration-snippet" || key == "server-snippet" || key == "snippets"
}

// ParseSnippet parses common unconditional directives from NGINX snippet annotations.
// Directives nested inside brace blocks (e.g. `if (...) { ... }`) or using runtime `$variables`
// (aside from standard HTTPS `return` redirects and capture-group rewrites) are preserved in UnhandledLines.
func ParseSnippet(raw string) SnippetAnalysis {
	out := SnippetAnalysis{
		RequestHeaders:  make(map[string]string),
		ResponseHeaders: make(map[string]string),
	}
	hideSet := make(map[string]bool)

	stmts := splitSnippetStatements(raw)
	braceDepth := 0
	for _, stmt := range stmts {
		if stmt.opensBrace {
			braceDepth++
			out.UnhandledLines = append(out.UnhandledLines, stmt.raw)
			continue
		}
		if stmt.closesBrace {
			if braceDepth > 0 {
				braceDepth--
			} else {
				out.UnhandledLines = append(out.UnhandledLines, stmt.raw)
			}
			continue
		}
		if braceDepth > 0 {
			out.UnhandledLines = append(out.UnhandledLines, stmt.raw)
			continue
		}

		tokens := splitDirectiveTokens(stmt.text)
		if len(tokens) == 0 {
			continue
		}
		if !consumeDirective(tokens, &out, hideSet) {
			out.UnhandledLines = append(out.UnhandledLines, stmt.raw)
		}
	}

	for h := range hideSet {
		out.RemoveResponseHeaders = append(out.RemoveResponseHeaders, h)
	}
	sort.Strings(out.RemoveResponseHeaders)
	return out
}

func consumeDirective(tokens []string, out *SnippetAnalysis, hideSet map[string]bool) bool {
	cmd := strings.ToLower(tokens[0])
	switch cmd {
	case "proxy_set_header":
		if len(tokens) < 3 {
			return false
		}
		name := tokens[1]
		val := strings.Join(tokens[2:], " ")
		if strings.Contains(name, "$") || strings.Contains(val, "$") {
			return false
		}
		out.RequestHeaders[name] = val
		out.Decomposed = append(out.Decomposed, "proxy_set_header "+name)
		return true

	case "add_header":
		if len(tokens) < 3 {
			return false
		}
		args := tokens[2:]
		if len(args) > 1 && strings.EqualFold(args[len(args)-1], "always") {
			args = args[:len(args)-1]
		}
		name := tokens[1]
		val := strings.Join(args, " ")
		if strings.Contains(name, "$") || strings.Contains(val, "$") {
			return false
		}
		out.ResponseHeaders[name] = val
		out.Decomposed = append(out.Decomposed, "add_header "+name)
		return true

	case "more_set_headers":
		if len(tokens) < 2 {
			return false
		}
		added := false
		for _, spec := range tokens[1:] {
			idx := strings.Index(spec, ":")
			if idx <= 0 {
				return false
			}
			k := strings.TrimSpace(spec[:idx])
			v := strings.TrimSpace(spec[idx+1:])
			if k == "" || strings.Contains(k, "$") || strings.Contains(v, "$") {
				return false
			}
			out.ResponseHeaders[k] = v
			out.Decomposed = append(out.Decomposed, "more_set_headers "+k)
			added = true
		}
		return added

	case "proxy_hide_header":
		if len(tokens) != 2 || strings.Contains(tokens[1], "$") {
			return false
		}
		hideSet[tokens[1]] = true
		out.Decomposed = append(out.Decomposed, "proxy_hide_header "+tokens[1])
		return true

	case "client_max_body_size":
		if len(tokens) != 2 || !isValidByteSizeLiteral(tokens[1]) {
			return false
		}
		out.BodySize = tokens[1]
		out.Decomposed = append(out.Decomposed, "client_max_body_size "+tokens[1])
		return true

	case "proxy_read_timeout":
		if len(tokens) != 2 || !isValidDurationLiteral(tokens[1]) {
			return false
		}
		out.ReadTimeout = tokens[1]
		out.Decomposed = append(out.Decomposed, "proxy_read_timeout "+tokens[1])
		return true

	case "proxy_connect_timeout":
		if len(tokens) != 2 || !isValidDurationLiteral(tokens[1]) {
			return false
		}
		out.ConnectTimeout = tokens[1]
		out.Decomposed = append(out.Decomposed, "proxy_connect_timeout "+tokens[1])
		return true

	case "proxy_send_timeout":
		if len(tokens) != 2 || !isValidDurationLiteral(tokens[1]) {
			return false
		}
		out.SendTimeout = tokens[1]
		out.Decomposed = append(out.Decomposed, "proxy_send_timeout "+tokens[1])
		return true

	case "return":
		if len(tokens) != 3 {
			return false
		}
		code, err := strconv.Atoi(tokens[1])
		if err != nil || (code != 301 && code != 302 && code != 307 && code != 308) {
			return false
		}
		target := tokens[2]
		if isHTTPSCanonicalRedirect(target) {
			out.RedirectToHTTPS = true
			out.Decomposed = append(out.Decomposed, fmt.Sprintf("return %d (HTTPS redirect)", code))
			return true
		}
		if strings.Contains(target, "$") {
			return false
		}
		out.Redirect = &SnippetRedirect{StatusCode: code, URL: target}
		out.Decomposed = append(out.Decomposed, fmt.Sprintf("return %d", code))
		return true

	case "rewrite":
		if len(tokens) < 3 || len(tokens) > 4 {
			return false
		}
		flag := ""
		if len(tokens) == 4 {
			flag = strings.ToLower(tokens[3])
		}
		if flag != "" && flag != "break" && flag != "last" {
			return false
		}
		repl := tokens[2]
		if hasNonCaptureDollarVar(repl) {
			return false
		}
		out.Rewrite = &SnippetRewrite{Regex: tokens[1], Replacement: repl}
		out.Decomposed = append(out.Decomposed, "rewrite "+tokens[1])
		return true
	}
	return false
}

func isHTTPSCanonicalRedirect(target string) bool {
	lower := strings.ToLower(strings.TrimSpace(target))
	return lower == "https://$host$request_uri" ||
		lower == "https://$server_name$request_uri" ||
		lower == "https://$http_host$request_uri"
}

func hasNonCaptureDollarVar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		if i+1 >= len(s) || s[i+1] < '0' || s[i+1] > '9' {
			return true
		}
	}
	return false
}

func isValidByteSizeLiteral(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	for _, suf := range []string{"gi", "gb", "g", "mi", "mb", "m", "ki", "kb", "k"} {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSuffix(s, suf)
			break
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	return err == nil && v >= 0
}

func isValidDurationLiteral(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	for _, suf := range []string{"ms", "s", "m", "h"} {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSuffix(s, suf)
			break
		}
	}
	v, err := strconv.Atoi(s)
	return err == nil && v > 0
}

type snippetStmt struct {
	text        string
	raw         string
	opensBrace  bool
	closesBrace bool
}

func splitSnippetStatements(raw string) []snippetStmt {
	var out []snippetStmt
	var cur strings.Builder
	var quote byte
	inComment := false
	escaped := false

	flush := func(opens, closes bool) {
		txt := strings.TrimSpace(cur.String())
		cur.Reset()
		if txt == "" && !opens && !closes {
			return
		}
		rawStr := txt
		if opens {
			if rawStr != "" {
				rawStr += " {"
			} else {
				rawStr = "{"
			}
		} else if closes {
			rawStr = "}"
		}
		out = append(out, snippetStmt{
			text:        txt,
			raw:         rawStr,
			opensBrace:  opens,
			closesBrace: closes,
		})
	}

	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inComment {
			if ch == '\n' {
				inComment = false
			}
			continue
		}
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == '\\' && quote == '"' {
				escaped = true
			} else if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '#':
			inComment = true
		case '\'', '"':
			quote = ch
			cur.WriteByte(ch)
		case ';':
			flush(false, false)
		case '\n':
			// Single-line statement fallback if newline follows directive or braces.
			flush(false, false)
		case '{':
			flush(true, false)
		case '}':
			flush(false, false)
			flush(false, true)
		default:
			cur.WriteByte(ch)
		}
	}
	flush(false, false)
	return out
}

func splitDirectiveTokens(stmt string) []string {
	var tokens []string
	var cur strings.Builder
	var quote byte
	escaped := false
	hasToken := false

	flush := func() {
		if hasToken {
			tokens = append(tokens, cur.String())
			cur.Reset()
			hasToken = false
		}
	}

	for i := 0; i < len(stmt); i++ {
		ch := stmt[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escaped = true
			} else if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			hasToken = true
		case ' ', '\t', '\r':
			flush()
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	flush()
	return tokens
}

func (a *Analyzer) mapSnippetAnnotation(key, value string, entry CompatibilityEntry) AnnotationMapping {
	res := ParseSnippet(value)
	if len(res.Decomposed) == 0 {
		return AnnotationMapping{
			OriginalKey:    key,
			OriginalValue:  value,
			Status:         entry.Status,
			TargetResource: entry.TargetResource,
			Note:           entry.Note,
		}
	}

	targets := a.snippetTargetResources(res)
	if len(res.UnhandledLines) == 0 {
		return AnnotationMapping{
			OriginalKey:    key,
			OriginalValue:  value,
			Status:         "partial",
			TargetResource: targets,
			Note:           fmt.Sprintf("Auto-decomposed snippet directives: %s (verify generated config)", strings.Join(res.Decomposed, ", ")),
		}
	}

	return AnnotationMapping{
		OriginalKey:    key,
		OriginalValue:  value,
		Status:         "unsupported",
		TargetResource: targets,
		Note:           fmt.Sprintf("Partially decomposed (%s); manual migration required for: %s", strings.Join(res.Decomposed, ", "), strings.Join(res.UnhandledLines, "; ")),
	}
}

func (a *Analyzer) snippetTargetResources(res SnippetAnalysis) string {
	var parts []string
	addUnique := func(label string) {
		for _, p := range parts {
			if p == label {
				return
			}
		}
		parts = append(parts, label)
	}

	if a.target == "traefik" {
		if len(res.RequestHeaders) > 0 || len(res.ResponseHeaders) > 0 || len(res.RemoveResponseHeaders) > 0 {
			addUnique("Middleware (Headers)")
		}
		if res.BodySize != "" {
			addUnique("Middleware (Buffering)")
		}
		if res.ReadTimeout != "" || res.ConnectTimeout != "" || res.SendTimeout != "" {
			addUnique("ServersTransport")
		}
		if res.RedirectToHTTPS {
			addUnique("Middleware (RedirectScheme)")
		}
		if res.Redirect != nil {
			addUnique("Middleware (RedirectRegex)")
		}
		if res.Rewrite != nil {
			addUnique("Middleware (ReplacePathRegex)")
		}
	} else {
		if len(res.RequestHeaders) > 0 {
			addUnique("HTTPRoute (RequestHeaderModifier)")
		}
		if len(res.ResponseHeaders) > 0 || len(res.RemoveResponseHeaders) > 0 {
			addUnique("HTTPRoute (ResponseHeaderModifier)")
		}
		if res.ReadTimeout != "" || res.ConnectTimeout != "" || res.SendTimeout != "" {
			addUnique("BackendTrafficPolicy (Timeout)")
		}
		if res.RedirectToHTTPS || res.Redirect != nil {
			addUnique("HTTPRoute (RequestRedirect)")
		}
		if res.BodySize != "" || res.Rewrite != nil {
			addUnique("EnvoyPatchPolicy / TODO")
		}
	}

	if len(parts) == 0 {
		return "N/A"
	}
	return strings.Join(parts, ", ")
}
