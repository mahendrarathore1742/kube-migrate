package traefik

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/kube-migrate/kube-migrate/pkg/analyzer"
	"github.com/kube-migrate/kube-migrate/pkg/generator"
	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

// Migrator generates Traefik migration files.
type Migrator struct{}

// NewMigrator creates a new Traefik migrator.
func NewMigrator() *Migrator {
	return &Migrator{}
}

// Migrate generates all files for Traefik migration.
func (m *Migrator) Migrate(scan *scanner.ScanResult, report *analyzer.AnalysisReport) ([]generator.GeneratedFile, error) {
	var files []generator.GeneratedFile

	// 1. Install scripts
	files = append(files, generateHelmInstall())
	files = append(files, generateHelmValues())

	// 2. Middlewares (one per ingress that needs them)
	for _, ing := range scan.Ingresses {
		if len(ing.NginxAnnotations) > 0 {
			mw := generateMiddleware(ing)
			if mw.Content != "" {
				files = append(files, mw)
			}
		}
	}

	// 3. Updated ingresses (or Traefik IngressRoutes for regex paths)
	for _, ing := range scan.Ingresses {
		if usesRegexRouting(ing) {
			files = append(files, generateIngressRoute(ing))
		} else {
			files = append(files, generateUpdatedIngress(ing))
		}
	}

	// 4. Verify script
	files = append(files, generateVerifyScript(scan))

	// 5. DNS guide
	files = append(files, generateDNSGuide())

	// 6. Cleanup
	files = append(files, generateCleanupScript())

	return files, nil
}

func generateHelmInstall() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "01-install-traefik/helm-install.sh",
		Content: `#!/bin/bash
set -euo pipefail

echo "=== Installing Traefik v3 alongside NGINX ==="
echo "This is safe — NGINX continues serving all traffic"
echo ""

# Add Traefik Helm repo
helm repo add traefik https://traefik.github.io/charts
helm repo update

# Install Traefik with custom values
helm install traefik traefik/traefik \
  --namespace traefik-system \
  --create-namespace \
  -f "$(dirname "$0")/values.yaml" \
  --wait

echo ""
echo "✅ Traefik installed successfully"
echo "   Traefik LoadBalancer IP:"
kubectl get svc -n traefik-system traefik -o jsonpath='{.status.loadBalancer.ingress[0].ip}'
echo ""
`,
		Description: "Traefik Helm install script",
		Category:    "install",
	}
}

func generateHelmValues() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "01-install-traefik/values.yaml",
		Content: `# Traefik Helm values — production-ready defaults
# Docs: https://doc.traefik.io/traefik/

# Replicas for high availability
deployment:
  replicas: 2

# Pod anti-affinity to spread across nodes
affinity:
  podAntiAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 100
        podAffinityTerm:
          labelSelector:
            matchLabels:
              app.kubernetes.io/name: traefik
          topologyKey: kubernetes.io/hostname

# Minimum availability
podDisruptionBudget:
  enabled: true
  minAvailable: 1

# Service — gets its own LoadBalancer IP
service:
  enabled: true
  spec:
    type: LoadBalancer

# Entrypoints
ports:
  web:
    port: 8000
    expose:
      default: true
    exposedPort: 80
  websecure:
    port: 8443
    expose:
      default: true
    exposedPort: 443
    http:
      tls:
        enabled: true

log:
  level: INFO
accessLog:
  enabled: true
`,
		Description: "Traefik Helm values file",
		Category:    "install",
	}
}

func generateMiddleware(ing scanner.IngressInfo) generator.GeneratedFile {
	var middlewares []string

	// Rate limiting
	if rps, ok := ing.NginxAnnotations["limit-rps"]; ok {
		middlewares = append(middlewares, fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-rate-limit
  namespace: %s
spec:
  rateLimit:
    average: %s
    burst: %s`, ing.Name, ing.Namespace, rps, rps))
	}

	// IP allowlist
	if ips, ok := ing.NginxAnnotations["whitelist-source-range"]; ok {
		cidrs := strings.Split(ips, ",")
		cidrList := ""
		for _, c := range cidrs {
			cidrList += fmt.Sprintf("\n      - \"%s\"", strings.TrimSpace(c))
		}
		middlewares = append(middlewares, fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-ip-allowlist
  namespace: %s
spec:
  ipAllowList:
    sourceRange:%s`, ing.Name, ing.Namespace, cidrList))
	}

	// Forward auth
	if authURL, ok := ing.NginxAnnotations["auth-url"]; ok {
		mw := fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-forward-auth
  namespace: %s
spec:
  forwardAuth:
    address: "%s"`, ing.Name, ing.Namespace, authURL)

		if headers, ok := ing.NginxAnnotations["auth-response-headers"]; ok {
			mw += "\n    authResponseHeaders:"
			for _, h := range strings.Split(headers, ",") {
				mw += fmt.Sprintf("\n      - \"%s\"", strings.TrimSpace(h))
			}
		}
		middlewares = append(middlewares, mw)
	}

	// CORS
	if ing.NginxAnnotations["enable-cors"] == "true" {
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
		middlewares = append(middlewares, cors.String())
	}

	// SSL redirect (ssl-redirect or force-ssl-redirect)
	if ing.NginxAnnotations["ssl-redirect"] == "true" || ing.NginxAnnotations["force-ssl-redirect"] == "true" {
		middlewares = append(middlewares, fmt.Sprintf(`---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: %s-redirect-https
  namespace: %s
spec:
  redirectScheme:
    scheme: https
    permanent: true`, ing.Name, ing.Namespace))
	}

	if len(middlewares) == 0 {
		return generator.GeneratedFile{}
	}

	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("02-middlewares/%s-%s.yaml", ing.Namespace, ing.Name),
		Content:     strings.Join(middlewares, "\n"),
		Description: fmt.Sprintf("Traefik Middleware CRDs for %s/%s", ing.Namespace, ing.Name),
		Category:    "middleware",
	}
}

func splitTrimCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func preservedAnnotations(ing scanner.IngressInfo) []string {
	var extraKeys []string
	for k := range ing.Annotations {
		if k == "kubernetes.io/ingress.class" || strings.HasPrefix(k, "nginx.ingress.kubernetes.io/") {
			continue
		}
		extraKeys = append(extraKeys, k)
	}
	sort.Strings(extraKeys)
	return extraKeys
}

func middlewareBaseNames(ing scanner.IngressInfo, includeRedirect bool) []string {
	var names []string
	if _, ok := ing.NginxAnnotations["limit-rps"]; ok {
		names = append(names, ing.Name+"-rate-limit")
	}
	if _, ok := ing.NginxAnnotations["whitelist-source-range"]; ok {
		names = append(names, ing.Name+"-ip-allowlist")
	}
	if _, ok := ing.NginxAnnotations["auth-url"]; ok {
		names = append(names, ing.Name+"-forward-auth")
	}
	if ing.NginxAnnotations["enable-cors"] == "true" {
		names = append(names, ing.Name+"-cors")
	}
	if includeRedirect && (ing.NginxAnnotations["ssl-redirect"] == "true" || ing.NginxAnnotations["force-ssl-redirect"] == "true") {
		names = append(names, ing.Name+"-redirect-https")
	}
	return names
}

func isRegexPath(path string) bool {
	return strings.ContainsAny(path, "()|[]^$") || strings.Contains(path, ".*")
}

func usesRegexRouting(ing scanner.IngressInfo) bool {
	if ing.NginxAnnotations["use-regex"] == "true" {
		return true
	}
	for _, rule := range ing.Rules {
		for _, p := range rule.Paths {
			if isRegexPath(p.Path) {
				return true
			}
		}
	}
	return false
}

func traefikMatchRule(host, path, pathType string) string {
	var parts []string
	if host != "" {
		if strings.HasPrefix(host, "*.") {
			parts = append(parts, fmt.Sprintf("HostRegexp(`^[^.]+%s$`)", regexp.QuoteMeta(host[1:])))
		} else {
			parts = append(parts, fmt.Sprintf("Host(`%s`)", host))
		}
	}

	p := path
	if p == "" {
		p = "/"
	}
	switch {
	case isRegexPath(p):
		expr := p
		if !strings.HasPrefix(expr, "^") {
			expr = "^" + expr
		}
		parts = append(parts, fmt.Sprintf("PathRegexp(`%s`)", expr))
	case pathType == "Exact":
		parts = append(parts, fmt.Sprintf("Path(`%s`)", p))
	default:
		parts = append(parts, fmt.Sprintf("PathPrefix(`%s`)", p))
	}

	return strings.Join(parts, " && ")
}

type ingressRouteEntry struct {
	Host        string
	Match       string
	ServiceName string
	Port        string
}

func formatTraefikPort(p scanner.PathInfo) string {
	if p.ServicePort > 0 {
		return fmt.Sprintf("%d", p.ServicePort)
	}
	if p.ServicePortName != "" {
		return p.ServicePortName
	}
	return "80"
}

func tlsSecretForHost(ing scanner.IngressInfo, host string) string {
	if len(ing.TLS) == 0 {
		return ""
	}
	for _, tls := range ing.TLS {
		for _, h := range tls.Hosts {
			if h == host {
				return tls.SecretName
			}
		}
	}
	return ing.TLS[0].SecretName
}

func writeIngressRouteDoc(b *strings.Builder, name, namespace string, annotations map[string]string, extraKeys []string, entryPoints []string, routes []ingressRouteEntry, mwNames []string, tlsEnabled bool, tlsSecret string) {
	b.WriteString("---\napiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n")
	fmt.Fprintf(b, "  name: %s\n  namespace: %s\n", name, namespace)
	if len(extraKeys) > 0 {
		b.WriteString("  annotations:\n")
		for _, k := range extraKeys {
			fmt.Fprintf(b, "    %s: %q\n", k, annotations[k])
		}
	}
	b.WriteString("spec:\n  entryPoints:\n")
	for _, ep := range entryPoints {
		fmt.Fprintf(b, "    - %s\n", ep)
	}
	if len(routes) == 0 {
		b.WriteString("  routes: []\n")
	} else {
		b.WriteString("  routes:\n")
		for _, r := range routes {
			fmt.Fprintf(b, "    - match: %q\n      kind: Rule\n", r.Match)
			if len(mwNames) > 0 {
				b.WriteString("      middlewares:\n")
				for _, mw := range mwNames {
					fmt.Fprintf(b, "        - name: %s\n          namespace: %s\n", mw, namespace)
				}
			}
			b.WriteString("      services:\n")
			fmt.Fprintf(b, "        - name: %s\n          port: %s\n", r.ServiceName, r.Port)
		}
	}
	if tlsEnabled {
		if tlsSecret != "" {
			fmt.Fprintf(b, "  tls:\n    secretName: %s\n", tlsSecret)
		} else {
			b.WriteString("  tls: {}\n")
		}
	}
}

func generateIngressRoute(ing scanner.IngressInfo) generator.GeneratedFile {
	var routes []ingressRouteEntry
	for _, rule := range ing.Rules {
		for _, p := range rule.Paths {
			routes = append(routes, ingressRouteEntry{
				Host:        rule.Host,
				Match:       traefikMatchRule(rule.Host, p.Path, p.PathType),
				ServiceName: p.ServiceName,
				Port:        formatTraefikPort(p),
			})
		}
	}

	extraKeys := preservedAnnotations(ing)
	sslRedirect := ing.NginxAnnotations["ssl-redirect"] == "true" || ing.NginxAnnotations["force-ssl-redirect"] == "true"
	hasTLS := len(ing.TLS) > 0
	nonRedirectMWs := middlewareBaseNames(ing, false)

	var b strings.Builder
	if sslRedirect {
		writeIngressRouteDoc(&b, ing.Name+"-redirect", ing.Namespace, ing.Annotations, extraKeys,
			[]string{"web"}, routes, []string{ing.Name + "-redirect-https"}, false, "")
	}

	if sslRedirect || hasTLS {
		var secretOrder []string
		bySecret := make(map[string][]ingressRouteEntry)
		for _, r := range routes {
			sec := tlsSecretForHost(ing, r.Host)
			if _, seen := bySecret[sec]; !seen {
				secretOrder = append(secretOrder, sec)
			}
			bySecret[sec] = append(bySecret[sec], r)
		}
		if len(secretOrder) == 0 {
			secretOrder = append(secretOrder, tlsSecretForHost(ing, ""))
		}
		for i, sec := range secretOrder {
			routeName := ing.Name
			if i > 0 {
				routeName = fmt.Sprintf("%s-%d", ing.Name, i+1)
			}
			writeIngressRouteDoc(&b, routeName, ing.Namespace, ing.Annotations, extraKeys,
				[]string{"websecure"}, bySecret[sec], nonRedirectMWs, true, sec)
		}
	} else {
		writeIngressRouteDoc(&b, ing.Name, ing.Namespace, ing.Annotations, extraKeys,
			[]string{"web"}, routes, nonRedirectMWs, false, "")
	}

	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("03-ingresses/%s-%s.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("Traefik IngressRoute for %s/%s (regex routing)", ing.Namespace, ing.Name),
		Category:    "ingress",
	}
}

func generateUpdatedIngress(ing scanner.IngressInfo) generator.GeneratedFile {
	var b strings.Builder

	fmt.Fprintf(&b, `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: %s
  namespace: %s
  annotations:
    # Switched to Traefik
    kubernetes.io/ingress.class: traefik`, ing.Name, ing.Namespace)

	// Preserve non-NGINX annotations (e.g., cert-manager, external-dns)
	for _, k := range preservedAnnotations(ing) {
		fmt.Fprintf(&b, "\n    %s: %q", k, ing.Annotations[k])
	}

	// Add middleware annotations if any were generated
	var mwNames []string
	for _, base := range middlewareBaseNames(ing, true) {
		mwNames = append(mwNames, fmt.Sprintf("%s-%s@kubernetescrd", ing.Namespace, base))
	}

	if len(mwNames) > 0 {
		fmt.Fprintf(&b, "\n    traefik.ingress.kubernetes.io/router.middlewares: %s",
			strings.Join(mwNames, ","))
	}

	b.WriteString("\nspec:\n  ingressClassName: traefik\n")

	// TLS
	if len(ing.TLS) > 0 {
		b.WriteString("  tls:\n")
		for _, tls := range ing.TLS {
			fmt.Fprintf(&b, "    - secretName: %s\n", tls.SecretName)
			if len(tls.Hosts) > 0 {
				b.WriteString("      hosts:\n")
				for _, h := range tls.Hosts {
					fmt.Fprintf(&b, "        - %s\n", h)
				}
			}
		}
	}

	// Rules
	if len(ing.Rules) > 0 {
		b.WriteString("  rules:\n")
		for _, rule := range ing.Rules {
			wroteRuleHeader := false
			if rule.Host != "" {
				fmt.Fprintf(&b, "    - host: %s\n", rule.Host)
				wroteRuleHeader = true
			}
			if len(rule.Paths) > 0 {
				if wroteRuleHeader {
					b.WriteString("      http:\n")
				} else {
					b.WriteString("    - http:\n")
				}
				b.WriteString("        paths:\n")
				for _, p := range rule.Paths {
					pathType := p.PathType
					if pathType == "" {
						pathType = "Prefix"
					}
					portVal := p.ServicePort
					if portVal <= 0 {
						portVal = 80
					}
					fmt.Fprintf(&b, "          - path: %s\n", p.Path)
					fmt.Fprintf(&b, "            pathType: %s\n", pathType)
					b.WriteString("            backend:\n")
					b.WriteString("              service:\n")
					fmt.Fprintf(&b, "                name: %s\n", p.ServiceName)
					b.WriteString("                port:\n")
					fmt.Fprintf(&b, "                  number: %d\n", portVal)
				}
			}
		}
	}

	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("03-ingresses/%s-%s.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("Updated Ingress for %s/%s (traefik ingressClassName)", ing.Namespace, ing.Name),
		Category:    "ingress",
	}
}

func generateVerifyScript(scan *scanner.ScanResult) generator.GeneratedFile {
	var b strings.Builder
	b.WriteString(`#!/bin/bash
set -euo pipefail

echo "=== Verifying Traefik Migration ==="
echo ""

# Get Traefik LoadBalancer IP
TRAEFIK_IP=$(kubectl get svc -n traefik-system traefik -o jsonpath='{.status.loadBalancer.ingress[0].ip}' 2>/dev/null)

if [ -z "$TRAEFIK_IP" ]; then
  echo "❌ Could not get Traefik LoadBalancer IP"
  exit 1
fi

echo "Traefik IP: $TRAEFIK_IP"
echo ""

`)

	for _, ing := range scan.Ingresses {
		for _, host := range ing.Hosts {
			fmt.Fprintf(&b, `echo "Testing %s..."
curl -sk --resolve %s:443:$TRAEFIK_IP https://%s/ -o /dev/null -w "  %%{http_code} %%{time_total}s\n"
`, host, host, host)
		}
	}

	b.WriteString(`
echo ""
echo "✅ Verification complete"
echo "   If all responses are 200, Traefik is ready for DNS cutover"
`)

	return generator.GeneratedFile{
		RelPath:     "04-verify.sh",
		Content:     b.String(),
		Description: "Verification script — tests all hosts via Traefik IP",
		Category:    "verify",
	}
}

func generateDNSGuide() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "05-dns-migration.md",
		Content: `# DNS Migration Guide

## Overview

After verifying that Traefik serves all hosts correctly, update DNS to point to the Traefik LoadBalancer IP.

## Steps

1. **Get the Traefik IP:**
   ` + "```bash" + `
   kubectl get svc -n traefik-system traefik -o jsonpath='{.status.loadBalancer.ingress[0].ip}'
   ` + "```" + `

2. **Update DNS records** — change A/CNAME records to the Traefik IP

3. **Wait for propagation** — DNS TTL determines how long this takes (typically 5–60 minutes)

4. **Monitor** — watch logs for errors:
   ` + "```bash" + `
   kubectl logs -n traefik-system -l app.kubernetes.io/name=traefik -f
   ` + "```" + `

5. **Keep NGINX running** for at least 24 hours as a safety net

## Rollback

If issues are found, revert DNS to the NGINX LoadBalancer IP:
` + "```bash" + `
kubectl get svc -n ingress-nginx ingress-nginx-controller -o jsonpath='{.status.loadBalancer.ingress[0].ip}'
` + "```" + `
`,
		Description: "DNS migration guide",
		Category:    "guide",
	}
}

func generateCleanupScript() generator.GeneratedFile {
	return generator.GeneratedFile{
		RelPath: "06-cleanup/remove-nginx.sh",
		Content: `#!/bin/bash
set -euo pipefail

echo "=== Removing NGINX Ingress Controller ==="
echo ""
echo "⚠️  WARNING: Only run this after:"
echo "   1. DNS has been updated to Traefik IP"
echo "   2. Traffic has been flowing through Traefik for 24+ hours"
echo "   3. No errors in Traefik logs"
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
