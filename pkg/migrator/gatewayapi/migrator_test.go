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
