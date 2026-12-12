package gatewayapi

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/kube-migrate/kube-migrate/pkg/generator"
	"github.com/kube-migrate/kube-migrate/pkg/migrator"
	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

func generatePolicies(ing scanner.IngressInfo) ([]generator.GeneratedFile, bool) {
	var files []generator.GeneratedFile
	usesExperimental := false

	if tp, ok := generateBackendTrafficPolicy(ing); ok {
		files = append(files, tp)
	}

	secFiles, needsBackendTLS := generateSecurityAndAuthPolicies(ing)
	files = append(files, secFiles...)
	if needsBackendTLS {
		usesExperimental = true
	}

	return files, usesExperimental
}

func generateBackendTrafficPolicy(ing scanner.IngressInfo) (generator.GeneratedFile, bool) {
	rps, hasRateLimit := ing.NginxAnnotations["limit-rps"]
	timeoutRaw, hasReadTimeout := ing.NginxAnnotations["proxy-read-timeout"]
	connectRaw := ing.NginxAnnotations["proxy-connect-timeout"]
	sendRaw := ing.NginxAnnotations["proxy-send-timeout"]
	_, hasValidConnect := migrator.NormalizeDuration(connectRaw)
	_, hasValidSend := migrator.NormalizeDuration(sendRaw)
	hasTimeout := hasReadTimeout || hasValidConnect || hasValidSend

	maxConns, hasConnLimit := migrator.ParsePositiveInt(ing.NginxAnnotations["limit-connections"])
	hashExpr, hasHash := ing.NginxAnnotations["upstream-hash-by"]
	hasHash = hasHash && strings.TrimSpace(hashExpr) != ""

	if !hasRateLimit && !hasTimeout && !hasConnLimit && !hasHash {
		return generator.GeneratedFile{}, false
	}

	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: BackendTrafficPolicy
metadata:
  name: %s-traffic-policy
  namespace: %s
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      name: %s
`, ing.Name, ing.Namespace, ing.Name)

	if hasRateLimit {
		fmt.Fprintf(&b, `  rateLimit:
    type: Local
    local:
      rules:
        - limit:
            requests: %s
            unit: Second
`, strings.TrimSpace(rps))
	}

	if hasTimeout {
		writeTimeoutBlock(&b, timeoutRaw, hasReadTimeout, connectRaw, hasValidConnect, sendRaw, hasValidSend)
	}

	if hasConnLimit {
		fmt.Fprintf(&b, `  circuitBreaker:
    maxConnections: %d
    maxParallelRequests: %d
`, maxConns, maxConns)
	}

	if hasHash {
		hashType, headerName, hashNote := resolveConsistentHash(hashExpr)
		if hashNote != "" {
			fmt.Fprintf(&b, "  # %s\n", hashNote)
		}
		fmt.Fprintf(&b, `  loadBalancer:
    type: ConsistentHash
    consistentHash:
      type: %s
`, hashType)
		if hashType == "Header" && headerName != "" {
			fmt.Fprintf(&b, `      header:
        name: %q
`, headerName)
		}
	}

	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("05-policies/%s-%s-traffic-policy.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("BackendTrafficPolicy for %s/%s", ing.Namespace, ing.Name),
		Category:    "policy",
	}, true
}

func writeTimeoutBlock(b *strings.Builder, readRaw string, hasRead bool, connectRaw string, hasConnect bool, sendRaw string, hasSend bool) {
	b.WriteString("  timeout:\n")
	if hasRead {
		reqSec, connectSec := normalizeTimeouts(readRaw)
		connectVal := fmt.Sprintf("%ds", connectSec)
		if hasConnect {
			if normConnect, ok := migrator.NormalizeDuration(connectRaw); ok {
				connectVal = normConnect
			}
		}
		fmt.Fprintf(b, `    tcp:
      connectTimeout: %s
    http:
      requestTimeout: %ds
`, connectVal, reqSec)
		return
	}

	if hasConnect {
		if normConnect, ok := migrator.NormalizeDuration(connectRaw); ok {
			fmt.Fprintf(b, `    tcp:
      connectTimeout: %s
`, normConnect)
		}
	}
	if hasSend {
		if normSend, ok := migrator.NormalizeDuration(sendRaw); ok {
			fmt.Fprintf(b, `    http:
      requestTimeout: %s
`, normSend)
		}
	}
}

func resolveConsistentHash(raw string) (hashType, headerName, note string) {
	expr := strings.TrimSpace(raw)
	switch {
	case expr == "$remote_addr" || expr == "$binary_remote_addr":
		return "SourceIP", "", ""
	case strings.HasPrefix(expr, "$http_") && len(expr) > len("$http_"):
		hdr := strings.ReplaceAll(strings.TrimPrefix(expr, "$http_"), "_", "-")
		return "Header", hdr, ""
	default:
		return "SourceIP", "", fmt.Sprintf("TODO: verify consistentHash mapping for NGINX upstream-hash-by %q", expr)
	}
}

func generateSecurityAndAuthPolicies(ing scanner.IngressInfo) ([]generator.GeneratedFile, bool) {
	var files []generator.GeneratedFile
	usesExperimental := false

	authURL, hasAuth := ing.NginxAnnotations["auth-url"]
	hasCORS := ing.NginxAnnotations["enable-cors"] == "true"
	allowCIDRs := normalizeCIDRs(ing.NginxAnnotations["whitelist-source-range"])
	denyCIDRs := normalizeCIDRs(ing.NginxAnnotations["denylist-source-range"])
	hasAuthz := len(allowCIDRs) > 0 || len(denyCIDRs) > 0

	if !hasAuth && !hasCORS && !hasAuthz {
		return nil, false
	}

	policyName := ing.Name + "-security"
	if hasAuth {
		policyName = ing.Name + "-ext-auth"
	}

	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: %s
  namespace: %s
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      name: %s
`, policyName, ing.Namespace, ing.Name)

	if hasCORS {
		writeSecurityCORSBlock(&b, ing)
	}

	if hasAuthz {
		writeSecurityAuthzBlock(&b, allowCIDRs, denyCIDRs)
	}

	if hasAuth {
		target := parseExtAuthURL(authURL, ing.Namespace)
		backendName := target.ServiceName
		if target.IsExternal {
			backendName = fmt.Sprintf("%s-ext-auth", ing.Name)
			files = append(files, generateExtAuthBackend(ing, backendName, target))
			if target.IsHTTPS && !target.IsIP {
				files = append(files, generateBackendTLSPolicy(ing, backendName, target.Host))
				usesExperimental = true
			}
		}

		b.WriteString("  extAuth:\n    http:\n      backendRefs:\n")
		if target.IsExternal {
			fmt.Fprintf(&b, `        - group: gateway.envoyproxy.io
          kind: Backend
          name: %s
          port: %d
`, backendName, target.Port)
		} else {
			fmt.Fprintf(&b, `        - name: %s
          port: %d
`, backendName, target.Port)
			if target.Namespace != "" && target.Namespace != ing.Namespace {
				fmt.Fprintf(&b, "          namespace: %s\n", target.Namespace)
			}
		}
		if target.Note != "" {
			fmt.Fprintf(&b, "      %s\n", target.Note)
		} else if target.IsExternal && target.IsHTTPS {
			if target.IsIP {
				fmt.Fprintf(&b, "      # TODO: external HTTPS auth-url %q uses IP endpoint — BackendTLSPolicy requires an FQDN hostname + CA ref\n", authURL)
			} else {
				fmt.Fprintf(&b, "      # TODO: external HTTPS auth-url %q uses BackendTLSPolicy %s-ext-auth-tls (System CAs); switch to caCertificateRefs if using a private CA\n", authURL, ing.Name)
			}
		}
		fmt.Fprintf(&b, "      path: %q\n", target.Path)

		if headers, ok := ing.NginxAnnotations["auth-response-headers"]; ok {
			respHeaders := migrator.SplitTrimCSV(headers)
			if len(respHeaders) > 0 {
				b.WriteString("      headersToBackend:\n")
				for _, h := range respHeaders {
					fmt.Fprintf(&b, "        - %q\n", h)
				}
			}
		}
		if signin, ok := ing.NginxAnnotations["auth-signin"]; ok && strings.TrimSpace(signin) != "" {
			fmt.Fprintf(&b, "      # NOTE: auth-signin %q has no native Envoy Gateway redirect; handle redirect in auth service\n", strings.TrimSpace(signin))
		}
	}

	files = append(files, generator.GeneratedFile{
		RelPath:     fmt.Sprintf("05-policies/%s-%s-security.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("Security policy for %s/%s", ing.Namespace, ing.Name),
		Category:    "policy",
	})

	return files, usesExperimental
}

func writeSecurityCORSBlock(b *strings.Builder, ing scanner.IngressInfo) {
	origins := []string{"*"}
	if raw := strings.TrimSpace(ing.NginxAnnotations["cors-allow-origin"]); raw != "" {
		origins = migrator.SplitTrimCSV(raw)
	}
	methods := []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"}
	if raw := strings.TrimSpace(ing.NginxAnnotations["cors-allow-methods"]); raw != "" {
		methods = migrator.SplitTrimCSV(raw)
	}
	maxAge := "86400s"
	if raw := strings.TrimSpace(ing.NginxAnnotations["cors-max-age"]); raw != "" {
		if norm, ok := migrator.NormalizeDuration(raw); ok {
			maxAge = norm
		}
	}

	b.WriteString("  cors:\n    allowOrigins:\n")
	for _, o := range origins {
		fmt.Fprintf(b, "      - %q\n", o)
	}
	b.WriteString("    allowMethods:\n")
	for _, m := range methods {
		fmt.Fprintf(b, "      - %q\n", m)
	}
	if allowHdrs := migrator.SplitTrimCSV(ing.NginxAnnotations["cors-allow-headers"]); len(allowHdrs) > 0 {
		b.WriteString("    allowHeaders:\n")
		for _, h := range allowHdrs {
			fmt.Fprintf(b, "      - %q\n", h)
		}
	}
	if exposeHdrs := migrator.SplitTrimCSV(ing.NginxAnnotations["cors-expose-headers"]); len(exposeHdrs) > 0 {
		b.WriteString("    exposeHeaders:\n")
		for _, h := range exposeHdrs {
			fmt.Fprintf(b, "      - %q\n", h)
		}
	}
	fmt.Fprintf(b, "    maxAge: %q\n", maxAge)
}

func writeSecurityAuthzBlock(b *strings.Builder, allowCIDRs, denyCIDRs []string) {
	defaultAction := "Deny"
	if len(allowCIDRs) == 0 && len(denyCIDRs) > 0 {
		defaultAction = "Allow"
	}
	fmt.Fprintf(b, "  authorization:\n    defaultAction: %s\n    rules:\n", defaultAction)

	if len(denyCIDRs) > 0 {
		b.WriteString("      - name: deny-source-ranges\n        action: Deny\n        principal:\n          clientCIDRs:\n")
		for _, c := range denyCIDRs {
			fmt.Fprintf(b, "            - %q\n", c)
		}
	}
	if len(allowCIDRs) > 0 {
		b.WriteString("      - name: allow-source-ranges\n        action: Allow\n        principal:\n          clientCIDRs:\n")
		for _, c := range allowCIDRs {
			fmt.Fprintf(b, "            - %q\n", c)
		}
	}
}

func normalizeCIDRs(raw string) []string {
	parts := migrator.SplitTrimCSV(raw)
	if len(parts) == 0 {
		return nil
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if _, _, err := net.ParseCIDR(p); err == nil {
			out = append(out, p)
			continue
		}
		if ip := net.ParseIP(p); ip != nil {
			if ip.To4() != nil {
				out = append(out, p+"/32")
			} else {
				out = append(out, p+"/128")
			}
			continue
		}
		out = append(out, p)
	}
	return out
}

func generateExtAuthBackend(ing scanner.IngressInfo, backendName string, target extAuthTarget) generator.GeneratedFile {
	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: Backend
metadata:
  name: %s
  namespace: %s
spec:
  endpoints:
`, backendName, ing.Namespace)
	if target.IsIP {
		fmt.Fprintf(&b, `    - ip:
        address: %s
        port: %d
`, target.Host, target.Port)
	} else {
		fmt.Fprintf(&b, `    - fqdn:
        hostname: %s
        port: %d
`, target.Host, target.Port)
	}
	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("05-policies/%s-%s-ext-auth-backend.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("External auth Backend for %s/%s", ing.Namespace, ing.Name),
		Category:    "policy",
	}
}

func generateBackendTLSPolicy(ing scanner.IngressInfo, backendName, host string) generator.GeneratedFile {
	content := fmt.Sprintf(`apiVersion: gateway.networking.k8s.io/v1alpha3
kind: BackendTLSPolicy
metadata:
  name: %s-ext-auth-tls
  namespace: %s
spec:
  targetRefs:
    - group: gateway.envoyproxy.io
      kind: Backend
      name: %s
  validation:
    hostname: %s
    wellKnownCACertificates: System
`, ing.Name, ing.Namespace, backendName, host)

	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("05-policies/%s-%s-ext-auth-tls.yaml", ing.Namespace, ing.Name),
		Content:     content,
		Description: fmt.Sprintf("BackendTLSPolicy for external HTTPS auth on %s/%s", ing.Namespace, ing.Name),
		Category:    "policy",
	}
}

func normalizeTimeouts(raw string) (reqSeconds int, connectSeconds int) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimSuffix(cleaned, "s")
	req, err := strconv.Atoi(cleaned)
	if err != nil || req <= 0 {
		req = 60
	}
	connect := 5
	if req < connect {
		connect = req
	}
	return req, connect
}

type extAuthTarget struct {
	ServiceName string
	Namespace   string
	Host        string
	IsExternal  bool
	IsIP        bool
	IsHTTPS     bool
	Port        int
	Path        string
	Note        string
}

var commonPublicTLDs = map[string]bool{
	"com": true, "io": true, "org": true, "net": true, "dev": true,
	"app": true, "co": true, "uk": true, "de": true, "info": true,
	"xyz": true, "ai": true, "me": true, "cloud": true,
}

func parseExtAuthURL(rawURL, defaultNS string) extAuthTarget {
	target := extAuthTarget{
		ServiceName: "auth-service",
		Namespace:   defaultNS,
		Port:        80,
		Path:        "/",
	}

	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		target.Note = fmt.Sprintf("# TODO: verify extAuth backendRef for auth-url %q", rawURL)
		return target
	}

	if u.Scheme == "https" {
		target.Port = 443
		target.IsHTTPS = true
	}
	if pStr := u.Port(); pStr != "" {
		if p, pErr := strconv.Atoi(pStr); pErr == nil && p > 0 {
			target.Port = p
		}
	}

	if reqURI := u.RequestURI(); reqURI != "" {
		target.Path = reqURI
	}

	host := u.Hostname()
	if net.ParseIP(host) != nil {
		target.Host = host
		target.IsExternal = true
		target.IsIP = true
		return target
	}

	parts := strings.Split(host, ".")
	if strings.HasSuffix(host, ".svc.cluster.local") || (len(parts) >= 3 && parts[2] == "svc") {
		target.ServiceName = parts[0]
		target.Namespace = parts[1]
	} else if len(parts) == 2 && !commonPublicTLDs[parts[1]] {
		target.ServiceName = parts[0]
		target.Namespace = parts[1]
	} else if len(parts) == 1 && host != "" {
		target.ServiceName = host
	} else {
		target.Host = host
		target.IsExternal = true
	}

	return target
}
