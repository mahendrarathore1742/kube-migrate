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
