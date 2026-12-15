package generator

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// IsKubernetesManifest reports whether YAML content appears to define a Kubernetes resource
// (top-level apiVersion and kind keys, excluding Helm values, shell scripts, and kustomization files).
func IsKubernetesManifest(content string) bool {
	hasAPIVersion := false
	hasKind := false
	isKustomization := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "apiVersion:") {
			hasAPIVersion = true
		}
		if strings.HasPrefix(trimmed, "kind:") {
			hasKind = true
			if strings.TrimSpace(strings.TrimPrefix(trimmed, "kind:")) == "Kustomization" {
				isKustomization = true
			}
		}
	}
	return hasAPIVersion && hasKind && !isKustomization
}

var kustomizeDirPriority = map[string]int{
	"03-gateway":     1,
	"02-middlewares": 2,
	"03-ingresses":   3,
	"04-httproutes":  4,
	"05-policies":    5,
}

// BuildKustomizeFiles generates per-directory and root kustomization.yaml manifests
// covering all Kubernetes YAML resources in files (skipping scripts, docs, and Helm values.yaml).
func BuildKustomizeFiles(files []GeneratedFile) []GeneratedFile {
	byDir := make(map[string][]string)
	for _, f := range files {
		cleanRel := path.Clean(strings.ReplaceAll(f.RelPath, "\\", "/"))
		if !strings.HasSuffix(cleanRel, ".yaml") && !strings.HasSuffix(cleanRel, ".yml") {
			continue
		}
		if !IsKubernetesManifest(f.Content) {
			continue
		}
		dir := path.Dir(cleanRel)
		base := path.Base(cleanRel)
		byDir[dir] = append(byDir[dir], base)
	}

	if len(byDir) == 0 {
		return nil
	}

	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Slice(dirs, func(i, j int) bool {
		pi, okI := kustomizeDirPriority[dirs[i]]
		pj, okJ := kustomizeDirPriority[dirs[j]]
		switch {
		case okI && okJ && pi != pj:
			return pi < pj
		case okI != okJ:
			return okI
		default:
			return dirs[i] < dirs[j]
		}
	})

	var out []GeneratedFile
	var rootResources []string

	for _, dir := range dirs {
		resList := byDir[dir]
		sortKustomizeResources(resList)

		if dir == "." {
			rootResources = append(rootResources, resList...)
			continue
		}

		var b strings.Builder
		b.WriteString("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n")
		for _, r := range resList {
			fmt.Fprintf(&b, "  - %s\n", r)
		}
		out = append(out, GeneratedFile{
			RelPath:     path.Join(dir, "kustomization.yaml"),
			Content:     b.String(),
			Description: fmt.Sprintf("Kustomize bundle for %s/", dir),
			Category:    "guide",
		})
		rootResources = append(rootResources, dir)
	}

	var rootBuilder strings.Builder
	rootBuilder.WriteString("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n")
	for _, r := range rootResources {
		fmt.Fprintf(&rootBuilder, "  - %s\n", r)
	}
	out = append(out, GeneratedFile{
		RelPath:     "kustomization.yaml",
		Content:     rootBuilder.String(),
		Description: "Root Kustomize bundle (kubectl apply -k . / ArgoCD / Flux)",
		Category:    "guide",
	})

	return out
}

func sortKustomizeResources(resources []string) {
	priority := func(name string) int {
		switch {
		case name == "gatewayclass.yaml":
			return 0
		case name == "gateway.yaml":
			return 1
		case strings.HasPrefix(name, "reference-grant-"):
			return 2
		default:
			return 3
		}
	}
	sort.Slice(resources, func(i, j int) bool {
		pi, pj := priority(resources[i]), priority(resources[j])
		if pi != pj {
			return pi < pj
		}
		return resources[i] < resources[j]
	})
}
