package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const nginxAnnotationPrefix = "nginx.ingress.kubernetes.io/"

// Scanner connects to a Kubernetes cluster and discovers Ingress resources.
type Scanner struct {
	clientset kubernetes.Interface
	dynClient dynamic.Interface
	config    Config
}

// Clientset returns the underlying concrete Kubernetes clientset when available.
func (s *Scanner) Clientset() *kubernetes.Clientset {
	cs, _ := s.clientset.(*kubernetes.Clientset)
	return cs
}

// Client returns the Kubernetes client interface (works with real and fake clientsets).
func (s *Scanner) Client() kubernetes.Interface {
	return s.clientset
}

// Dynamic returns the Kubernetes dynamic client for inspecting CRDs (Gateways, HTTPRoutes, Traefik CRDs, etc.).
func (s *Scanner) Dynamic() dynamic.Interface {
	return s.dynClient
}

// NewScannerWithClients creates a Scanner backed by pre-constructed Kubernetes interfaces (primarily for testing).
func NewScannerWithClients(cs kubernetes.Interface, dyn dynamic.Interface) *Scanner {
	return &Scanner{
		clientset: cs,
		dynClient: dyn,
		config:    loadConfig(),
	}
}

// NewScanner creates a scanner connected to the cluster.
func NewScanner(kubeconfigPath, kubecontext string) (*Scanner, error) {
	cfg, err := buildConfig(kubeconfigPath, kubecontext)
	if err != nil {
		return nil, fmt.Errorf("building kubeconfig: %w", err)
	}

	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating kubernetes client: %w", err)
	}

	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}

	return &Scanner{
		clientset: cs,
		dynClient: dyn,
		config:    loadConfig(),
	}, nil
}

// Scan enumerates Ingress resources (applying config defaults), detects the controller, and returns results.
func (s *Scanner) Scan(namespace string) (*ScanResult, error) {
	return s.ScanWithOptions(ScanOptions{
		Namespace:           namespace,
		IngressClass:        s.config.IngressClass,
		ControllerNamespace: s.config.ControllerNamespace,
	})
}

// ScanWithOptions enumerates Ingress resources filtered by ScanOptions and detects the controller and ConfigMap.
func (s *Scanner) ScanWithOptions(opts ScanOptions) (*ScanResult, error) {
	ctx := context.Background()

	ingressClass := opts.IngressClass
	if ingressClass == "" {
		ingressClass = s.config.IngressClass
	}
	ctrlNS := opts.ControllerNamespace
	if ctrlNS == "" {
		ctrlNS = s.config.ControllerNamespace
	}

	// Detect controller & optional global ingress-nginx ConfigMap
	controller, cmArg, err := s.detectControllerWithNamespace(ctx, ctrlNS)
	if err != nil {
		controller = ControllerInfo{Type: "unknown", Version: "unknown"}
	}
	globalConfigMap := s.detectGlobalConfigMap(ctx, controller, cmArg)

	// List ingresses
	ingList, err := s.clientset.NetworkingV1().Ingresses(opts.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing ingresses: %w", err)
	}

	defaultClass := ""
	if ingressClass != "" {
		defaultClass = s.findDefaultIngressClass(ctx)
	}

	ingresses := make([]IngressInfo, 0, len(ingList.Items))
	for _, ing := range ingList.Items {
		if ingressClass != "" && !MatchesIngressClass(ing, ingressClass, defaultClass) {
			continue
		}
		info := convertIngress(ing, s.config.IgnoreAnnotations)
		ingresses = append(ingresses, info)
	}

	return &ScanResult{
		Controller:      controller,
		GlobalConfigMap: globalConfigMap,
		Ingresses:       ingresses,
	}, nil
}

// FindDefaultIngressClass inspects NetworkingV1 IngressClasses for the cluster default class.
func (s *Scanner) FindDefaultIngressClass(ctx context.Context) string {
	return s.findDefaultIngressClass(ctx)
}

func (s *Scanner) findDefaultIngressClass(ctx context.Context) string {
	list, err := s.clientset.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return ""
	}
	for _, ic := range list.Items {
		if ic.Annotations["ingressclass.kubernetes.io/is-default-class"] == "true" {
			return ic.Name
		}
	}
	return ""
}

// MatchesIngressClass reports whether an Ingress matches targetClass (considering defaultClass when omitted).
func MatchesIngressClass(ing networkingv1.Ingress, targetClass, defaultClass string) bool {
	cls := ""
	if ing.Spec.IngressClassName != nil {
		cls = *ing.Spec.IngressClassName
	}
	if cls == "" {
		cls = ing.Annotations["kubernetes.io/ingress.class"]
	}
	if cls == "" {
		return defaultClass != "" && defaultClass == targetClass
	}
	return cls == targetClass
}

func convertIngress(ing networkingv1.Ingress, ignorePrefixes []string) IngressInfo {
	info := IngressInfo{
		Namespace:        ing.Namespace,
		Name:             ing.Name,
		Annotations:      ing.Annotations,
		NginxAnnotations: make(map[string]string),
	}

	if ing.Spec.IngressClassName != nil {
		info.IngressClassName = *ing.Spec.IngressClassName
	}

	// Extract NGINX-specific annotations
	for k, v := range ing.Annotations {
		if strings.HasPrefix(k, nginxAnnotationPrefix) {
			shortKey := strings.TrimPrefix(k, nginxAnnotationPrefix)
			if !shouldIgnoreAnnotation(shortKey, ignorePrefixes) {
				info.NginxAnnotations[shortKey] = v
			}
		}
	}

	// Extract hosts
	hostSet := make(map[string]bool)
	for _, rule := range ing.Spec.Rules {
		if rule.Host != "" {
			hostSet[rule.Host] = true
		}
	}
	// Sort hosts for deterministic output
	sortedHosts := make([]string, 0, len(hostSet))
	for h := range hostSet {
		sortedHosts = append(sortedHosts, h)
	}
	sort.Strings(sortedHosts)
	info.Hosts = sortedHosts

	// Extract TLS
	for _, tls := range ing.Spec.TLS {
		info.TLS = append(info.TLS, TLSInfo{
			Hosts:      tls.Hosts,
			SecretName: tls.SecretName,
		})
	}

	// Extract rules
	for _, rule := range ing.Spec.Rules {
		ri := RuleInfo{Host: rule.Host}
		if rule.HTTP != nil {
			for _, path := range rule.HTTP.Paths {
				pi := PathInfo{
					Path: path.Path,
				}
				if path.PathType != nil {
					pi.PathType = string(*path.PathType)
				}
				if path.Backend.Service != nil {
					pi.ServiceName = path.Backend.Service.Name
					if path.Backend.Service.Port.Number != 0 {
						pi.ServicePort = path.Backend.Service.Port.Number
					} else if path.Backend.Service.Port.Name != "" {
						pi.ServicePortName = path.Backend.Service.Port.Name
					}
				}
				ri.Paths = append(ri.Paths, pi)
			}
		}
		info.Rules = append(info.Rules, ri)
	}

	// Preserve defaultBackend when no HTTP rules are present
	if len(info.Rules) == 0 && ing.Spec.DefaultBackend != nil && ing.Spec.DefaultBackend.Service != nil {
		pi := PathInfo{
			Path:        "/",
			PathType:    "Prefix",
			ServiceName: ing.Spec.DefaultBackend.Service.Name,
		}
		if ing.Spec.DefaultBackend.Service.Port.Number != 0 {
			pi.ServicePort = ing.Spec.DefaultBackend.Service.Port.Number
		} else if ing.Spec.DefaultBackend.Service.Port.Name != "" {
			pi.ServicePortName = ing.Spec.DefaultBackend.Service.Port.Name
		}
		info.Rules = append(info.Rules, RuleInfo{
			Paths: []PathInfo{pi},
		})
	}

	info.Complexity = classifyComplexity(info.NginxAnnotations)

	return info
}

// classifyComplexity assigns a complexity tier based on annotation usage.
func classifyComplexity(nginx map[string]string) string {
	if len(nginx) == 0 {
		return "simple"
	}

	unsupported := map[string]bool{
		"proxy-body-size":         true,
		"client-body-buffer-size": true,
		"snippets":                true,
		"lua-resty-waf":           true,
		"modsecurity-snippet":     true,
	}

	complex := map[string]bool{
		"auth-url":               true,
		"auth-response-headers":  true,
		"canary":                 true,
		"canary-weight":          true,
		"limit-rps":              true,
		"limit-connections":      true,
		"rewrite-target":         true,
		"use-regex":              true,
		"affinity":               true,
		"whitelist-source-range": true,
		"denylist-source-range":  true,
		"proxy-read-timeout":     true,
		"proxy-connect-timeout":  true,
	}

	for k := range nginx {
		if unsupported[k] {
			return "complex"
		}
	}
	for k := range nginx {
		if complex[k] {
			return "moderate"
		}
	}
	return "simple"
}

func buildConfig(kubeconfigPath, kubecontext string) (*rest.Config, error) {
	if kubeconfigPath == "" {
		kubeconfigPath = os.Getenv("KUBECONFIG")
	}
	if kubeconfigPath == "" {
		home, _ := os.UserHomeDir()
		kubeconfigPath = filepath.Join(home, ".kube", "config")
	}

	loadingRules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfigPath}
	overrides := &clientcmd.ConfigOverrides{}
	if kubecontext != "" {
		overrides.CurrentContext = kubecontext
	}

	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
}
