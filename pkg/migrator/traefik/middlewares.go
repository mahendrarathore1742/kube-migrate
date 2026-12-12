package traefik

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kube-migrate/kube-migrate/pkg/generator"
	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

var rewriteCaptureRegex = regexp.MustCompile(`\$[0-9]+`)

type rewriteSpec struct {
	Name        string
	Doc         string
	Regex       string
	Replacement string
	StaticPath  string
}

type rewritePlan struct {
	PerPath bool
	Shared  string
	ByPath  map[string]string
	Specs   []rewriteSpec
}

func generateMiddleware(ing scanner.IngressInfo) generator.GeneratedFile {
	var docs []string

	appendIf := func(doc string) {
		if doc != "" {
			docs = append(docs, doc)
		}
	}

	appendIf(buildRateLimitMiddleware(ing))
	appendIf(buildIPAllowListMiddleware(ing))
	appendIf(buildInFlightReqMiddleware(ing))
	appendIf(buildForwardAuthMiddleware(ing))
	appendIf(buildCORSMiddleware(ing))
	appendIf(buildHeadersMiddleware(ing))
	appendIf(buildBufferingMiddleware(ing))
	appendIf(buildErrorsMiddleware(ing))

	rewrites := resolveRewritePlan(ing)
	for _, spec := range rewrites.Specs {
		appendIf(spec.Doc)
	}

	appendIf(buildRedirectMiddleware(ing))
	appendIf(buildServersTransport(ing))

	if len(docs) == 0 {
		return generator.GeneratedFile{}
	}

	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("02-middlewares/%s-%s.yaml", ing.Namespace, ing.Name),
		Content:     strings.Join(docs, "\n"),
		Description: fmt.Sprintf("Traefik Middleware and ServersTransport CRDs for %s/%s", ing.Namespace, ing.Name),
		Category:    "middleware",
	}
}

func buildRateLimitMiddleware(ing scanner.IngressInfo) string {
	rps, ok := ing.NginxAnnotations["limit-rps"]
	if !ok {
		return ""
	}
	return fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-rate-limit
  namespace: %s
spec:
  rateLimit:
    average: %s
    burst: %s`, ing.Name, ing.Namespace, rps, rps)
}

func buildIPAllowListMiddleware(ing scanner.IngressInfo) string {
	ips, ok := ing.NginxAnnotations["whitelist-source-range"]
	if !ok {
		return ""
	}
	var cidrs strings.Builder
	for _, c := range splitTrimCSV(ips) {
		fmt.Fprintf(&cidrs, "\n      - %q", c)
	}
	if cidrs.Len() == 0 {
		return ""
	}
	return fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-ip-allowlist
  namespace: %s
spec:
  ipAllowList:
    sourceRange:%s`, ing.Name, ing.Namespace, cidrs.String())
}

func buildInFlightReqMiddleware(ing scanner.IngressInfo) string {
	raw, ok := ing.NginxAnnotations["limit-connections"]
	if !ok {
		return ""
	}
	amount, valid := parsePositiveInt(raw)
	if !valid {
		return ""
	}
	return fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-in-flight-req
  namespace: %s
spec:
  inFlightReq:
    amount: %d
    sourceCriterion:
      ipStrategy: {}`, ing.Name, ing.Namespace, amount)
}

func buildForwardAuthMiddleware(ing scanner.IngressInfo) string {
	authURL, ok := ing.NginxAnnotations["auth-url"]
	if !ok {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, `---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-forward-auth
  namespace: %s
spec:
  forwardAuth:
    address: %q`, ing.Name, ing.Namespace, authURL)

	if headers, ok := ing.NginxAnnotations["auth-response-headers"]; ok {
		respHeaders := splitTrimCSV(headers)
		if len(respHeaders) > 0 {
			b.WriteString("\n    authResponseHeaders:")
			for _, h := range respHeaders {
				fmt.Fprintf(&b, "\n      - %q", h)
			}
		}
	}
	if signin, ok := ing.NginxAnnotations["auth-signin"]; ok && strings.TrimSpace(signin) != "" {
		fmt.Fprintf(&b, "\n    # NOTE: auth-signin %q — Traefik ForwardAuth delegates 302 redirects to the auth service directly", strings.TrimSpace(signin))
	}
	return b.String()
}

func buildCORSMiddleware(ing scanner.IngressInfo) string {
	if ing.NginxAnnotations["enable-cors"] != "true" {
		return ""
	}

	methods := []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"}
	if raw, ok := ing.NginxAnnotations["cors-allow-methods"]; ok && strings.TrimSpace(raw) != "" {
		methods = splitTrimCSV(raw)
	}
	origins := []string{"*"}
	if raw, ok := ing.NginxAnnotations["cors-allow-origin"]; ok && strings.TrimSpace(raw) != "" {
		origins = splitTrimCSV(raw)
	}
	maxAge := "86400"
	if raw, ok := ing.NginxAnnotations["cors-max-age"]; ok && strings.TrimSpace(raw) != "" {
		maxAge = strings.TrimSpace(raw)
	}

	var cors strings.Builder
	fmt.Fprintf(&cors, `---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-cors
  namespace: %s
spec:
  headers:
    accessControlAllowMethods:`, ing.Name, ing.Namespace)
	for _, m := range methods {
		fmt.Fprintf(&cors, "\n      - %q", m)
	}
	cors.WriteString("\n    accessControlAllowOriginList:")
	for _, o := range origins {
		fmt.Fprintf(&cors, "\n      - %q", o)
	}
	if raw, ok := ing.NginxAnnotations["cors-allow-headers"]; ok && strings.TrimSpace(raw) != "" {
		cors.WriteString("\n    accessControlAllowHeaders:")
		for _, h := range splitTrimCSV(raw) {
			fmt.Fprintf(&cors, "\n      - %q", h)
		}
	}
	if raw, ok := ing.NginxAnnotations["cors-expose-headers"]; ok && strings.TrimSpace(raw) != "" {
		cors.WriteString("\n    accessControlExposeHeaders:")
		for _, h := range splitTrimCSV(raw) {
			fmt.Fprintf(&cors, "\n      - %q", h)
		}
	}
	fmt.Fprintf(&cors, "\n    accessControlMaxAge: %s", maxAge)
	return cors.String()
}

func hstsEnabled(ing scanner.IngressInfo) bool {
	if raw, ok := ing.NginxAnnotations["hsts"]; ok {
		val := strings.ToLower(strings.TrimSpace(raw))
		if val == "false" {
			return false
		}
		if val == "true" {
			return true
		}
	}
	if _, ok := parseHSTSMaxAge(ing.NginxAnnotations["hsts-max-age"]); ok {
		return true
	}
	return ing.NginxAnnotations["hsts-include-subdomains"] == "true" || ing.NginxAnnotations["hsts-preload"] == "true"
}

func parseHSTSMaxAge(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimSuffix(strings.ToLower(trimmed), "s")
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

func buildHeadersMiddleware(ing scanner.IngressInfo) string {
	useHSTS := hstsEnabled(ing)
	reqHeaders, configMapRef := parseProxySetHeaders(ing.NginxAnnotations["proxy-set-headers"])

	if !useHSTS && len(reqHeaders) == 0 {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, `---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-headers
  namespace: %s
spec:
  headers:`, ing.Name, ing.Namespace)

	if useHSTS {
		stsSeconds := int64(15724800)
		if parsed, ok := parseHSTSMaxAge(ing.NginxAnnotations["hsts-max-age"]); ok {
			stsSeconds = parsed
		}
		fmt.Fprintf(&b, "\n    stsSeconds: %d", stsSeconds)
		if ing.NginxAnnotations["hsts-include-subdomains"] == "true" {
			b.WriteString("\n    stsIncludeSubdomains: true")
		}
		if ing.NginxAnnotations["hsts-preload"] == "true" {
			b.WriteString("\n    stsPreload: true")
		}
	}

	if len(reqHeaders) > 0 {
		b.WriteString("\n    customRequestHeaders:")
		keys := make([]string, 0, len(reqHeaders))
		for k := range reqHeaders {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "\n      %q: %q", k, reqHeaders[k])
		}
	} else if configMapRef != "" {
		fmt.Fprintf(&b, "\n    # TODO: copy headers from ConfigMap %q into customRequestHeaders", configMapRef)
	}

	return b.String()
}

func buildBufferingMiddleware(ing scanner.IngressInfo) string {
	maxReq, hasMaxReq := parseNginxByteSize(ing.NginxAnnotations["proxy-body-size"])
	memReq, hasMemReq := parseNginxByteSize(ing.NginxAnnotations["client-body-buffer-size"])

	if !hasMaxReq && !hasMemReq {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, `---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-buffering
  namespace: %s
spec:
  buffering:`, ing.Name, ing.Namespace)
	if hasMaxReq {
		fmt.Fprintf(&b, "\n    maxRequestBodyBytes: %d", maxReq)
	}
	if hasMemReq {
		fmt.Fprintf(&b, "\n    memRequestBodyBytes: %d", memReq)
	}
	return b.String()
}

func buildErrorsMiddleware(ing scanner.IngressInfo) string {
	raw, ok := ing.NginxAnnotations["custom-http-errors"]
	if !ok {
		return ""
	}
	statuses := splitTrimCSV(raw)
	if len(statuses) == 0 {
		return ""
	}

	svcName := "error-pages"
	svcNS := ""
	todoComment := "\n    # TODO: verify error backend Service name and port"
	if backend, ok := ing.NginxAnnotations["default-backend"]; ok && strings.TrimSpace(backend) != "" {
		parts := strings.SplitN(strings.TrimSpace(backend), "/", 2)
		if len(parts) == 2 {
			svcNS = strings.TrimSpace(parts[0])
			svcName = strings.TrimSpace(parts[1])
		} else {
			svcName = parts[0]
		}
		todoComment = ""
		if svcNS != "" && svcNS != ing.Namespace {
			todoComment = "\n    # NOTE: cross-namespace errors service requires providers.kubernetesCRD.allowCrossNamespace=true"
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, `---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-errors
  namespace: %s
spec:
  errors:%s
    status:`, ing.Name, ing.Namespace, todoComment)
	for _, s := range statuses {
		fmt.Fprintf(&b, "\n      - %q", s)
	}
	b.WriteString("\n    service:")
	fmt.Fprintf(&b, "\n      name: %s", svcName)
	if svcNS != "" && svcNS != ing.Namespace {
		fmt.Fprintf(&b, "\n      namespace: %s", svcNS)
	}
	b.WriteString("\n      port: 80")
	b.WriteString("\n    query: \"/{status}.html\"")
	return b.String()
}

func buildRedirectMiddleware(ing scanner.IngressInfo) string {
	if ing.NginxAnnotations["ssl-redirect"] != "true" && ing.NginxAnnotations["force-ssl-redirect"] != "true" {
		return ""
	}
	return fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-redirect-https
  namespace: %s
spec:
  redirectScheme:
    scheme: https
    permanent: true`, ing.Name, ing.Namespace)
}

func resolveRewritePlan(ing scanner.IngressInfo) rewritePlan {
	target := strings.TrimSpace(ing.NginxAnnotations["rewrite-target"])
	if target == "" {
		return rewritePlan{}
	}

	if !rewriteCaptureRegex.MatchString(target) {
		name := ing.Name + "-rewrite"
		doc := fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s
  namespace: %s
spec:
  replacePath:
    path: %q`, name, ing.Namespace, target)
		return rewritePlan{
			Shared: name,
			Specs:  []rewriteSpec{{Name: name, Doc: doc, StaticPath: target}},
		}
	}

	// Collect unique normalized path regexes in deterministic rule order.
	seen := make(map[string]bool)
	var uniquePaths []string
	for _, rule := range ing.Rules {
		for _, p := range rule.Paths {
			pathKey := normalizeIngressPath(p.Path)
			if !seen[pathKey] {
				seen[pathKey] = true
				uniquePaths = append(uniquePaths, pathKey)
			}
		}
	}
	if len(uniquePaths) == 0 {
		uniquePaths = []string{"/"}
	}

	buildRegex := func(path string) string {
		if isRegexPath(path) {
			if strings.HasPrefix(path, "^") {
				return path
			}
			return "^" + path
		}
		if path == "/" {
			return "^/(.*)"
		}
		return "^" + strings.TrimSuffix(path, "/") + "(.*)"
	}

	if len(uniquePaths) == 1 {
		regex := buildRegex(uniquePaths[0])
		name := ing.Name + "-rewrite"
		doc := fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s
  namespace: %s
spec:
  replacePathRegex:
    regex: %q
    replacement: %q`, name, ing.Namespace, regex, target)
		return rewritePlan{
			Shared: name,
			Specs:  []rewriteSpec{{Name: name, Doc: doc, Regex: regex, Replacement: target}},
		}
	}

	byPath := make(map[string]string, len(uniquePaths))
	specs := make([]rewriteSpec, 0, len(uniquePaths))
	for i, path := range uniquePaths {
		name := fmt.Sprintf("%s-rewrite-%d", ing.Name, i+1)
		regex := buildRegex(path)
		doc := fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s
  namespace: %s
spec:
  replacePathRegex:
    regex: %q
    replacement: %q`, name, ing.Namespace, regex, target)
		byPath[path] = name
		specs = append(specs, rewriteSpec{
			Name:        name,
			Doc:         doc,
			Regex:       regex,
			Replacement: target,
		})
	}
	return rewritePlan{
		PerPath: true,
		ByPath:  byPath,
		Specs:   specs,
	}
}

func buildServersTransport(ing scanner.IngressInfo) string {
	dial, hasDial := normalizeDuration(ing.NginxAnnotations["proxy-connect-timeout"])
	respHdr, hasRespHdr := normalizeDuration(ing.NginxAnnotations["proxy-read-timeout"])
	idleConn, hasIdleConn := normalizeDuration(ing.NginxAnnotations["proxy-send-timeout"])

	if !hasDial && !hasRespHdr && !hasIdleConn {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, `---
apiVersion: traefik.io/v1alpha1
kind: ServersTransport
metadata:
  name: %s-transport
  namespace: %s
spec:`, ing.Name, ing.Namespace)

	proto := strings.ToUpper(strings.TrimSpace(ing.NginxAnnotations["backend-protocol"]))
	if proto == "HTTPS" || proto == "GRPCS" {
		b.WriteString("\n  # NOTE: set insecureSkipVerify: true if the backend uses a self-signed TLS certificate")
	}

	b.WriteString("\n  forwardingTimeouts:")
	if hasDial {
		fmt.Fprintf(&b, "\n    dialTimeout: %s", dial)
	}
	if hasRespHdr {
		fmt.Fprintf(&b, "\n    responseHeaderTimeout: %s", respHdr)
	}
	if hasIdleConn {
		fmt.Fprintf(&b, "\n    idleConnTimeout: %s", idleConn)
	}
	return b.String()
}

func hasServersTransport(ing scanner.IngressInfo) bool {
	return buildServersTransport(ing) != ""
}

func middlewareBaseNames(ing scanner.IngressInfo, includeRedirect bool) []string {
	var names []string
	if _, ok := ing.NginxAnnotations["limit-rps"]; ok {
		names = append(names, ing.Name+"-rate-limit")
	}
	if len(splitTrimCSV(ing.NginxAnnotations["whitelist-source-range"])) > 0 {
		names = append(names, ing.Name+"-ip-allowlist")
	}
	if _, ok := parsePositiveInt(ing.NginxAnnotations["limit-connections"]); ok {
		names = append(names, ing.Name+"-in-flight-req")
	}
	if _, ok := ing.NginxAnnotations["auth-url"]; ok {
		names = append(names, ing.Name+"-forward-auth")
	}
	if ing.NginxAnnotations["enable-cors"] == "true" {
		names = append(names, ing.Name+"-cors")
	}
	if buildHeadersMiddleware(ing) != "" {
		names = append(names, ing.Name+"-headers")
	}
	if buildBufferingMiddleware(ing) != "" {
		names = append(names, ing.Name+"-buffering")
	}
	if buildErrorsMiddleware(ing) != "" {
		names = append(names, ing.Name+"-errors")
	}
	if plan := resolveRewritePlan(ing); plan.Shared != "" {
		names = append(names, plan.Shared)
	}
	if includeRedirect && (ing.NginxAnnotations["ssl-redirect"] == "true" || ing.NginxAnnotations["force-ssl-redirect"] == "true") {
		names = append(names, ing.Name+"-redirect-https")
	}
	return names
}

func parsePositiveInt(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func parseNonNegativeInt(raw string) (int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// parseNginxByteSize converts NGINX size strings (e.g. "0", "10m", "512k", "1g", "1048576") to bytes.
func parseNginxByteSize(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	lower := strings.ToLower(trimmed)

	byteUnits := []struct {
		suffix string
		mult   int64
	}{
		{"gi", 1024 * 1024 * 1024},
		{"gb", 1024 * 1024 * 1024},
		{"g", 1024 * 1024 * 1024},
		{"mi", 1024 * 1024},
		{"mb", 1024 * 1024},
		{"m", 1024 * 1024},
		{"ki", 1024},
		{"kb", 1024},
		{"k", 1024},
	}

	var mult int64 = 1
	numStr := lower
	for _, u := range byteUnits {
		if strings.HasSuffix(lower, u.suffix) {
			mult = u.mult
			numStr = strings.TrimSuffix(lower, u.suffix)
			break
		}
	}

	val, err := strconv.ParseInt(strings.TrimSpace(numStr), 10, 64)
	if err != nil || val < 0 {
		return 0, false
	}
	return val * mult, true
}

func normalizeDuration(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if secs, err := strconv.Atoi(trimmed); err == nil {
		if secs <= 0 {
			return "", false
		}
		return fmt.Sprintf("%ds", secs), true
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d <= 0 {
		return "", false
	}
	return trimmed, true
}

func parseProxySetHeaders(raw string) (map[string]string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, ""
	}
	// If no '=' or ':' exists, treat it as an ingress-nginx ConfigMap reference (e.g. "default/custom-headers").
	if !strings.ContainsAny(trimmed, ":=") {
		return nil, trimmed
	}

	headers := make(map[string]string)
	lines := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == '\n' || r == ';'
	})
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var k, v string
		if idx := strings.IndexAny(line, ":="); idx > 0 {
			k = strings.TrimSpace(line[:idx])
			v = strings.TrimSpace(line[idx+1:])
		}
		if k != "" {
			headers[k] = v
		}
	}
	if len(headers) == 0 {
		return nil, trimmed
	}
	return headers, ""
}

func normalizeIngressPath(path string) string {
	if path == "" {
		return "/"
	}
	return path
}
