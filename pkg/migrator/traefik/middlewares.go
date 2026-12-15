package traefik

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/kube-migrate/kube-migrate/pkg/generator"
	"github.com/kube-migrate/kube-migrate/pkg/migrator"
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

func generateMiddleware(ing scanner.IngressInfo, effects migrator.SnippetEffects) generator.GeneratedFile {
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
	appendIf(buildHeadersMiddleware(ing, effects))
	appendIf(buildBufferingMiddleware(ing))
	appendIf(buildErrorsMiddleware(ing))

	rewrites := resolveRewritePlan(ing)
	for _, spec := range rewrites.Specs {
		appendIf(spec.Doc)
	}
	if rewrites.Shared == "" && !rewrites.PerPath {
		appendIf(buildSnippetRewriteMiddleware(ing, effects))
	}
	appendIf(buildSnippetRedirectMiddleware(ing, effects))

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
	for _, c := range migrator.SplitTrimCSV(ips) {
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
	amount, valid := migrator.ParsePositiveInt(raw)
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
		respHeaders := migrator.SplitTrimCSV(headers)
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
		methods = migrator.SplitTrimCSV(raw)
	}
	origins := []string{"*"}
	if raw, ok := ing.NginxAnnotations["cors-allow-origin"]; ok && strings.TrimSpace(raw) != "" {
		origins = migrator.SplitTrimCSV(raw)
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
		for _, h := range migrator.SplitTrimCSV(raw) {
			fmt.Fprintf(&cors, "\n      - %q", h)
		}
	}
	if raw, ok := ing.NginxAnnotations["cors-expose-headers"]; ok && strings.TrimSpace(raw) != "" {
		cors.WriteString("\n    accessControlExposeHeaders:")
		for _, h := range migrator.SplitTrimCSV(raw) {
			fmt.Fprintf(&cors, "\n      - %q", h)
		}
	}
	fmt.Fprintf(&cors, "\n    accessControlMaxAge: %s", maxAge)
	return cors.String()
}

func buildHeadersMiddleware(ing scanner.IngressInfo, effects migrator.SnippetEffects) string {
	useHSTS := migrator.HSTSEnabled(ing)
	reqHeaders, configMapRef := migrator.MergeRequestHeaders(ing, effects.RequestHeaders)
	hasRespHeaders := len(effects.ResponseHeaders) > 0 || len(effects.RemoveResponseHeaders) > 0

	if !useHSTS && len(reqHeaders) == 0 && !hasRespHeaders {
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
		if parsed, ok := migrator.ParseHSTSMaxAge(ing.NginxAnnotations["hsts-max-age"]); ok {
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

	if hasRespHeaders {
		mergedResp := make(map[string]string, len(effects.ResponseHeaders)+len(effects.RemoveResponseHeaders))
		for _, rm := range effects.RemoveResponseHeaders {
			mergedResp[rm] = ""
		}
		for k, v := range effects.ResponseHeaders {
			mergedResp[k] = v
		}
		keys := make([]string, 0, len(mergedResp))
		for k := range mergedResp {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\n    customResponseHeaders:")
		for _, k := range keys {
			fmt.Fprintf(&b, "\n      %q: %q", k, mergedResp[k])
		}
	}

	return b.String()
}

func buildSnippetRedirectMiddleware(ing scanner.IngressInfo, effects migrator.SnippetEffects) string {
	if effects.Redirect == nil {
		return ""
	}
	permanent := effects.Redirect.StatusCode == 301 || effects.Redirect.StatusCode == 308
	return fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-snippet-redirect
  namespace: %s
spec:
  redirectRegex:
    regex: "^(.*)$"
    replacement: %q
    permanent: %t`, ing.Name, ing.Namespace, effects.Redirect.URL, permanent)
}

func buildSnippetRewriteMiddleware(ing scanner.IngressInfo, effects migrator.SnippetEffects) string {
	if effects.Rewrite == nil {
		return ""
	}
	return fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-snippet-rewrite
  namespace: %s
spec:
  replacePathRegex:
    regex: %q
    replacement: %q`, ing.Name, ing.Namespace, effects.Rewrite.Regex, effects.Rewrite.Replacement)
}

func buildBufferingMiddleware(ing scanner.IngressInfo) string {
	maxReq, hasMaxReq := migrator.ParseNginxByteSize(ing.NginxAnnotations["proxy-body-size"])
	memReq, hasMemReq := migrator.ParseNginxByteSize(ing.NginxAnnotations["client-body-buffer-size"])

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
	statuses := migrator.SplitTrimCSV(raw)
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
			pathKey := migrator.NormalizeIngressPath(p.Path)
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
	dial, hasDial := migrator.NormalizeDuration(ing.NginxAnnotations["proxy-connect-timeout"])
	respHdr, hasRespHdr := migrator.NormalizeDuration(ing.NginxAnnotations["proxy-read-timeout"])
	idleConn, hasIdleConn := migrator.NormalizeDuration(ing.NginxAnnotations["proxy-send-timeout"])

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

func middlewareBaseNames(ing scanner.IngressInfo, effects migrator.SnippetEffects, includeRedirect bool) []string {
	var names []string
	if _, ok := ing.NginxAnnotations["limit-rps"]; ok {
		names = append(names, ing.Name+"-rate-limit")
	}
	if len(migrator.SplitTrimCSV(ing.NginxAnnotations["whitelist-source-range"])) > 0 {
		names = append(names, ing.Name+"-ip-allowlist")
	}
	if _, ok := migrator.ParsePositiveInt(ing.NginxAnnotations["limit-connections"]); ok {
		names = append(names, ing.Name+"-in-flight-req")
	}
	if _, ok := ing.NginxAnnotations["auth-url"]; ok {
		names = append(names, ing.Name+"-forward-auth")
	}
	if ing.NginxAnnotations["enable-cors"] == "true" {
		names = append(names, ing.Name+"-cors")
	}
	if buildHeadersMiddleware(ing, effects) != "" {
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
	} else if !plan.PerPath && buildSnippetRewriteMiddleware(ing, effects) != "" {
		names = append(names, ing.Name+"-snippet-rewrite")
	}
	if buildSnippetRedirectMiddleware(ing, effects) != "" {
		names = append(names, ing.Name+"-snippet-redirect")
	}
	if includeRedirect && (ing.NginxAnnotations["ssl-redirect"] == "true" || ing.NginxAnnotations["force-ssl-redirect"] == "true") {
		names = append(names, ing.Name+"-redirect-https")
	}
	return names
}
