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

	plans := buildCanaryPlans(scan.Ingresses)

	// 2. Middlewares and ServersTransports
	for _, ing := range scan.Ingresses {
		if len(ing.NginxAnnotations) == 0 {
			continue
		}
		key := ingressKey{Namespace: ing.Namespace, Name: ing.Name}
		if plans.mergedWeighted[key] {
			// Emit only ServersTransport if the weighted-merged canary needs custom timeouts.
			if transportDoc := buildServersTransport(ing); transportDoc != "" {
				files = append(files, generator.GeneratedFile{
					RelPath:     fmt.Sprintf("02-middlewares/%s-%s.yaml", ing.Namespace, ing.Name),
					Content:     transportDoc,
					Description: fmt.Sprintf("Traefik ServersTransport CRD for merged canary %s/%s", ing.Namespace, ing.Name),
					Category:    "middleware",
				})
			}
			continue
		}
		mw := generateMiddleware(ing)
		if mw.Content != "" {
			files = append(files, mw)
		}
	}

	// 3. Updated ingresses (or Traefik IngressRoutes when CRD routing/service features are needed)
	for _, ing := range scan.Ingresses {
		key := ingressKey{Namespace: ing.Namespace, Name: ing.Name}
		if plans.mergedWeighted[key] {
			continue
		}
		if usesIngressRoute(ing, plans) {
			files = append(files, generateIngressRoute(ing, plans))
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

type ingressKey struct {
	Namespace string
	Name      string
}

type routeMatchKey struct {
	Host string
	Path string
}

type canaryAttachment struct {
	Ingress scanner.IngressInfo
	Path    scanner.PathInfo
	Weight  int
}

type canaryPlan struct {
	mergedWeighted map[ingressKey]bool
	primaryTargets map[ingressKey]map[routeMatchKey][]canaryAttachment
	primaryNotes   map[ingressKey][]string
}

func buildCanaryPlans(ingresses []scanner.IngressInfo) canaryPlan {
	plan := canaryPlan{
		mergedWeighted: make(map[ingressKey]bool),
		primaryTargets: make(map[ingressKey]map[routeMatchKey][]canaryAttachment),
		primaryNotes:   make(map[ingressKey][]string),
	}

	for _, canaryIng := range ingresses {
		if canaryIng.NginxAnnotations["canary"] != "true" {
			continue
		}

		hasHeader := strings.TrimSpace(canaryIng.NginxAnnotations["canary-by-header"]) != ""
		hasCookie := strings.TrimSpace(canaryIng.NginxAnnotations["canary-by-cookie"]) != ""
		hasHeaderOrCookie := hasHeader || hasCookie

		weight, validWeight := parseNonNegativeInt(canaryIng.NginxAnnotations["canary-weight"])
		if validWeight && weight > 100 {
			weight = 100
		}

		// Pair weighted canaries (either weight-only or header/cookie + positive weight) onto matching primary routes.
		if !hasHeaderOrCookie || (validWeight && weight > 0) {
			if !validWeight {
				weight = 0
			}
			cKey := ingressKey{Namespace: canaryIng.Namespace, Name: canaryIng.Name}
			if primaryKey, attached := attachCanaryToPrimary(canaryIng, weight, ingresses, plan.primaryTargets); attached {
				if !hasHeaderOrCookie {
					plan.mergedWeighted[cKey] = true
				}
				plan.primaryNotes[primaryKey] = append(plan.primaryNotes[primaryKey],
					fmt.Sprintf("Merged weighted canary %s/%s (%d%% weight) into matching IngressRoute service(s)", canaryIng.Namespace, canaryIng.Name, weight))
			}
		}
	}

	return plan
}

func attachCanaryToPrimary(
	canaryIng scanner.IngressInfo,
	weight int,
	ingresses []scanner.IngressInfo,
	targets map[ingressKey]map[routeMatchKey][]canaryAttachment,
) (ingressKey, bool) {
	canaryPaths := make(map[routeMatchKey]scanner.PathInfo)
	for _, r := range canaryIng.Rules {
		for _, p := range r.Paths {
			canaryPaths[routeMatchKey{Host: r.Host, Path: normalizeIngressPath(p.Path)}] = p
		}
	}
	if len(canaryPaths) == 0 {
		return ingressKey{}, false
	}

	for _, candidate := range ingresses {
		if candidate.Namespace != canaryIng.Namespace || candidate.NginxAnnotations["canary"] == "true" {
			continue
		}
		pKey := ingressKey{Namespace: candidate.Namespace, Name: candidate.Name}
		matched := false
		for _, r := range candidate.Rules {
			for _, p := range r.Paths {
				mk := routeMatchKey{Host: r.Host, Path: normalizeIngressPath(p.Path)}
				cPath, ok := canaryPaths[mk]
				if !ok {
					continue
				}
				if targets[pKey] == nil {
					targets[pKey] = make(map[routeMatchKey][]canaryAttachment)
				}
				targets[pKey][mk] = append(targets[pKey][mk], canaryAttachment{
					Ingress: canaryIng,
					Path:    cPath,
					Weight:  weight,
				})
				matched = true
			}
		}
		if matched {
			return pKey, true
		}
	}
	return ingressKey{}, false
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

func backendScheme(ing scanner.IngressInfo) (string, string) {
	proto := strings.ToUpper(strings.TrimSpace(ing.NginxAnnotations["backend-protocol"]))
	switch proto {
	case "", "HTTP":
		return "", ""
	case "GRPC":
		return "h2c", ""
	case "HTTPS", "GRPCS":
		return "https", ""
	default:
		return "", proto
	}
}

func hasStickyAffinity(ing scanner.IngressInfo) bool {
	return strings.EqualFold(strings.TrimSpace(ing.NginxAnnotations["affinity"]), "cookie")
}

func usesIngressRoute(ing scanner.IngressInfo, plan canaryPlan) bool {
	if usesRegexRouting(ing) || resolveRewritePlan(ing).PerPath || hasServersTransport(ing) || hasStickyAffinity(ing) {
		return true
	}
	if scheme, _ := backendScheme(ing); scheme != "" {
		return true
	}
	if ing.NginxAnnotations["canary"] == "true" {
		return true
	}
	key := ingressKey{Namespace: ing.Namespace, Name: ing.Name}
	return len(plan.primaryTargets[key]) > 0
}

func formatMatcherArg(val string) string {
	if !strings.Contains(val, "`") {
		return fmt.Sprintf("`%s`", val)
	}
	return fmt.Sprintf("%q", val)
}

func canaryMatchClauses(ing scanner.IngressInfo) ([]string, bool) {
	if ing.NginxAnnotations["canary"] != "true" {
		return nil, false
	}

	var clauses []string
	if hdr := strings.TrimSpace(ing.NginxAnnotations["canary-by-header"]); hdr != "" {
		if pat := strings.TrimSpace(ing.NginxAnnotations["canary-by-header-pattern"]); pat != "" {
			clauses = append(clauses, fmt.Sprintf("HeaderRegexp(%s, %s)", formatMatcherArg(hdr), formatMatcherArg(pat)))
		} else {
			val := strings.TrimSpace(ing.NginxAnnotations["canary-by-header-value"])
			if val == "" {
				val = "always"
			}
			clauses = append(clauses, fmt.Sprintf("Header(%s, %s)", formatMatcherArg(hdr), formatMatcherArg(val)))
		}
	}
	if cookie := strings.TrimSpace(ing.NginxAnnotations["canary-by-cookie"]); cookie != "" {
		pattern := fmt.Sprintf(`(?:^|;\s*)%s=always(?:;|$)`, regexp.QuoteMeta(cookie))
		clauses = append(clauses, fmt.Sprintf("HeaderRegexp(`Cookie`, %s)", formatMatcherArg(pattern)))
	}
	return clauses, len(clauses) > 0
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

	p := normalizeIngressPath(path)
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

type stickyCookieConfig struct {
	Name     string
	Path     string
	MaxAge   *int
	Secure   bool
	SameSite string
}

type traefikServiceRef struct {
	Name             string
	Port             string
	Weight           *int
	Scheme           string
	ServersTransport string
	Sticky           *stickyCookieConfig
}

type ingressRouteEntry struct {
	Host        string
	Match       string
	Priority    int
	Middlewares []string
	Services    []traefikServiceRef
}

func buildStickyCookieConfig(ing scanner.IngressInfo) *stickyCookieConfig {
	if !hasStickyAffinity(ing) {
		return nil
	}
	cfg := &stickyCookieConfig{
		Name:   strings.TrimSpace(ing.NginxAnnotations["session-cookie-name"]),
		Path:   strings.TrimSpace(ing.NginxAnnotations["session-cookie-path"]),
		Secure: strings.EqualFold(strings.TrimSpace(ing.NginxAnnotations["session-cookie-secure"]), "true"),
	}
	if maxAge, ok := parseNonNegativeInt(ing.NginxAnnotations["session-cookie-max-age"]); ok {
		cfg.MaxAge = &maxAge
	}
	sameSite := strings.ToLower(strings.TrimSpace(ing.NginxAnnotations["session-cookie-samesite"]))
	switch sameSite {
	case "lax", "strict", "none":
		cfg.SameSite = sameSite
	}
	return cfg
}

func buildServiceRef(ing scanner.IngressInfo, p scanner.PathInfo, weight *int) traefikServiceRef {
	scheme, _ := backendScheme(ing)
	transport := ""
	if hasServersTransport(ing) {
		transport = ing.Name + "-transport"
	}
	return traefikServiceRef{
		Name:             p.ServiceName,
		Port:             formatTraefikPort(p),
		Weight:           weight,
		Scheme:           scheme,
		ServersTransport: transport,
		Sticky:           buildStickyCookieConfig(ing),
	}
}

func routeMigrationNotes(ing scanner.IngressInfo, plan canaryPlan, standaloneWeightedCanary bool) []string {
	var notes []string
	if _, cmRef := parseProxySetHeaders(ing.NginxAnnotations["proxy-set-headers"]); cmRef != "" {
		notes = append(notes, fmt.Sprintf("TODO: proxy-set-headers references ConfigMap %q — copy keys into customRequestHeaders on Middleware %s-headers", cmRef, ing.Name))
	}
	if deny, ok := ing.NginxAnnotations["denylist-source-range"]; ok && strings.TrimSpace(deny) != "" {
		notes = append(notes, fmt.Sprintf("TODO: denylist-source-range %q has no native Traefik equivalent — configure an inverted IPAllowList or plugin", strings.TrimSpace(deny)))
	}
	if strings.EqualFold(strings.TrimSpace(ing.NginxAnnotations["affinity-mode"]), "balanced") {
		notes = append(notes, "NOTE: affinity-mode=balanced is not supported by Traefik; sticky cookies provide persistent affinity")
	}
	if _, unsupportedProto := backendScheme(ing); unsupportedProto != "" {
		notes = append(notes, fmt.Sprintf("TODO: backend-protocol %q is not supported natively in Traefik", unsupportedProto))
	}
	if hashBy, ok := ing.NginxAnnotations["upstream-hash-by"]; ok && strings.TrimSpace(hashBy) != "" {
		notes = append(notes, fmt.Sprintf("TODO: upstream-hash-by %q consistent hashing has no native Traefik equivalent", strings.TrimSpace(hashBy)))
	}
	key := ingressKey{Namespace: ing.Namespace, Name: ing.Name}
	notes = append(notes, plan.primaryNotes[key]...)
	if standaloneWeightedCanary {
		notes = append(notes, "TODO: no matching primary Ingress found in scan; add primary Service weight alongside canary Service before applying")
	}
	return notes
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

func writeIngressRouteDoc(b *strings.Builder, name, namespace string, annotations map[string]string, extraKeys []string, notes []string, entryPoints []string, routes []ingressRouteEntry, tlsEnabled bool, tlsSecret string) {
	b.WriteString("---\n")
	for _, note := range notes {
		fmt.Fprintf(b, "# %s\n", note)
	}
	b.WriteString("apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n")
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
			if r.Priority > 0 {
				fmt.Fprintf(b, "      priority: %d\n", r.Priority)
			}
			if len(r.Middlewares) > 0 {
				b.WriteString("      middlewares:\n")
				for _, mw := range r.Middlewares {
					fmt.Fprintf(b, "        - name: %s\n          namespace: %s\n", mw, namespace)
				}
			}
			b.WriteString("      services:\n")
			for _, s := range r.Services {
				fmt.Fprintf(b, "        - name: %s\n          port: %s\n", s.Name, s.Port)
				if s.Weight != nil {
					fmt.Fprintf(b, "          weight: %d\n", *s.Weight)
				}
				if s.Scheme != "" {
					fmt.Fprintf(b, "          scheme: %s\n", s.Scheme)
				}
				if s.ServersTransport != "" {
					fmt.Fprintf(b, "          serversTransport: %s\n", s.ServersTransport)
				}
				if s.Sticky != nil {
					b.WriteString("          sticky:\n            cookie:")
					if s.Sticky.Name == "" && s.Sticky.Path == "" && s.Sticky.MaxAge == nil && !s.Sticky.Secure && s.Sticky.SameSite == "" {
						b.WriteString(" {}\n")
					} else {
						b.WriteByte('\n')
						if s.Sticky.Name != "" {
							fmt.Fprintf(b, "              name: %q\n", s.Sticky.Name)
						}
						if s.Sticky.Path != "" {
							fmt.Fprintf(b, "              path: %q\n", s.Sticky.Path)
						}
						if s.Sticky.MaxAge != nil {
							fmt.Fprintf(b, "              maxAge: %d\n", *s.Sticky.MaxAge)
						}
						if s.Sticky.Secure {
							b.WriteString("              secure: true\n")
						}
						if s.Sticky.SameSite != "" {
							fmt.Fprintf(b, "              sameSite: %q\n", s.Sticky.SameSite)
						}
					}
				}
			}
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

func generateIngressRoute(ing scanner.IngressInfo, plan canaryPlan) generator.GeneratedFile {
	ingKey := ingressKey{Namespace: ing.Namespace, Name: ing.Name}
	rewrites := resolveRewritePlan(ing)
	nonRedirectMWs := middlewareBaseNames(ing, false)
	canaryClauses, isCanaryRule := canaryMatchClauses(ing)

	standaloneWeightedCanary := false
	var standaloneWeight *int
	if ing.NginxAnnotations["canary"] == "true" && !isCanaryRule {
		standaloneWeightedCanary = true
		w, ok := parseNonNegativeInt(ing.NginxAnnotations["canary-weight"])
		if !ok {
			w = 0
		}
		if w > 100 {
			w = 100
		}
		standaloneWeight = &w
	}

	var redirectRoutes []ingressRouteEntry
	var mainRoutes []ingressRouteEntry

	for _, rule := range ing.Rules {
		for _, p := range rule.Paths {
			baseMatch := traefikMatchRule(rule.Host, p.Path, p.PathType)
			routeMatch := baseMatch
			priority := 0
			if isCanaryRule {
				priority = 1000
				if len(canaryClauses) == 1 {
					routeMatch += " && " + canaryClauses[0]
				} else {
					routeMatch += " && (" + strings.Join(canaryClauses, " || ") + ")"
				}
			}

			mws := append([]string{}, nonRedirectMWs...)
			if rewrites.PerPath {
				if perPathMW, ok := rewrites.ByPath[normalizeIngressPath(p.Path)]; ok {
					mws = append(mws, perPathMW)
				}
			}

			var services []traefikServiceRef
			attachments := plan.primaryTargets[ingKey][routeMatchKey{Host: rule.Host, Path: normalizeIngressPath(p.Path)}]
			if len(attachments) > 0 {
				totalCanaryWeight := 0
				for _, att := range attachments {
					totalCanaryWeight += att.Weight
				}
				primaryWeight := 100 - totalCanaryWeight
				if primaryWeight < 0 {
					primaryWeight = 0
				}
				services = append(services, buildServiceRef(ing, p, &primaryWeight))
				for i := range attachments {
					att := attachments[i]
					w := att.Weight
					services = append(services, buildServiceRef(att.Ingress, att.Path, &w))
				}
			} else {
				services = append(services, buildServiceRef(ing, p, standaloneWeight))
			}

			mainRoutes = append(mainRoutes, ingressRouteEntry{
				Host:        rule.Host,
				Match:       routeMatch,
				Priority:    priority,
				Middlewares: mws,
				Services:    services,
			})
			redirectRoutes = append(redirectRoutes, ingressRouteEntry{
				Host:        rule.Host,
				Match:       routeMatch,
				Priority:    priority,
				Middlewares: []string{ing.Name + "-redirect-https"},
				Services:    services,
			})
		}
	}

	extraKeys := preservedAnnotations(ing)
	notes := routeMigrationNotes(ing, plan, standaloneWeightedCanary)
	sslRedirect := ing.NginxAnnotations["ssl-redirect"] == "true" || ing.NginxAnnotations["force-ssl-redirect"] == "true"
	hasTLS := len(ing.TLS) > 0

	var b strings.Builder
	wroteNotes := false
	consumeNotes := func() []string {
		if wroteNotes {
			return nil
		}
		wroteNotes = true
		return notes
	}

	if sslRedirect {
		writeIngressRouteDoc(&b, ing.Name+"-redirect", ing.Namespace, ing.Annotations, extraKeys, consumeNotes(),
			[]string{"web"}, redirectRoutes, false, "")
	}

	if sslRedirect || hasTLS {
		var secretOrder []string
		bySecret := make(map[string][]ingressRouteEntry)
		for _, r := range mainRoutes {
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
			writeIngressRouteDoc(&b, routeName, ing.Namespace, ing.Annotations, extraKeys, consumeNotes(),
				[]string{"websecure"}, bySecret[sec], true, sec)
		}
	} else {
		writeIngressRouteDoc(&b, ing.Name, ing.Namespace, ing.Annotations, extraKeys, consumeNotes(),
			[]string{"web"}, mainRoutes, false, "")
	}

	return generator.GeneratedFile{
		RelPath:     fmt.Sprintf("03-ingresses/%s-%s.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("Traefik IngressRoute for %s/%s", ing.Namespace, ing.Name),
		Category:    "ingress",
	}
}

func generateUpdatedIngress(ing scanner.IngressInfo) generator.GeneratedFile {
	var b strings.Builder

	for _, note := range routeMigrationNotes(ing, canaryPlan{}, false) {
		fmt.Fprintf(&b, "# %s\n", note)
	}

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
