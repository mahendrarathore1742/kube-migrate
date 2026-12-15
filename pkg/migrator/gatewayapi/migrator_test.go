package gatewayapi

import (
	"strings"
	"testing"

	"github.com/kube-migrate/kube-migrate/pkg/analyzer"
	"github.com/kube-migrate/kube-migrate/pkg/scanner"
	"sigs.k8s.io/yaml"
)

func TestMigrate_Empty(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{Ingresses: []scanner.IngressInfo{}}
	report := &analyzer.AnalysisReport{Target: "gateway-api"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// CRD install + envoy install + envoy values + gatewayclass + gateway + verify + cleanup = 7
	if len(files) < 5 {
		t.Errorf("expected at least 5 base files, got %d", len(files))
	}
}

func TestMigrate_GeneratesHTTPRoutes(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "my-app",
				Hosts:     []string{"app.example.com"},
				NginxAnnotations: map[string]string{
					"ssl-redirect": "true",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "app.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "my-app", ServicePort: 80},
						},
					},
				},
			},
		},
	}
	report := &analyzer.AnalysisReport{Target: "gateway-api"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	hasHTTPRoute := false
	hasRedirect := false
	for _, f := range files {
		if strings.Contains(f.RelPath, "04-httproutes/") {
			if strings.Contains(f.RelPath, "redirect") {
				hasRedirect = true
				if !strings.Contains(f.Content, "RequestRedirect") {
					t.Error("redirect route missing RequestRedirect filter")
				}
			} else {
				hasHTTPRoute = true
				if !strings.Contains(f.Content, "kind: HTTPRoute") {
					t.Error("HTTPRoute file missing kind")
				}
			}
		}
	}
	if !hasHTTPRoute {
		t.Error("no HTTPRoute files generated")
	}
	if !hasRedirect {
		t.Error("no redirect route generated")
	}
}

func TestMigrate_GeneratesPolicies(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "api",
				NginxAnnotations: map[string]string{
					"limit-rps":             "10",
					"auth-url":              "http://custom-auth.auth-ns.svc.cluster.local:8080/verify",
					"auth-response-headers": "Authorization, X-User-Id",
					"proxy-read-timeout":    "60s",
				},
			},
		},
	}
	report := &analyzer.AnalysisReport{Target: "gateway-api"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var trafficPolicy, securityPolicy string
	policyCount := 0
	for _, f := range files {
		if f.Category == "policy" {
			policyCount++
			var doc interface{}
			if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil {
				t.Errorf("invalid YAML in %s: %v\n%s", f.RelPath, err, f.Content)
			}
		}
		if strings.Contains(f.RelPath, "traffic-policy") {
			trafficPolicy = f.Content
		}
		if strings.Contains(f.RelPath, "security") {
			securityPolicy = f.Content
		}
	}

	if policyCount != 2 {
		t.Errorf("expected 2 merged policy files (traffic-policy + security), got %d", policyCount)
	}
	if !strings.Contains(trafficPolicy, "rateLimit:") || !strings.Contains(trafficPolicy, "timeout:") {
		t.Errorf("expected merged BackendTrafficPolicy with rateLimit and timeout:\n%s", trafficPolicy)
	}
	if !strings.Contains(trafficPolicy, "requestTimeout: 60s") || strings.Contains(trafficPolicy, "60ss") {
		t.Errorf("expected normalized 60s timeout:\n%s", trafficPolicy)
	}
	if !strings.Contains(securityPolicy, "name: custom-auth") ||
		!strings.Contains(securityPolicy, "namespace: auth-ns") ||
		!strings.Contains(securityPolicy, "port: 8080") ||
		!strings.Contains(securityPolicy, `path: "/verify"`) {
		t.Errorf("expected parsed extAuth service/namespace/port/path:\n%s", securityPolicy)
	}
}

func TestMigrate_ExternalAuthAndShortTimeout(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "demo-app",
				Name:      "edge",
				NginxAnnotations: map[string]string{
					"auth-url":           "https://auth.example.com/oauth/verify",
					"proxy-read-timeout": "2",
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var sawValues, sawBackend, sawSecurity bool
	for _, f := range files {
		if strings.HasSuffix(f.RelPath, ".yaml") {
			var doc interface{}
			if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil {
				t.Errorf("invalid YAML in %s: %v\n%s", f.RelPath, err, f.Content)
			}
		}
		if f.RelPath == "02-install-envoy-gateway/values.yaml" {
			sawValues = true
			if !strings.Contains(f.Content, "enableBackend: true") {
				t.Errorf("Envoy Gateway values.yaml should enable Backend API:\n%s", f.Content)
			}
		}
		if strings.Contains(f.RelPath, "traffic-policy") {
			if !strings.Contains(f.Content, "connectTimeout: 2s") || !strings.Contains(f.Content, "requestTimeout: 2s") {
				t.Errorf("connectTimeout must not exceed requestTimeout:\n%s", f.Content)
			}
		}
		if f.RelPath == "05-policies/demo-app-edge-ext-auth-backend.yaml" {
			sawBackend = true
			if !strings.Contains(f.Content, "kind: Backend") ||
				!strings.Contains(f.Content, "hostname: auth.example.com") ||
				!strings.Contains(f.Content, "port: 443") {
				t.Errorf("expected Backend manifest for external auth-url:\n%s", f.Content)
			}
		}
		if strings.Contains(f.RelPath, "security") {
			sawSecurity = true
			if !strings.Contains(f.Content, "kind: Backend") ||
				!strings.Contains(f.Content, "name: edge-ext-auth") ||
				!strings.Contains(f.Content, "port: 443") ||
				!strings.Contains(f.Content, `path: "/oauth/verify"`) ||
				!strings.Contains(f.Content, "TODO:") {
				t.Errorf("expected Backend ref + TODO warning + parsed port 443 and path:\n%s", f.Content)
			}
		}
	}
	if !sawValues || !sawBackend || !sawSecurity {
		t.Errorf("expected values (%v), backend (%v), and security (%v) files", sawValues, sawBackend, sawSecurity)
	}
}

func TestMigrate_GatewayHasTLSListeners(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "my-app",
				Hosts:     []string{"app.example.com"},
				TLS: []scanner.TLSInfo{
					{Hosts: []string{"app.example.com"}, SecretName: "app-tls"},
				},
			},
		},
	}
	report := &analyzer.AnalysisReport{Target: "gateway-api"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range files {
		if f.RelPath == "03-gateway/gateway.yaml" {
			if !strings.Contains(f.Content, "protocol: HTTPS") {
				t.Error("gateway missing HTTPS listener")
			}
			if !strings.Contains(f.Content, "app-tls") {
				t.Error("gateway missing TLS secret ref")
			}
			if !strings.Contains(f.Content, "namespace: default") {
				t.Error("gateway missing cross-namespace TLS secret namespace")
			}
		}
	}
}

func TestMigrate_MatchesCorrectHTTPSListenersAndReferenceGrant(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace:        "app-a",
				Name:             "alpha",
				Hosts:            []string{"alpha.example.com"},
				NginxAnnotations: map[string]string{"force-ssl-redirect": "true"},
				TLS: []scanner.TLSInfo{
					{Hosts: []string{"alpha.example.com"}, SecretName: "alpha-tls"},
				},
			},
			{
				Namespace: "app-b",
				Name:      "beta",
				Hosts:     []string{"beta.example.com", "www.beta.example.com"},
				TLS: []scanner.TLSInfo{
					{Hosts: []string{"beta.example.com", "www.beta.example.com"}, SecretName: "beta-tls"},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var gwContent, alphaRoute, alphaRedirect, betaRoute string
	hasGrantA, hasGrantB := false, false
	for _, f := range files {
		switch f.RelPath {
		case "03-gateway/gateway.yaml":
			gwContent = f.Content
		case "03-gateway/reference-grant-app-a.yaml":
			hasGrantA = strings.Contains(f.Content, "kind: ReferenceGrant") && strings.Contains(f.Content, "namespace: app-a")
		case "03-gateway/reference-grant-app-b.yaml":
			hasGrantB = strings.Contains(f.Content, "kind: ReferenceGrant") && strings.Contains(f.Content, "namespace: app-b")
		case "04-httproutes/app-a-alpha.yaml":
			alphaRoute = f.Content
		case "04-httproutes/app-a-alpha-redirect.yaml":
			alphaRedirect = f.Content
		case "04-httproutes/app-b-beta.yaml":
			betaRoute = f.Content
		}
	}

	if !hasGrantA || !hasGrantB {
		t.Errorf("expected ReferenceGrant files for app-a (%v) and app-b (%v)", hasGrantA, hasGrantB)
	}
	if !strings.Contains(gwContent, "https-1") || !strings.Contains(gwContent, "https-2") || !strings.Contains(gwContent, "https-3") {
		t.Errorf("expected 3 HTTPS listeners in gateway.yaml:\n%s", gwContent)
	}
	if !strings.Contains(alphaRoute, "sectionName: https-1") {
		t.Errorf("alpha route should bind to https-1, got:\n%s", alphaRoute)
	}
	if !strings.Contains(alphaRedirect, "RequestRedirect") {
		t.Errorf("force-ssl-redirect should emit redirect route, got:\n%s", alphaRedirect)
	}
	if strings.Contains(betaRoute, "sectionName: https-1") {
		t.Errorf("beta route must NOT hardcode sectionName: https-1:\n%s", betaRoute)
	}
	if !strings.Contains(betaRoute, "sectionName: https-2") || !strings.Contains(betaRoute, "sectionName: https-3") {
		t.Errorf("beta route should bind to https-2 and https-3:\n%s", betaRoute)
	}
	for _, f := range files {
		if strings.HasSuffix(f.RelPath, ".yaml") {
			var doc interface{}
			if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil {
				t.Errorf("invalid YAML in %s: %v\n%s", f.RelPath, err, f.Content)
			}
		}
	}
}

func TestMigrate_NamedPortFallback(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "named-port-app",
				Hosts:     []string{"app.example.com"},
				Rules: []scanner.RuleInfo{
					{
						Host: "app.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "svc", ServicePortName: "http"},
						},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range files {
		if f.RelPath == "04-httproutes/default-named-port-app.yaml" {
			if strings.Contains(f.Content, "port: 0") {
				t.Errorf("must not emit invalid port: 0 in:\n%s", f.Content)
			}
			if !strings.Contains(f.Content, "port: 80") || !strings.Contains(f.Content, "source named port: http") {
				t.Errorf("expected port 80 fallback with named-port comment in:\n%s", f.Content)
			}
		}
	}
}

func TestMigrate_URLRewriteMultiRuleAndRegex(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "ecommerce",
				Name:      "full-featured",
				Hosts:     []string{"shop.example.com"},
				NginxAnnotations: map[string]string{
					"rewrite-target": "/$2",
					"use-regex":      "true",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "shop.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "frontend", ServicePort: 80},
							{Path: "/api(/|$)(.*)", PathType: "ImplementationSpecific", ServiceName: "api", ServicePort: 8080},
							{Path: "/ws", PathType: "Prefix", ServiceName: "realtime", ServicePort: 8081},
						},
					},
				},
			},
			{
				Namespace: "default",
				Name:      "static-rewrite",
				Hosts:     []string{"static.example.com"},
				NginxAnnotations: map[string]string{
					"rewrite-target": "/",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "static.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/v1", PathType: "Prefix", ServiceName: "v1-svc", ServicePort: 80},
							{Path: "/health", PathType: "Exact", ServiceName: "health-svc", ServicePort: 80},
						},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	type parsedRoute struct {
		Spec struct {
			Rules []struct {
				Matches []struct {
					Path struct {
						Type  string `json:"type"`
						Value string `json:"value"`
					} `json:"path"`
				} `json:"matches"`
				Filters []struct {
					Type       string `json:"type"`
					URLRewrite *struct {
						Path *struct {
							Type               string `json:"type"`
							ReplacePrefixMatch string `json:"replacePrefixMatch"`
							ReplaceFullPath    string `json:"replaceFullPath"`
						} `json:"path"`
					} `json:"urlRewrite"`
				} `json:"filters"`
			} `json:"rules"`
		} `json:"spec"`
	}

	for _, f := range files {
		if f.RelPath == "04-httproutes/ecommerce-full-featured.yaml" {
			var route parsedRoute
			if err := yaml.Unmarshal([]byte(f.Content), &route); err != nil {
				t.Fatalf("invalid YAML: %v\n%s", err, f.Content)
			}
			if len(route.Spec.Rules) != 3 {
				t.Fatalf("expected 3 rules, got %d", len(route.Spec.Rules))
			}
			if len(route.Spec.Rules[0].Filters) != 0 {
				t.Errorf("root '/' rule should have no URLRewrite filter, got %+v", route.Spec.Rules[0].Filters)
			}
			if len(route.Spec.Rules[1].Filters) != 1 || route.Spec.Rules[1].Matches[0].Path.Type != "PathPrefix" || route.Spec.Rules[1].Matches[0].Path.Value != "/api" {
				t.Errorf("api regex rule should convert to PathPrefix /api with URLRewrite, got %+v", route.Spec.Rules[1])
			}
			if route.Spec.Rules[1].Filters[0].URLRewrite.Path.ReplacePrefixMatch != "/" {
				t.Errorf("expected replacePrefixMatch '/', got %q", route.Spec.Rules[1].Filters[0].URLRewrite.Path.ReplacePrefixMatch)
			}
			if len(route.Spec.Rules[2].Filters) != 0 {
				t.Errorf("'/ws' rule must not receive URLRewrite filter, got %+v", route.Spec.Rules[2].Filters)
			}
		}
		if f.RelPath == "04-httproutes/default-static-rewrite.yaml" {
			var route parsedRoute
			if err := yaml.Unmarshal([]byte(f.Content), &route); err != nil {
				t.Fatalf("invalid YAML: %v\n%s", err, f.Content)
			}
			if len(route.Spec.Rules[0].Filters) != 1 || route.Spec.Rules[0].Filters[0].URLRewrite.Path.Type != "ReplacePrefixMatch" {
				t.Errorf("expected ReplacePrefixMatch on /v1 rule, got %+v", route.Spec.Rules[0])
			}
			if len(route.Spec.Rules[1].Filters) != 1 || route.Spec.Rules[1].Filters[0].URLRewrite.Path.Type != "ReplaceFullPath" {
				t.Errorf("expected ReplaceFullPath on Exact /health rule, got %+v", route.Spec.Rules[1])
			}
		}
	}
}

func TestMigrate_InstallScriptsAvoidCRDConflict(t *testing.T) {
	m := NewMigrator()
	files, err := m.Migrate(&scanner.ScanResult{}, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var crdScript, helmScript string
	for _, f := range files {
		switch f.RelPath {
		case "01-install-gateway-api-crds/install.sh":
			crdScript = f.Content
		case "02-install-envoy-gateway/helm-install.sh":
			helmScript = f.Content
		}
	}

	if !strings.Contains(crdScript, "kubectl apply --server-side --force-conflicts") {
		t.Errorf("CRD install script should use server-side apply:\n%s", crdScript)
	}
	if !strings.Contains(helmScript, "helm pull oci://docker.io/envoyproxy/gateway-helm") ||
		!strings.Contains(helmScript, "kubectl apply --server-side --force-conflicts -R -f") {
		t.Errorf("Envoy Gateway install script should apply CRDs recursively via server-side apply:\n%s", helmScript)
	}
	if !strings.Contains(helmScript, "helm upgrade --install") || !strings.Contains(helmScript, "--skip-crds") {
		t.Errorf("Envoy Gateway install script should use helm upgrade --install with --skip-crds:\n%s", helmScript)
	}
}

func TestMigrate_ExternalAuthIPBackend(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "ip-auth",
				NginxAnnotations: map[string]string{
					"auth-url": "http://192.0.2.10:8080/check",
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var backendYAML, securityYAML string
	for _, f := range files {
		if f.RelPath == "05-policies/default-ip-auth-ext-auth-backend.yaml" {
			backendYAML = f.Content
		}
		if f.RelPath == "05-policies/default-ip-auth-security.yaml" {
			securityYAML = f.Content
		}
	}
	if !strings.Contains(backendYAML, "address: 192.0.2.10") || !strings.Contains(backendYAML, "port: 8080") {
		t.Errorf("expected IP Backend endpoint for IP auth-url, got:\n%s", backendYAML)
	}
	if !strings.Contains(securityYAML, "kind: Backend") || !strings.Contains(securityYAML, "name: ip-auth-ext-auth") {
		t.Errorf("expected SecurityPolicy referencing ip-auth-ext-auth Backend, got:\n%s", securityYAML)
	}
}

func assertValidGatewayYAML(t *testing.T, relPath, content string) {
	t.Helper()
	if !strings.HasSuffix(relPath, ".yaml") && !strings.HasSuffix(relPath, ".yml") {
		return
	}
	var doc interface{}
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		t.Errorf("invalid YAML in %s: %v\n%s", relPath, err, content)
	}
}

func TestMigrate_CORSAuthzCircuitBreakerAndConsistentHash(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "api",
				Hosts:     []string{"api.example.com"},
				NginxAnnotations: map[string]string{
					"enable-cors":            "true",
					"cors-allow-origin":      "https://app.example.com, https://admin.example.com",
					"cors-allow-methods":     "GET, POST, OPTIONS",
					"cors-allow-headers":     "Authorization, Content-Type",
					"cors-expose-headers":    "X-Request-Id",
					"cors-max-age":           "3600",
					"whitelist-source-range": "10.0.0.0/8, 203.0.113.5",
					"denylist-source-range":  "192.168.1.5",
					"limit-connections":      "100",
					"proxy-connect-timeout":  "10",
					"upstream-hash-by":       "$http_x_user_id",
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "api.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "api-svc", ServicePort: 80}},
					},
				},
			},
			{
				Namespace: "prod",
				Name:      "deny-only",
				Hosts:     []string{"deny.example.com"},
				NginxAnnotations: map[string]string{
					"denylist-source-range": "198.51.100.10",
					"upstream-hash-by":      "$remote_addr",
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "deny.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "deny-svc", ServicePort: 80}},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var apiTraffic, apiSec, denyTraffic, denySec, installSh string
	for _, f := range files {
		assertValidGatewayYAML(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "01-install-gateway-api-crds/install.sh":
			installSh = f.Content
		case "05-policies/prod-api-traffic-policy.yaml":
			apiTraffic = f.Content
		case "05-policies/prod-api-security.yaml":
			apiSec = f.Content
		case "05-policies/prod-deny-only-traffic-policy.yaml":
			denyTraffic = f.Content
		case "05-policies/prod-deny-only-security.yaml":
			denySec = f.Content
		}
	}

	if !strings.Contains(installSh, "standard-install.yaml") {
		t.Errorf("expected standard-install.yaml when no experimental features used, got:\n%s", installSh)
	}

	var tp struct {
		Spec struct {
			Timeout *struct {
				TCP *struct {
					ConnectTimeout string `json:"connectTimeout"`
				} `json:"tcp"`
			} `json:"timeout"`
			CircuitBreaker *struct {
				MaxConnections      int `json:"maxConnections"`
				MaxParallelRequests int `json:"maxParallelRequests"`
			} `json:"circuitBreaker"`
			LoadBalancer *struct {
				Type           string `json:"type"`
				ConsistentHash *struct {
					Type   string `json:"type"`
					Header *struct {
						Name string `json:"name"`
					} `json:"header"`
				} `json:"consistentHash"`
			} `json:"loadBalancer"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(apiTraffic), &tp); err != nil {
		t.Fatalf("invalid traffic policy YAML: %v\n%s", err, apiTraffic)
	}
	if tp.Spec.Timeout == nil || tp.Spec.Timeout.TCP == nil || tp.Spec.Timeout.TCP.ConnectTimeout != "10s" {
		t.Errorf("unexpected connectTimeout: %+v", tp.Spec.Timeout)
	}
	if tp.Spec.CircuitBreaker == nil || tp.Spec.CircuitBreaker.MaxConnections != 100 {
		t.Errorf("unexpected circuitBreaker: %+v", tp.Spec.CircuitBreaker)
	}
	if tp.Spec.LoadBalancer == nil || tp.Spec.LoadBalancer.ConsistentHash == nil ||
		tp.Spec.LoadBalancer.ConsistentHash.Type != "Header" ||
		tp.Spec.LoadBalancer.ConsistentHash.Header.Name != "x-user-id" {
		t.Errorf("unexpected consistentHash loadBalancer: %+v", tp.Spec.LoadBalancer)
	}
	if !strings.Contains(denyTraffic, "type: SourceIP") {
		t.Errorf("expected $remote_addr to map to SourceIP consistentHash:\n%s", denyTraffic)
	}

	var sp struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Cors *struct {
				AllowOrigins  []string `json:"allowOrigins"`
				AllowMethods  []string `json:"allowMethods"`
				AllowHeaders  []string `json:"allowHeaders"`
				ExposeHeaders []string `json:"exposeHeaders"`
				MaxAge        string   `json:"maxAge"`
			} `json:"cors"`
			Authorization *struct {
				DefaultAction string `json:"defaultAction"`
				Rules         []struct {
					Name      string `json:"name"`
					Action    string `json:"action"`
					Principal struct {
						ClientCIDRs []string `json:"clientCIDRs"`
					} `json:"principal"`
				} `json:"rules"`
			} `json:"authorization"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(apiSec), &sp); err != nil {
		t.Fatalf("invalid security policy YAML: %v\n%s", err, apiSec)
	}
	if sp.Metadata.Name != "api-security" {
		t.Errorf("expected api-security name when auth-url is absent, got %q", sp.Metadata.Name)
	}
	if sp.Spec.Cors == nil || len(sp.Spec.Cors.AllowOrigins) != 2 || sp.Spec.Cors.MaxAge != "3600s" || len(sp.Spec.Cors.ExposeHeaders) != 1 {
		t.Errorf("unexpected CORS config: %+v", sp.Spec.Cors)
	}
	if sp.Spec.Authorization == nil || sp.Spec.Authorization.DefaultAction != "Deny" || len(sp.Spec.Authorization.Rules) != 2 {
		t.Fatalf("unexpected authorization config: %+v", sp.Spec.Authorization)
	}
	if sp.Spec.Authorization.Rules[0].Action != "Deny" || sp.Spec.Authorization.Rules[0].Principal.ClientCIDRs[0] != "192.168.1.5/32" {
		t.Errorf("expected deny rule first with normalized /32 CIDR: %+v", sp.Spec.Authorization.Rules[0])
	}
	if sp.Spec.Authorization.Rules[1].Action != "Allow" || sp.Spec.Authorization.Rules[1].Principal.ClientCIDRs[1] != "203.0.113.5/32" {
		t.Errorf("expected allow rule second with normalized /32 CIDR: %+v", sp.Spec.Authorization.Rules[1])
	}
	if !strings.Contains(denySec, "defaultAction: Allow") || !strings.Contains(denySec, "198.51.100.10/32") {
		t.Errorf("expected Allow defaultAction for deny-only Ingress:\n%s", denySec)
	}
}

func TestMigrate_BackendTLSPolicyForExternalHTTPSAuth(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "auth",
				Name:      "fqdn-https",
				NginxAnnotations: map[string]string{
					"auth-url": "https://idp.example.com/verify",
				},
			},
			{
				Namespace: "auth",
				Name:      "ip-https",
				NginxAnnotations: map[string]string{
					"auth-url": "https://192.0.2.50:8443/check",
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var tlsPolicyYAML, ipSecurityYAML, installSh string
	for _, f := range files {
		assertValidGatewayYAML(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "01-install-gateway-api-crds/install.sh":
			installSh = f.Content
		case "05-policies/auth-fqdn-https-ext-auth-tls.yaml":
			tlsPolicyYAML = f.Content
		case "05-policies/auth-ip-https-ext-auth-tls.yaml":
			t.Errorf("must not emit BackendTLSPolicy for IP auth endpoint:\n%s", f.Content)
		case "05-policies/auth-ip-https-security.yaml":
			ipSecurityYAML = f.Content
		}
	}

	if !strings.Contains(installSh, "experimental-install.yaml") {
		t.Errorf("expected experimental-install.yaml when BackendTLSPolicy is generated:\n%s", installSh)
	}

	var tlsPolicy struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Spec       struct {
			TargetRefs []struct {
				Group string `json:"group"`
				Kind  string `json:"kind"`
				Name  string `json:"name"`
			} `json:"targetRefs"`
			Validation struct {
				Hostname                string `json:"hostname"`
				WellKnownCACertificates string `json:"wellKnownCACertificates"`
			} `json:"validation"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(tlsPolicyYAML), &tlsPolicy); err != nil {
		t.Fatalf("invalid BackendTLSPolicy YAML: %v\n%s", err, tlsPolicyYAML)
	}
	if tlsPolicy.APIVersion != "gateway.networking.k8s.io/v1alpha3" || tlsPolicy.Kind != "BackendTLSPolicy" {
		t.Errorf("unexpected BackendTLSPolicy GVK: %+v", tlsPolicy)
	}
	if tlsPolicy.Spec.TargetRefs[0].Kind != "Backend" || tlsPolicy.Spec.TargetRefs[0].Name != "fqdn-https-ext-auth" ||
		tlsPolicy.Spec.Validation.Hostname != "idp.example.com" || tlsPolicy.Spec.Validation.WellKnownCACertificates != "System" {
		t.Errorf("unexpected BackendTLSPolicy spec: %+v", tlsPolicy.Spec)
	}
	if !strings.Contains(ipSecurityYAML, "requires an FQDN hostname") {
		t.Errorf("expected IP HTTPS auth warning in security policy:\n%s", ipSecurityYAML)
	}
}

func TestMigrate_HTTPRouteHSTSHeadersStickyAndNotes(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "web",
				Name:      "app",
				Hosts:     []string{"app.example.com"},
				NginxAnnotations: map[string]string{
					"use-regex":               "true",
					"rewrite-target":          "/$2",
					"hsts":                    "true",
					"hsts-max-age":            "31536000",
					"hsts-include-subdomains": "true",
					"hsts-preload":            "true",
					"proxy-set-headers":       "X-Forwarded-Proto: https\nX-Env=prod",
					"affinity":                "cookie",
					"session-cookie-name":     "APP_SESS",
					"session-cookie-max-age":  "1800",
					"session-cookie-samesite": "Lax",
					"proxy-body-size":         "25m",
					"backend-protocol":        "GRPC",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "app.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/api(/|$)(.*)", PathType: "ImplementationSpecific", ServiceName: "api-svc", ServicePort: 50051},
						},
					},
				},
			},
			{
				Namespace: "web",
				Name:      "no-hsts",
				Hosts:     []string{"plain.example.com"},
				NginxAnnotations: map[string]string{
					"hsts":              "false",
					"hsts-max-age":      "31536000",
					"proxy-set-headers": "web/custom-headers",
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "plain.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "plain-svc", ServicePort: 80}},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var installSh, appRouteYAML, noHstsYAML string
	for _, f := range files {
		assertValidGatewayYAML(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "01-install-gateway-api-crds/install.sh":
			installSh = f.Content
		case "04-httproutes/web-app.yaml":
			appRouteYAML = f.Content
		case "04-httproutes/web-no-hsts.yaml":
			noHstsYAML = f.Content
		}
	}

	if !strings.Contains(installSh, "experimental-install.yaml") {
		t.Errorf("expected experimental-install.yaml when sessionPersistence is used:\n%s", installSh)
	}

	var route struct {
		Spec struct {
			Rules []struct {
				Filters []struct {
					Type                  string    `json:"type"`
					URLRewrite            *struct{} `json:"urlRewrite"`
					RequestHeaderModifier *struct {
						Set []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"set"`
					} `json:"requestHeaderModifier"`
					ResponseHeaderModifier *struct {
						Set []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"set"`
					} `json:"responseHeaderModifier"`
				} `json:"filters"`
				SessionPersistence *struct {
					Type            string `json:"type"`
					SessionName     string `json:"sessionName"`
					AbsoluteTimeout string `json:"absoluteTimeout"`
					CookieConfig    *struct {
						LifetimeType string `json:"lifetimeType"`
					} `json:"cookieConfig"`
				} `json:"sessionPersistence"`
			} `json:"rules"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(appRouteYAML), &route); err != nil {
		t.Fatalf("invalid HTTPRoute YAML: %v\n%s", err, appRouteYAML)
	}
	r := route.Spec.Rules[0]
	if len(r.Filters) != 3 {
		t.Fatalf("expected 3 filters (URLRewrite + RequestHeaderModifier + ResponseHeaderModifier), got %d:\n%s", len(r.Filters), appRouteYAML)
	}
	if r.Filters[1].RequestHeaderModifier == nil || len(r.Filters[1].RequestHeaderModifier.Set) != 2 {
		t.Errorf("unexpected RequestHeaderModifier: %+v", r.Filters[1])
	}
	if r.Filters[2].ResponseHeaderModifier == nil || r.Filters[2].ResponseHeaderModifier.Set[0].Value != "max-age=31536000; includeSubDomains; preload" {
		t.Errorf("unexpected HSTS ResponseHeaderModifier: %+v", r.Filters[2])
	}
	if r.SessionPersistence == nil || r.SessionPersistence.SessionName != "APP_SESS" || r.SessionPersistence.AbsoluteTimeout != "1800s" || r.SessionPersistence.CookieConfig.LifetimeType != "Permanent" {
		t.Errorf("unexpected sessionPersistence: %+v", r.SessionPersistence)
	}
	for _, want := range []string{"proxy-body-size", "appProtocol: kubernetes.io/h2c", "sameSite"} {
		if !strings.Contains(appRouteYAML, want) {
			t.Errorf("expected note containing %q in:\n%s", want, appRouteYAML)
		}
	}
	if strings.Contains(noHstsYAML, "Strict-Transport-Security") {
		t.Errorf("hsts=false must not emit HSTS header:\n%s", noHstsYAML)
	}
	if !strings.Contains(noHstsYAML, "web/custom-headers") {
		t.Errorf("expected ConfigMap reference TODO in:\n%s", noHstsYAML)
	}
}

func TestMigrate_CanaryWeightHeaderCookie(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "web",
				Hosts:     []string{"app.example.com"},
				Rules: []scanner.RuleInfo{
					{
						Host:  "app.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "web-v1", ServicePort: 80}},
					},
				},
			},
			{
				Namespace:        "prod",
				Name:             "web-canary-weight",
				Hosts:            []string{"app.example.com"},
				NginxAnnotations: map[string]string{"canary": "true", "canary-weight": "25"},
				Rules: []scanner.RuleInfo{
					{
						Host:  "app.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "web-v2", ServicePort: 8080}},
					},
				},
			},
			{
				Namespace: "prod",
				Name:      "web-canary-hdr",
				Hosts:     []string{"app.example.com"},
				NginxAnnotations: map[string]string{
					"canary":           "true",
					"canary-by-header": "X-Canary",
					"canary-by-cookie": "beta",
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "app.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "web-beta", ServicePort: 80}},
					},
				},
			},
			{
				Namespace:        "isolated",
				Name:             "orphan",
				Hosts:            []string{"orphan.example.com"},
				NginxAnnotations: map[string]string{"canary": "true", "canary-weight": "10"},
				Rules: []scanner.RuleInfo{
					{
						Host:  "orphan.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "orphan-v2", ServicePort: 80}},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var primaryYAML, hdrYAML, orphanYAML string
	for _, f := range files {
		assertValidGatewayYAML(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "04-httproutes/prod-web-canary-weight.yaml":
			t.Errorf("weighted-merged canary should not emit duplicate HTTPRoute:\n%s", f.Content)
		case "04-httproutes/prod-web.yaml":
			primaryYAML = f.Content
		case "04-httproutes/prod-web-canary-hdr.yaml":
			hdrYAML = f.Content
		case "04-httproutes/isolated-orphan.yaml":
			orphanYAML = f.Content
		}
	}

	var primary struct {
		Spec struct {
			Rules []struct {
				BackendRefs []struct {
					Name   string `json:"name"`
					Port   int    `json:"port"`
					Weight *int   `json:"weight"`
				} `json:"backendRefs"`
			} `json:"rules"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(primaryYAML), &primary); err != nil {
		t.Fatalf("invalid primary HTTPRoute: %v\n%s", err, primaryYAML)
	}
	refs := primary.Spec.Rules[0].BackendRefs
	if len(refs) != 2 || refs[0].Name != "web-v1" || *refs[0].Weight != 75 || refs[1].Name != "web-v2" || *refs[1].Weight != 25 {
		t.Errorf("unexpected weighted backendRefs: %+v", refs)
	}

	var hdr struct {
		Spec struct {
			Rules []struct {
				Matches []struct {
					Headers []struct {
						Type  string `json:"type"`
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"headers"`
				} `json:"matches"`
			} `json:"rules"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(hdrYAML), &hdr); err != nil {
		t.Fatalf("invalid header canary HTTPRoute: %v\n%s", err, hdrYAML)
	}
	matches := hdr.Spec.Rules[0].Matches
	if len(matches) != 2 ||
		matches[0].Headers[0].Name != "X-Canary" || matches[0].Headers[0].Value != "always" ||
		matches[1].Headers[0].Type != "RegularExpression" || matches[1].Headers[0].Name != "Cookie" {
		t.Errorf("unexpected header/cookie OR matches: %+v", matches)
	}

	if !strings.Contains(orphanYAML, "weight: 10") || !strings.Contains(orphanYAML, "TODO:") {
		t.Errorf("expected standalone orphan weight + TODO:\n%s", orphanYAML)
	}
}

func TestMigrate_EcosystemCertManagerExternalDNSAndConfigMap(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		GlobalConfigMap: &scanner.ControllerConfigMap{
			Namespace: "ingress-nginx",
			Name:      "ingress-nginx-controller",
			Data: map[string]string{
				"use-forwarded-headers": "true",
				"proxy-body-size":       "50m",
			},
		},
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "web",
				Hosts:     []string{"web.example.com"},
				TLS:       []scanner.TLSInfo{{Hosts: []string{"web.example.com"}, SecretName: "web-tls"}},
				Annotations: map[string]string{
					"cert-manager.io/issuer":                    "vault-issuer",
					"external-dns.alpha.kubernetes.io/hostname": "web.example.com",
					"external-dns.alpha.kubernetes.io/ttl":      "300",
					"external-dns.alpha.kubernetes.io/target":   "edge.example.com",
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "web.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "web-svc", ServicePort: 80}},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var valuesYAML, certYAML, routeYAML string
	for _, f := range files {
		assertValidGatewayYAML(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "02-install-envoy-gateway/values.yaml":
			valuesYAML = f.Content
		case "03-gateway/cert-prod-web-tls.yaml":
			certYAML = f.Content
		case "04-httproutes/prod-web.yaml":
			routeYAML = f.Content
		}
	}

	if !strings.Contains(valuesYAML, "use-forwarded-headers=true") || !strings.Contains(valuesYAML, "proxy-body-size=50m") {
		t.Errorf("expected ConfigMap notes in Envoy Gateway values.yaml:\n%s", valuesYAML)
	}
	if !strings.Contains(certYAML, "kind: Certificate") || !strings.Contains(certYAML, "kind: Issuer") || !strings.Contains(certYAML, "vault-issuer") {
		t.Errorf("expected cert-manager Certificate CRD in 03-gateway/:\n%s", certYAML)
	}
	if !strings.Contains(routeYAML, `external-dns.alpha.kubernetes.io/hostname: "web.example.com"`) ||
		!strings.Contains(routeYAML, `external-dns.alpha.kubernetes.io/ttl: "300"`) {
		t.Errorf("expected preserved external-dns annotations on HTTPRoute:\n%s", routeYAML)
	}
}

func TestMigrate_SnippetDecompositionGatewayAPI(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "snippet-app",
				Hosts:     []string{"app.example.com"},
				NginxAnnotations: map[string]string{
					"configuration-snippet": `
proxy_set_header X-Edge-Secret s3cr3t;
add_header X-Frame-Options DENY always;
proxy_hide_header X-Powered-By;
proxy_read_timeout 45s;
if ($remote_addr ~ "^10\.") {
  return 403;
}
`,
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "app.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "app-svc", ServicePort: 80}},
					},
				},
			},
			{
				Namespace: "prod",
				Name:      "snippet-redir",
				Hosts:     []string{"old.example.com"},
				NginxAnnotations: map[string]string{
					"server-snippet": "return 301 https://new.example.com/v2;",
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "old.example.com",
						Paths: []scanner.PathInfo{{Path: "/", PathType: "Prefix", ServiceName: "legacy-svc", ServicePort: 80}},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "gateway-api"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var appRoute, appPolicy, redirRoute string
	for _, f := range files {
		assertValidGatewayYAML(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "04-httproutes/prod-snippet-app.yaml":
			appRoute = f.Content
		case "05-policies/prod-snippet-app-traffic-policy.yaml":
			appPolicy = f.Content
		case "04-httproutes/prod-snippet-redir.yaml":
			redirRoute = f.Content
		}
	}

	for _, want := range []string{"RequestHeaderModifier", "X-Edge-Secret", "ResponseHeaderModifier", "X-Frame-Options", "remove:", "X-Powered-By", "manual snippet migration required"} {
		if !strings.Contains(appRoute, want) {
			t.Errorf("expected %s in Gateway API snippet HTTPRoute:\n%s", want, appRoute)
		}
	}
	if !strings.Contains(appPolicy, "requestTimeout: 45s") {
		t.Errorf("expected BackendTrafficPolicy timeout from snippet:\n%s", appPolicy)
	}
	if !strings.Contains(redirRoute, "RequestRedirect") || !strings.Contains(redirRoute, "hostname: new.example.com") || strings.Contains(redirRoute, "backendRefs:") {
		t.Errorf("expected RequestRedirect rule without backendRefs for return 301 snippet:\n%s", redirRoute)
	}
}
