package scanner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanManifests_DirWithMultiDocAndFilters(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "apps")
	if err := os.MkdirAll(nested, 0755); err != nil {
		t.Fatal(err)
	}

	ctrlYAML := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: ingress-nginx-controller
  namespace: ingress-nginx
  labels:
    app.kubernetes.io/name: ingress-nginx
spec:
  template:
    spec:
      containers:
        - name: controller
          image: registry.k8s.io/ingress-nginx/controller:v1.11.0
          args:
            - --configmap=$(POD_NAMESPACE)/nginx-global
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: nginx-global
  namespace: ingress-nginx
data:
  proxy-body-size: 32m
  use-forwarded-headers: "true"
---
apiVersion: networking.k8s.io/v1
kind: IngressClass
metadata:
  name: nginx
  annotations:
    ingressclass.kubernetes.io/is-default-class: "true"
`
	if err := os.WriteFile(filepath.Join(dir, "controller.yaml"), []byte(ctrlYAML), 0644); err != nil {
		t.Fatal(err)
	}

	appsYAML := `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: prod-web
  namespace: prod
  annotations:
    nginx.ingress.kubernetes.io/ssl-redirect: "true"
spec:
  ingressClassName: nginx
  rules:
    - host: web.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: web
                port:
                  number: 80
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: default-ns-app
spec:
  rules:
    - host: default.example.com
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: internal-alb
  namespace: prod
spec:
  ingressClassName: alb
  rules:
    - host: internal.example.com
---
apiVersion: v1
kind: Service
metadata:
  name: ignored-svc
  namespace: prod
`
	if err := os.WriteFile(filepath.Join(nested, "ingresses.yml"), []byte(appsYAML), 0644); err != nil {
		t.Fatal(err)
	}

	res, err := ScanManifests([]string{dir}, nil, ScanOptions{
		Namespace:    "prod",
		IngressClass: "nginx",
	})
	if err != nil {
		t.Fatalf("ScanManifests failed: %v", err)
	}

	if res.Controller.Type != "nginx" || res.Controller.Version != "v1.11.0" {
		t.Errorf("unexpected offline controller detection: %+v", res.Controller)
	}
	if res.GlobalConfigMap == nil || res.GlobalConfigMap.Name != "nginx-global" || res.GlobalConfigMap.Data["proxy-body-size"] != "32m" {
		t.Errorf("expected offline GlobalConfigMap captured, got %+v", res.GlobalConfigMap)
	}
	if len(res.Ingresses) != 1 || res.Ingresses[0].Name != "prod-web" {
		t.Fatalf("expected only prod/prod-web matching filters, got %+v", res.Ingresses)
	}

	// Verify unfiltered default namespace inference
	allRes, err := ScanManifests([]string{dir}, nil, ScanOptions{IngressClass: "nginx"})
	if err != nil {
		t.Fatalf("ScanManifests unfiltered failed: %v", err)
	}
	if len(allRes.Ingresses) != 2 {
		t.Fatalf("expected 2 nginx ingresses (explicit + default-class), got %d", len(allRes.Ingresses))
	}
	sawDefault := false
	for _, ing := range allRes.Ingresses {
		if ing.Name == "default-ns-app" && ing.Namespace == "default" {
			sawDefault = true
		}
	}
	if !sawDefault {
		t.Errorf("expected omitted metadata.namespace to default to 'default', got %+v", allRes.Ingresses)
	}
}

func TestScanManifests_StdinAndListKind(t *testing.T) {
	helmStream := `apiVersion: v1
kind: List
items:
  - apiVersion: networking.k8s.io/v1
    kind: Ingress
    metadata:
      name: piped-app
      namespace: staging
      annotations:
        nginx.ingress.kubernetes.io/limit-rps: "20"
    spec:
      rules:
        - host: staging.example.com
          http:
            paths:
              - path: /
                pathType: Prefix
                backend:
                  service:
                    name: api
                    port:
                      number: 8080
`
	res, err := ScanManifests([]string{"-"}, strings.NewReader(helmStream), ScanOptions{})
	if err != nil {
		t.Fatalf("ScanManifests stdin failed: %v", err)
	}
	if res.Controller.Type != "offline" {
		t.Errorf("expected offline controller type fallback, got %+v", res.Controller)
	}
	if len(res.Ingresses) != 1 || res.Ingresses[0].Name != "piped-app" || res.Ingresses[0].NginxAnnotations["limit-rps"] != "20" {
		t.Fatalf("unexpected piped ingress: %+v", res.Ingresses)
	}
}
