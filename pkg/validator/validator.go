package validator

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/kube-migrate/kube-migrate/pkg/migrator"
	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

// ValidationResult summarizes controller, resource, and optional HTTP parity checks.
type ValidationResult struct {
	Phase         string         `json:"phase"` // pre-migration | migrating | post-migration
	Target        string         `json:"target"`
	Namespace     string         `json:"namespace,omitempty"`
	TargetRunning bool           `json:"targetRunning"`
	NginxRunning  bool           `json:"nginxRunning"`
	NginxAddress  string         `json:"nginxAddress,omitempty"`
	TargetAddress string         `json:"targetAddress,omitempty"`
	NextSteps     []string       `json:"nextSteps"`
	Checks        []Check        `json:"checks"`
	ParityResults []ParityResult `json:"parityResults,omitempty"`
}

// Check is a single validation check result.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // pass | fail | skip
	Detail string `json:"detail"`
}

// Options configures migration validation and optional HTTP parity probing.
type Options struct {
	Namespace           string
	IngressClass        string
	ControllerNamespace string
	CompareHTTP         bool
	OldAddress          string
	NewAddress          string
	InsecureTLS         bool
	RequestTimeout      time.Duration
	HTTPClientFn        func(targetAddr string, insecure bool, timeout time.Duration) *http.Client
}

// HasFailures reports whether any validation check or HTTP parity probe failed.
func (r *ValidationResult) HasFailures() bool {
	for _, c := range r.Checks {
		if c.Status == "fail" {
			return true
		}
	}
	for _, p := range r.ParityResults {
		if p.Status == "fail" {
			return true
		}
	}
	return false
}

// Validate runs controller, LoadBalancer, TLS secret, target CRD, and optional HTTP parity checks.
func Validate(ctx context.Context, sc *scanner.Scanner, target string, opts Options) *ValidationResult {
	result := &ValidationResult{
		Target:    target,
		Namespace: opts.Namespace,
	}

	var cs kubernetes.Interface
	var dyn dynamic.Interface
	if sc != nil {
		cs = sc.Client()
		dyn = sc.Dynamic()
	}

	// 1. Controller pods
	nginxNSList := []string{"ingress-nginx"}
	if opts.ControllerNamespace != "" && opts.ControllerNamespace != "ingress-nginx" {
		nginxNSList = []string{opts.ControllerNamespace, "ingress-nginx"}
	}
	var nginxQueries []controllerQuery
	for _, ns := range nginxNSList {
		nginxQueries = append(nginxQueries,
			controllerQuery{Namespace: ns, Selector: "app.kubernetes.io/name=ingress-nginx,app.kubernetes.io/component=controller"},
			controllerQuery{Namespace: ns, Selector: "app=ingress-nginx"},
		)
	}
	nginxRunning, nginxPodDetail := checkControllerPod(ctx, cs, nginxQueries)
	result.NginxRunning = nginxRunning

	var targetQueries []controllerQuery
	targetName := "Traefik"
	switch target {
	case "traefik":
		targetName = "Traefik"
		targetQueries = []controllerQuery{
			{Namespace: "traefik-system", Selector: "app.kubernetes.io/name=traefik"},
			{Namespace: "traefik", Selector: "app.kubernetes.io/name=traefik"},
		}
	case "gateway-api":
		targetName = "Envoy Gateway"
		targetQueries = []controllerQuery{
			{Namespace: "envoy-gateway-system", Selector: "control-plane=envoy-gateway"},
			{Namespace: "envoy-gateway-system", Selector: "app.kubernetes.io/name=envoy-gateway"},
		}
	}

	targetRunning, targetPodDetail := checkControllerPod(ctx, cs, targetQueries)
	result.TargetRunning = targetRunning

	result.Phase = determinePhase(result.NginxRunning, result.TargetRunning)

	result.Checks = append(result.Checks, Check{
		Name:   "NGINX Controller",
		Status: boolToStatus(result.NginxRunning),
		Detail: boolToDetail(result.NginxRunning, nginxPodDetail, "NGINX controller pod not running in ingress-nginx"),
	})
	result.Checks = append(result.Checks, Check{
		Name:   targetName + " Controller",
		Status: boolToStatus(result.TargetRunning),
		Detail: boolToDetail(result.TargetRunning, targetPodDetail, targetName+" pod not running"),
	})

	// 2. LoadBalancer addresses
	result.NginxAddress, _ = findLoadBalancerAddress(ctx, cs, nginxNSList)
	var lbNS []string
	if target == "traefik" {
		lbNS = []string{"traefik-system", "traefik"}
	} else {
		lbNS = []string{"envoy-gateway-system"}
	}
	targetAddr, targetLBCheck := checkTargetLoadBalancer(ctx, cs, targetName, lbNS, result.TargetRunning)
	result.TargetAddress = targetAddr
	result.Checks = append(result.Checks, targetLBCheck)

	// 3. Ingress listing & TLS Secrets
	ingList := listIngresses(ctx, cs, opts.Namespace, opts.IngressClass, sc)
	result.Checks = append(result.Checks, checkTLSSecrets(ctx, cs, ingList))

	// 4. Target-specific Kubernetes resources / CRDs
	switch target {
	case "gateway-api":
		result.Checks = append(result.Checks, checkGatewayStatus(ctx, dyn, result.TargetRunning))
		result.Checks = append(result.Checks, checkHTTPRouteStatus(ctx, dyn, opts.Namespace, ingList, result.TargetRunning))
		result.Checks = append(result.Checks, checkReferenceGrants(ctx, dyn, ingList))
		result.Checks = append(result.Checks, checkEnvoyPolicies(ctx, dyn, opts.Namespace))
	case "traefik":
		irList, irRegistered := listUnstructured(ctx, dyn, schema.GroupVersionResource{
			Group: "traefik.io", Version: "v1alpha1", Resource: "ingressroutes",
		}, opts.Namespace)
		result.Checks = append(result.Checks, checkTraefikRouteAdoption(ingList, irList, irRegistered, result.TargetRunning))
		result.Checks = append(result.Checks, checkTraefikRefs(ctx, dyn, opts.Namespace, ingList, irList, result.TargetRunning))
	}

	// 5. Optional live HTTP parity comparison
	if opts.CompareHTTP {
		parityCheck, parityResults := runHTTPParity(ctx, ingList, result.NginxAddress, result.TargetAddress, opts)
		result.ParityResults = parityResults
		result.Checks = append(result.Checks, parityCheck)
	}

	result.NextSteps = BuildSteps(target, result.Phase)
	return result
}

func determinePhase(nginxRunning, targetRunning bool) string {
	switch {
	case !nginxRunning && targetRunning:
		return "post-migration"
	case nginxRunning && targetRunning:
		return "migrating"
	default:
		return "pre-migration"
	}
}

type controllerQuery struct {
	Namespace string
	Selector  string
}

func checkControllerPod(ctx context.Context, cs kubernetes.Interface, queries []controllerQuery) (bool, string) {
	if cs == nil {
		return false, ""
	}
	for _, q := range queries {
		pods, err := cs.CoreV1().Pods(q.Namespace).List(ctx, metav1.ListOptions{
			LabelSelector: q.Selector,
		})
		if err != nil || len(pods.Items) == 0 {
			continue
		}
		runningCount := 0
		notReady := 0
		for _, pod := range pods.Items {
			if pod.Status.Phase != corev1.PodRunning {
				continue
			}
			runningCount++
			for _, st := range pod.Status.ContainerStatuses {
				if !st.Ready {
					notReady++
					break
				}
			}
		}
		if runningCount > 0 {
			if notReady > 0 {
				return false, fmt.Sprintf("%d pod(s) running in %s (%d container(s) not ready)", runningCount, q.Namespace, notReady)
			}
			return true, fmt.Sprintf("%d pod(s) running in %s", runningCount, q.Namespace)
		}
	}
	return false, ""
}

func findLoadBalancerAddress(ctx context.Context, cs kubernetes.Interface, namespaces []string) (string, bool) {
	if cs == nil {
		return "", false
	}
	sawService := false
	for _, ns := range namespaces {
		svcs, err := cs.CoreV1().Services(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			continue
		}
		for _, svc := range svcs.Items {
			if svc.Spec.Type != corev1.ServiceTypeLoadBalancer {
				continue
			}
			sawService = true
			for _, ing := range svc.Status.LoadBalancer.Ingress {
				if ing.IP != "" {
					return ing.IP, true
				}
				if ing.Hostname != "" {
					return ing.Hostname, true
				}
			}
		}
	}
	return "", sawService
}

func checkTargetLoadBalancer(ctx context.Context, cs kubernetes.Interface, targetName string, namespaces []string, targetRunning bool) (string, Check) {
	if cs == nil {
		return "", Check{Name: "LoadBalancer Address", Status: "skip", Detail: "Kubernetes client unavailable"}
	}
	addr, sawLBService := findLoadBalancerAddress(ctx, cs, namespaces)
	if addr != "" {
		return addr, Check{
			Name:   "LoadBalancer Address",
			Status: "pass",
			Detail: fmt.Sprintf("%s LoadBalancer external address: %s", targetName, addr),
		}
	}
	if !targetRunning {
		return "", Check{
			Name:   "LoadBalancer Address",
			Status: "skip",
			Detail: fmt.Sprintf("Skipped until %s is installed", targetName),
		}
	}
	if sawLBService {
		return "", Check{
			Name:   "LoadBalancer Address",
			Status: "fail",
			Detail: fmt.Sprintf("%s LoadBalancer Service found, external IP/hostname is still pending", targetName),
		}
	}
	return "", Check{
		Name:   "LoadBalancer Address",
		Status: "skip",
		Detail: fmt.Sprintf("No LoadBalancer Service reported in %s", strings.Join(namespaces, "/")),
	}
}

func listIngresses(ctx context.Context, cs kubernetes.Interface, namespace, ingressClass string, sc *scanner.Scanner) []networkingv1.Ingress {
	if cs == nil {
		return nil
	}
	ingList, err := cs.NetworkingV1().Ingresses(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil
	}
	if ingressClass == "" {
		return ingList.Items
	}
	defaultClass := ""
	if sc != nil {
		defaultClass = sc.FindDefaultIngressClass(ctx)
	}
	var filtered []networkingv1.Ingress
	for _, ing := range ingList.Items {
		if scanner.MatchesIngressClass(ing, ingressClass, defaultClass) {
			filtered = append(filtered, ing)
		}
	}
	return filtered
}

func checkTLSSecrets(ctx context.Context, cs kubernetes.Interface, ingresses []networkingv1.Ingress) Check {
	if cs == nil {
		return Check{Name: "TLS Secrets", Status: "skip", Detail: "Kubernetes client unavailable"}
	}

	type secretKey struct {
		ns   string
		name string
	}
	seen := make(map[secretKey]bool)
	var keys []secretKey
	for _, ing := range ingresses {
		for _, tls := range ing.Spec.TLS {
			if tls.SecretName == "" {
				continue
			}
			k := secretKey{ns: ing.Namespace, name: tls.SecretName}
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}

	if len(keys) == 0 {
		return Check{
			Name:   "TLS Secrets",
			Status: "skip",
			Detail: "No Ingress TLS secrets configured",
		}
	}

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].ns != keys[j].ns {
			return keys[i].ns < keys[j].ns
		}
		return keys[i].name < keys[j].name
	})

	var missing, expired []string
	apiUnavailable := 0
	for _, k := range keys {
		sec, err := cs.CoreV1().Secrets(k.ns).Get(ctx, k.name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				// Distinguish missing Secret vs mocked server that doesn't implement /secrets (404 page not found).
				missing = append(missing, k.ns+"/"+k.name)
			} else {
				apiUnavailable++
			}
			continue
		}
		if crt, ok := sec.Data["tls.crt"]; ok && len(crt) > 0 {
			if isCertificateExpired(crt, time.Now()) {
				expired = append(expired, k.ns+"/"+k.name)
			}
		}
	}

	if apiUnavailable == len(keys) {
		return Check{
			Name:   "TLS Secrets",
			Status: "skip",
			Detail: "Secret API unavailable for verification",
		}
	}

	var problems []string
	if len(missing) > 0 {
		problems = append(problems, "missing: "+strings.Join(missing, ", "))
	}
	if len(expired) > 0 {
		problems = append(problems, "expired: "+strings.Join(expired, ", "))
	}
	if len(problems) > 0 {
		return Check{
			Name:   "TLS Secrets",
			Status: "fail",
			Detail: fmt.Sprintf("%d TLS secret(s) checked (%s)", len(keys), strings.Join(problems, "; ")),
		}
	}

	return Check{
		Name:   "TLS Secrets",
		Status: "pass",
		Detail: fmt.Sprintf("All %d referenced TLS secret(s) exist and are valid", len(keys)),
	}
}

func isCertificateExpired(pemBytes []byte, now time.Time) bool {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false
	}
	return now.After(cert.NotAfter)
}

func listUnstructured(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, namespace string) ([]unstructured.Unstructured, bool) {
	if dyn == nil {
		return nil, false
	}
	var list *unstructured.UnstructuredList
	var err error
	if namespace != "" {
		list, err = dyn.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{})
	} else {
		list, err = dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		if apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err) {
			return nil, false
		}
		return nil, false
	}
	return list.Items, true
}

func checkGatewayStatus(ctx context.Context, dyn dynamic.Interface, targetRunning bool) Check {
	items, registered := listUnstructured(ctx, dyn, schema.GroupVersionResource{
		Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways",
	}, "")
	if !registered {
		return Check{Name: "Gateway Status", Status: "skip", Detail: "Gateway CRD not registered or dynamic client unavailable"}
	}
	if len(items) == 0 {
		if !targetRunning {
			return Check{Name: "Gateway Status", Status: "skip", Detail: "No Gateway resources applied yet"}
		}
		return Check{Name: "Gateway Status", Status: "fail", Detail: "Envoy Gateway is running but no Gateway resources exist"}
	}

	var unhealthy []string
	for _, item := range items {
		conds := extractConditionMap(item.Object, "status", "conditions")
		acc := conds["Accepted"]
		prog := conds["Programmed"]
		if acc != "True" || prog != "True" {
			unhealthy = append(unhealthy, fmt.Sprintf("%s/%s (Accepted=%s, Programmed=%s)", item.GetNamespace(), item.GetName(), acc, prog))
		}
	}
	if len(unhealthy) > 0 {
		return Check{
			Name:   "Gateway Status",
			Status: "fail",
			Detail: "Unhealthy Gateway(s): " + strings.Join(unhealthy, "; "),
		}
	}
	return Check{
		Name:   "Gateway Status",
		Status: "pass",
		Detail: fmt.Sprintf("%d/%d Gateway(s) Accepted and Programmed", len(items), len(items)),
	}
}

func checkHTTPRouteStatus(ctx context.Context, dyn dynamic.Interface, namespace string, ingresses []networkingv1.Ingress, targetRunning bool) Check {
	items, registered := listUnstructured(ctx, dyn, schema.GroupVersionResource{
		Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes",
	}, namespace)
	if !registered {
		return Check{Name: "HTTPRoute Status", Status: "skip", Detail: "HTTPRoute CRD not registered or dynamic client unavailable"}
	}
	if len(items) == 0 {
		if !targetRunning || len(ingresses) == 0 {
			return Check{Name: "HTTPRoute Status", Status: "skip", Detail: "No HTTPRoute resources applied yet"}
		}
		return Check{Name: "HTTPRoute Status", Status: "fail", Detail: fmt.Sprintf("No HTTPRoutes applied for %d scanned Ingress(es)", len(ingresses))}
	}

	var unhealthy []string
	for _, item := range items {
		parents, found, _ := unstructured.NestedSlice(item.Object, "status", "parents")
		if !found || len(parents) == 0 {
			unhealthy = append(unhealthy, fmt.Sprintf("%s/%s (no parent status)", item.GetNamespace(), item.GetName()))
			continue
		}
		for _, pRaw := range parents {
			pMap, ok := pRaw.(map[string]interface{})
			if !ok {
				continue
			}
			conds := extractConditionMap(pMap, "conditions")
			if conds["Accepted"] != "True" || conds["ResolvedRefs"] != "True" {
				unhealthy = append(unhealthy, fmt.Sprintf("%s/%s (Accepted=%s, ResolvedRefs=%s)", item.GetNamespace(), item.GetName(), conds["Accepted"], conds["ResolvedRefs"]))
				break
			}
		}
	}

	if len(unhealthy) > 0 {
		return Check{
			Name:   "HTTPRoute Status",
			Status: "fail",
			Detail: "HTTPRoute issue(s): " + strings.Join(unhealthy, "; "),
		}
	}
	return Check{
		Name:   "HTTPRoute Status",
		Status: "pass",
		Detail: fmt.Sprintf("%d/%d HTTPRoute(s) Accepted & ResolvedRefs", len(items), len(items)),
	}
}

func checkReferenceGrants(ctx context.Context, dyn dynamic.Interface, ingresses []networkingv1.Ingress) Check {
	nsSet := make(map[string]bool)
	for _, ing := range ingresses {
		for _, tls := range ing.Spec.TLS {
			if tls.SecretName != "" && ing.Namespace != "" && ing.Namespace != "envoy-gateway-system" {
				nsSet[ing.Namespace] = true
			}
		}
	}
	if len(nsSet) == 0 {
		return Check{Name: "ReferenceGrants", Status: "skip", Detail: "No cross-namespace TLS secrets requiring ReferenceGrant"}
	}
	if dyn == nil {
		return Check{Name: "ReferenceGrants", Status: "skip", Detail: "Dynamic client unavailable"}
	}

	gvr := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"}
	var namespaces []string
	for ns := range nsSet {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)

	var missing []string
	checkedAny := false
	for _, ns := range namespaces {
		items, registered := listUnstructured(ctx, dyn, gvr, ns)
		if !registered {
			continue
		}
		checkedAny = true
		if !hasGatewaySecretGrant(items) {
			missing = append(missing, ns)
		}
	}

	if !checkedAny {
		return Check{Name: "ReferenceGrants", Status: "skip", Detail: "ReferenceGrant CRD not registered on API server"}
	}
	if len(missing) > 0 {
		return Check{
			Name:   "ReferenceGrants",
			Status: "fail",
			Detail: "Missing Gateway→Secret ReferenceGrant in namespace(s): " + strings.Join(missing, ", "),
		}
	}
	return Check{
		Name:   "ReferenceGrants",
		Status: "pass",
		Detail: fmt.Sprintf("ReferenceGrants allow main-gateway Secret access in %d namespace(s)", len(namespaces)),
	}
}

func hasGatewaySecretGrant(items []unstructured.Unstructured) bool {
	for _, item := range items {
		froms, _, _ := unstructured.NestedSlice(item.Object, "spec", "from")
		tos, _, _ := unstructured.NestedSlice(item.Object, "spec", "to")

		validFrom := false
		for _, fRaw := range froms {
			f, ok := fRaw.(map[string]interface{})
			if !ok {
				continue
			}
			if f["kind"] == "Gateway" && f["group"] == "gateway.networking.k8s.io" && f["namespace"] == "envoy-gateway-system" {
				validFrom = true
				break
			}
		}
		validTo := false
		for _, tRaw := range tos {
			t, ok := tRaw.(map[string]interface{})
			if !ok {
				continue
			}
			grp, _ := t["group"].(string)
			if t["kind"] == "Secret" && grp == "" {
				validTo = true
				break
			}
		}
		if validFrom && validTo {
			return true
		}
	}
	return false
}

func checkEnvoyPolicies(ctx context.Context, dyn dynamic.Interface, namespace string) Check {
	if dyn == nil {
		return Check{Name: "Gateway Policy Status", Status: "skip", Detail: "Dynamic client unavailable"}
	}
	policyGVRs := []schema.GroupVersionResource{
		{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "backendtrafficpolicies"},
		{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "securitypolicies"},
	}

	total := 0
	var rejected []string
	for _, gvr := range policyGVRs {
		items, registered := listUnstructured(ctx, dyn, gvr, namespace)
		if !registered {
			continue
		}
		for _, item := range items {
			total++
			ancestors, found, _ := unstructured.NestedSlice(item.Object, "status", "ancestors")
			if !found || len(ancestors) == 0 {
				continue
			}
			for _, aRaw := range ancestors {
				aMap, ok := aRaw.(map[string]interface{})
				if !ok {
					continue
				}
				conds := extractConditionMap(aMap, "conditions")
				if acc, hasAcc := conds["Accepted"]; hasAcc && acc != "True" {
					rejected = append(rejected, fmt.Sprintf("%s %s/%s (Accepted=%s)", item.GetKind(), item.GetNamespace(), item.GetName(), acc))
					break
				}
			}
		}
	}

	if total == 0 {
		return Check{Name: "Gateway Policy Status", Status: "skip", Detail: "No Envoy Gateway policy resources found"}
	}
	if len(rejected) > 0 {
		return Check{
			Name:   "Gateway Policy Status",
			Status: "fail",
			Detail: "Rejected policy resource(s): " + strings.Join(rejected, "; "),
		}
	}
	return Check{
		Name:   "Gateway Policy Status",
		Status: "pass",
		Detail: fmt.Sprintf("%d/%d Envoy Gateway policy resource(s) healthy", total, total),
	}
}

func checkTraefikRouteAdoption(ingresses []networkingv1.Ingress, ingressRoutes []unstructured.Unstructured, irRegistered, targetRunning bool) Check {
	traefikIngs := 0
	nginxIngs := 0
	for _, ing := range ingresses {
		cls := ""
		if ing.Spec.IngressClassName != nil {
			cls = *ing.Spec.IngressClassName
		}
		if cls == "" {
			cls = ing.Annotations["kubernetes.io/ingress.class"]
		}
		switch cls {
		case "traefik":
			traefikIngs++
		case "nginx":
			nginxIngs++
		}
	}

	irCount := 0
	if irRegistered {
		irCount = len(ingressRoutes)
	}

	if !targetRunning && traefikIngs == 0 && irCount == 0 {
		return Check{Name: "Traefik Route Adoption", Status: "skip", Detail: "No Traefik Ingress or IngressRoute resources applied yet"}
	}
	if traefikIngs == 0 && irCount == 0 && len(ingresses) > 0 {
		return Check{
			Name:   "Traefik Route Adoption",
			Status: "fail",
			Detail: fmt.Sprintf("0 Ingress/IngressRoute resources targeting Traefik (%d NGINX Ingress(es) remain)", nginxIngs),
		}
	}
	return Check{
		Name:   "Traefik Route Adoption",
		Status: "pass",
		Detail: fmt.Sprintf("%d Traefik Ingress(es) and %d IngressRoute(s) active (%d NGINX Ingress(es) in cluster)", traefikIngs, irCount, nginxIngs),
	}
}

func checkTraefikRefs(ctx context.Context, dyn dynamic.Interface, namespace string, ingresses []networkingv1.Ingress, ingressRoutes []unstructured.Unstructured, targetRunning bool) Check {
	if dyn == nil {
		return Check{Name: "Traefik Middleware Refs", Status: "skip", Detail: "Dynamic client unavailable"}
	}

	mws, mwRegistered := listUnstructured(ctx, dyn, schema.GroupVersionResource{
		Group: "traefik.io", Version: "v1alpha1", Resource: "middlewares",
	}, namespace)
	transports, stRegistered := listUnstructured(ctx, dyn, schema.GroupVersionResource{
		Group: "traefik.io", Version: "v1alpha1", Resource: "serverstransports",
	}, namespace)
	if !mwRegistered && !stRegistered {
		return Check{Name: "Traefik Middleware Refs", Status: "skip", Detail: "Traefik Middleware/ServersTransport CRDs not registered"}
	}

	existingMW := make(map[string]bool, len(mws))
	for _, item := range mws {
		existingMW[item.GetNamespace()+"/"+item.GetName()] = true
	}
	existingST := make(map[string]bool, len(transports))
	for _, item := range transports {
		existingST[item.GetNamespace()+"/"+item.GetName()] = true
	}

	checkedRefs := 0
	var missing []string

	// Check Ingress router.middlewares annotations
	for _, ing := range ingresses {
		raw := ing.Annotations["traefik.ingress.kubernetes.io/router.middlewares"]
		for _, ref := range migrator.SplitTrimCSV(raw) {
			checkedRefs++
			ns, name, ok := parseTraefikCRDRef(ref, ing.Namespace)
			if !ok || !mwRegistered {
				continue
			}
			if !existingMW[ns+"/"+name] {
				missing = append(missing, fmt.Sprintf("Middleware %s/%s (from Ingress %s/%s)", ns, name, ing.Namespace, ing.Name))
			}
		}
	}

	// Check IngressRoute middlewares + serversTransport refs
	for _, ir := range ingressRoutes {
		irNS := ir.GetNamespace()
		irName := ir.GetName()
		routes, _, _ := unstructured.NestedSlice(ir.Object, "spec", "routes")
		for _, rRaw := range routes {
			rMap, ok := rRaw.(map[string]interface{})
			if !ok {
				continue
			}
			routeMWs, _, _ := unstructured.NestedSlice(rMap, "middlewares")
			for _, mRaw := range routeMWs {
				mMap, ok := mRaw.(map[string]interface{})
				if !ok {
					continue
				}
				name, _ := mMap["name"].(string)
				if name == "" {
					continue
				}
				ns, _ := mMap["namespace"].(string)
				if ns == "" {
					ns = irNS
				}
				checkedRefs++
				if mwRegistered && !existingMW[ns+"/"+name] {
					missing = append(missing, fmt.Sprintf("Middleware %s/%s (from IngressRoute %s/%s)", ns, name, irNS, irName))
				}
			}
			routeSvcs, _, _ := unstructured.NestedSlice(rMap, "services")
			for _, sRaw := range routeSvcs {
				sMap, ok := sRaw.(map[string]interface{})
				if !ok {
					continue
				}
				stName, _ := sMap["serversTransport"].(string)
				if stName == "" {
					continue
				}
				checkedRefs++
				if stRegistered && !existingST[irNS+"/"+stName] {
					missing = append(missing, fmt.Sprintf("ServersTransport %s/%s (from IngressRoute %s/%s)", irNS, stName, irNS, irName))
				}
			}
		}
	}

	if len(missing) > 0 {
		return Check{
			Name:   "Traefik Middleware Refs",
			Status: "fail",
			Detail: "Missing referenced CRD(s): " + strings.Join(missing, "; "),
		}
	}
	if checkedRefs == 0 && len(mws) == 0 && len(transports) == 0 {
		statusDetail := "No Traefik Middleware or ServersTransport CRDs deployed"
		if !targetRunning {
			statusDetail = "Skipped until Traefik is installed"
		}
		return Check{Name: "Traefik Middleware Refs", Status: "skip", Detail: statusDetail}
	}
	return Check{
		Name:   "Traefik Middleware Refs",
		Status: "pass",
		Detail: fmt.Sprintf("All %d Middleware/ServersTransport reference(s) resolved (%d Middleware, %d ServersTransport)", checkedRefs, len(mws), len(transports)),
	}
}

func parseTraefikCRDRef(ref, defaultNS string) (string, string, bool) {
	if !strings.HasSuffix(ref, "@kubernetescrd") {
		return "", "", false
	}
	base := strings.TrimSuffix(ref, "@kubernetescrd")
	// Format generated by kube-migrate: <ns>-<name>
	prefix := defaultNS + "-"
	if strings.HasPrefix(base, prefix) {
		return defaultNS, strings.TrimPrefix(base, prefix), true
	}
	if idx := strings.Index(base, "-"); idx > 0 {
		return base[:idx], base[idx+1:], true
	}
	return defaultNS, base, true
}

func extractConditionMap(obj map[string]interface{}, path ...string) map[string]string {
	out := make(map[string]string)
	slice, found, _ := unstructured.NestedSlice(obj, path...)
	if !found {
		return out
	}
	for _, cRaw := range slice {
		c, ok := cRaw.(map[string]interface{})
		if !ok {
			continue
		}
		t, _ := c["type"].(string)
		s, _ := c["status"].(string)
		if t != "" {
			out[t] = s
		}
	}
	return out
}

// BuildSteps returns phase-appropriate recommended next steps.
func BuildSteps(target, phase string) []string {
	switch phase {
	case "pre-migration":
		if target == "traefik" {
			return []string{
				"Generate migration files (kube-migrate migrate --target traefik)",
				"Review 00-migration-report.md to understand all changes",
				"Install Traefik alongside NGINX (safe — won't affect production traffic)",
			}
		}
		return []string{
			"Generate migration files (kube-migrate migrate --target gateway-api)",
			"Review 00-migration-report.md for a full migration overview",
			"Install Gateway API CRDs (01-install-gateway-api-crds/install.sh)",
			"Install Envoy Gateway alongside NGINX (safe — won't affect production traffic)",
		}
	case "migrating":
		return []string{
			"Apply middleware/policy and route resources",
			"Run HTTP parity validation (kube-migrate validate --compare) against both controllers",
			"Update DNS to the new controller's LoadBalancer IP",
			"Monitor for 24+ hours before cleanup",
		}
	case "post-migration":
		return []string{
			"Monitor application logs and metrics for 24+ hours",
			"Verify all TLS certificates renew correctly",
			"Update any CI/CD pipelines to deploy new resource types",
		}
	}
	return nil
}

func boolToStatus(b bool) string {
	if b {
		return "pass"
	}
	return "fail"
}

func boolToDetail(b bool, pass, fail string) string {
	if b {
		return pass
	}
	return fail
}
