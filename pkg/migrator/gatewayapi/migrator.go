package gatewayapi

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/kube-migrate/kube-migrate/pkg/analyzer"
	"github.com/kube-migrate/kube-migrate/pkg/generator"
	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

// Version constants with environment variable overrides.
var (
	gatewayAPIVersion   = getEnvOrDefault("KUBE_MIGRATE_GATEWAY_API_VERSION", "v1.2.0")
	envoyGatewayVersion = getEnvOrDefault("KUBE_MIGRATE_ENVOY_GATEWAY_VERSION", "v1.3.0")
)

func getEnvOrDefault(key, defaultValue string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultValue
}

// Migrator generates Gateway API (Envoy Gateway) migration files.
type Migrator struct{}

// NewMigrator creates a new Gateway API migrator.
func NewMigrator() *Migrator {
	return &Migrator{}
}

// Migrate generates all files for Gateway API migration.
func (m *Migrator) Migrate(scan *scanner.ScanResult, report *analyzer.AnalysisReport) ([]generator.GeneratedFile, error) {
	var files []generator.GeneratedFile

	// 1. CRD install
	files = append(files, generateCRDInstall())

	// 2. Envoy Gateway install
	files = append(files, generateEnvoyGatewayInstall())
	files = append(files, generateEnvoyGatewayValues())

	// 3. Gateway resources
	listeners, hostToListener := buildTLSListeners(scan)
	files = append(files, generateGatewayClass())
	files = append(files, generateGateway(listeners))
	files = append(files, generateReferenceGrants(listeners)...)

	// 4. HTTPRoutes
	for _, ing := range scan.Ingresses {
		routes := generateHTTPRoutes(ing, hostToListener)
		files = append(files, routes...)
	}

	// 5. Policies
	for _, ing := range scan.Ingresses {
		policies := generatePolicies(ing)
		files = append(files, policies...)
	}

	// 6. Verify
	files = append(files, generateVerifyScript(scan))

	// 7. Cleanup
	files = append(files, generateCleanupScript())

	return files, nil
}

func generateCRDInstall() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "01-install-gateway-api-crds/install.sh",
		Content: fmt.Sprintf(`#!/bin/bash
set -euo pipefail

echo "=== Installing Gateway API CRDs ==="
echo "This is safe — it only registers API types, no traffic changes"
echo ""

kubectl apply --server-side --force-conflicts -f https://github.com/kubernetes-sigs/gateway-api/releases/download/%s/standard-install.yaml

echo ""
echo "✅ Gateway API CRDs installed"
kubectl get crd | grep gateway
`, gatewayAPIVersion),
		Description: "Gateway API CRD install script",
		Category:    "install",
	}
}

func generateEnvoyGatewayInstall() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "02-install-envoy-gateway/helm-install.sh",
		Content: fmt.Sprintf(`#!/bin/bash
set -euo pipefail

echo "=== Installing Envoy Gateway ==="
echo "This installs alongside NGINX — production traffic is unaffected"
echo ""

TMP_CHART_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_CHART_DIR"' EXIT

helm pull oci://docker.io/envoyproxy/gateway-helm --version %s --untar -d "$TMP_CHART_DIR"

# Apply CRDs via server-side apply so pre-installed Gateway API CRDs do not conflict
kubectl apply --server-side --force-conflicts -R -f "$TMP_CHART_DIR/gateway-helm/crds"

helm upgrade --install eg "$TMP_CHART_DIR/gateway-helm" \
  -n envoy-gateway-system \
  --create-namespace \
  -f "$(dirname "$0")/values.yaml" \
  --skip-crds \
  --wait

echo ""
echo "✅ Envoy Gateway installed"
kubectl get pods -n envoy-gateway-system
`, envoyGatewayVersion),
		Description: "Envoy Gateway Helm install script",
		Category:    "install",
	}
}

func generateEnvoyGatewayValues() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "02-install-envoy-gateway/values.yaml",
		Content: `# Envoy Gateway Helm values
config:
  envoyGateway:
    extensionApis:
      enableBackend: true
    logging:
      level:
        default: info
`,
		Description: "Envoy Gateway Helm values",
		Category:    "install",
	}
}

func generateGatewayClass() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "03-gateway/gatewayclass.yaml",
		Content: `apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: envoy-gateway
spec:
  controllerName: gateway.envoyproxy.io/gatewayclass-controller
`,
		Description: "GatewayClass for Envoy Gateway",
		Category:    "gateway",
	}
}

type tlsListener struct {
	Name            string
	Host            string
	SecretName      string
	SecretNamespace string
}

func buildTLSListeners(scan *scanner.ScanResult) ([]tlsListener, map[string]string) {
	type secretRef struct {
		name      string
		namespace string
	}
	tlsHosts := make(map[string]secretRef)
	for _, ing := range scan.Ingresses {
		for _, tls := range ing.TLS {
			for _, host := range tls.Hosts {
				if host == "" {
					continue
				}
				tlsHosts[host] = secretRef{
					name:      tls.SecretName,
					namespace: ing.Namespace,
				}
			}
		}
	}

	sortedHosts := make([]string, 0, len(tlsHosts))
	for host := range tlsHosts {
		sortedHosts = append(sortedHosts, host)
	}
	sort.Strings(sortedHosts)

	listeners := make([]tlsListener, 0, len(sortedHosts))
	hostToListener := make(map[string]string, len(sortedHosts))
	for i, host := range sortedHosts {
		ref := tlsHosts[host]
		name := fmt.Sprintf("https-%d", i+1)
		listeners = append(listeners, tlsListener{
			Name:            name,
			Host:            host,
			SecretName:      ref.name,
			SecretNamespace: ref.namespace,
		})
		hostToListener[host] = name
	}
	return listeners, hostToListener
}

func generateGateway(listeners []tlsListener) generator.GeneratedFile {
	var b strings.Builder
	b.WriteString(`apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: main-gateway
  namespace: envoy-gateway-system
spec:
  gatewayClassName: envoy-gateway
  listeners:
    - name: http
      protocol: HTTP
      port: 80
      allowedRoutes:
        namespaces:
          from: All
`)

	for _, l := range listeners {
		fmt.Fprintf(&b, `    - name: %s
      protocol: HTTPS
      port: 443
      hostname: "%s"
      allowedRoutes:
        namespaces:
          from: All
      tls:
        mode: Terminate
        certificateRefs:
          - kind: Secret
            name: %s
`, l.Name, l.Host, l.SecretName)
		if l.SecretNamespace != "" && l.SecretNamespace != "envoy-gateway-system" {
			fmt.Fprintf(&b, "            namespace: %s\n", l.SecretNamespace)
		}
	}

	return generator.GeneratedFile{
		RelPath:     "03-gateway/gateway.yaml",
		Content:     b.String(),
		Description: "Gateway with HTTP + HTTPS listeners",
		Category:    "gateway",
	}
}

func generateReferenceGrants(listeners []tlsListener) []generator.GeneratedFile {
	nsSet := make(map[string]bool)
	for _, l := range listeners {
		if l.SecretNamespace != "" && l.SecretNamespace != "envoy-gateway-system" {
			nsSet[l.SecretNamespace] = true
		}
	}
	if len(nsSet) == 0 {
		return nil
	}

	namespaces := make([]string, 0, len(nsSet))
	for ns := range nsSet {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)

	files := make([]generator.GeneratedFile, 0, len(namespaces))
	for _, ns := range namespaces {
		content := fmt.Sprintf(`apiVersion: gateway.networking.k8s.io/v1beta1
kind: ReferenceGrant
metadata:
  name: allow-main-gateway-secrets
  namespace: %s
spec:
  from:
    - group: gateway.networking.k8s.io
      kind: Gateway
      namespace: envoy-gateway-system
  to:
    - group: ""
      kind: Secret
`, ns)
		files = append(files, generator.GeneratedFile{
			RelPath:     fmt.Sprintf("03-gateway/reference-grant-%s.yaml", ns),
			Content:     content,
			Description: fmt.Sprintf("Allow main-gateway to reference TLS Secrets in %s", ns),
			Category:    "gateway",
		})
	}
	return files
}

func generateHTTPRoutes(ing scanner.IngressInfo, hostToListener map[string]string) []generator.GeneratedFile {
	var files []generator.GeneratedFile

	// Generate redirect route (HTTP→HTTPS) if ssl-redirect or force-ssl-redirect is enabled
	sslRedirect := ing.NginxAnnotations["ssl-redirect"] == "true" || ing.NginxAnnotations["force-ssl-redirect"] == "true"
	if sslRedirect {
		var b strings.Builder
		fmt.Fprintf(&b, `apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: %s-redirect
  namespace: %s
spec:
  parentRefs:
    - name: main-gateway
      namespace: envoy-gateway-system
      sectionName: http
`, ing.Name, ing.Namespace)

		if len(ing.Hosts) > 0 {
			b.WriteString("  hostnames:\n")
			for _, host := range ing.Hosts {
				fmt.Fprintf(&b, "    - \"%s\"\n", host)
			}
		}

		b.WriteString(`  rules:
    - filters:
        - type: RequestRedirect
          requestRedirect:
            scheme: https
            statusCode: 301
`)

		files = append(files, generator.GeneratedFile{
			RelPath:     fmt.Sprintf("04-httproutes/%s-%s-redirect.yaml", ing.Namespace, ing.Name),
			Content:     b.String(),
			Description: fmt.Sprintf("HTTP→HTTPS redirect for %s/%s", ing.Namespace, ing.Name),
			Category:    "httproute",
		})
	}

	// Collect matching HTTPS listener sectionNames for this Ingress's TLS hosts
	var matchedListeners []string
	if len(ing.TLS) > 0 {
		seen := make(map[string]bool)
		for _, tls := range ing.TLS {
			for _, host := range tls.Hosts {
				if sec, ok := hostToListener[host]; ok && !seen[sec] {
					seen[sec] = true
					matchedListeners = append(matchedListeners, sec)
				}
			}
		}
		sort.Strings(matchedListeners)
	}

	// Generate main HTTPRoute
	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: %s
  namespace: %s
spec:
  parentRefs:
`, ing.Name, ing.Namespace)

	if len(matchedListeners) > 0 {
		for _, sec := range matchedListeners {
			fmt.Fprintf(&b, `    - name: main-gateway
      namespace: envoy-gateway-system
      sectionName: %s
`, sec)
		}
	} else {
		b.WriteString(`    - name: main-gateway
      namespace: envoy-gateway-system
`)
	}

	if len(ing.Hosts) > 0 {
		b.WriteString("  hostnames:\n")
		for _, host := range ing.Hosts {
			fmt.Fprintf(&b, "    - \"%s\"\n", host)
		}
	}

	rewriteTarget, hasRewrite := ing.NginxAnnotations["rewrite-target"]
	b.WriteString("  rules:\n")
	for _, rule := range ing.Rules {
		for _, path := range rule.Paths {
			matchType := "PathPrefix"
			if path.PathType == "Exact" {
				matchType = "Exact"
			}
			// Detect regex paths
			if strings.ContainsAny(path.Path, "()|[]") {
				matchType = "RegularExpression"
			}

			matchValue := path.Path
			filterYAML := ""
			if hasRewrite {
				matchType, matchValue, filterYAML = resolveURLRewrite(matchType, matchValue, rewriteTarget)
			}
			portVal := path.ServicePort
			portComment := ""
			if portVal <= 0 {
				portVal = 80
				if path.ServicePortName != "" {
					portComment = fmt.Sprintf(" # TODO: Gateway API requires numeric port (source named port: %s)", path.ServicePortName)
				}
			}

			fmt.Fprintf(&b, `    - matches:
        - path:
            type: %s
            value: %s
      backendRefs:
        - name: %s
          port: %d%s
`, matchType, matchValue, path.ServiceName, portVal, portComment)
			if filterYAML != "" {
				b.WriteString(filterYAML)
			}
		}
	}

	files = append(files, generator.GeneratedFile{
		RelPath:     fmt.Sprintf("04-httproutes/%s-%s.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("HTTPRoute for %s/%s", ing.Namespace, ing.Name),
		Category:    "httproute",
	})

	return files
}

var regexPrefixPattern = regexp.MustCompile(`^\^?(/[A-Za-z0-9._-]+)(?:\(/\|\$\)\(\.\*\)|/\(\.\*\))$`)
var captureSuffixPattern = regexp.MustCompile(`^(.*)/\$[0-9]+$`)

func resolveURLRewrite(matchType, matchValue, rewriteTarget string) (string, string, string) {
	if !strings.Contains(rewriteTarget, "$") {
		switch matchType {
		case "PathPrefix":
			return matchType, matchValue, fmt.Sprintf(`      filters:
        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplacePrefixMatch
              replacePrefixMatch: %s
`, rewriteTarget)
		case "Exact":
			return matchType, matchValue, fmt.Sprintf(`      filters:
        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplaceFullPath
              replaceFullPath: %s
`, rewriteTarget)
		default:
			return matchType, matchValue, fmt.Sprintf("      # TODO: Gateway API URLRewrite ReplacePrefixMatch requires PathPrefix; configure rewrite for %q\n", rewriteTarget)
		}
	}

	// Capture-group rewrite-target (e.g. "/$2"): convert standard NGINX prefix strip regex
	// such as "/api(/|$)(.*)" or "/api/(.*)" into a valid PathPrefix + ReplacePrefixMatch rule.
	if matchType == "RegularExpression" {
		if m := regexPrefixPattern.FindStringSubmatch(matchValue); len(m) == 2 {
			prefix := m[1]
			replacement := "/"
			if cm := captureSuffixPattern.FindStringSubmatch(rewriteTarget); len(cm) == 2 && cm[1] != "" {
				replacement = cm[1]
			}
			return "PathPrefix", prefix, fmt.Sprintf(`      filters:
        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplacePrefixMatch
              replacePrefixMatch: %s
`, replacement)
		}
		return matchType, matchValue, fmt.Sprintf("      # TODO: rewrite-target %q uses regex capture groups; configure URLRewrite or EnvoyPatchPolicy manually\n", rewriteTarget)
	}

	// Non-regex path on an Ingress that also uses a capture-group rewrite-target (e.g., "/" or "/ws"): do not attach /$2.
	return matchType, matchValue, ""
}

func generatePolicies(ing scanner.IngressInfo) []generator.GeneratedFile {
	var files []generator.GeneratedFile

	// Merge BackendTrafficPolicy (rate limit + timeout) into a single resource per HTTPRoute
	// so Envoy Gateway does not report conflicting policies on the same targetRef.
	rps, hasRateLimit := ing.NginxAnnotations["limit-rps"]
	timeoutRaw, hasTimeout := ing.NginxAnnotations["proxy-read-timeout"]
	if hasRateLimit || hasTimeout {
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
			reqSec, connectSec := normalizeTimeouts(timeoutRaw)
			fmt.Fprintf(&b, `  timeout:
    tcp:
      connectTimeout: %ds
    http:
      requestTimeout: %ds
`, connectSec, reqSec)
		}

		files = append(files, generator.GeneratedFile{
			RelPath:     fmt.Sprintf("05-policies/%s-%s-traffic-policy.yaml", ing.Namespace, ing.Name),
			Content:     b.String(),
			Description: fmt.Sprintf("BackendTrafficPolicy for %s/%s", ing.Namespace, ing.Name),
			Category:    "policy",
		})
	}

	// Auth policy
	if authURL, ok := ing.NginxAnnotations["auth-url"]; ok {
		target := parseExtAuthURL(authURL, ing.Namespace)
		backendName := target.ServiceName
		if target.IsExternal {
			backendName = fmt.Sprintf("%s-ext-auth", ing.Name)
			files = append(files, generateExtAuthBackend(ing, backendName, target))
		}

		var b strings.Builder
		fmt.Fprintf(&b, `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: %s-ext-auth
  namespace: %s
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      name: %s
  extAuth:
    http:
      backendRefs:
`, ing.Name, ing.Namespace, ing.Name)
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
			fmt.Fprintf(&b, "      # TODO: external HTTPS auth-url %q uses Backend %s; configure BackendTLSPolicy if upstream TLS verification is required\n", authURL, backendName)
		}
		fmt.Fprintf(&b, "      path: %q\n", target.Path)

		if headers, ok := ing.NginxAnnotations["auth-response-headers"]; ok {
			b.WriteString("      headersToBackend:\n")
			for _, h := range strings.Split(headers, ",") {
				trimmed := strings.TrimSpace(h)
				if trimmed != "" {
					fmt.Fprintf(&b, "        - %q\n", trimmed)
				}
			}
		}

		files = append(files, generator.GeneratedFile{
			RelPath:     fmt.Sprintf("05-policies/%s-%s-security.yaml", ing.Namespace, ing.Name),
			Content:     b.String(),
			Description: fmt.Sprintf("Security policy for %s/%s", ing.Namespace, ing.Name),
			Category:    "policy",
		})
	}

	return files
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

func generateVerifyScript(scan *scanner.ScanResult) generator.GeneratedFile {
	var b strings.Builder
	b.WriteString(`#!/bin/bash
set -euo pipefail

echo "=== Verifying Gateway API Migration ==="
echo ""

# Get Envoy Gateway IP
EG_IP=$(kubectl get svc -n envoy-gateway-system -l gateway.networking.k8s.io/owning-gateway-name=main-gateway -o jsonpath='{.items[0].status.loadBalancer.ingress[0].ip}' 2>/dev/null)

if [ -z "$EG_IP" ]; then
  echo "❌ Could not get Envoy Gateway LoadBalancer IP"
  exit 1
fi

echo "Envoy Gateway IP: $EG_IP"
echo ""

`)
	for _, ing := range scan.Ingresses {
		for _, host := range ing.Hosts {
			fmt.Fprintf(&b, `echo "Testing %s..."
curl -sk --resolve %s:443:$EG_IP https://%s/ -o /dev/null -w "  %%{http_code} %%{time_total}s\n"
`, host, host, host)
		}
	}

	b.WriteString(`
echo ""
echo "✅ Verification complete"
`)

	return generator.GeneratedFile{
		RelPath:     "06-verify.sh",
		Content:     b.String(),
		Description: "Verification script for Gateway API migration",
		Category:    "verify",
	}
}

func generateCleanupScript() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "07-cleanup/remove-nginx.sh",
		Content: `#!/bin/bash
set -euo pipefail

echo "=== Removing NGINX Ingress Controller ==="
echo ""
echo "⚠️  WARNING: Only run this after:"
echo "   1. DNS has been updated to Envoy Gateway IP"
echo "   2. Traffic has been flowing through Envoy Gateway for 24+ hours"
echo "   3. No errors in Envoy Gateway logs"
echo ""
read -p "Are you sure? (yes/no): " CONFIRM

if [ "$CONFIRM" != "yes" ]; then
  echo "Cancelled."
  exit 0
fi

# Backup NGINX values
echo "Backing up NGINX Helm values..."
helm get values ingress-nginx -n ingress-nginx > nginx-values-backup.yaml 2>/dev/null || true

# Uninstall NGINX
echo "Removing NGINX Ingress Controller..."
helm uninstall ingress-nginx -n ingress-nginx

echo ""
echo "✅ NGINX removed. Backup saved to nginx-values-backup.yaml"
`,
		Description: "Cleanup script — removes NGINX after migration",
		Category:    "cleanup",
	}
}
