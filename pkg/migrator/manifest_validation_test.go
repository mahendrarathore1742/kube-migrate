package migrator_test

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/kube-migrate/kube-migrate/pkg/analyzer"
	"github.com/kube-migrate/kube-migrate/pkg/generator"
	"github.com/kube-migrate/kube-migrate/pkg/migrator/gatewayapi"
	"github.com/kube-migrate/kube-migrate/pkg/migrator/traefik"
	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

var rfc1123SubdomainRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

func decodeGeneratedYAMLDocs(t *testing.T, relPath, content string) []unstructured.Unstructured {
	t.Helper()
	dec := k8syaml.NewYAMLOrJSONDecoder(strings.NewReader(content), 4096)
	var docs []unstructured.Unstructured
	for {
		var raw map[string]interface{}
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s: invalid YAML document: %v\n%s", relPath, err, content)
		}
		if len(raw) == 0 {
			continue
		}
		docs = append(docs, unstructured.Unstructured{Object: raw})
	}
	return docs
}

func validateRFC1123Name(t *testing.T, relPath, kind, name string) {
	t.Helper()
	if name == "" || len(name) > 253 || !rfc1123SubdomainRe.MatchString(name) {
		t.Errorf("%s (%s): invalid Kubernetes metadata.name %q", relPath, kind, name)
	}
}

func validateGeneratedBundle(t *testing.T, target string, files []generator.GeneratedFile) {
	t.Helper()

	fileSet := make(map[string]bool, len(files))
	for _, f := range files {
		fileSet[path.Clean(f.RelPath)] = true
	}

	gateways := make(map[string]bool)
	httpRoutes := make(map[string]bool)
	middlewares := make(map[string]bool)
	transports := make(map[string]bool)
	var decoded []struct {
		relPath string
		obj     unstructured.Unstructured
	}

	for _, f := range files {
		if strings.HasSuffix(f.RelPath, ".sh") {
			if _, err := exec.LookPath("bash"); err == nil {
				cmd := exec.Command("bash", "-n")
				cmd.Stdin = strings.NewReader(f.Content)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("[%s] %s failed bash -n syntax check: %v\n%s", target, f.RelPath, err, string(out))
				}
			}
			continue
		}

		if (!strings.HasSuffix(f.RelPath, ".yaml") && !strings.HasSuffix(f.RelPath, ".yml")) ||
			strings.HasSuffix(f.RelPath, "values.yaml") {
			continue
		}

		docs := decodeGeneratedYAMLDocs(t, f.RelPath, f.Content)
		if len(docs) == 0 {
			t.Errorf("[%s] %s decoded zero Kubernetes YAML documents", target, f.RelPath)
			continue
		}

		for _, obj := range docs {
			apiVersion := obj.GetAPIVersion()
			kind := obj.GetKind()
			if apiVersion == "" || kind == "" {
				t.Errorf("[%s] %s missing apiVersion (%q) or kind (%q)", target, f.RelPath, apiVersion, kind)
				continue
			}

			decoded = append(decoded, struct {
				relPath string
				obj     unstructured.Unstructured
			}{relPath: f.RelPath, obj: obj})

			if kind == "Kustomization" {
				if apiVersion != "kustomize.config.k8s.io/v1beta1" {
					t.Errorf("[%s] %s unexpected Kustomization apiVersion %q", target, f.RelPath, apiVersion)
				}
				resources, found, _ := unstructured.NestedStringSlice(obj.Object, "resources")
				if !found || len(resources) == 0 {
					t.Errorf("[%s] %s Kustomization has no resources", target, f.RelPath)
				}
				dir := path.Dir(path.Clean(f.RelPath))
				for _, res := range resources {
					joined := path.Clean(path.Join(dir, res))
					subKust := path.Join(joined, "kustomization.yaml")
					if !fileSet[joined] && !fileSet[subKust] {
						t.Errorf("[%s] %s references missing Kustomize resource %q (resolved %q)", target, f.RelPath, res, joined)
					}
				}
				continue
			}

			name := obj.GetName()
			ns := obj.GetNamespace()
			validateRFC1123Name(t, f.RelPath, kind, name)

			key := ns + "/" + name
			switch kind {
			case "GatewayClass":
				if ctrl, ok, _ := unstructured.NestedString(obj.Object, "spec", "controllerName"); !ok || ctrl == "" {
					t.Errorf("[%s] %s GatewayClass %s missing spec.controllerName", target, f.RelPath, name)
				}
			case "Gateway":
				gateways[key] = true
				gateways["/"+name] = true
				if cls, ok, _ := unstructured.NestedString(obj.Object, "spec", "gatewayClassName"); !ok || cls == "" {
					t.Errorf("[%s] %s Gateway %s missing spec.gatewayClassName", target, f.RelPath, name)
				}
				if listeners, ok, _ := unstructured.NestedSlice(obj.Object, "spec", "listeners"); !ok || len(listeners) == 0 {
					t.Errorf("[%s] %s Gateway %s missing spec.listeners", target, f.RelPath, name)
				}
			case "HTTPRoute":
				httpRoutes[key] = true
				if refs, ok, _ := unstructured.NestedSlice(obj.Object, "spec", "parentRefs"); !ok || len(refs) == 0 {
					t.Errorf("[%s] %s HTTPRoute %s missing spec.parentRefs", target, f.RelPath, name)
				}
				if rules, ok, _ := unstructured.NestedSlice(obj.Object, "spec", "rules"); !ok || len(rules) == 0 {
					t.Errorf("[%s] %s HTTPRoute %s missing spec.rules", target, f.RelPath, name)
				}
			case "SecurityPolicy", "BackendTrafficPolicy":
				if apiVersion != "gateway.envoyproxy.io/v1alpha1" {
					t.Errorf("[%s] %s %s unexpected apiVersion %q", target, f.RelPath, kind, apiVersion)
				}
				refs, ok, _ := unstructured.NestedSlice(obj.Object, "spec", "targetRefs")
				refSingle, okSingle, _ := unstructured.NestedMap(obj.Object, "spec", "targetRef")
				if (!ok || len(refs) == 0) && (!okSingle || len(refSingle) == 0) {
					t.Errorf("[%s] %s %s %s missing spec.targetRefs/targetRef", target, f.RelPath, kind, name)
				}
			case "BackendTLSPolicy":
				if refs, ok, _ := unstructured.NestedSlice(obj.Object, "spec", "targetRefs"); !ok || len(refs) == 0 {
					t.Errorf("[%s] %s BackendTLSPolicy %s missing spec.targetRefs", target, f.RelPath, name)
				}
				if val, ok, _ := unstructured.NestedMap(obj.Object, "spec", "validation"); !ok || len(val) == 0 {
					t.Errorf("[%s] %s BackendTLSPolicy %s missing spec.validation", target, f.RelPath, name)
				}
			case "Middleware":
				if apiVersion != "traefik.io/v1alpha1" {
					t.Errorf("[%s] %s Middleware unexpected apiVersion %q", target, f.RelPath, apiVersion)
				}
				middlewares[key] = true
				if spec, ok, _ := unstructured.NestedMap(obj.Object, "spec"); !ok || len(spec) == 0 {
					t.Errorf("[%s] %s Middleware %s has empty spec", target, f.RelPath, name)
				}
			case "ServersTransport":
				if apiVersion != "traefik.io/v1alpha1" {
					t.Errorf("[%s] %s ServersTransport unexpected apiVersion %q", target, f.RelPath, apiVersion)
				}
				transports[key] = true
				if spec, ok, _ := unstructured.NestedMap(obj.Object, "spec"); !ok || len(spec) == 0 {
					t.Errorf("[%s] %s ServersTransport %s has empty spec", target, f.RelPath, name)
				}
			case "IngressRoute":
				if apiVersion != "traefik.io/v1alpha1" {
					t.Errorf("[%s] %s IngressRoute unexpected apiVersion %q", target, f.RelPath, apiVersion)
				}
				if routes, ok, _ := unstructured.NestedSlice(obj.Object, "spec", "routes"); !ok || len(routes) == 0 {
					t.Errorf("[%s] %s IngressRoute %s missing spec.routes", target, f.RelPath, name)
				}
			case "Certificate":
				if apiVersion != "cert-manager.io/v1" {
					t.Errorf("[%s] %s Certificate unexpected apiVersion %q", target, f.RelPath, apiVersion)
				}
				if sec, ok, _ := unstructured.NestedString(obj.Object, "spec", "secretName"); !ok || sec == "" {
					t.Errorf("[%s] %s Certificate %s missing spec.secretName", target, f.RelPath, name)
				}
			case "Ingress":
				if apiVersion != "networking.k8s.io/v1" {
					t.Errorf("[%s] %s Ingress unexpected apiVersion %q", target, f.RelPath, apiVersion)
				}
			}
		}
	}

	// Cross-reference validation across emitted resources
	for _, entry := range decoded {
		obj := entry.obj
		ns := obj.GetNamespace()
		switch obj.GetKind() {
		case "HTTPRoute":
			parentRefs, _, _ := unstructured.NestedSlice(obj.Object, "spec", "parentRefs")
			for _, pr := range parentRefs {
				prMap, _ := pr.(map[string]interface{})
				pName, _ := prMap["name"].(string)
				pNS, _ := prMap["namespace"].(string)
				if pNS == "" {
					pNS = ns
				}
				if !gateways[pNS+"/"+pName] && !gateways["/"+pName] {
					t.Errorf("[%s] %s HTTPRoute %s references missing Gateway %s/%s", target, entry.relPath, obj.GetName(), pNS, pName)
				}
			}
		case "SecurityPolicy", "BackendTrafficPolicy":
			refs, _, _ := unstructured.NestedSlice(obj.Object, "spec", "targetRefs")
			for _, tr := range refs {
				trMap, _ := tr.(map[string]interface{})
				tKind, _ := trMap["kind"].(string)
				tName, _ := trMap["name"].(string)
				if tKind == "HTTPRoute" && !httpRoutes[ns+"/"+tName] {
					t.Errorf("[%s] %s %s references missing HTTPRoute %s/%s", target, entry.relPath, obj.GetName(), ns, tName)
				}
				if tKind == "Gateway" && !gateways[ns+"/"+tName] && !gateways["/"+tName] {
					t.Errorf("[%s] %s %s references missing Gateway %s/%s", target, entry.relPath, obj.GetName(), ns, tName)
				}
			}
		case "IngressRoute":
			routes, _, _ := unstructured.NestedSlice(obj.Object, "spec", "routes")
			for _, r := range routes {
				rMap, _ := r.(map[string]interface{})
				mws, _, _ := unstructured.NestedSlice(rMap, "middlewares")
				for _, mw := range mws {
					mwMap, _ := mw.(map[string]interface{})
					mName, _ := mwMap["name"].(string)
					mNS, _ := mwMap["namespace"].(string)
					if mNS == "" {
						mNS = ns
					}
					if !middlewares[mNS+"/"+mName] {
						t.Errorf("[%s] %s IngressRoute %s references missing Middleware %s/%s", target, entry.relPath, obj.GetName(), mNS, mName)
					}
				}
				svcs, _, _ := unstructured.NestedSlice(rMap, "services")
				for _, s := range svcs {
					sMap, _ := s.(map[string]interface{})
					if stName, ok := sMap["serversTransport"].(string); ok && stName != "" {
						if !transports[ns+"/"+stName] {
							t.Errorf("[%s] %s IngressRoute %s references missing ServersTransport %s/%s", target, entry.relPath, obj.GetName(), ns, stName)
						}
					}
				}
			}
		case "Ingress":
			if target != "traefik" {
				continue
			}
			ann := obj.GetAnnotations()
			if refs := ann["traefik.ingress.kubernetes.io/router.middlewares"]; refs != "" {
				for _, ref := range strings.Split(refs, ",") {
					trimmed := strings.TrimSpace(strings.TrimSuffix(ref, "@kubernetescrd"))
					expectedPrefix := ns + "-"
					if !strings.HasPrefix(trimmed, expectedPrefix) {
						t.Errorf("[%s] %s Ingress %s middleware ref %q missing namespace prefix %q", target, entry.relPath, obj.GetName(), ref, expectedPrefix)
						continue
					}
					mwName := strings.TrimPrefix(trimmed, expectedPrefix)
					if !middlewares[ns+"/"+mwName] {
						t.Errorf("[%s] %s Ingress %s references missing Middleware %s/%s", target, entry.relPath, obj.GetName(), ns, mwName)
					}
				}
			}
			// Ensure annotation key doesn't retain broken YAML comments as raw string values
			if strings.Contains(ann["traefik.ingress.kubernetes.io/router.middlewares"], " ") {
				t.Errorf("[%s] %s Ingress %s has unexpected whitespace in router.middlewares annotation %q", target, entry.relPath, obj.GetName(), ann["traefik.ingress.kubernetes.io/router.middlewares"])
			}
		}
	}
}

func TestExamplesManifestsValidAndCrossReferenced(t *testing.T) {
	corpora := []struct {
		name       string
		path       string
		minIngress int
	}{
		{name: "examples", path: "../../examples", minIngress: 11},
		{name: "test-cluster", path: "../../test-cluster", minIngress: 1},
	}

	for _, corpus := range corpora {
		t.Run(corpus.name, func(t *testing.T) {
			scanRes, err := scanner.ScanManifests([]string{corpus.path}, nil, scanner.ScanOptions{})
			if err != nil {
				t.Fatalf("failed scanning %s directory: %v", corpus.name, err)
			}
			if len(scanRes.Ingresses) < corpus.minIngress {
				t.Fatalf("expected at least %d ingresses in %s, got %d", corpus.minIngress, corpus.name, len(scanRes.Ingresses))
			}

			// Gateway API full + Kustomize validation
			gwReport := analyzer.NewAnalyzer("gateway-api").Analyze(scanRes)
			gwFiles, err := gatewayapi.NewMigrator().Migrate(scanRes, gwReport)
			if err != nil {
				t.Fatalf("gateway-api migration failed: %v", err)
			}
			gwFiles = append(gwFiles, generator.BuildKustomizeFiles(gwFiles)...)
			validateGeneratedBundle(t, corpus.name+"/gateway-api", gwFiles)

			// Traefik full + Kustomize validation
			trReport := analyzer.NewAnalyzer("traefik").Analyze(scanRes)
			trFiles, err := traefik.NewMigrator().Migrate(scanRes, trReport)
			if err != nil {
				t.Fatalf("traefik migration failed: %v", err)
			}
			trFiles = append(trFiles, generator.BuildKustomizeFiles(trFiles)...)
			validateGeneratedBundle(t, corpus.name+"/traefik", trFiles)

			// Ensure root kustomization manifests are well-formed for both targets
			for _, pair := range []struct {
				target string
				files  []generator.GeneratedFile
			}{
				{"gateway-api", gwFiles},
				{"traefik", trFiles},
			} {
				var foundRoot bool
				for _, f := range pair.files {
					if f.RelPath == "kustomization.yaml" && bytes.Contains([]byte(f.Content), []byte("kind: Kustomization")) {
						foundRoot = true
					}
				}
				if !foundRoot {
					t.Errorf("[%s/%s] expected root kustomization.yaml in bundle", corpus.name, pair.target)
				}
			}
		})
	}
}
