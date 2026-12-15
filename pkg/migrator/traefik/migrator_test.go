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

func assertAllValidYAMLDocs(t *testing.T, relPath, content string) {
	t.Helper()
	if !strings.HasSuffix(relPath, ".yaml") && !strings.HasSuffix(relPath, ".yml") {
		return
	}
	for _, part := range strings.Split(content, "\n---") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		var doc interface{}
		if err := yaml.Unmarshal([]byte(part), &doc); err != nil {
			t.Errorf("invalid YAML doc in %s: %v\n%s", relPath, err, part)
		}
	}
}

func TestMigrate_ExtendedMiddlewares(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "api",
				Hosts:     []string{"api.example.com"},
				NginxAnnotations: map[string]string{
					"hsts":                    "true",
					"hsts-max-age":            "31536000",
					"hsts-include-subdomains": "true",
					"hsts-preload":            "true",
					"proxy-set-headers":       "X-Forwarded-Proto: https\nX-App-Env=production",
					"limit-connections":       "25",
					"proxy-body-size":         "10m",
					"client-body-buffer-size": "512k",
					"custom-http-errors":      "404, 500-503",
					"default-backend":         "ops/custom-errors",
					"rewrite-target":          "/v2",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "api.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/old", PathType: "Prefix", ServiceName: "api-svc", ServicePort: 8080},
						},
					},
				},
			},
			{
				Namespace: "prod",
				Name:      "hsts-disabled",
				NginxAnnotations: map[string]string{
					"hsts":         "false",
					"hsts-max-age": "31536000",
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "traefik"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var apiMW, apiIng string
	for _, f := range files {
		assertAllValidYAMLDocs(t, f.RelPath, f.Content)
		if f.RelPath == "02-middlewares/prod-hsts-disabled.yaml" {
			t.Errorf("hsts=false should not generate headers middleware, got:\n%s", f.Content)
		}
		if f.RelPath == "02-middlewares/prod-api.yaml" {
			apiMW = f.Content
		}
		if f.RelPath == "03-ingresses/prod-api.yaml" {
			apiIng = f.Content
		}
	}

	if apiMW == "" || apiIng == "" {
		t.Fatalf("expected prod-api middleware and ingress files (mw=%d, ing=%d)", len(apiMW), len(apiIng))
	}

	type mwDoc struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Headers *struct {
				STSSeconds           int64             `json:"stsSeconds"`
				STSIncludeSubdomains bool              `json:"stsIncludeSubdomains"`
				STSPreload           bool              `json:"stsPreload"`
				CustomRequestHeaders map[string]string `json:"customRequestHeaders"`
			} `json:"headers"`
			InFlightReq *struct {
				Amount int `json:"amount"`
			} `json:"inFlightReq"`
			Buffering *struct {
				MaxRequestBodyBytes int64 `json:"maxRequestBodyBytes"`
				MemRequestBodyBytes int64 `json:"memRequestBodyBytes"`
			} `json:"buffering"`
			Errors *struct {
				Status  []string `json:"status"`
				Service struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
					Port      int    `json:"port"`
				} `json:"service"`
				Query string `json:"query"`
			} `json:"errors"`
			ReplacePath *struct {
				Path string `json:"path"`
			} `json:"replacePath"`
		} `json:"spec"`
	}

	byName := make(map[string]mwDoc)
	for _, part := range strings.Split(apiMW, "\n---") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		var doc mwDoc
		if err := yaml.Unmarshal([]byte(part), &doc); err != nil {
			t.Fatalf("unmarshal middleware: %v", err)
		}
		byName[doc.Metadata.Name] = doc
	}

	hdr, ok := byName["api-headers"]
	if !ok || hdr.Spec.Headers == nil {
		t.Fatalf("missing api-headers middleware: %+v", byName)
	}
	if hdr.Spec.Headers.STSSeconds != 31536000 || !hdr.Spec.Headers.STSIncludeSubdomains || !hdr.Spec.Headers.STSPreload {
		t.Errorf("unexpected HSTS config: %+v", hdr.Spec.Headers)
	}
	if hdr.Spec.Headers.CustomRequestHeaders["X-Forwarded-Proto"] != "https" || hdr.Spec.Headers.CustomRequestHeaders["X-App-Env"] != "production" {
		t.Errorf("unexpected customRequestHeaders: %+v", hdr.Spec.Headers.CustomRequestHeaders)
	}

	ifr, ok := byName["api-in-flight-req"]
	if !ok || ifr.Spec.InFlightReq == nil || ifr.Spec.InFlightReq.Amount != 25 {
		t.Errorf("unexpected inFlightReq middleware: %+v", ifr)
	}

	buf, ok := byName["api-buffering"]
	if !ok || buf.Spec.Buffering == nil || buf.Spec.Buffering.MaxRequestBodyBytes != 10*1024*1024 || buf.Spec.Buffering.MemRequestBodyBytes != 512*1024 {
		t.Errorf("unexpected buffering middleware: %+v", buf)
	}

	errsMW, ok := byName["api-errors"]
	if !ok || errsMW.Spec.Errors == nil {
		t.Fatalf("missing api-errors middleware")
	}
	if errsMW.Spec.Errors.Service.Name != "custom-errors" || errsMW.Spec.Errors.Service.Namespace != "ops" || len(errsMW.Spec.Errors.Status) != 2 {
		t.Errorf("unexpected errors middleware: %+v", errsMW.Spec.Errors)
	}

	rw, ok := byName["api-rewrite"]
	if !ok || rw.Spec.ReplacePath == nil || rw.Spec.ReplacePath.Path != "/v2" {
		t.Errorf("unexpected replacePath middleware: %+v", rw)
	}

	for _, ref := range []string{
		"prod-api-in-flight-req@kubernetescrd",
		"prod-api-headers@kubernetescrd",
		"prod-api-buffering@kubernetescrd",
		"prod-api-errors@kubernetescrd",
		"prod-api-rewrite@kubernetescrd",
	} {
		if !strings.Contains(apiIng, ref) {
			t.Errorf("updated Ingress missing middleware ref %s:\n%s", ref, apiIng)
		}
	}
}

func TestMigrate_RewriteTargetRegexPerPath(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "apps",
				Name:      "multi-rewrite",
				Hosts:     []string{"gw.example.com"},
				NginxAnnotations: map[string]string{
					"use-regex":      "true",
					"rewrite-target": "/$2",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "gw.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/api(/|$)(.*)", PathType: "ImplementationSpecific", ServiceName: "api-svc", ServicePort: 80},
							{Path: "/admin(/|$)(.*)", PathType: "ImplementationSpecific", ServiceName: "admin-svc", ServicePort: 80},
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

	var mwYAML, irYAML string
	for _, f := range files {
		assertAllValidYAMLDocs(t, f.RelPath, f.Content)
		if f.RelPath == "02-middlewares/apps-multi-rewrite.yaml" {
			mwYAML = f.Content
		}
		if f.RelPath == "03-ingresses/apps-multi-rewrite.yaml" {
			irYAML = f.Content
		}
	}

	if !strings.Contains(mwYAML, "multi-rewrite-rewrite-1") || !strings.Contains(mwYAML, "multi-rewrite-rewrite-2") {
		t.Fatalf("expected per-path replacePathRegex middlewares, got:\n%s", mwYAML)
	}
	if !strings.Contains(mwYAML, `regex: "^/api(/|$)(.*)"`) || !strings.Contains(mwYAML, `regex: "^/admin(/|$)(.*)"`) {
		t.Errorf("unexpected replacePathRegex patterns:\n%s", mwYAML)
	}

	var ir struct {
		Spec struct {
			Routes []struct {
				Match       string `json:"match"`
				Middlewares []struct {
					Name string `json:"name"`
				} `json:"middlewares"`
			} `json:"routes"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(irYAML), &ir); err != nil {
		t.Fatalf("invalid IngressRoute YAML: %v", err)
	}
	if len(ir.Spec.Routes) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(ir.Spec.Routes))
	}
	if ir.Spec.Routes[0].Middlewares[0].Name != "multi-rewrite-rewrite-1" || ir.Spec.Routes[1].Middlewares[0].Name != "multi-rewrite-rewrite-2" {
		t.Errorf("expected per-route rewrite middlewares mapped accurately, got: %+v", ir.Spec.Routes)
	}
}

func TestMigrate_ServersTransportStickyAndBackendScheme(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "svc",
				Name:      "grpc-app",
				Hosts:     []string{"grpc.example.com"},
				TLS:       []scanner.TLSInfo{{Hosts: []string{"grpc.example.com"}, SecretName: "grpc-tls"}},
				NginxAnnotations: map[string]string{
					"proxy-connect-timeout":   "10",
					"proxy-read-timeout":      "60s",
					"proxy-send-timeout":      "90",
					"backend-protocol":        "GRPC",
					"affinity":                "cookie",
					"affinity-mode":           "balanced",
					"session-cookie-name":     "ROUTEID",
					"session-cookie-path":     "/",
					"session-cookie-max-age":  "3600",
					"session-cookie-secure":   "true",
					"session-cookie-samesite": "Strict",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "grpc.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "grpc-svc", ServicePort: 50051},
						},
					},
				},
			},
			{
				Namespace: "svc",
				Name:      "default-sticky",
				Hosts:     []string{"sticky.example.com"},
				NginxAnnotations: map[string]string{
					"affinity": "cookie",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "sticky.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "sticky-svc", ServicePort: 80},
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

	var transportYAML, irYAML, defaultStickyYAML string
	for _, f := range files {
		assertAllValidYAMLDocs(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "02-middlewares/svc-grpc-app.yaml":
			transportYAML = f.Content
		case "03-ingresses/svc-grpc-app.yaml":
			irYAML = f.Content
		case "03-ingresses/svc-default-sticky.yaml":
			defaultStickyYAML = f.Content
		}
	}

	var st struct {
		Kind string `json:"kind"`
		Spec struct {
			ForwardingTimeouts struct {
				DialTimeout           string `json:"dialTimeout"`
				ResponseHeaderTimeout string `json:"responseHeaderTimeout"`
				IdleConnTimeout       string `json:"idleConnTimeout"`
			} `json:"forwardingTimeouts"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(transportYAML), &st); err != nil {
		t.Fatalf("invalid ServersTransport YAML: %v\n%s", err, transportYAML)
	}
	if st.Kind != "ServersTransport" ||
		st.Spec.ForwardingTimeouts.DialTimeout != "10s" ||
		st.Spec.ForwardingTimeouts.ResponseHeaderTimeout != "60s" ||
		st.Spec.ForwardingTimeouts.IdleConnTimeout != "90s" {
		t.Errorf("unexpected ServersTransport: %+v", st)
	}

	var ir struct {
		Kind string `json:"kind"`
		Spec struct {
			Routes []struct {
				Services []struct {
					Name             string `json:"name"`
					Scheme           string `json:"scheme"`
					ServersTransport string `json:"serversTransport"`
					Sticky           *struct {
						Cookie struct {
							Name     string `json:"name"`
							Path     string `json:"path"`
							MaxAge   int    `json:"maxAge"`
							Secure   bool   `json:"secure"`
							SameSite string `json:"sameSite"`
						} `json:"cookie"`
					} `json:"sticky"`
				} `json:"services"`
			} `json:"routes"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(irYAML), &ir); err != nil {
		t.Fatalf("invalid IngressRoute YAML: %v\n%s", err, irYAML)
	}
	svcRef := ir.Spec.Routes[0].Services[0]
	if svcRef.Scheme != "h2c" || svcRef.ServersTransport != "grpc-app-transport" {
		t.Errorf("unexpected scheme/transport: %+v", svcRef)
	}
	if svcRef.Sticky == nil || svcRef.Sticky.Cookie.Name != "ROUTEID" || svcRef.Sticky.Cookie.MaxAge != 3600 || !svcRef.Sticky.Cookie.Secure || svcRef.Sticky.Cookie.SameSite != "strict" || svcRef.Sticky.Cookie.Path != "/" {
		t.Errorf("unexpected sticky cookie config: %+v", svcRef.Sticky)
	}
	if !strings.Contains(irYAML, "affinity-mode=balanced") {
		t.Errorf("expected affinity-mode note comment in:\n%s", irYAML)
	}
	if !strings.Contains(defaultStickyYAML, "cookie: {}") {
		t.Errorf("expected empty sticky cookie map when no session-cookie-* given:\n%s", defaultStickyYAML)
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
				TLS:       []scanner.TLSInfo{{Hosts: []string{"app.example.com"}, SecretName: "app-tls"}},
				Rules: []scanner.RuleInfo{
					{
						Host: "app.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "web-v1", ServicePort: 80},
						},
					},
				},
			},
			{
				Namespace: "prod",
				Name:      "web-canary-weight",
				Hosts:     []string{"app.example.com"},
				NginxAnnotations: map[string]string{
					"canary":             "true",
					"canary-weight":      "20",
					"proxy-read-timeout": "30",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "app.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "web-v2", ServicePort: 8080},
						},
					},
				},
			},
			{
				Namespace: "prod",
				Name:      "web-canary-header",
				Hosts:     []string{"app.example.com"},
				TLS:       []scanner.TLSInfo{{Hosts: []string{"app.example.com"}, SecretName: "app-tls"}},
				NginxAnnotations: map[string]string{
					"canary":                 "true",
					"canary-by-header":       "X-Canary",
					"canary-by-header-value": "beta",
					"canary-by-cookie":       "env",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "app.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "web-beta", ServicePort: 80},
						},
					},
				},
			},
			{
				Namespace: "isolated",
				Name:      "orphan-canary",
				Hosts:     []string{"orphan.example.com"},
				NginxAnnotations: map[string]string{
					"canary":        "true",
					"canary-weight": "15",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "orphan.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "orphan-v2", ServicePort: 80},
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

	var primaryIR, headerIR, canaryTransport, orphanIR string
	for _, f := range files {
		assertAllValidYAMLDocs(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "03-ingresses/prod-web-canary-weight.yaml":
			t.Errorf("weighted-merged canary should not emit conflicting standalone IngressRoute:\n%s", f.Content)
		case "02-middlewares/prod-web-canary-weight.yaml":
			canaryTransport = f.Content
		case "03-ingresses/prod-web.yaml":
			primaryIR = f.Content
		case "03-ingresses/prod-web-canary-header.yaml":
			headerIR = f.Content
		case "03-ingresses/isolated-orphan-canary.yaml":
			orphanIR = f.Content
		}
	}

	if !strings.Contains(canaryTransport, "kind: ServersTransport") || !strings.Contains(canaryTransport, "web-canary-weight-transport") {
		t.Errorf("expected ServersTransport emitted for merged canary:\n%s", canaryTransport)
	}

	var parsedPrimary struct {
		Spec struct {
			Routes []struct {
				Services []struct {
					Name             string `json:"name"`
					Weight           *int   `json:"weight"`
					ServersTransport string `json:"serversTransport"`
				} `json:"services"`
			} `json:"routes"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(primaryIR), &parsedPrimary); err != nil {
		t.Fatalf("invalid primary IngressRoute: %v\n%s", err, primaryIR)
	}
	svcs := parsedPrimary.Spec.Routes[0].Services
	if len(svcs) != 2 || svcs[0].Name != "web-v1" || *svcs[0].Weight != 80 || svcs[1].Name != "web-v2" || *svcs[1].Weight != 20 || svcs[1].ServersTransport != "web-canary-weight-transport" {
		t.Errorf("unexpected weighted services: %+v\n%s", svcs, primaryIR)
	}

	var parsedHeader struct {
		Spec struct {
			Routes []struct {
				Match    string `json:"match"`
				Priority int    `json:"priority"`
			} `json:"routes"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(headerIR), &parsedHeader); err != nil {
		t.Fatalf("invalid header canary IngressRoute: %v\n%s", err, headerIR)
	}
	r := parsedHeader.Spec.Routes[0]
	if r.Priority != 1000 || !strings.Contains(r.Match, "Header(`X-Canary`, `beta`)") || !strings.Contains(r.Match, "HeaderRegexp(`Cookie`") {
		t.Errorf("unexpected header/cookie canary match/priority: %+v", r)
	}

	if !strings.Contains(orphanIR, "weight: 15") || !strings.Contains(orphanIR, "TODO:") {
		t.Errorf("expected standalone orphan canary weight + TODO:\n%s", orphanIR)
	}
}

func TestMigrate_ConfigMapHeadersAndUnsupportedNotes(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "default",
				Name:      "cm-app",
				Hosts:     []string{"cm.example.com"},
				NginxAnnotations: map[string]string{
					"proxy-set-headers":     "default/custom-headers",
					"denylist-source-range": "10.0.0.0/8",
					"upstream-hash-by":      "$request_uri",
				},
				Rules: []scanner.RuleInfo{
					{
						Host: "cm.example.com",
						Paths: []scanner.PathInfo{
							{Path: "/", PathType: "Prefix", ServiceName: "cm-svc", ServicePort: 80},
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

	var ingYAML string
	for _, f := range files {
		assertAllValidYAMLDocs(t, f.RelPath, f.Content)
		if f.RelPath == "02-middlewares/default-cm-app.yaml" {
			t.Errorf("ConfigMap-only proxy-set-headers without HSTS should not emit empty Middleware CRD:\n%s", f.Content)
		}
		if f.RelPath == "03-ingresses/default-cm-app.yaml" {
			ingYAML = f.Content
		}
	}

	for _, want := range []string{"default/custom-headers", "denylist-source-range", "upstream-hash-by"} {
		if !strings.Contains(ingYAML, want) {
			t.Errorf("expected TODO note mentioning %s in:\n%s", want, ingYAML)
		}
	}
}

func TestMigrate_GlobalConfigMapForwardedHeadersAndCertManagerCertificate(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		GlobalConfigMap: &scanner.ControllerConfigMap{
			Namespace: "ingress-nginx",
			Name:      "ingress-nginx-controller",
			Data: map[string]string{
				"use-forwarded-headers": "true",
				"proxy-real-ip-cidr":    "10.0.0.0/8, 192.168.0.0/16",
			},
		},
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "regex-tls",
				Hosts:     []string{"secure.example.com"},
				TLS:       []scanner.TLSInfo{{Hosts: []string{"secure.example.com"}, SecretName: "secure-tls"}},
				Annotations: map[string]string{
					"cert-manager.io/cluster-issuer": "letsencrypt-prod",
				},
				NginxAnnotations: map[string]string{
					"use-regex": "true",
				},
				Rules: []scanner.RuleInfo{
					{
						Host:  "secure.example.com",
						Paths: []scanner.PathInfo{{Path: "/v1/(.*)", ServiceName: "app-svc", ServicePort: 80}},
					},
				},
			},
		},
	}

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "traefik"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var valuesYAML, certYAML string
	for _, f := range files {
		assertAllValidYAMLDocs(t, f.RelPath, f.Content)
		if f.RelPath == "01-install-traefik/values.yaml" {
			valuesYAML = f.Content
		}
		if f.RelPath == "03-ingresses/cert-prod-secure-tls.yaml" {
			certYAML = f.Content
		}
	}

	if !strings.Contains(valuesYAML, "forwardedHeaders:") || !strings.Contains(valuesYAML, `"10.0.0.0/8"`) {
		t.Errorf("expected trustedIPs forwardedHeaders in Traefik values.yaml:\n%s", valuesYAML)
	}
	if !strings.Contains(certYAML, "kind: Certificate") || !strings.Contains(certYAML, "kind: ClusterIssuer") || !strings.Contains(certYAML, "letsencrypt-prod") {
		t.Errorf("expected cert-manager Certificate CRD for IngressRoute TLS secret:\n%s", certYAML)
	}
}

func TestMigrate_SnippetDecompositionTraefik(t *testing.T) {
	m := NewMigrator()
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "snippet-app",
				Hosts:     []string{"app.example.com"},
				NginxAnnotations: map[string]string{
					"configuration-snippet": `
add_header X-Frame-Options DENY always;
more_set_headers "X-XSS-Protection: 1; mode=block";
proxy_set_header X-Edge-Secret s3cr3t;
proxy_hide_header X-Powered-By;
client_max_body_size 15m;
proxy_read_timeout 45s;
rewrite ^/old/(.*)$ /v2/$1 break;
if ($request_method = PURGE) {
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
				Name:      "snippet-redirect",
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

	files, err := m.Migrate(scan, &analyzer.AnalysisReport{Target: "traefik"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var appMW, appIR, redirMW string
	for _, f := range files {
		assertAllValidYAMLDocs(t, f.RelPath, f.Content)
		switch f.RelPath {
		case "02-middlewares/prod-snippet-app.yaml":
			appMW = f.Content
		case "03-ingresses/prod-snippet-app.yaml":
			appIR = f.Content
		case "02-middlewares/prod-snippet-redirect.yaml":
			redirMW = f.Content
		}
	}

	for _, want := range []string{
		"customRequestHeaders:",
		`"X-Edge-Secret": "s3cr3t"`,
		"customResponseHeaders:",
		`"X-Frame-Options": "DENY"`,
		`"X-Powered-By": ""`,
		"maxRequestBodyBytes: 15728640",
		"responseHeaderTimeout: 45s",
		"replacePathRegex:",
		`regex: "^/old/(.*)$"`,
	} {
		if !strings.Contains(appMW, want) {
			t.Errorf("expected %s in Traefik snippet middlewares:\n%s", want, appMW)
		}
	}
	if !strings.Contains(appIR, "snippet-app-headers") || !strings.Contains(appIR, "snippet-app-snippet-rewrite") || !strings.Contains(appIR, "manual snippet migration required") {
		t.Errorf("expected snippet middlewares + manual TODO in IngressRoute:\n%s", appIR)
	}
	if !strings.Contains(redirMW, "redirectRegex:") || !strings.Contains(redirMW, `"https://new.example.com/v2"`) || !strings.Contains(redirMW, "permanent: true") {
		t.Errorf("expected redirectRegex middleware for return 301 snippet:\n%s", redirMW)
	}
}
