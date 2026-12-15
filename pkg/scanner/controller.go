package scanner

import (
	"context"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// detectControllerWithNamespace identifies the active ingress controller by inspecting
// deployments in preferredNS (if provided) and common controller namespaces.
func (s *Scanner) detectControllerWithNamespace(ctx context.Context, preferredNS string) (ControllerInfo, string, error) {
	defaults := []string{
		"ingress-nginx",
		"traefik",
		"traefik-system",
		"envoy-gateway-system",
		"kube-system",
		"default",
	}

	var namespaces []string
	seen := make(map[string]bool)
	if preferredNS != "" {
		namespaces = append(namespaces, preferredNS)
		seen[preferredNS] = true
	}
	for _, ns := range defaults {
		if !seen[ns] {
			seen[ns] = true
			namespaces = append(namespaces, ns)
		}
	}

	for _, ns := range namespaces {
		controller, cmArg, err := s.detectInNamespace(ctx, ns)
		if err == nil && controller.Type != "unknown" {
			return controller, cmArg, nil
		}
	}

	return ControllerInfo{
		Type:    "unknown",
		Version: "unknown",
	}, "", fmt.Errorf("no ingress controller detected")
}

// detectInNamespace checks a specific namespace for ingress controller deployments.
func (s *Scanner) detectInNamespace(ctx context.Context, namespace string) (ControllerInfo, string, error) {
	deployList, err := s.clientset.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return ControllerInfo{Type: "unknown", Version: "unknown"}, "", err
	}

	for _, deploy := range deployList.Items {
		controller := matchDeployment(deploy)
		if controller.Type != "unknown" {
			controller.Namespace = namespace
			controller.PodName = getControllerPodName(deploy)
			cmArg := extractConfigMapArg(deploy.Spec.Template.Spec.Containers, namespace)
			return controller, cmArg, nil
		}
	}

	return ControllerInfo{Type: "unknown", Version: "unknown"}, "", fmt.Errorf("no controller found in %s", namespace)
}

func extractConfigMapArg(containers []corev1.Container, defaultNS string) string {
	for _, c := range containers {
		for i, arg := range c.Args {
			var raw string
			switch {
			case strings.HasPrefix(arg, "--configmap="):
				raw = strings.TrimPrefix(arg, "--configmap=")
			case arg == "--configmap" && i+1 < len(c.Args):
				raw = c.Args[i+1]
			}
			if raw != "" {
				return strings.ReplaceAll(strings.TrimSpace(raw), "$(POD_NAMESPACE)", defaultNS)
			}
		}
	}
	return ""
}

func (s *Scanner) detectGlobalConfigMap(ctx context.Context, ctrl ControllerInfo, cmArg string) *ControllerConfigMap {
	if s.clientset == nil || ctrl.Type != "nginx" {
		return nil
	}

	type cmKey struct {
		ns   string
		name string
	}
	var candidates []cmKey
	seen := make(map[cmKey]bool)
	addCandidate := func(ns, name string) {
		if ns == "" || name == "" {
			return
		}
		k := cmKey{ns: ns, name: name}
		if !seen[k] {
			seen[k] = true
			candidates = append(candidates, k)
		}
	}

	if cmArg != "" {
		if parts := strings.SplitN(cmArg, "/", 2); len(parts) == 2 {
			addCandidate(parts[0], parts[1])
		} else {
			addCandidate(ctrl.Namespace, cmArg)
		}
	}
	addCandidate(ctrl.Namespace, "ingress-nginx-controller")
	addCandidate(ctrl.Namespace, "nginx-configuration")

	for _, c := range candidates {
		cm, err := s.clientset.CoreV1().ConfigMaps(c.ns).Get(ctx, c.name, metav1.GetOptions{})
		if err != nil || len(cm.Data) == 0 {
			continue
		}
		dataCopy := make(map[string]string, len(cm.Data))
		for k, v := range cm.Data {
			dataCopy[k] = v
		}
		return &ControllerConfigMap{
			Namespace: cm.Namespace,
			Name:      cm.Name,
			Data:      dataCopy,
		}
	}
	return nil
}

// matchDeployment checks if a deployment matches known ingress controller patterns.
func matchDeployment(deploy appsv1.Deployment) ControllerInfo {
	name := strings.ToLower(deploy.Name)
	labels := deploy.Labels

	// NGINX Ingress Controller
	if strings.Contains(name, "ingress-nginx") ||
		labels["app.kubernetes.io/name"] == "ingress-nginx" ||
		labels["app"] == "ingress-nginx" {
		return ControllerInfo{
			Type:    "nginx",
			Version: extractVersion(deploy.Spec.Template.Spec.Containers),
			PodName: deploy.Name,
		}
	}

	// Traefik
	if strings.Contains(name, "traefik") ||
		labels["app.kubernetes.io/name"] == "traefik" ||
		labels["app"] == "traefik" {
		return ControllerInfo{
			Type:    "traefik",
			Version: extractVersion(deploy.Spec.Template.Spec.Containers),
			PodName: deploy.Name,
		}
	}

	// Envoy Gateway
	if strings.Contains(name, "envoy-gateway") ||
		strings.Contains(name, "gateway") && strings.Contains(name, "envoy") ||
		labels["app.kubernetes.io/name"] == "envoy-gateway" {
		return ControllerInfo{
			Type:    "envoy-gateway",
			Version: extractVersion(deploy.Spec.Template.Spec.Containers),
			PodName: deploy.Name,
		}
	}

	// HAProxy Ingress
	if strings.Contains(name, "haproxy") &&
		(strings.Contains(name, "ingress") || strings.Contains(name, "controller")) {
		return ControllerInfo{
			Type:    "haproxy",
			Version: extractVersion(deploy.Spec.Template.Spec.Containers),
			PodName: deploy.Name,
		}
	}

	// Istio
	if strings.Contains(name, "istio-ingress") ||
		labels["app"] == "istio-ingressgateway" {
		return ControllerInfo{
			Type:    "istio",
			Version: extractVersion(deploy.Spec.Template.Spec.Containers),
			PodName: deploy.Name,
		}
	}

	return ControllerInfo{Type: "unknown", Version: "unknown"}
}

// extractVersion attempts to extract version from container images.
func extractVersion(containers []corev1.Container) string {
	for _, c := range containers {
		parts := strings.Split(c.Image, ":")
		if len(parts) == 2 {
			version := parts[1]
			// Clean up version string
			if idx := strings.IndexAny(version, "-+"); idx > 0 {
				version = version[:idx]
			}
			return version
		}
	}
	return "unknown"
}

// getControllerPodName returns the deployment name as a base for pod lookup.
func getControllerPodName(deploy appsv1.Deployment) string {
	return deploy.Name
}
