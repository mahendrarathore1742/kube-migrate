package traefik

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
	report := &analyzer.AnalysisReport{Target: "traefik"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should still have install, verify, dns guide, cleanup
	if len(files) < 4 {
		t.Errorf("expected at least 4 base files, got %d", len(files))
	}
}

func TestMigrate_WithAnnotations(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "my-app",
				Hosts:     []string{"app.example.com"},
				NginxAnnotations: map[string]string{
					"ssl-redirect": "true",
					"limit-rps":    "10",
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
	report := &analyzer.AnalysisReport{Target: "traefik"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Check that middleware file was generated
	hasMiddleware := false
	hasIngress := false
	for _, f := range files {
		if strings.Contains(f.RelPath, "02-middlewares/") {
			hasMiddleware = true
			if !strings.Contains(f.Content, "rate-limit") {
				t.Error("middleware file missing rate-limit")
			}
			if !strings.Contains(f.Content, "redirect-https") {
				t.Error("middleware file missing redirect-https")
			}
		}
		if strings.Contains(f.RelPath, "03-ingresses/") {
			hasIngress = true
			if !strings.Contains(f.Content, "ingressClassName: traefik") {
				t.Error("ingress file missing traefik ingressClassName")
			}
		}
	}
	if !hasMiddleware {
		t.Error("no middleware files generated")
	}
	if !hasIngress {
		t.Error("no ingress files generated")
	}
}

func TestMigrate_VerifyScriptHasHosts(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "web",
				Hosts:     []string{"web.example.com", "api.example.com"},
			},
		},
	}
	report := &analyzer.AnalysisReport{Target: "traefik"}

	files, err := m.Migrate(scan, report)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, f := range files {
		if f.RelPath == "04-verify.sh" {
			if !strings.Contains(f.Content, "web.example.com") {
				t.Error("verify script missing host web.example.com")
			}
			if !strings.Contains(f.Content, "api.example.com") {
				t.Error("verify script missing host api.example.com")
			}
		}
	}
}

func TestMigrate_CORSListSplitDisabledCORSForceSSLAndPreservedAnnotations(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "web",
				Hosts:     []string{"example.com", "www.example.com"},
				Annotations: map[string]string{
					"kubernetes.io/ingress.class":               "nginx",
					"nginx.ingress.kubernetes.io/enable-cors":   "true",
					"cert-manager.io/cluster-issuer":            "letsencrypt-prod",
					"external-dns.alpha.kubernetes.io/hostname": "example.com",
				},
				NginxAnnotations: map[string]string{
					"enable-cors":         "true",
					"cors-allow-origin":   "https://example.com, https://www.example.com",
					"cors-allow-methods":  "GET, OPTIONS",
					"cors-allow-headers":  "Authorization, Content-Type",
					"cors-expose-headers": "X-Request-Id",
					"cors-max-age":        "3600",
					"force-ssl-redirect":  "true",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "web-svc", ServicePort: 80},
						},
					},
				},
			},
			{
				Namespace: "prod",
				Name:      "cors-off",
				NginxAnnotations: map[string]string{
					"enable-cors": "false",
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "traefik"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var webMW, webIng string
	for _, f := range files {
		if f.RelPath == "02-middlewares/prod-cors-off.yaml" {
			t.Errorf("enable-cors=false must not generate middleware, got:\n%s", f.Content)
		}
		if f.RelPath == "02-middlewares/prod-web.yaml" {
			webMW = f.Content
		}
		if f.RelPath == "03-ingresses/prod-web.yaml" {
			webIng = f.Content
		}
		if strings.HasSuffix(f.RelPath, ".yaml") {
			for _, part := range strings.Split(f.Content, "\n---") {
				if strings.TrimSpace(part) == "" {
					continue
				}
				var doc interface{}
				if err := yaml.Unmarshal([]byte(part), &doc); err != nil {
					t.Errorf("invalid YAML doc in %s: %v\n%s", f.RelPath, err, part)
				}
			}
		}
	}

	if !strings.Contains(webMW, `"https://example.com"`) || !strings.Contains(webMW, `"https://www.example.com"`) {
		t.Errorf("cors-allow-origin should split comma values:\n%s", webMW)
	}
	if !strings.Contains(webMW, "accessControlAllowHeaders:") || !strings.Contains(webMW, "accessControlExposeHeaders:") || !strings.Contains(webMW, "accessControlMaxAge: 3600") {
		t.Errorf("missing cors headers/maxAge fields:\n%s", webMW)
	}
	if !strings.Contains(webMW, "redirectScheme:") {
		t.Errorf("force-ssl-redirect=true should emit redirectScheme middleware:\n%s", webMW)
	}
	if !strings.Contains(webIng, `cert-manager.io/cluster-issuer: "letsencrypt-prod"`) {
		t.Errorf("expected preserved non-NGINX annotation:\n%s", webIng)
	}
	if strings.Contains(webIng, "host:") {
		t.Errorf("empty rule.Host should omit host field rather than emitting null host:\n%s", webIng)
	}
	if !strings.Contains(webIng, "prod-web-redirect-https@kubernetescrd") {
		t.Errorf("expected redirect middleware reference on updated Ingress:\n%s", webIng)
	}
}

func TestMigrate_TraefikHelmValuesSchema(t *testing.T) {
	m := NewMigrator()
	files, err := m.Migrate(&scanner.ScanResult{}, &analyzer.AnalysisReport{Target: "traefik"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var valuesYAML string
	for _, f := range files {
		if f.RelPath == "01-install-traefik/values.yaml" {
			valuesYAML = f.Content
			break
		}
	}
	if valuesYAML == "" {
		t.Fatal("missing 01-install-traefik/values.yaml")
	}

	var parsed struct {
		Service struct {
			Enabled bool   `json:"enabled"`
			Type    string `json:"type"`
			Spec    struct {
				Type string `json:"type"`
			} `json:"spec"`
		} `json:"service"`
		Ports struct {
			Websecure struct {
				TLS *struct {
					Enabled bool `json:"enabled"`
				} `json:"tls"`
				HTTP struct {
					TLS struct {
						Enabled bool `json:"enabled"`
					} `json:"tls"`
				} `json:"http"`
			} `json:"websecure"`
		} `json:"ports"`
		Logs interface{} `json:"logs"`
		Log  struct {
			Level string `json:"level"`
		} `json:"log"`
		AccessLog struct {
			Enabled bool `json:"enabled"`
		} `json:"accessLog"`
	}
	if err := yaml.Unmarshal([]byte(valuesYAML), &parsed); err != nil {
		t.Fatalf("invalid values.yaml: %v\n%s", err, valuesYAML)
	}

	if parsed.Service.Type != "" {
		t.Errorf("deprecated service.type should not be set, got %q", parsed.Service.Type)
	}
	if parsed.Service.Spec.Type != "LoadBalancer" {
		t.Errorf("expected service.spec.type=LoadBalancer, got %q", parsed.Service.Spec.Type)
	}
	if parsed.Ports.Websecure.TLS != nil {
		t.Errorf("deprecated ports.websecure.tls should not be set")
	}
	if !parsed.Ports.Websecure.HTTP.TLS.Enabled {
		t.Errorf("expected ports.websecure.http.tls.enabled=true")
	}
	if parsed.Logs != nil {
		t.Errorf("deprecated top-level logs key should not be set")
	}
	if parsed.Log.Level != "INFO" {
		t.Errorf("expected log.level=INFO, got %q", parsed.Log.Level)
	}
	if !parsed.AccessLog.Enabled {
		t.Errorf("expected accessLog.enabled=true")
	}
}

func TestMigrate_RegexIngressProducesIngressRoute(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "ecommerce",
				Name:      "regex-shop",
				Hosts:     []string{"*.shop.example.com"},
				TLS: []scanner.TLSInfo{
					{Hosts: []string{"*.shop.example.com"}, SecretName: "shop-tls"},
				},
				NginxAnnotations: map[string]string{
					"use-regex":    "true",
					"ssl-redirect": "true",
					"limit-rps":    "50",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "*.shop.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "frontend", ServicePort: 80},
							{Path: "/api(/|$)(.*)", PathType: "ImplementationSpecific", ServiceName: "api", ServicePort: 8080},
							{Path: "/health", PathType: "Exact", ServiceName: "health", ServicePortName: "http"},
						},
					},
				},
			},
			{
				Namespace: "default",
				Name:      "plain-regex-path",
				Rules: []scanner.RuleInfo{
					{
						Host: "ws.example.com",
						Paths: []scanner.PathInfo{
							{Path: "^/socket.io(/|$)(.*)", PathType: "ImplementationSpecific", ServiceName: "ws-svc", ServicePort: 80},
						},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "traefik"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	type parsedIR struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec struct {
			EntryPoints []string `json:"entryPoints"`
			Routes      []struct {
				Match       string `json:"match"`
				Kind        string `json:"kind"`
				Middlewares []struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
				} `json:"middlewares"`
				Services []struct {
					Name string      `json:"name"`
					Port interface{} `json:"port"`
				} `json:"services"`
			} `json:"routes"`
			TLS *struct {
				SecretName string `json:"secretName"`
			} `json:"tls"`
		} `json:"spec"`
	}

	var sawShop, sawPlain bool
	for _, f := range files {
		if f.RelPath == "03-ingresses/ecommerce-regex-shop.yaml" {
			sawShop = true
			var docs []parsedIR
			for _, part := range strings.Split(f.Content, "\n---") {
				if strings.TrimSpace(part) == "" {
					continue
				}
				var ir parsedIR
				if err := yaml.Unmarshal([]byte(part), &ir); err != nil {
					t.Fatalf("invalid YAML in %s: %v\n%s", f.RelPath, err, part)
				}
				docs = append(docs, ir)
			}
			if len(docs) != 2 {
				t.Fatalf("expected 2 IngressRoute docs (web redirect + websecure), got %d:\n%s", len(docs), f.Content)
			}

			redir, mainIR := docs[0], docs[1]
			if redir.Kind != "IngressRoute" || redir.APIVersion != "traefik.io/v1alpha1" {
				t.Errorf("expected traefik.io/v1alpha1 IngressRoute, got %s %s", redir.APIVersion, redir.Kind)
			}
			if len(redir.Spec.EntryPoints) != 1 || redir.Spec.EntryPoints[0] != "web" {
				t.Errorf("redirect IngressRoute should bind web entrypoint, got %v", redir.Spec.EntryPoints)
			}
			if len(redir.Spec.Routes[0].Middlewares) != 1 || redir.Spec.Routes[0].Middlewares[0].Name != "regex-shop-redirect-https" {
				t.Errorf("redirect route should attach redirect-https middleware, got %+v", redir.Spec.Routes[0].Middlewares)
			}
			if mainIR.Spec.EntryPoints[0] != "websecure" || mainIR.Spec.TLS == nil || mainIR.Spec.TLS.SecretName != "shop-tls" {
				t.Errorf("main IngressRoute should bind websecure with shop-tls, got %+v", mainIR.Spec)
			}
			if len(mainIR.Spec.Routes[0].Middlewares) != 1 || mainIR.Spec.Routes[0].Middlewares[0].Name != "regex-shop-rate-limit" {
				t.Errorf("main route should attach only rate-limit middleware (not redirect-https), got %+v", mainIR.Spec.Routes[0].Middlewares)
			}
			if !strings.Contains(mainIR.Spec.Routes[0].Match, "HostRegexp(`^[^.]+\\.shop\\.example\\.com$`)") || !strings.Contains(mainIR.Spec.Routes[0].Match, "PathPrefix(`/`)") {
				t.Errorf("unexpected root match: %s", mainIR.Spec.Routes[0].Match)
			}
			if !strings.Contains(mainIR.Spec.Routes[1].Match, "PathRegexp(`^/api(/|$)(.*)`)") {
				t.Errorf("expected PathRegexp for regex path, got: %s", mainIR.Spec.Routes[1].Match)
			}
			if !strings.Contains(mainIR.Spec.Routes[2].Match, "Path(`/health`)") || mainIR.Spec.Routes[2].Services[0].Port != "http" {
				t.Errorf("expected Exact Path(`/health`) with named port http, got: %+v", mainIR.Spec.Routes[2])
			}
		}
		if f.RelPath == "03-ingresses/default-plain-regex-path.yaml" {
			sawPlain = true
			var ir parsedIR
			if err := yaml.Unmarshal([]byte(f.Content), &ir); err != nil {
				t.Fatalf("invalid YAML: %v\n%s", err, f.Content)
			}
			if ir.Kind != "IngressRoute" || ir.Spec.TLS != nil || ir.Spec.EntryPoints[0] != "web" {
				t.Errorf("expected non-TLS HTTP IngressRoute, got %+v", ir)
			}
			if !strings.Contains(ir.Spec.Routes[0].Match, "PathRegexp(`^/socket.io(/|$)(.*)`)") {
				t.Errorf("should not double-prepend ^ on already anchored regex, got %s", ir.Spec.Routes[0].Match)
			}
		}
	}
	if !sawShop || !sawPlain {
		t.Errorf("expected both IngressRoute files to be generated (sawShop=%v, sawPlain=%v)", sawShop, sawPlain)
	}
}
