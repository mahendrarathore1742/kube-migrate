package validator

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

func generateCertPEM(t *testing.T, notAfter time.Time) []byte {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "app.example.com"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func checkByName(checks []Check, name string) (Check, bool) {
	for _, c := range checks {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

func newGatewayDynamicFake(t *testing.T, objects ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	scheme := runtime.NewScheme()
	gvrToListKind := map[schema.GroupVersionResource]string{
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:                 "GatewayList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}:               "HTTPRouteList",
		{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"}:     "ReferenceGrantList",
		{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "backendtrafficpolicies"}: "BackendTrafficPolicyList",
		{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "securitypolicies"}:       "SecurityPolicyList",
		{Group: "traefik.io", Version: "v1alpha1", Resource: "ingressroutes"}:                     "IngressRouteList",
		{Group: "traefik.io", Version: "v1alpha1", Resource: "middlewares"}:                       "MiddlewareList",
		{Group: "traefik.io", Version: "v1alpha1", Resource: "serverstransports"}:                 "ServersTransportList",
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrToListKind)
	kindToGVR := map[string]schema.GroupVersionResource{
		"Gateway":              {Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"},
		"HTTPRoute":            {Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"},
		"ReferenceGrant":       {Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"},
		"BackendTrafficPolicy": {Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "backendtrafficpolicies"},
		"SecurityPolicy":       {Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "securitypolicies"},
		"IngressRoute":         {Group: "traefik.io", Version: "v1alpha1", Resource: "ingressroutes"},
		"Middleware":           {Group: "traefik.io", Version: "v1alpha1", Resource: "middlewares"},
		"ServersTransport":     {Group: "traefik.io", Version: "v1alpha1", Resource: "serverstransports"},
	}
	for _, obj := range objects {
		gvr, ok := kindToGVR[obj.GetKind()]
		if !ok {
			t.Fatalf("unexpected unstructured kind %q", obj.GetKind())
		}
		if err := client.Tracker().Create(gvr, obj, obj.GetNamespace()); err != nil {
			t.Fatalf("tracking %s: %v", obj.GetKind(), err)
		}
	}
	return client
}

func TestValidateGatewayAPIHealthyCluster(t *testing.T) {
	validPEM := generateCertPEM(t, time.Now().Add(30*24*time.Hour))
	cs := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "nginx-0", Namespace: "ingress-nginx", Labels: map[string]string{"app.kubernetes.io/name": "ingress-nginx", "app.kubernetes.io/component": "controller"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "c", Ready: true}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "eg-0", Namespace: "envoy-gateway-system", Labels: map[string]string{"control-plane": "envoy-gateway"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "c", Ready: true}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "ingress-nginx-controller", Namespace: "ingress-nginx"},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
			Status:     corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "203.0.113.10"}}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "envoy-main", Namespace: "envoy-gateway-system"},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
			Status:     corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "203.0.113.20"}}}},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "app-tls", Namespace: "prod"},
			Data:       map[string][]byte{"tls.crt": validPEM},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "prod"},
			Spec: networkingv1.IngressSpec{
				TLS: []networkingv1.IngressTLS{{Hosts: []string{"app.example.com"}, SecretName: "app-tls"}},
				Rules: []networkingv1.IngressRule{{
					Host: "app.example.com",
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/"}}},
					},
				}},
			},
		},
	)

	gw := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "Gateway",
		"metadata":   map[string]interface{}{"name": "main-gateway", "namespace": "envoy-gateway-system"},
		"status": map[string]interface{}{
			"conditions": []interface{}{
				map[string]interface{}{"type": "Accepted", "status": "True"},
				map[string]interface{}{"type": "Programmed", "status": "True"},
			},
		},
	}}
	route := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "HTTPRoute",
		"metadata":   map[string]interface{}{"name": "app", "namespace": "prod"},
		"status": map[string]interface{}{
			"parents": []interface{}{
				map[string]interface{}{
					"conditions": []interface{}{
						map[string]interface{}{"type": "Accepted", "status": "True"},
						map[string]interface{}{"type": "ResolvedRefs", "status": "True"},
					},
				},
			},
		},
	}}
	grant := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1beta1",
		"kind":       "ReferenceGrant",
		"metadata":   map[string]interface{}{"name": "allow-main-gateway-secrets", "namespace": "prod"},
		"spec": map[string]interface{}{
			"from": []interface{}{map[string]interface{}{"group": "gateway.networking.k8s.io", "kind": "Gateway", "namespace": "envoy-gateway-system"}},
			"to":   []interface{}{map[string]interface{}{"group": "", "kind": "Secret"}},
		},
	}}
	policy := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.envoyproxy.io/v1alpha1",
		"kind":       "BackendTrafficPolicy",
		"metadata":   map[string]interface{}{"name": "app-traffic", "namespace": "prod"},
		"status": map[string]interface{}{
			"ancestors": []interface{}{
				map[string]interface{}{
					"conditions": []interface{}{map[string]interface{}{"type": "Accepted", "status": "True"}},
				},
			},
		},
	}}

	sc := scanner.NewScannerWithClients(cs, newGatewayDynamicFake(t, gw, route, grant, policy))
	res := Validate(context.Background(), sc, "gateway-api", Options{})

	if res.Phase != "migrating" || res.NginxAddress != "203.0.113.10" || res.TargetAddress != "203.0.113.20" {
		t.Fatalf("unexpected phase/addresses: %+v", res)
	}
	if res.HasFailures() {
		t.Fatalf("expected all checks passing, got checks=%+v", res.Checks)
	}
	for _, want := range []string{"LoadBalancer Address", "TLS Secrets", "Gateway Status", "HTTPRoute Status", "ReferenceGrants", "Gateway Policy Status"} {
		c, ok := checkByName(res.Checks, want)
		if !ok || c.Status != "pass" {
			t.Errorf("check %q = (%+v, ok=%v), want pass", want, c, ok)
		}
	}
}

func TestValidateGatewayAPIDetectsExpiredSecretMissingGrantAndFailedRoute(t *testing.T) {
	expiredPEM := generateCertPEM(t, time.Now().Add(-48*time.Hour))
	cs := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "eg-0", Namespace: "envoy-gateway-system", Labels: map[string]string{"control-plane": "envoy-gateway"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "envoy-pending", Namespace: "envoy-gateway-system"},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "expired-tls", Namespace: "prod"},
			Data:       map[string][]byte{"tls.crt": expiredPEM},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "prod"},
			Spec: networkingv1.IngressSpec{
				TLS: []networkingv1.IngressTLS{
					{Hosts: []string{"app.example.com"}, SecretName: "expired-tls"},
					{Hosts: []string{"missing.example.com"}, SecretName: "missing-tls"},
				},
			},
		},
	)

	route := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "HTTPRoute",
		"metadata":   map[string]interface{}{"name": "app", "namespace": "prod"},
		"status": map[string]interface{}{
			"parents": []interface{}{
				map[string]interface{}{
					"conditions": []interface{}{
						map[string]interface{}{"type": "Accepted", "status": "True"},
						map[string]interface{}{"type": "ResolvedRefs", "status": "False"},
					},
				},
			},
		},
	}}

	gw := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "Gateway",
		"metadata":   map[string]interface{}{"name": "main-gateway", "namespace": "envoy-gateway-system"},
		"status": map[string]interface{}{
			"conditions": []interface{}{
				map[string]interface{}{"type": "Accepted", "status": "True"},
				map[string]interface{}{"type": "Programmed", "status": "False"},
			},
		},
	}}

	sc := scanner.NewScannerWithClients(cs, newGatewayDynamicFake(t, gw, route))
	res := Validate(context.Background(), sc, "gateway-api", Options{})

	if !res.HasFailures() {
		t.Fatal("expected failures for pending LB, expired/missing TLS secrets, unprogrammed Gateway, missing ReferenceGrant, and failed HTTPRoute")
	}
	if c, _ := checkByName(res.Checks, "Gateway Status"); c.Status != "fail" || !strings.Contains(c.Detail, "Programmed=False") {
		t.Errorf("expected Gateway Programmed=False failure, got %+v", c)
	}
	if c, _ := checkByName(res.Checks, "LoadBalancer Address"); c.Status != "fail" {
		t.Errorf("expected pending LoadBalancer fail, got %+v", c)
	}
	if c, _ := checkByName(res.Checks, "TLS Secrets"); c.Status != "fail" || !strings.Contains(c.Detail, "expired:") || !strings.Contains(c.Detail, "missing:") {
		t.Errorf("expected expired + missing TLS secret details, got %+v", c)
	}
	if c, _ := checkByName(res.Checks, "HTTPRoute Status"); c.Status != "fail" || !strings.Contains(c.Detail, "ResolvedRefs=False") {
		t.Errorf("expected HTTPRoute failure details, got %+v", c)
	}
	if c, _ := checkByName(res.Checks, "ReferenceGrants"); c.Status != "fail" || !strings.Contains(c.Detail, "prod") {
		t.Errorf("expected missing ReferenceGrant in prod, got %+v", c)
	}
}

func TestValidateTraefikRefsAndAdoption(t *testing.T) {
	traefikClass := "traefik"
	cs := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "traefik-0", Namespace: "traefik-system", Labels: map[string]string{"app.kubernetes.io/name": "traefik"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "web",
				Namespace: "prod",
				Annotations: map[string]string{
					"traefik.ingress.kubernetes.io/router.middlewares": "prod-web-rate-limit@kubernetescrd,prod-missing-mw@kubernetescrd",
				},
			},
			Spec: networkingv1.IngressSpec{IngressClassName: &traefikClass},
		},
	)

	mw := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "traefik.io/v1alpha1",
		"kind":       "Middleware",
		"metadata":   map[string]interface{}{"name": "web-rate-limit", "namespace": "prod"},
	}}
	ir := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "traefik.io/v1alpha1",
		"kind":       "IngressRoute",
		"metadata":   map[string]interface{}{"name": "api", "namespace": "prod"},
		"spec": map[string]interface{}{
			"routes": []interface{}{
				map[string]interface{}{
					"services": []interface{}{
						map[string]interface{}{"name": "api-svc", "serversTransport": "missing-transport"},
					},
				},
			},
		},
	}}

	sc := scanner.NewScannerWithClients(cs, newGatewayDynamicFake(t, mw, ir))
	res := Validate(context.Background(), sc, "traefik", Options{})

	if res.Phase != "post-migration" {
		t.Errorf("expected post-migration phase when nginx stopped and traefik running, got %q", res.Phase)
	}
	if c, _ := checkByName(res.Checks, "Traefik Route Adoption"); c.Status != "pass" {
		t.Errorf("expected Traefik Route Adoption pass, got %+v", c)
	}
	if c, _ := checkByName(res.Checks, "Traefik Middleware Refs"); c.Status != "fail" ||
		!strings.Contains(c.Detail, "prod/missing-mw") ||
		!strings.Contains(c.Detail, "prod/missing-transport") {
		t.Errorf("expected missing middleware + serversTransport detection, got %+v", c)
	}
}

func TestValidateHTTPParityComparison(t *testing.T) {
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
		case "/redirect":
			http.Redirect(w, r, "https://app.example.com/login", http.StatusMovedPermanently)
		case "/diff":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oldSrv.Close()

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
		case "/redirect":
			http.Redirect(w, r, "https://app.example.com/login", http.StatusMovedPermanently)
		case "/diff":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer newSrv.Close()

	cs := fake.NewSimpleClientset(
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{
					{
						Host: "app.example.com",
						IngressRuleValue: networkingv1.IngressRuleValue{
							HTTP: &networkingv1.HTTPIngressRuleValue{
								Paths: []networkingv1.HTTPIngressPath{
									{Path: "/ok"},
									{Path: "/redirect"},
									{Path: "/diff"},
									{Path: "/api(/|$)(.*)"},
								},
							},
						},
					},
				},
			},
		},
	)

	oldAddr := strings.TrimPrefix(oldSrv.URL, "http://")
	newAddr := strings.TrimPrefix(newSrv.URL, "http://")

	sc := scanner.NewScannerWithClients(cs, newGatewayDynamicFake(t))
	res := Validate(context.Background(), sc, "traefik", Options{
		CompareHTTP: true,
		OldAddress:  oldAddr,
		NewAddress:  newAddr,
	})

	parityCheck, ok := checkByName(res.Checks, "HTTP Parity")
	if !ok || parityCheck.Status != "fail" || !strings.Contains(parityCheck.Detail, "2 matched, 1 mismatched") {
		t.Fatalf("unexpected HTTP Parity check: %+v (results=%+v)", parityCheck, res.ParityResults)
	}
	if len(res.ParityResults) != 4 {
		t.Fatalf("expected 4 parity results (/ok, /redirect, /diff, regex skip), got %d", len(res.ParityResults))
	}
	// Verify regex path was skipped cleanly
	foundRegexSkip := false
	for _, p := range res.ParityResults {
		if strings.Contains(p.Path, "api") && p.Status == "skip" {
			foundRegexSkip = true
		}
	}
	if !foundRegexSkip {
		t.Errorf("expected regex path to be skipped, got %+v", res.ParityResults)
	}
}
