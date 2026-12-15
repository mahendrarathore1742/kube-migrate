package generator

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestIsKubernetesManifest(t *testing.T) {
	if IsKubernetesManifest("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: []\n") {
		t.Error("Kustomization manifests must return false so kubectl apply -f skips them")
	}
	if !IsKubernetesManifest("apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata:\n  name: main\n") {
		t.Error("expected Gateway manifest to be recognized as a Kubernetes manifest")
	}
}

func TestBuildKustomizeFiles_GatewayAPIAndOrdering(t *testing.T) {
	files := []GeneratedFile{
		{RelPath: "01-install-gateway-api-crds/install.sh", Content: "#!/bin/bash\n"},
		{RelPath: "02-install-envoy-gateway/values.yaml", Content: "config:\n  envoyGateway: {}\n"},
		{RelPath: "03-gateway/gateway.yaml", Content: "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\n"},
		{RelPath: "03-gateway/gatewayclass.yaml", Content: "apiVersion: gateway.networking.k8s.io/v1\nkind: GatewayClass\n"},
		{RelPath: "03-gateway/reference-grant-prod.yaml", Content: "apiVersion: gateway.networking.k8s.io/v1beta1\nkind: ReferenceGrant\n"},
		{RelPath: "03-gateway/cert-prod-tls.yaml", Content: "apiVersion: cert-manager.io/v1\nkind: Certificate\n"},
		{RelPath: "04-httproutes/prod-web.yaml", Content: "apiVersion: gateway.networking.k8s.io/v1\nkind: HTTPRoute\n"},
		{RelPath: "05-policies/prod-web-security.yaml", Content: "apiVersion: gateway.envoyproxy.io/v1alpha1\nkind: SecurityPolicy\n"},
	}

	kFiles := BuildKustomizeFiles(files)
	if len(kFiles) != 4 {
		t.Fatalf("expected 4 kustomization files (3 subdirs + root), got %d: %+v", len(kFiles), kFiles)
	}

	byPath := make(map[string]string, len(kFiles))
	for _, f := range kFiles {
		var parsed interface{}
		if err := yaml.Unmarshal([]byte(f.Content), &parsed); err != nil {
			t.Errorf("invalid YAML in %s: %v\n%s", f.RelPath, err, f.Content)
		}
		byPath[f.RelPath] = f.Content
	}

	root := byPath["kustomization.yaml"]
	gwIdx := strings.Index(root, "03-gateway")
	routeIdx := strings.Index(root, "04-httproutes")
	polIdx := strings.Index(root, "05-policies")
	if gwIdx < 0 || routeIdx < 0 || polIdx < 0 || gwIdx >= routeIdx || routeIdx >= polIdx {
		t.Errorf("expected root kustomization ordered gateway -> httproutes -> policies:\n%s", root)
	}
	if strings.Contains(root, "02-install-envoy-gateway") || strings.Contains(root, "install.sh") {
		t.Errorf("root kustomization must exclude non-K8s Helm values and scripts:\n%s", root)
	}

	gwKust := byPath["03-gateway/kustomization.yaml"]
	gcPos := strings.Index(gwKust, "gatewayclass.yaml")
	gPos := strings.Index(gwKust, "gateway.yaml")
	rgPos := strings.Index(gwKust, "reference-grant-prod.yaml")
	certPos := strings.Index(gwKust, "cert-prod-tls.yaml")
	if gcPos >= gPos || gPos >= rgPos || rgPos >= certPos {
		t.Errorf("expected 03-gateway/kustomization.yaml ordered gatewayclass -> gateway -> reference-grant -> cert:\n%s", gwKust)
	}
}

func TestBuildKustomizeFiles_EmptyReturnsNil(t *testing.T) {
	files := []GeneratedFile{
		{RelPath: "01-install-traefik/values.yaml", Content: "log:\n  level: INFO\n"},
		{RelPath: "04-verify.sh", Content: "#!/bin/bash\n"},
	}
	if got := BuildKustomizeFiles(files); len(got) != 0 {
		t.Errorf("expected nil for files with no Kubernetes manifests, got %+v", got)
	}
}
