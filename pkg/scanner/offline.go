package scanner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
)

type parsedManifests struct {
	ingresses     []networkingv1.Ingress
	configMaps    map[string]corev1.ConfigMap
	defaultClass  string
	controller    ControllerInfo
	configMapArg  string
	hasController bool
}

// ScanManifests parses Kubernetes YAML/JSON files, directories, and/or "-" stdin
// into a ScanResult without requiring a live Kubernetes API server.
func ScanManifests(paths []string, stdin io.Reader, opts ScanOptions) (*ScanResult, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("at least one manifest path or '-' is required")
	}

	cfg := loadConfig()
	ingressClass := opts.IngressClass
	if ingressClass == "" {
		ingressClass = cfg.IngressClass
	}

	parsed := parsedManifests{
		configMaps: make(map[string]corev1.ConfigMap),
		controller: ControllerInfo{Type: "offline", Version: "manifests"},
	}

	for _, p := range paths {
		if p == "-" {
			if stdin == nil {
				return nil, fmt.Errorf("stdin reader is nil for '-' input")
			}
			if err := decodeManifestStream(stdin, "-", &parsed); err != nil {
				return nil, err
			}
			continue
		}

		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", p, err)
		}
		if info.IsDir() {
			var files []string
			err := filepath.WalkDir(p, func(path string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if d.IsDir() {
					return nil
				}
				ext := strings.ToLower(filepath.Ext(path))
				if ext == ".yaml" || ext == ".yml" || ext == ".json" {
					files = append(files, path)
				}
				return nil
			})
			if err != nil {
				return nil, fmt.Errorf("walking %s: %w", p, err)
			}
			sort.Strings(files)
			for _, f := range files {
				if err := decodeManifestFile(f, &parsed); err != nil {
					return nil, err
				}
			}
		} else {
			if err := decodeManifestFile(p, &parsed); err != nil {
				return nil, err
			}
		}
	}

	globalCM := findOfflineConfigMap(parsed)

	ingresses := make([]IngressInfo, 0, len(parsed.ingresses))
	for _, ing := range parsed.ingresses {
		if opts.Namespace != "" && ing.Namespace != opts.Namespace {
			continue
		}
		if ingressClass != "" && !MatchesIngressClass(ing, ingressClass, parsed.defaultClass) {
			continue
		}
		ingresses = append(ingresses, convertIngress(ing, cfg.IgnoreAnnotations))
	}

	return &ScanResult{
		Controller:      parsed.controller,
		GlobalConfigMap: globalCM,
		Ingresses:       ingresses,
	}, nil
}

func decodeManifestFile(path string, parsed *parsedManifests) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return decodeManifestStream(f, path, parsed)
}

func decodeManifestStream(r io.Reader, source string, parsed *parsedManifests) error {
	dec := k8syaml.NewYAMLOrJSONDecoder(r, 4096)
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decoding YAML in %s: %w", source, err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		if err := consumeRawManifest(trimmed, parsed); err != nil {
			return fmt.Errorf("parsing object in %s: %w", source, err)
		}
	}
}

func consumeRawManifest(raw []byte, parsed *parsedManifests) error {
	var meta struct {
		Kind  string            `json:"kind"`
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return err
	}

	// Expand Kubernetes List/IngressList bundles recursively.
	if meta.Kind == "List" || strings.HasSuffix(meta.Kind, "List") {
		for _, item := range meta.Items {
			if len(bytes.TrimSpace(item)) == 0 {
				continue
			}
			if err := consumeRawManifest(item, parsed); err != nil {
				return err
			}
		}
		return nil
	}

	switch meta.Kind {
	case "Ingress":
		var ing networkingv1.Ingress
		if err := json.Unmarshal(raw, &ing); err != nil {
			return err
		}
		if ing.Namespace == "" {
			ing.Namespace = "default"
		}
		parsed.ingresses = append(parsed.ingresses, ing)
	case "IngressClass":
		var ic networkingv1.IngressClass
		if err := json.Unmarshal(raw, &ic); err != nil {
			return err
		}
		if ic.Annotations["ingressclass.kubernetes.io/is-default-class"] == "true" {
			parsed.defaultClass = ic.Name
		}
	case "ConfigMap":
		var cm corev1.ConfigMap
		if err := json.Unmarshal(raw, &cm); err != nil {
			return err
		}
		if cm.Namespace == "" {
			cm.Namespace = "default"
		}
		if cm.Name != "" {
			parsed.configMaps[cm.Namespace+"/"+cm.Name] = cm
		}
	case "Deployment":
		var deploy appsv1.Deployment
		if err := json.Unmarshal(raw, &deploy); err != nil {
			return err
		}
		if deploy.Namespace == "" {
			deploy.Namespace = "default"
		}
		ctrl := matchDeployment(deploy)
		if !parsed.hasController && ctrl.Type != "unknown" {
			ctrl.Namespace = deploy.Namespace
			ctrl.PodName = deploy.Name
			parsed.controller = ctrl
			parsed.configMapArg = extractConfigMapArg(deploy.Spec.Template.Spec.Containers, deploy.Namespace)
			parsed.hasController = true
		}
	}
	return nil
}

func findOfflineConfigMap(parsed parsedManifests) *ControllerConfigMap {
	if len(parsed.configMaps) == 0 {
		return nil
	}

	var keys []string
	if parsed.configMapArg != "" {
		if strings.Contains(parsed.configMapArg, "/") {
			keys = append(keys, parsed.configMapArg)
		} else {
			keys = append(keys, parsed.controller.Namespace+"/"+parsed.configMapArg)
		}
	}
	for _, ns := range []string{parsed.controller.Namespace, "ingress-nginx", "default"} {
		if ns == "" {
			continue
		}
		keys = append(keys, ns+"/ingress-nginx-controller", ns+"/nginx-configuration")
	}

	for _, k := range keys {
		if cm, ok := parsed.configMaps[k]; ok && len(cm.Data) > 0 {
			dataCopy := make(map[string]string, len(cm.Data))
			for dk, dv := range cm.Data {
				dataCopy[dk] = dv
			}
			return &ControllerConfigMap{
				Namespace: cm.Namespace,
				Name:      cm.Name,
				Data:      dataCopy,
			}
		}
	}
	return nil
}
