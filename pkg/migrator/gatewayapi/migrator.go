package gatewayapi

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/kube-migrate/kube-migrate/pkg/analyzer"
	"github.com/kube-migrate/kube-migrate/pkg/generator"
	"github.com/kube-migrate/kube-migrate/pkg/migrator"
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
	var routeAndPolicyFiles []generator.GeneratedFile
	needsExperimental := false

	// Gateway resources
	listeners, hostToListener := buildTLSListeners(scan)
	routeAndPolicyFiles = append(routeAndPolicyFiles, generateGatewayClass())
	routeAndPolicyFiles = append(routeAndPolicyFiles, generateGateway(listeners))
	routeAndPolicyFiles = append(routeAndPolicyFiles, generateReferenceGrants(listeners)...)

	enriched := make([]scanner.IngressInfo, len(scan.Ingresses))
	effectsByKey := make(map[migrator.IngressKey]migrator.SnippetEffects, len(scan.Ingresses))
	for i, ing := range scan.Ingresses {
		eIng, eff := migrator.ExtractIngressSnippets(ing)
		enriched[i] = eIng
		effectsByKey[migrator.IngressKey{Namespace: eIng.Namespace, Name: eIng.Name}] = eff
	}

	plans := migrator.BuildCanaryPlans(enriched)

	// Emit cert-manager Certificate CRDs so TLS issuance continues after leaving NGINX Ingress
	routeAndPolicyFiles = append(routeAndPolicyFiles, migrator.BuildCertManagerCertificates(
		enriched,
		func(ing scanner.IngressInfo) bool {
			return !plans.MergedWeighted[migrator.IngressKey{Namespace: ing.Namespace, Name: ing.Name}]
		},
		"03-gateway",
		"gateway",
	)...)

	// HTTPRoutes
	for _, ing := range enriched {
		key := migrator.IngressKey{Namespace: ing.Namespace, Name: ing.Name}
		if plans.MergedWeighted[key] {
			continue
		}
		routes, expRoutes := generateHTTPRoutes(ing, effectsByKey[key], hostToListener, plans)
		if expRoutes {
			needsExperimental = true
		}
		routeAndPolicyFiles = append(routeAndPolicyFiles, routes...)
	}

	// Policies
	for _, ing := range enriched {
		key := migrator.IngressKey{Namespace: ing.Namespace, Name: ing.Name}
		if plans.MergedWeighted[key] {
			continue
		}
		policies, expPolicies := generatePolicies(ing)
		if expPolicies {
			needsExperimental = true
		}
		routeAndPolicyFiles = append(routeAndPolicyFiles, policies...)
	}

	var files []generator.GeneratedFile

	// 1. CRD install
	files = append(files, generateCRDInstall(needsExperimental))

	// 2. Envoy Gateway install
	files = append(files, generateEnvoyGatewayInstall())
	files = append(files, generateEnvoyGatewayValues(scan.GlobalConfigMap))

	// 3-5. Gateway, HTTPRoutes, and Policies
	files = append(files, routeAndPolicyFiles...)

	// 6. Verify
	files = append(files, generateVerifyScript(scan))

	// 7. Cleanup
	files = append(files, generateCleanupScript())

	return files, nil
}

func generateCRDInstall(experimental bool) generator.GeneratedFile {
	bundle := "standard-install.yaml"
	note := "# Installing Standard channel Gateway API CRDs"
	if experimental {
		bundle = "experimental-install.yaml"
		note = "# Installing Experimental channel CRDs (required for BackendTLSPolicy / sessionPersistence)"
	}
	return generator.GeneratedFile{
		RelPath: "01-install-gateway-api-crds/install.sh",
		Content: fmt.Sprintf(`#!/bin/bash
set -euo pipefail

echo "=== Installing Gateway API CRDs ==="
echo "This is safe — it only registers API types, no traffic changes"
echo ""

%s
kubectl apply --server-side --force-conflicts -f https://github.com/kubernetes-sigs/gateway-api/releases/download/%s/%s

echo ""
echo "✅ Gateway API CRDs installed"
kubectl get crd | grep gateway
`, note, gatewayAPIVersion, bundle),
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

func generateEnvoyGatewayValues(globalCM *scanner.ControllerConfigMap) generator.GeneratedFile {
	var notes strings.Builder
	if globalCM != nil && len(globalCM.Data) > 0 {
		notes.WriteString("# Global ingress-nginx ConfigMap settings detected (" + globalCM.Namespace + "/" + globalCM.Name + "):\n")
		if strings.EqualFold(strings.TrimSpace(globalCM.Data["use-forwarded-headers"]), "true") {
			notes.WriteString("#   - use-forwarded-headers=true: verify ClientTrafficPolicy.headers / proxyProtocol for trusted proxies\n")
		}
		if bodySize := strings.TrimSpace(globalCM.Data["proxy-body-size"]); bodySize != "" {
			notes.WriteString("#   - proxy-body-size=" + bodySize + ": verify EnvoyPatchPolicy or ClientTrafficPolicy.connection.bufferLimit\n")
		}
		if sslProto := strings.TrimSpace(globalCM.Data["ssl-protocols"]); sslProto != "" {
			notes.WriteString("#   - ssl-protocols=" + sslProto + ": configure ClientTrafficPolicy.tls minVersion/ciphers if non-default\n")
		}
	}
	return generator.GeneratedFile{
		RelPath: "02-install-envoy-gateway/values.yaml",
		Content: notes.String() + `# Envoy Gateway Helm values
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

type headerMatchSpec struct {
	Type  string
	Name  string
	Value string
}

func generateHTTPRoutes(ing scanner.IngressInfo, effects migrator.SnippetEffects, hostToListener map[string]string, plan migrator.CanaryPlan) ([]generator.GeneratedFile, bool) {
	var files []generator.GeneratedFile
	usesExperimental := false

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

	headerMatchers := canaryHeaderMatches(ing)
	standaloneWeightedCanary := false
	var standaloneWeight *int
	if ing.NginxAnnotations["canary"] == "true" && len(headerMatchers) == 0 {
		standaloneWeightedCanary = true
		w, ok := migrator.ParseNonNegativeInt(ing.NginxAnnotations["canary-weight"])
		if !ok {
			w = 0
		}
		if w > 100 {
			w = 100
		}
		standaloneWeight = &w
	}

	var b strings.Builder
	for _, note := range routeMigrationNotes(ing, effects, plan, standaloneWeightedCanary) {
		fmt.Fprintf(&b, "# %s\n", note)
	}

	fmt.Fprintf(&b, `apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: %s
  namespace: %s
`, ing.Name, ing.Namespace)

	if dnsKeys := migrator.ExternalDNSAnnotations(ing); len(dnsKeys) > 0 {
		b.WriteString("  annotations:\n")
		for _, k := range dnsKeys {
			fmt.Fprintf(&b, "    %s: %q\n", k, ing.Annotations[k])
		}
	}

	b.WriteString("spec:\n  parentRefs:\n")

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

	ingKey := migrator.IngressKey{Namespace: ing.Namespace, Name: ing.Name}
	rewriteTarget, hasRewrite := ing.NginxAnnotations["rewrite-target"]
	sharedFilterItems := buildSharedHeaderFilters(ing, effects)
	snippetRedirectFilter := buildSnippetRedirectFilter(effects.Redirect)
	sessionBlock, hasSticky := buildSessionPersistenceBlock(ing)
	if hasSticky {
		usesExperimental = true
	}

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
			var ruleFilterItems []string
			filterTodo := ""
			if hasRewrite {
				var rewriteItem string
				matchType, matchValue, rewriteItem, filterTodo = resolveURLRewrite(matchType, matchValue, rewriteTarget)
				if rewriteItem != "" && snippetRedirectFilter == "" {
					ruleFilterItems = append(ruleFilterItems, rewriteItem)
				}
			}
			if snippetRedirectFilter != "" {
				ruleFilterItems = append(ruleFilterItems, snippetRedirectFilter)
			}
			ruleFilterItems = append(ruleFilterItems, sharedFilterItems...)

			writeRuleMatches(&b, matchType, matchValue, headerMatchers)
			if snippetRedirectFilter == "" {
				b.WriteString("      backendRefs:\n")

				attachments := plan.PrimaryTargets[ingKey][migrator.RouteMatchKey{Host: rule.Host, Path: migrator.NormalizeIngressPath(path.Path)}]
				if len(attachments) > 0 {
					totalCanary := 0
					for _, att := range attachments {
						totalCanary += att.Weight
					}
					primaryWeight := 100 - totalCanary
					if primaryWeight < 0 {
						primaryWeight = 0
					}
					writeBackendRef(&b, path.ServiceName, path.ServicePort, path.ServicePortName, &primaryWeight)
					for _, att := range attachments {
						w := att.Weight
						writeBackendRef(&b, att.Path.ServiceName, att.Path.ServicePort, att.Path.ServicePortName, &w)
					}
				} else {
					writeBackendRef(&b, path.ServiceName, path.ServicePort, path.ServicePortName, standaloneWeight)
				}
			}

			if filterTodo != "" {
				b.WriteString(filterTodo)
			}
			if len(ruleFilterItems) > 0 {
				b.WriteString("      filters:\n")
				for _, item := range ruleFilterItems {
					b.WriteString(item)
				}
			}
			if sessionBlock != "" && snippetRedirectFilter == "" {
				b.WriteString(sessionBlock)
			}
		}
	}

	files = append(files, generator.GeneratedFile{
		RelPath:     fmt.Sprintf("04-httproutes/%s-%s.yaml", ing.Namespace, ing.Name),
		Content:     b.String(),
		Description: fmt.Sprintf("HTTPRoute for %s/%s", ing.Namespace, ing.Name),
		Category:    "httproute",
	})

	return files, usesExperimental
}

func writeRuleMatches(b *strings.Builder, matchType, matchValue string, headerMatchers []headerMatchSpec) {
	b.WriteString("    - matches:\n")
	if len(headerMatchers) == 0 {
		fmt.Fprintf(b, `        - path:
            type: %s
            value: %s
`, matchType, matchValue)
		return
	}
	for _, hm := range headerMatchers {
		fmt.Fprintf(b, `        - path:
            type: %s
            value: %s
          headers:
            - type: %s
              name: %q
              value: %q
`, matchType, matchValue, hm.Type, hm.Name, hm.Value)
	}
}

func writeBackendRef(b *strings.Builder, svcName string, port int32, portName string, weight *int) {
	portVal := port
	portComment := ""
	if portVal <= 0 {
		portVal = 80
		if portName != "" {
			portComment = fmt.Sprintf(" # TODO: Gateway API requires numeric port (source named port: %s)", portName)
		}
	}
	fmt.Fprintf(b, "        - name: %s\n          port: %d%s\n", svcName, portVal, portComment)
	if weight != nil {
		fmt.Fprintf(b, "          weight: %d\n", *weight)
	}
}

func canaryHeaderMatches(ing scanner.IngressInfo) []headerMatchSpec {
	if ing.NginxAnnotations["canary"] != "true" {
		return nil
	}
	var specs []headerMatchSpec
	if hdr := strings.TrimSpace(ing.NginxAnnotations["canary-by-header"]); hdr != "" {
		if pat := strings.TrimSpace(ing.NginxAnnotations["canary-by-header-pattern"]); pat != "" {
			specs = append(specs, headerMatchSpec{Type: "RegularExpression", Name: hdr, Value: pat})
		} else {
			val := strings.TrimSpace(ing.NginxAnnotations["canary-by-header-value"])
			if val == "" {
				val = "always"
			}
			specs = append(specs, headerMatchSpec{Type: "Exact", Name: hdr, Value: val})
		}
	}
	if cookie := strings.TrimSpace(ing.NginxAnnotations["canary-by-cookie"]); cookie != "" {
		specs = append(specs, headerMatchSpec{
			Type:  "RegularExpression",
			Name:  "Cookie",
			Value: fmt.Sprintf(`(?:^|;\s*)%s=always(?:;|$)`, regexp.QuoteMeta(cookie)),
		})
	}
	return specs
}

func buildSnippetRedirectFilter(redir *analyzer.SnippetRedirect) string {
	if redir == nil || (redir.StatusCode != 301 && redir.StatusCode != 302) {
		return ""
	}
	u, err := url.Parse(redir.URL)
	if err != nil {
		return ""
	}
	var fb strings.Builder
	fb.WriteString("        - type: RequestRedirect\n          requestRedirect:\n")
	if u.Scheme != "" {
		fmt.Fprintf(&fb, "            scheme: %s\n", u.Scheme)
	}
	if u.Hostname() != "" {
		fmt.Fprintf(&fb, "            hostname: %s\n", u.Hostname())
	}
	if p := u.Port(); p != "" {
		if portNum, err := strconv.Atoi(p); err == nil && portNum > 0 {
			fmt.Fprintf(&fb, "            port: %d\n", portNum)
		}
	}
	if u.Path != "" {
		fmt.Fprintf(&fb, "            path:\n              type: ReplaceFullPath\n              replaceFullPath: %q\n", u.Path)
	}
	fmt.Fprintf(&fb, "            statusCode: %d\n", redir.StatusCode)
	return fb.String()
}

func buildSharedHeaderFilters(ing scanner.IngressInfo, effects migrator.SnippetEffects) []string {
	var filters []string

	if reqHeaders, _ := migrator.MergeRequestHeaders(ing, effects.RequestHeaders); len(reqHeaders) > 0 {
		keys := make([]string, 0, len(reqHeaders))
		for k := range reqHeaders {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		var fb strings.Builder
		fb.WriteString("        - type: RequestHeaderModifier\n          requestHeaderModifier:\n            set:\n")
		for _, k := range keys {
			fmt.Fprintf(&fb, "              - name: %q\n                value: %q\n", k, reqHeaders[k])
		}
		filters = append(filters, fb.String())
	}

	respHeaders := make(map[string]string, len(effects.ResponseHeaders)+1)
	for k, v := range effects.ResponseHeaders {
		respHeaders[k] = v
	}
	if migrator.HSTSEnabled(ing) {
		stsSeconds := int64(15724800)
		if parsed, ok := migrator.ParseHSTSMaxAge(ing.NginxAnnotations["hsts-max-age"]); ok {
			stsSeconds = parsed
		}
		hstsVal := fmt.Sprintf("max-age=%d", stsSeconds)
		if ing.NginxAnnotations["hsts-include-subdomains"] == "true" {
			hstsVal += "; includeSubDomains"
		}
		if ing.NginxAnnotations["hsts-preload"] == "true" {
			hstsVal += "; preload"
		}
		respHeaders["Strict-Transport-Security"] = hstsVal
	}

	if len(respHeaders) > 0 || len(effects.RemoveResponseHeaders) > 0 {
		var fb strings.Builder
		fb.WriteString("        - type: ResponseHeaderModifier\n          responseHeaderModifier:\n")
		if len(respHeaders) > 0 {
			keys := make([]string, 0, len(respHeaders))
			for k := range respHeaders {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			fb.WriteString("            set:\n")
			for _, k := range keys {
				fmt.Fprintf(&fb, "              - name: %q\n                value: %q\n", k, respHeaders[k])
			}
		}
		if len(effects.RemoveResponseHeaders) > 0 {
			fb.WriteString("            remove:\n")
			for _, h := range effects.RemoveResponseHeaders {
				fmt.Fprintf(&fb, "              - %q\n", h)
			}
		}
		filters = append(filters, fb.String())
	}

	return filters
}

func buildSessionPersistenceBlock(ing scanner.IngressInfo) (string, bool) {
	if !strings.EqualFold(strings.TrimSpace(ing.NginxAnnotations["affinity"]), "cookie") {
		return "", false
	}

	sessionName := strings.TrimSpace(ing.NginxAnnotations["session-cookie-name"])
	if sessionName == "" {
		sessionName = "INGRESSCOOKIE"
	}

	var b strings.Builder
	fmt.Fprintf(&b, `      sessionPersistence:
        type: Cookie
        sessionName: %q
`, sessionName)

	if maxAge, ok := migrator.ParsePositiveInt(ing.NginxAnnotations["session-cookie-max-age"]); ok {
		fmt.Fprintf(&b, "        absoluteTimeout: %ds\n", maxAge)
		b.WriteString("        cookieConfig:\n          lifetimeType: Permanent\n")
	} else {
		b.WriteString("        cookieConfig:\n          lifetimeType: Session\n")
	}
	return b.String(), true
}

func routeMigrationNotes(ing scanner.IngressInfo, effects migrator.SnippetEffects, plan migrator.CanaryPlan, standaloneWeightedCanary bool) []string {
	var notes []string
	if _, cmRef := migrator.MergeRequestHeaders(ing, effects.RequestHeaders); cmRef != "" {
		notes = append(notes, fmt.Sprintf("TODO: proxy-set-headers references ConfigMap %q — copy keys into RequestHeaderModifier filter", cmRef))
	}
	if effects.Rewrite != nil {
		notes = append(notes, fmt.Sprintf("TODO: snippet rewrite %q -> %q requires URLRewrite ReplacePrefixMatch or EnvoyPatchPolicy", effects.Rewrite.Regex, effects.Rewrite.Replacement))
	}
	if effects.Redirect != nil && effects.Redirect.StatusCode != 301 && effects.Redirect.StatusCode != 302 {
		notes = append(notes, fmt.Sprintf("TODO: snippet return %d %q — Gateway API RequestRedirect supports statusCode 301/302", effects.Redirect.StatusCode, effects.Redirect.URL))
	}
	if len(effects.UnhandledLines) > 0 {
		notes = append(notes, fmt.Sprintf("TODO: manual snippet migration required for: %s", strings.Join(effects.UnhandledLines, "; ")))
	}
	for _, key := range []string{"proxy-body-size", "client-body-buffer-size"} {
		if v := strings.TrimSpace(ing.NginxAnnotations[key]); v != "" {
			notes = append(notes, fmt.Sprintf("TODO: %s=%q has no core Gateway API equivalent — configure EnvoyPatchPolicy or ClientTrafficPolicy.connection.bufferLimit if needed", key, v))
		}
	}
	if errPages := strings.TrimSpace(ing.NginxAnnotations["custom-http-errors"]); errPages != "" {
		notes = append(notes, fmt.Sprintf("TODO: custom-http-errors=%q requires EnvoyPatchPolicy or custom error response handling", errPages))
	}
	proto := strings.ToUpper(strings.TrimSpace(ing.NginxAnnotations["backend-protocol"]))
	switch proto {
	case "", "HTTP":
	case "GRPC":
		notes = append(notes, "TODO: backend-protocol=GRPC — ensure backend Service port sets appProtocol: kubernetes.io/h2c")
	case "HTTPS", "GRPCS":
		notes = append(notes, fmt.Sprintf("TODO: backend-protocol=%s — create a BackendTLSPolicy targeting the backend Service", proto))
	default:
		notes = append(notes, fmt.Sprintf("TODO: backend-protocol=%q is not supported natively in Gateway API", proto))
	}
	if strings.EqualFold(strings.TrimSpace(ing.NginxAnnotations["affinity"]), "cookie") {
		if ing.NginxAnnotations["session-cookie-path"] != "" || ing.NginxAnnotations["session-cookie-secure"] != "" || ing.NginxAnnotations["session-cookie-samesite"] != "" {
			notes = append(notes, "NOTE: Gateway API sessionPersistence does not expose custom cookie path, secure, or sameSite attributes")
		}
	}
	key := migrator.IngressKey{Namespace: ing.Namespace, Name: ing.Name}
	notes = append(notes, plan.PrimaryNotes[key]...)
	if standaloneWeightedCanary {
		notes = append(notes, "TODO: no matching primary Ingress found in scan; add primary backendRef with remaining weight before applying")
	}
	return notes
}

var regexPrefixPattern = regexp.MustCompile(`^\^?(/[A-Za-z0-9._-]+)(?:\(/\|\$\)\(\.\*\)|/\(\.\*\))$`)
var captureSuffixPattern = regexp.MustCompile(`^(.*)/\$[0-9]+$`)

func resolveURLRewrite(matchType, matchValue, rewriteTarget string) (string, string, string, string) {
	if !strings.Contains(rewriteTarget, "$") {
		switch matchType {
		case "PathPrefix":
			return matchType, matchValue, fmt.Sprintf(`        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplacePrefixMatch
              replacePrefixMatch: %s
`, rewriteTarget), ""
		case "Exact":
			return matchType, matchValue, fmt.Sprintf(`        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplaceFullPath
              replaceFullPath: %s
`, rewriteTarget), ""
		default:
			return matchType, matchValue, "", fmt.Sprintf("      # TODO: Gateway API URLRewrite ReplacePrefixMatch requires PathPrefix; configure rewrite for %q\n", rewriteTarget)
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
			return "PathPrefix", prefix, fmt.Sprintf(`        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplacePrefixMatch
              replacePrefixMatch: %s
`, replacement), ""
		}
		return matchType, matchValue, "", fmt.Sprintf("      # TODO: rewrite-target %q uses regex capture groups; configure URLRewrite or EnvoyPatchPolicy manually\n", rewriteTarget)
	}

	// Non-regex path on an Ingress that also uses a capture-group rewrite-target (e.g., "/" or "/ws"): do not attach /$2.
	return matchType, matchValue, "", ""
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
