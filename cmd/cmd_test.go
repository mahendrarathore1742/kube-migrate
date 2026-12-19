package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kube-migrate/kube-migrate/pkg/validator"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func resetCmdState(t *testing.T) {
	t.Helper()
	kubeconfig = ""
	kubecontext = ""
	namespace = ""
	ingressClass = ""
	controllerNamespace = ""
	fromDir = ""
	manifestFiles = nil
	outputFormat = "table"
	analyzeTarget = ""
	migrateTarget = ""
	migrateOutputDir = "./migration"
	migrateKustomize = false
	rootCmd.SetIn(nil)
	validateTarget = ""
	validateCompare = false
	validateOldIP = ""
	validateNewIP = ""
	validateInsecure = false
	validateStrict = false
	validateTimeout = 5 * time.Second
	for _, c := range []*cobra.Command{rootCmd, scanCmd, analyzeCmd, migrateCmd, validateCmd, uiCmd} {
		c.Flags().VisitAll(func(f *pflag.Flag) {
			f.Changed = false
		})
	}
}

func setupMockClusterAndCwd(t *testing.T, cfgYAML string) (string, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/networking.k8s.io/v1/ingresses":
			_, _ = w.Write([]byte(`{"apiVersion":"networking.k8s.io/v1","kind":"IngressList","items":[{"metadata":{"name":"app-all","namespace":"default"},"spec":{"rules":[{"host":"all.example.com"}]}}]}`))
		case "/apis/networking.k8s.io/v1/namespaces/prod/ingresses":
			_, _ = w.Write([]byte(`{"apiVersion":"networking.k8s.io/v1","kind":"IngressList","items":[{"metadata":{"name":"app-prod","namespace":"prod","annotations":{"nginx.ingress.kubernetes.io/ssl-redirect":"true"}},"spec":{"rules":[{"host":"prod.example.com","http":{"paths":[{"path":"/","pathType":"Prefix","backend":{"service":{"name":"svc","port":{"number":80}}}}]}}]}}]}`))
		default:
			if strings.HasSuffix(r.URL.Path, "/deployments") {
				_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"DeploymentList","items":[]}`))
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(orig)
	})

	if cfgYAML != "" {
		if err := os.WriteFile(filepath.Join(dir, ".kube-migrate.yaml"), []byte(cfgYAML), 0644); err != nil {
			t.Fatal(err)
		}
	}

	kcPath := filepath.Join(dir, "kubeconfig")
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
`, srv.URL)
	if err := os.WriteFile(kcPath, []byte(kc), 0600); err != nil {
		t.Fatal(err)
	}
	return dir, kcPath
}

func TestConfigFileProvidesDefaultsToAnalyzeAndMigrate(t *testing.T) {
	resetCmdState(t)
	dir, kc := setupMockClusterAndCwd(t, "target: traefik\noutputDir: ./custom-mig\nnamespace: prod\n")

	// analyze without --target uses .kube-migrate.yaml target & namespace
	rootCmd.SetArgs([]string{"--kubeconfig", kc, "analyze", "-o", "json"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("analyze failed: %v", err)
	}
	if analyzeTarget != "traefik" {
		t.Errorf("expected analyzeTarget 'traefik' from config, got %q", analyzeTarget)
	}
	if namespace != "prod" {
		t.Errorf("expected namespace 'prod' from config, got %q", namespace)
	}

	// migrate without --target or --output-dir uses config defaults
	resetCmdState(t)
	rootCmd.SetArgs([]string{"--kubeconfig", kc, "migrate"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("migrate failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "custom-mig", "00-migration-report.md")); err != nil {
		t.Errorf("expected report written to config outputDir ./custom-mig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "custom-mig", "03-ingresses", "prod-app-prod.yaml")); err != nil {
		t.Errorf("expected prod ingress generated via config namespace: %v", err)
	}
}

func TestCLIFlagsOverrideConfigFile(t *testing.T) {
	resetCmdState(t)
	dir, kc := setupMockClusterAndCwd(t, "target: traefik\noutputDir: ./from-config\nnamespace: prod\n")

	rootCmd.SetArgs([]string{"--kubeconfig", kc, "migrate", "--target", "gateway-api", "--output-dir", "./from-flag"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("migrate failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "from-flag", "03-gateway", "gateway.yaml")); err != nil {
		t.Errorf("expected gateway.yaml in CLI override dir ./from-flag: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "from-config")); !os.IsNotExist(err) {
		t.Errorf("expected ./from-config not to be created when --output-dir passed")
	}
}

func TestMissingTargetErrorsWithoutConfig(t *testing.T) {
	resetCmdState(t)
	_, kc := setupMockClusterAndCwd(t, "")

	rootCmd.SetArgs([]string{"--kubeconfig", kc, "analyze"})
	if err := rootCmd.Execute(); err == nil {
		t.Fatal("expected error when --target omitted and no .kube-migrate.yaml exists")
	}
}

func TestInvalidConfigFailsEarly(t *testing.T) {
	resetCmdState(t)
	_, kc := setupMockClusterAndCwd(t, "target: unsupported-ctrl\n")

	rootCmd.SetArgs([]string{"--kubeconfig", kc, "scan"})
	if err := rootCmd.Execute(); err == nil {
		t.Fatal("expected error for invalid target in .kube-migrate.yaml")
	}
}

func TestValidateCommandAndStrictMode(t *testing.T) {
	resetCmdState(t)
	_, kc := setupMockClusterAndCwd(t, "target: gateway-api\n")

	rootCmd.SetArgs([]string{"--kubeconfig", kc, "validate", "-o", "json"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("validate without --strict failed: %v", err)
	}
	if validateTarget != "gateway-api" {
		t.Errorf("expected validateTarget from config, got %q", validateTarget)
	}

	resetCmdState(t)
	rootCmd.SetArgs([]string{"--kubeconfig", kc, "validate", "--target", "traefik", "--strict"})
	if err := rootCmd.Execute(); err == nil {
		t.Fatal("expected validate --strict to fail when controllers are not running")
	}
}

func TestConfigFileIngressClassAndControllerNamespace(t *testing.T) {
	resetCmdState(t)
	_, kc := setupMockClusterAndCwd(t, "target: traefik\ningressClass: nginx\ncontrollerNamespace: custom-ctrl\n")

	rootCmd.SetArgs([]string{"--kubeconfig", kc, "scan"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("scan with config failed: %v", err)
	}
	if ingressClass != "nginx" || controllerNamespace != "custom-ctrl" {
		t.Errorf("expected ingressClass=nginx controllerNamespace=custom-ctrl, got %q %q", ingressClass, controllerNamespace)
	}
}

func TestOfflineFromDirAndStdinKustomizeMigrate(t *testing.T) {
	resetCmdState(t)
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(orig)
	})

	manifestDir := filepath.Join(dir, "manifests")
	if err := os.MkdirAll(manifestDir, 0755); err != nil {
		t.Fatal(err)
	}
	ingYAML := `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: offline-web
  namespace: shop
  annotations:
    nginx.ingress.kubernetes.io/ssl-redirect: "true"
spec:
  rules:
    - host: shop.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: web
                port:
                  number: 80
`
	if err := os.WriteFile(filepath.Join(manifestDir, "ing.yaml"), []byte(ingYAML), 0644); err != nil {
		t.Fatal(err)
	}

	// Scan and analyze offline without kubeconfig
	rootCmd.SetArgs([]string{"scan", "--from-dir", manifestDir, "-o", "json"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("offline scan failed: %v", err)
	}

	resetCmdState(t)
	rootCmd.SetArgs([]string{"analyze", "--from-dir", manifestDir, "--target", "traefik"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("offline analyze failed: %v", err)
	}

	// Migrate via stdin (-f -) with --kustomize
	resetCmdState(t)
	outDir := filepath.Join(dir, "out-kustomize")
	rootCmd.SetIn(strings.NewReader(ingYAML))
	rootCmd.SetArgs([]string{"migrate", "-f", "-", "--target", "gateway-api", "--output-dir", outDir, "--kustomize"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("offline stdin migrate failed: %v", err)
	}

	for _, rel := range []string{
		"00-migration-report.md",
		"04-httproutes/shop-offline-web.yaml",
		"04-httproutes/kustomization.yaml",
		"03-gateway/kustomization.yaml",
		"kustomization.yaml",
	} {
		if _, err := os.Stat(filepath.Join(outDir, rel)); err != nil {
			t.Errorf("expected generated file %s: %v", rel, err)
		}
	}
}

func TestGlobalConfigMapTableOutputsAndParityPrint(t *testing.T) {
	resetCmdState(t)
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	cmManifest := `apiVersion: v1
kind: ConfigMap
metadata:
  name: ingress-nginx-controller
  namespace: ingress-nginx
data:
  use-forwarded-headers: "true"
  proxy-real-ip-cidr: "10.0.0.0/8"
  http-snippet: "map $http_x $y { default 0; }"
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: cm-web
  namespace: default
  annotations:
    nginx.ingress.kubernetes.io/ssl-redirect: "true"
    nginx.ingress.kubernetes.io/whitelist-source-range: "10.0.0.0/8"
    nginx.ingress.kubernetes.io/lua-resty-waf: "active"
spec:
  rules:
    - host: cm.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: web
                port:
                  number: 80
`
	manifestFile := filepath.Join(dir, "bundle.yaml")
	if err := os.WriteFile(manifestFile, []byte(cmManifest), 0644); err != nil {
		t.Fatal(err)
	}

	// Table scan + analyze output exercising GlobalConfigMap table formatting
	rootCmd.SetArgs([]string{"scan", "-f", manifestFile})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("table scan failed: %v", err)
	}

	resetCmdState(t)
	rootCmd.SetArgs([]string{"analyze", "-f", manifestFile, "--target", "gateway-api"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("table analyze failed: %v", err)
	}

	// Exercise printValidationResult with parity probes and next steps
	if icon := statusIcon("pass"); icon != "✅" {
		t.Errorf("statusIcon(pass) = %q", icon)
	}
	if icon := statusIcon("fail"); icon != "❌" {
		t.Errorf("statusIcon(fail) = %q", icon)
	}
	if icon := statusIcon("skip"); icon != "⏭️" {
		t.Errorf("statusIcon(skip) = %q", icon)
	}

	err = printValidationResult(&validator.ValidationResult{
		Target:        "gateway-api",
		Phase:         "migrating",
		NginxRunning:  true,
		NginxAddress:  "1.2.3.4",
		TargetRunning: true,
		TargetAddress: "5.6.7.8",
		Checks: []validator.Check{
			{Name: "NGINX Controller", Status: "pass", Detail: "Running"},
			{Name: "HTTP Parity", Status: "fail", Detail: "Mismatch on /api"},
		},
		ParityResults: []validator.ParityResult{
			{Scheme: "https", Host: "cm.example.com", Path: "/", OldStatus: 200, NewStatus: 200, Status: "pass", Detail: "Matched HTTP 200"},
		},
		NextSteps: []string{"Investigate /api mismatch", "Cut over DNS"},
	})
	if err != nil {
		t.Fatalf("printValidationResult failed: %v", err)
	}
}
