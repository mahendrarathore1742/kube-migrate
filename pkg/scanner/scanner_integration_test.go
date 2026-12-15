package scanner

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestScanWithFakeClientset(t *testing.T) {
	// Create fake deployments
	deployments := []appsv1.Deployment{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ingress-nginx-controller",
				Namespace: "ingress-nginx",
				Labels: map[string]string{
					"app.kubernetes.io/name": "ingress-nginx",
				},
			},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "controller", Image: "ingress-nginx/controller:v1.9.4"},
						},
					},
				},
			},
		},
	}

	// Create fake ingresses
	ingresses := []networkingv1.Ingress{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "my-app",
				Namespace: "default",
				Annotations: map[string]string{
					"nginx.ingress.kubernetes.io/ssl-redirect": "true",
					"nginx.ingress.kubernetes.io/limit-rps":    "10",
				},
			},
			Spec: networkingv1.IngressSpec{
				IngressClassName: strPtr("nginx"),
				Rules: []networkingv1.IngressRule{
					{
						Host: "myapp.example.com",
						IngressRuleValue: networkingv1.IngressRuleValue{
							HTTP: &networkingv1.HTTPIngressRuleValue{
								Paths: []networkingv1.HTTPIngressPath{
									{
										Path:     "/",
										PathType: pathTypePtr(networkingv1.PathTypePrefix),
										Backend: networkingv1.IngressBackend{
											Service: &networkingv1.IngressServiceBackend{
												Name: "my-app-svc",
												Port: networkingv1.ServiceBackendPort{
													Number: 80,
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	// Create fake clientset
	clientset := fake.NewSimpleClientset()

	// Add deployments
	for i := range deployments {
		_, err := clientset.AppsV1().Deployments(deployments[i].Namespace).Create(
			context.Background(), &deployments[i], metav1.CreateOptions{},
		)
		if err != nil {
			t.Fatalf("failed to create deployment: %v", err)
		}
	}

	// Add ingresses
	for i := range ingresses {
		_, err := clientset.NetworkingV1().Ingresses(ingresses[i].Namespace).Create(
			context.Background(), &ingresses[i], metav1.CreateOptions{},
		)
		if err != nil {
			t.Fatalf("failed to create ingress: %v", err)
		}
	}

	// Create scanner with fake clientset
	scanner := newScannerForTest(clientset)

	// Test scan
	result, err := scanner.Scan("")
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}

	// Verify controller detection
	if result.Controller.Type == "unknown" {
		t.Error("expected controller to be detected, got 'unknown'")
	}

	// Verify ingresses
	if len(result.Ingresses) != 1 {
		t.Fatalf("expected 1 ingress, got %d", len(result.Ingresses))
	}

	ing := result.Ingresses[0]
	if ing.Name != "my-app" {
		t.Errorf("expected ingress name 'my-app', got %q", ing.Name)
	}
	if ing.Namespace != "default" {
		t.Errorf("expected namespace 'default', got %q", ing.Namespace)
	}
	if len(ing.NginxAnnotations) != 2 {
		t.Errorf("expected 2 nginx annotations, got %d", len(ing.NginxAnnotations))
	}
	if ing.Complexity != "moderate" {
		t.Errorf("expected complexity 'moderate', got %q", ing.Complexity)
	}
}

func TestScanNamespaceFilter(t *testing.T) {
	clientset := fake.NewSimpleClientset()

	// Add ingress in default namespace
	ingress1 := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-1",
			Namespace: "default",
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{
				{Host: "app1.example.com"},
			},
		},
	}
	if _, err := clientset.NetworkingV1().Ingresses("default").Create(context.Background(), ingress1, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to create ingress: %v", err)
	}

	// Add ingress in production namespace
	ingress2 := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-2",
			Namespace: "production",
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{
				{Host: "app2.example.com"},
			},
		},
	}
	if _, err := clientset.NetworkingV1().Ingresses("production").Create(context.Background(), ingress2, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to create ingress: %v", err)
	}

	scanner := newScannerForTest(clientset)

	// Scan only default namespace
	result, err := scanner.Scan("default")
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}

	if len(result.Ingresses) != 1 {
		t.Fatalf("expected 1 ingress in default namespace, got %d", len(result.Ingresses))
	}
	if result.Ingresses[0].Name != "app-1" {
		t.Errorf("expected ingress 'app-1', got %q", result.Ingresses[0].Name)
	}
}

func TestConvertIngressExtractsHosts(t *testing.T) {
	ingress := networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "multi-host",
			Namespace: "default",
			Annotations: map[string]string{
				"nginx.ingress.kubernetes.io/ssl-redirect": "true",
				"custom-annotation":                        "value",
			},
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{
				{Host: "host1.example.com"},
				{Host: "host2.example.com"},
				{Host: "host3.example.com"},
			},
		},
	}

	info := convertIngress(ingress, nil)

	if len(info.Hosts) != 3 {
		t.Errorf("expected 3 hosts, got %d", len(info.Hosts))
	}

	// Check nginx annotations extracted correctly
	if len(info.NginxAnnotations) != 1 {
		t.Errorf("expected 1 nginx annotation, got %d", len(info.NginxAnnotations))
	}
	if _, ok := info.NginxAnnotations["ssl-redirect"]; !ok {
		t.Error("expected ssl-redirect annotation")
	}

	// Check all annotations preserved
	if len(info.Annotations) != 2 {
		t.Errorf("expected 2 total annotations, got %d", len(info.Annotations))
	}
}

func TestConvertIngressExtractsTLS(t *testing.T) {
	ingress := networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "tls-app",
			Namespace: "default",
		},
		Spec: networkingv1.IngressSpec{
			TLS: []networkingv1.IngressTLS{
				{
					Hosts:      []string{"secure.example.com", "www.secure.example.com"},
					SecretName: "tls-secret",
				},
			},
			Rules: []networkingv1.IngressRule{
				{Host: "secure.example.com"},
			},
		},
	}

	info := convertIngress(ingress, nil)

	if len(info.TLS) != 1 {
		t.Fatalf("expected 1 TLS config, got %d", len(info.TLS))
	}
	if info.TLS[0].SecretName != "tls-secret" {
		t.Errorf("expected secret 'tls-secret', got %q", info.TLS[0].SecretName)
	}
	if len(info.TLS[0].Hosts) != 2 {
		t.Errorf("expected 2 TLS hosts, got %d", len(info.TLS[0].Hosts))
	}
}

func TestConvertIngressIgnoresAnnotations(t *testing.T) {
	ingress := networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "filtered",
			Namespace: "default",
			Annotations: map[string]string{
				"nginx.ingress.kubernetes.io/ssl-redirect":         "true",
				"kubectl.kubernetes.io/last-applied-configuration": "{}",
				"meta.helm.sh/release-name":                        "my-release",
				"custom-internal-annotation":                       "value",
			},
		},
	}

	// Ignore custom-internal-annotation
	info := convertIngress(ingress, []string{"custom-"})

	// Should only have ssl-redirect in nginx annotations
	if len(info.NginxAnnotations) != 1 {
		t.Errorf("expected 1 nginx annotation (filtered), got %d", len(info.NginxAnnotations))
	}
	if _, ok := info.NginxAnnotations["ssl-redirect"]; !ok {
		t.Error("expected ssl-redirect annotation")
	}
}

func TestScanDetectsTraefikInTraefikSystem(t *testing.T) {
	clientset := fake.NewSimpleClientset()
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "traefik",
			Namespace: "traefik-system",
			Labels: map[string]string{
				"app.kubernetes.io/name": "traefik",
			},
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "traefik", Image: "traefik:v3.2.0"},
					},
				},
			},
		},
	}
	if _, err := clientset.AppsV1().Deployments("traefik-system").Create(
		context.Background(), deploy, metav1.CreateOptions{},
	); err != nil {
		t.Fatalf("failed to create deployment: %v", err)
	}

	s := newScannerForTest(clientset)
	result, err := s.Scan("")
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if result.Controller.Type != "traefik" {
		t.Errorf("expected controller type 'traefik', got %q", result.Controller.Type)
	}
	if result.Controller.Namespace != "traefik-system" {
		t.Errorf("expected namespace 'traefik-system', got %q", result.Controller.Namespace)
	}
	if result.Controller.Version != "v3.2.0" {
		t.Errorf("expected version 'v3.2.0', got %q", result.Controller.Version)
	}
}

// newScannerForTest creates a Scanner with a fake clientset for testing.
// Note: This uses type assertion to set the concrete fake clientset.
func newScannerForTest(clientset *fake.Clientset) *Scanner {
	return &Scanner{
		clientset: clientset,
		config:    Config{},
	}
}

func TestConvertIngressNilPathTypeAndNamedPort(t *testing.T) {
	ingress := networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "legacy-named-port",
			Namespace: "default",
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{
				{
					Host: "legacy.example.com",
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{
								{
									Path:     "/",
									PathType: nil,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: "web",
											Port: networkingv1.ServiceBackendPort{
												Name: "http",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	info := convertIngress(ingress, nil)
	if len(info.Rules) != 1 || len(info.Rules[0].Paths) != 1 {
		t.Fatalf("expected 1 rule with 1 path, got %+v", info.Rules)
	}
	p := info.Rules[0].Paths[0]
	if p.PathType != "" {
		t.Errorf("expected empty PathType when nil, got %q", p.PathType)
	}
	if p.ServicePort != 0 {
		t.Errorf("expected ServicePort 0 for named port, got %d", p.ServicePort)
	}
	if p.ServicePortName != "http" {
		t.Errorf("expected ServicePortName 'http', got %q", p.ServicePortName)
	}
}

func TestConvertIngressDefaultBackend(t *testing.T) {
	ingress := networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "default-only",
			Namespace: "default",
		},
		Spec: networkingv1.IngressSpec{
			DefaultBackend: &networkingv1.IngressBackend{
				Service: &networkingv1.IngressServiceBackend{
					Name: "fallback-svc",
					Port: networkingv1.ServiceBackendPort{
						Number: 8080,
					},
				},
			},
		},
	}

	info := convertIngress(ingress, nil)
	if len(info.Rules) != 1 || len(info.Rules[0].Paths) != 1 {
		t.Fatalf("expected 1 synthesized rule from DefaultBackend, got %+v", info.Rules)
	}
	p := info.Rules[0].Paths[0]
	if p.ServiceName != "fallback-svc" || p.ServicePort != 8080 || p.Path != "/" {
		t.Errorf("unexpected synthesized path: %+v", p)
	}
}

// Helper functions
func strPtr(s string) *string {
	return &s
}

func pathTypePtr(p networkingv1.PathType) *networkingv1.PathType {
	return &p
}

func TestScanDetectsCustomControllerNamespaceConfigMapAndIngressClassFilter(t *testing.T) {
	cs := fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ingress-nginx-controller",
				Namespace: "edge-nginx",
				Labels:    map[string]string{"app.kubernetes.io/name": "ingress-nginx"},
			},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "controller",
								Image: "registry.k8s.io/ingress-nginx/controller:v1.11.2",
								Args:  []string{"--configmap=$(POD_NAMESPACE)/custom-nginx-cm"},
							},
						},
					},
				},
			},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "custom-nginx-cm", Namespace: "edge-nginx"},
			Data: map[string]string{
				"proxy-body-size":       "50m",
				"use-forwarded-headers": "true",
			},
		},
		&networkingv1.IngressClass{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "nginx-ext",
				Annotations: map[string]string{"ingressclass.kubernetes.io/is-default-class": "true"},
			},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "explicit-match", Namespace: "default"},
			Spec: networkingv1.IngressSpec{
				IngressClassName: strPtr("nginx-ext"),
				Rules:            []networkingv1.IngressRule{{Host: "explicit.example.com"}},
			},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "default-class-match", Namespace: "default"},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{{Host: "default.example.com"}},
			},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "alb-ignored", Namespace: "default"},
			Spec: networkingv1.IngressSpec{
				IngressClassName: strPtr("alb"),
				Rules:            []networkingv1.IngressRule{{Host: "alb.example.com"}},
			},
		},
	)

	s := newScannerForTest(cs)
	res, err := s.ScanWithOptions(ScanOptions{
		IngressClass:        "nginx-ext",
		ControllerNamespace: "edge-nginx",
	})
	if err != nil {
		t.Fatalf("ScanWithOptions failed: %v", err)
	}
	if res.Controller.Type != "nginx" || res.Controller.Namespace != "edge-nginx" {
		t.Errorf("unexpected controller: %+v", res.Controller)
	}
	if res.GlobalConfigMap == nil || res.GlobalConfigMap.Name != "custom-nginx-cm" || res.GlobalConfigMap.Data["proxy-body-size"] != "50m" {
		t.Fatalf("expected custom ConfigMap captured, got %+v", res.GlobalConfigMap)
	}
	if len(res.Ingresses) != 2 {
		t.Fatalf("expected 2 Ingresses matching class nginx-ext (explicit + default class), got %d: %+v", len(res.Ingresses), res.Ingresses)
	}
}
