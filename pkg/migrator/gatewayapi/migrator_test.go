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
					"limit-rps":          "10",
					"auth-url":           "http://auth.svc/verify",
					"proxy-read-timeout": "60",
				},
			},
		},
	}
	report := &analyzer.AnalysisReport{Target: "gateway-api"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	hasRateLimit := false
	hasSecurity := false
	hasTimeout := false
	for _, f := range files {
		if strings.Contains(f.RelPath, "rate-limit") {
			hasRateLimit = true
		}
		if strings.Contains(f.RelPath, "security") {
			hasSecurity = true
		}
		if strings.Contains(f.RelPath, "timeout") {
			hasTimeout = true
		}
	}

	if !hasRateLimit {
		t.Error("no rate limit policy generated")
	}
	if !hasSecurity {
		t.Error("no security policy generated")
	}
	if !hasTimeout {
		t.Error("no timeout policy generated")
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
