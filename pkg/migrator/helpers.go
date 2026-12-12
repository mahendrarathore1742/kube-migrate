package migrator

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

// IngressKey uniquely identifies an Ingress by namespace and name.
type IngressKey struct {
	Namespace string
	Name      string
}

// RouteMatchKey identifies a rule path under a host for canary pairing.
type RouteMatchKey struct {
	Host string
	Path string
}

// CanaryAttachment describes a weighted canary backend paired with a primary route.
type CanaryAttachment struct {
	Ingress scanner.IngressInfo
	Path    scanner.PathInfo
	Weight  int
}

// CanaryPlan captures weighted canary merges and annotations across scanned Ingresses.
type CanaryPlan struct {
	MergedWeighted map[IngressKey]bool
	PrimaryTargets map[IngressKey]map[RouteMatchKey][]CanaryAttachment
	PrimaryNotes   map[IngressKey][]string
}

// BuildCanaryPlans pairs weighted canary Ingresses with matching primary Ingresses in the same namespace.
func BuildCanaryPlans(ingresses []scanner.IngressInfo) CanaryPlan {
	plan := CanaryPlan{
		MergedWeighted: make(map[IngressKey]bool),
		PrimaryTargets: make(map[IngressKey]map[RouteMatchKey][]CanaryAttachment),
		PrimaryNotes:   make(map[IngressKey][]string),
	}

	for _, canaryIng := range ingresses {
		if canaryIng.NginxAnnotations["canary"] != "true" {
			continue
		}

		hasHeader := strings.TrimSpace(canaryIng.NginxAnnotations["canary-by-header"]) != ""
		hasCookie := strings.TrimSpace(canaryIng.NginxAnnotations["canary-by-cookie"]) != ""
		hasHeaderOrCookie := hasHeader || hasCookie

		weight, validWeight := ParseNonNegativeInt(canaryIng.NginxAnnotations["canary-weight"])
		if validWeight && weight > 100 {
			weight = 100
		}

		if !hasHeaderOrCookie || (validWeight && weight > 0) {
			if !validWeight {
				weight = 0
			}
			cKey := IngressKey{Namespace: canaryIng.Namespace, Name: canaryIng.Name}
			if primaryKey, attached := attachCanaryToPrimary(canaryIng, weight, ingresses, plan.PrimaryTargets); attached {
				if !hasHeaderOrCookie {
					plan.MergedWeighted[cKey] = true
				}
				plan.PrimaryNotes[primaryKey] = append(plan.PrimaryNotes[primaryKey],
					fmt.Sprintf("Merged weighted canary %s/%s (%d%% traffic) into matching route", canaryIng.Namespace, canaryIng.Name, weight))
			}
		}
	}

	return plan
}

func attachCanaryToPrimary(
	canaryIng scanner.IngressInfo,
	weight int,
	ingresses []scanner.IngressInfo,
	targets map[IngressKey]map[RouteMatchKey][]CanaryAttachment,
) (IngressKey, bool) {
	canaryPaths := make(map[RouteMatchKey]scanner.PathInfo)
	for _, r := range canaryIng.Rules {
		for _, p := range r.Paths {
			canaryPaths[RouteMatchKey{Host: r.Host, Path: NormalizeIngressPath(p.Path)}] = p
		}
	}
	if len(canaryPaths) == 0 {
		return IngressKey{}, false
	}

	for _, candidate := range ingresses {
		if candidate.Namespace != canaryIng.Namespace || candidate.NginxAnnotations["canary"] == "true" {
			continue
		}
		pKey := IngressKey{Namespace: candidate.Namespace, Name: candidate.Name}
		matched := false
		for _, r := range candidate.Rules {
			for _, p := range r.Paths {
				mk := RouteMatchKey{Host: r.Host, Path: NormalizeIngressPath(p.Path)}
				cPath, ok := canaryPaths[mk]
				if !ok {
					continue
				}
				if targets[pKey] == nil {
					targets[pKey] = make(map[RouteMatchKey][]CanaryAttachment)
				}
				targets[pKey][mk] = append(targets[pKey][mk], CanaryAttachment{
					Ingress: canaryIng,
					Path:    cPath,
					Weight:  weight,
				})
				matched = true
			}
		}
		if matched {
			return pKey, true
		}
	}
	return IngressKey{}, false
}

// SplitTrimCSV splits a comma-separated string and drops empty elements.
func SplitTrimCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ParsePositiveInt parses a strictly positive base-10 integer.
func ParsePositiveInt(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// ParseNonNegativeInt parses a non-negative base-10 integer.
func ParseNonNegativeInt(raw string) (int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// ParseHSTSMaxAge parses an hsts-max-age value (plain seconds or with optional "s" suffix).
func ParseHSTSMaxAge(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimSuffix(strings.ToLower(trimmed), "s")
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// HSTSEnabled reports whether HSTS should be emitted for an Ingress.
func HSTSEnabled(ing scanner.IngressInfo) bool {
	if raw, ok := ing.NginxAnnotations["hsts"]; ok {
		val := strings.ToLower(strings.TrimSpace(raw))
		if val == "false" {
			return false
		}
		if val == "true" {
			return true
		}
	}
	if _, ok := ParseHSTSMaxAge(ing.NginxAnnotations["hsts-max-age"]); ok {
		return true
	}
	return ing.NginxAnnotations["hsts-include-subdomains"] == "true" || ing.NginxAnnotations["hsts-preload"] == "true"
}

// NormalizeDuration normalizes NGINX integer seconds ("60") or Go durations ("60s", "1m").
func NormalizeDuration(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if secs, err := strconv.Atoi(trimmed); err == nil {
		if secs <= 0 {
			return "", false
		}
		return fmt.Sprintf("%ds", secs), true
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d <= 0 {
		return "", false
	}
	return trimmed, true
}

// ParseNginxByteSize converts NGINX size strings (e.g. "0", "10m", "512k", "1g", "1048576") to bytes.
func ParseNginxByteSize(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	lower := strings.ToLower(trimmed)

	byteUnits := []struct {
		suffix string
		mult   int64
	}{
		{"gi", 1024 * 1024 * 1024},
		{"gb", 1024 * 1024 * 1024},
		{"g", 1024 * 1024 * 1024},
		{"mi", 1024 * 1024},
		{"mb", 1024 * 1024},
		{"m", 1024 * 1024},
		{"ki", 1024},
		{"kb", 1024},
		{"k", 1024},
	}

	var mult int64 = 1
	numStr := lower
	for _, u := range byteUnits {
		if strings.HasSuffix(lower, u.suffix) {
			mult = u.mult
			numStr = strings.TrimSuffix(lower, u.suffix)
			break
		}
	}

	val, err := strconv.ParseInt(strings.TrimSpace(numStr), 10, 64)
	if err != nil || val < 0 {
		return 0, false
	}
	return val * mult, true
}

// ParseProxySetHeaders extracts inline Key: Value / Key=Value headers, or returns a ConfigMap reference.
func ParseProxySetHeaders(raw string) (map[string]string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, ""
	}
	// If no '=' or ':' exists, treat it as an ingress-nginx ConfigMap reference (e.g. "default/custom-headers").
	if !strings.ContainsAny(trimmed, ":=") {
		return nil, trimmed
	}

	headers := make(map[string]string)
	lines := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == '\n' || r == ';'
	})
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var k, v string
		if idx := strings.IndexAny(line, ":="); idx > 0 {
			k = strings.TrimSpace(line[:idx])
			v = strings.TrimSpace(line[idx+1:])
		}
		if k != "" {
			headers[k] = v
		}
	}
	if len(headers) == 0 {
		return nil, trimmed
	}
	return headers, ""
}

// NormalizeIngressPath returns "/" when path is empty.
func NormalizeIngressPath(path string) string {
	if path == "" {
		return "/"
	}
	return path
}
