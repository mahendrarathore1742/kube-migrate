package scanner

import (
	"os"
	"path/filepath"
	"testing"
)

func chdirTemp(t *testing.T) string {
	t.Helper()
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
	return dir
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		target  string
		wantErr bool
	}{
		{"empty", "", false},
		{"traefik", "traefik", false},
		{"gateway-api", "gateway-api", false},
		{"invalid", "nginx", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{Target: tt.target}
			err := cfg.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfig_MissingFile(t *testing.T) {
	chdirTemp(t)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("expected nil error for missing config file, got %v", err)
	}
	if cfg.Target != "" || cfg.OutputDir != "" || cfg.Namespace != "" {
		t.Errorf("expected zero config, got %+v", cfg)
	}
}

func TestLoadConfig_ValidFile(t *testing.T) {
	dir := chdirTemp(t)
	content := `target: traefik
outputDir: ./custom-out
namespace: production
ingressClass: nginx-external
controllerNamespace: edge-ingress
ignoreAnnotations:
  - "custom.io/"
`
	if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Target != "traefik" || cfg.OutputDir != "./custom-out" || cfg.Namespace != "production" ||
		cfg.IngressClass != "nginx-external" || cfg.ControllerNamespace != "edge-ingress" {
		t.Errorf("unexpected parsed config: %+v", cfg)
	}
	if len(cfg.IgnoreAnnotations) != 1 || cfg.IgnoreAnnotations[0] != "custom.io/" {
		t.Errorf("unexpected ignoreAnnotations: %+v", cfg.IgnoreAnnotations)
	}
}

func TestLoadConfig_InvalidTarget(t *testing.T) {
	dir := chdirTemp(t)
	if err := os.WriteFile(filepath.Join(dir, configFileName), []byte("target: bad-target\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error for invalid target in .kube-migrate.yaml")
	}
}

func TestLoadConfig_MalformedYAML(t *testing.T) {
	dir := chdirTemp(t)
	if err := os.WriteFile(filepath.Join(dir, configFileName), []byte("target: [\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error for malformed YAML in .kube-migrate.yaml")
	}
}
