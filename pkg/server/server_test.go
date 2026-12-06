package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kube-migrate/kube-migrate/pkg/analyzer"
)

func TestIsKubernetesManifest(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{"valid deployment", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: test", true},
		{"valid service", "---\napiVersion: v1\nkind: Service\nmetadata:\n  name: svc", true},
		{"helm values", "replicas: 2\nservice:\n  type: LoadBalancer", false},
		{"shell script", "#!/bin/bash\nset -euo pipefail\necho hello", false},
		{"empty", "", false},
		{"apiVersion only", "apiVersion: v1\nname: test", false},
		{"kind only", "kind: ConfigMap\nname: test", false},
		{"configmap", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: test", true},
		{"kustomization", "resources:\n  - deployment.yaml", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isKubernetesManifest(tt.content)
			if got != tt.want {
				t.Errorf("isKubernetesManifest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStatusWriter(t *testing.T) {
	sw := &statusWriter{status: 200}
	if sw.status != 200 {
		t.Errorf("expected 200, got %d", sw.status)
	}
}

func TestMiddlewareFunctions(t *testing.T) {
	dummy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	if corsMiddleware(dummy) == nil {
		t.Error("corsMiddleware returned nil")
	}
	if loggingMiddleware(dummy) == nil {
		t.Error("loggingMiddleware returned nil")
	}
	if bodySizeMiddleware(dummy) == nil {
		t.Error("bodySizeMiddleware returned nil")
	}
}

func TestGuidesMapsExist(t *testing.T) {
	if len(traefikGuides) == 0 {
		t.Error("traefikGuides is empty")
	}
	if len(gatewayAPIGuides) == 0 {
		t.Error("gatewayAPIGuides is empty")
	}
	for _, key := range []string{"ssl-redirect", "auth-url", "limit-rps", "rewrite-target"} {
		if _, ok := traefikGuides[key]; !ok {
			t.Errorf("traefikGuides missing: %s", key)
		}
		if _, ok := gatewayAPIGuides[key]; !ok {
			t.Errorf("gatewayAPIGuides missing: %s", key)
		}
	}
}

func TestValidationHelpers(t *testing.T) {
	if boolToStatus(true) != "pass" {
		t.Error("boolToStatus(true) != pass")
	}
	if boolToStatus(false) != "fail" {
		t.Error("boolToStatus(false) != fail")
	}
	if boolToDetail(true, "y", "n") != "y" {
		t.Error("boolToDetail true failed")
	}
	if boolToDetail(false, "y", "n") != "n" {
		t.Error("boolToDetail false failed")
	}
}

func TestBuildSteps(t *testing.T) {
	for _, tc := range []struct {
		target string
		phase  string
	}{
		{"traefik", "pre-migration"},
		{"gateway-api", "pre-migration"},
		{"traefik", "migrating"},
		{"traefik", "post-migration"},
	} {
		steps := buildSteps(tc.target, tc.phase, false)
		if len(steps) == 0 {
			t.Errorf("buildSteps(%s, %s) returned empty", tc.target, tc.phase)
		}
	}
}

func TestBuildStepsEmptyPhase(t *testing.T) {
	steps := buildSteps("traefik", "unknown-phase", false)
	if steps != nil {
		t.Errorf("expected nil for unknown phase, got %v", steps)
	}
}

func TestEnrichReport(t *testing.T) {
	report := &analyzer.AnalysisReport{
		Target: "traefik",
		IngressReports: []analyzer.IngressReport{
			{
				Namespace: "default",
				Name:      "my-app",
				Mappings: []analyzer.AnnotationMapping{
					{
						OriginalKey: "ssl-redirect",
						Note:        "original note",
					},
					{
						OriginalKey: "unknown-annotation",
						Note:        "keep this",
					},
				},
			},
		},
	}

	enrichReport(report, "traefik")

	// First annotation should be enriched
	if report.IngressReports[0].Mappings[0].Note == "original note" {
		t.Error("enrichReport did not update note for ssl-redirect")
	}

	// Unknown annotation should keep original note
	if report.IngressReports[0].Mappings[1].Note != "keep this" {
		t.Error("enrichReport modified unknown annotation note")
	}
}

func TestEnrichReportGatewayAPI(t *testing.T) {
	report := &analyzer.AnalysisReport{
		Target: "gateway-api",
		IngressReports: []analyzer.IngressReport{
			{
				Namespace: "default",
				Name:      "api-gateway",
				Mappings: []analyzer.AnnotationMapping{
					{
						OriginalKey: "ssl-redirect",
						Note:        "old",
					},
				},
			},
		},
	}

	enrichReport(report, "gateway-api")

	// Should use gatewayAPIGuides
	if report.IngressReports[0].Mappings[0].Note == "old" {
		t.Error("enrichReport did not update note for gateway-api target")
	}
}

func TestSPAHandler(t *testing.T) {
	// Create a temporary directory with test files
	tmpDir := t.TempDir()
	testFile := filepath.Join(tmpDir, "test.html")
	if err := os.WriteFile(testFile, []byte("<html>test</html>"), 0644); err != nil {
		t.Fatal(err)
	}

	handler := spaHandler(http.Dir(tmpDir))
	if handler == nil {
		t.Error("spaHandler returned nil")
	}
}

func TestSPAHandlerFallback(t *testing.T) {
	tmpDir := t.TempDir()
	// Create index.html
	indexFile := filepath.Join(tmpDir, "index.html")
	if err := os.WriteFile(indexFile, []byte("<html>index</html>"), 0644); err != nil {
		t.Fatal(err)
	}

	handler := spaHandler(http.Dir(tmpDir))

	// Request for non-existent file should fallback to index.html
	req := httptest.NewRequest("GET", "/nonexistent", nil)
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestNewServer(t *testing.T) {
	srv := NewServer("/path/to/kubeconfig", "my-context", 3000)
	if srv.kubeconfig != "/path/to/kubeconfig" {
		t.Errorf("expected kubeconfig '/path/to/kubeconfig', got %q", srv.kubeconfig)
	}
	if srv.kubecontext != "my-context" {
		t.Errorf("expected context 'my-context', got %q", srv.kubecontext)
	}
	if srv.port != 3000 {
		t.Errorf("expected port 3000, got %d", srv.port)
	}
}

func TestWriteJSON(t *testing.T) {
	w := httptest.NewRecorder()
	data := map[string]string{"key": "value"}

	writeJSON(w, data)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("expected application/json, got %q", w.Header().Get("Content-Type"))
	}
}

func TestWriteError(t *testing.T) {
	w := httptest.NewRecorder()

	writeError(w, http.StatusBadRequest, "invalid request")

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("expected application/json, got %q", w.Header().Get("Content-Type"))
	}
}

func TestHandleScanMethodNotAllowed(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("DELETE", "/api/scan", nil)
	w := httptest.NewRecorder()

	srv.handleScan(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}

func TestHandleAnalyzeMethodNotAllowed(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("GET", "/api/analyze", nil)
	w := httptest.NewRecorder()

	srv.handleAnalyze(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}

func TestHandleMigrateMethodNotAllowed(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("GET", "/api/migrate", nil)
	w := httptest.NewRecorder()

	srv.handleMigrate(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}

func TestHandleValidateMethodNotAllowed(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("GET", "/api/validate", nil)
	w := httptest.NewRecorder()

	srv.handleValidate(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}

func TestHandleAnalyzeInvalidTarget(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("POST", "/api/analyze", strings.NewReader(`{"target":"invalid"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.handleAnalyze(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestHandleMigrateInvalidTarget(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("POST", "/api/migrate", strings.NewReader(`{"target":"invalid"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.handleMigrate(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestHandleDownloadMissingTarget(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("GET", "/api/download", nil)
	w := httptest.NewRecorder()

	srv.handleDownload(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestHandleApplyMethodNotAllowed(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("GET", "/api/apply", nil)
	w := httptest.NewRecorder()

	srv.handleApply(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}

func TestHandleApplyMissingParams(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("POST", "/api/apply", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.handleApply(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestBodySizeMiddleware(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	handler := bodySizeMiddleware(inner)

	// Small request should pass through
	req := httptest.NewRequest("POST", "/api/test", strings.NewReader("small"))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if !called {
		t.Error("handler was not called")
	}
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestLoggingMiddlewareNonAPI(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	})

	handler := loggingMiddleware(inner)

	// Non-API request should pass through without logging
	req := httptest.NewRequest("GET", "/static/file.html", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if !called {
		t.Error("handler was not called for non-API path")
	}
}

func TestCorsMiddlewareAllowedOrigin(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := corsMiddleware(inner)

	// Test CORS headers with allowed origin
	req := httptest.NewRequest("GET", "/api/test", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Errorf("expected allowed origin header, got %q", w.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestCorsMiddlewareDisallowedOrigin(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := corsMiddleware(inner)

	// Test CORS headers with disallowed origin
	req := httptest.NewRequest("GET", "/api/test", nil)
	req.Header.Set("Origin", "https://evil.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("expected no Allow-Origin header for disallowed origin, got %q", w.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestCorsMiddlewareOptions(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := corsMiddleware(inner)

	// Test OPTIONS preflight request
	req := httptest.NewRequest("OPTIONS", "/api/test", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Errorf("expected 204 for OPTIONS, got %d", w.Code)
	}
}

func TestAuthMiddlewareNoTokenConfigured(t *testing.T) {
	srv := NewServer("", "", 8080)
	// No token set - should allow all requests

	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	handler := srv.authMiddleware(inner)

	req := httptest.NewRequest("GET", "/api/test", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if !called {
		t.Error("handler was not called when no token configured")
	}
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestAuthMiddlewareMissingHeader(t *testing.T) {
	srv := NewServer("", "", 8080)
	srv.authToken = "secret-token"

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := srv.authMiddleware(inner)

	// No Authorization header
	req := httptest.NewRequest("GET", "/api/test", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", w.Code)
	}
}

func TestAuthMiddlewareInvalidFormat(t *testing.T) {
	srv := NewServer("", "", 8080)
	srv.authToken = "secret-token"

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := srv.authMiddleware(inner)

	// Wrong format
	req := httptest.NewRequest("GET", "/api/test", nil)
	req.Header.Set("Authorization", "Basic abc123")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", w.Code)
	}
}

func TestAuthMiddlewareInvalidToken(t *testing.T) {
	srv := NewServer("", "", 8080)
	srv.authToken = "secret-token"

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := srv.authMiddleware(inner)

	// Wrong token
	req := httptest.NewRequest("GET", "/api/test", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", w.Code)
	}
}

func TestAuthMiddlewareValidToken(t *testing.T) {
	srv := NewServer("", "", 8080)
	srv.authToken = "secret-token"

	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	handler := srv.authMiddleware(inner)

	// Correct token
	req := httptest.NewRequest("GET", "/api/test", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if !called {
		t.Error("handler was not called with valid token")
	}
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestHandleValidateInvalidTarget(t *testing.T) {
	srv := NewServer("", "", 8080)
	req := httptest.NewRequest("POST", "/api/validate", strings.NewReader(`{"target":"invalid"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.handleValidate(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid target, got %d", w.Code)
	}
}

func setupMockKubeServer(t *testing.T, nginxRunning, envoyRunning bool, emptyIngresses bool) string {
	t.Helper()
	mockK8s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/networking.k8s.io/v1/ingresses":
			if emptyIngresses {
				_, _ = w.Write([]byte(`{"apiVersion":"networking.k8s.io/v1","kind":"IngressList","items":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"apiVersion":"networking.k8s.io/v1",
				"kind":"IngressList",
				"items":[{
					"metadata":{"name":"web","namespace":"default","annotations":{"nginx.ingress.kubernetes.io/ssl-redirect":"true"}},
					"spec":{"rules":[{"host":"app.example.com","http":{"paths":[{"path":"/","pathType":"Prefix","backend":{"service":{"name":"web","port":{"number":80}}}}]}}]}
				}]
			}`))
		case "/apis/apps/v1/namespaces/ingress-nginx/deployments":
			if nginxRunning {
				_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DeploymentList","items":[{"metadata":{"name":"ingress-nginx-controller","namespace":"ingress-nginx","labels":{"app.kubernetes.io/name":"ingress-nginx"}},"spec":{"template":{"spec":{"containers":[{"image":"controller:v1.11.0"}]}}}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DeploymentList","items":[]}`))
		case "/api/v1/namespaces/ingress-nginx/pods":
			if nginxRunning {
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"nginx-0"},"status":{"phase":"Running"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[]}`))
		case "/api/v1/namespaces/envoy-gateway-system/pods":
			if envoyRunning {
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"eg-0"},"status":{"phase":"Running"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[]}`))
		default:
			if strings.HasSuffix(r.URL.Path, "/deployments") {
				_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DeploymentList","items":[]}`))
				return
			}
			if strings.HasSuffix(r.URL.Path, "/pods") {
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[]}`))
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockK8s.Close)

	kcPath := filepath.Join(t.TempDir(), "kubeconfig")
	kc := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: %s
  name: mock
contexts:
- context:
    cluster: mock
    user: mock
  name: mock
current-context: mock
users:
- name: mock
  user:
    token: test
`, mockK8s.URL)
	if err := os.WriteFile(kcPath, []byte(kc), 0600); err != nil {
		t.Fatal(err)
	}
	return kcPath
}

func TestHandlersEndToEndWithMockCluster(t *testing.T) {
	kc := setupMockKubeServer(t, true, true, false)
	srv := NewServer(kc, "", 8080)

	// /api/scan
	w := httptest.NewRecorder()
	srv.handleScan(w, httptest.NewRequest("POST", "/api/scan", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("handleScan status = %d, body = %s", w.Code, w.Body.String())
	}

	// /api/analyze populates hosts
	w = httptest.NewRecorder()
	srv.handleAnalyze(w, httptest.NewRequest("POST", "/api/analyze", strings.NewReader(`{"target":"gateway-api"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("handleAnalyze status = %d, body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"hosts":["app.example.com"]`) {
		t.Errorf("expected hosts in analyze response, got: %s", w.Body.String())
	}

	// /api/migrate
	w = httptest.NewRecorder()
	srv.handleMigrate(w, httptest.NewRequest("POST", "/api/migrate", strings.NewReader(`{"target":"traefik"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("handleMigrate status = %d, body = %s", w.Code, w.Body.String())
	}

	// /api/download
	w = httptest.NewRecorder()
	srv.handleDownload(w, httptest.NewRequest("GET", "/api/download?target=gateway-api", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("handleDownload status = %d", w.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil || len(zr.File) == 0 {
		t.Fatalf("expected valid non-empty zip, err=%v", err)
	}

	// /api/validate (migrating phase: both nginx & envoy running)
	w = httptest.NewRecorder()
	srv.handleValidate(w, httptest.NewRequest("POST", "/api/validate", strings.NewReader(`{"target":"gateway-api"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("handleValidate status = %d", w.Code)
	}
	var valRes ValidationResult
	if err := json.Unmarshal(w.Body.Bytes(), &valRes); err != nil {
		t.Fatal(err)
	}
	if valRes.Phase != "migrating" || !valRes.NginxRunning || !valRes.TargetRunning {
		t.Errorf("unexpected validation result: %+v", valRes)
	}

	// /api/apply non-manifest category returns [] (not null) for applied
	w = httptest.NewRecorder()
	srv.handleApply(w, httptest.NewRequest("POST", "/api/apply", strings.NewReader(`{"target":"traefik","category":"install","dryRun":true}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("handleApply status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), `"applied":null`) {
		t.Errorf("expected non-null applied array, got: %s", w.Body.String())
	}
}

func TestHandleAnalyzeEmptyClusterReturnsEmptyArray(t *testing.T) {
	kc := setupMockKubeServer(t, false, false, true)
	srv := NewServer(kc, "", 8080)

	w := httptest.NewRecorder()
	srv.handleAnalyze(w, httptest.NewRequest("POST", "/api/analyze", strings.NewReader(`{"target":"traefik"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"ingressReports":null`) {
		t.Errorf("ingressReports must encode as [] not null: %s", w.Body.String())
	}
}
