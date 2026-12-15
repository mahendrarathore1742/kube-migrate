package migrator

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kube-migrate/kube-migrate/pkg/analyzer"
	"github.com/kube-migrate/kube-migrate/pkg/generator"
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

// ExternalDNSAnnotations returns sorted external-dns.alpha.kubernetes.io/* annotation keys on ing.
func ExternalDNSAnnotations(ing scanner.IngressInfo) []string {
	var keys []string
	for k := range ing.Annotations {
		if strings.HasPrefix(k, "external-dns.alpha.kubernetes.io/") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// BuildCertManagerCertificates emits cert-manager.io/v1 Certificate CRDs for matching Ingresses that use
// cert-manager.io/cluster-issuer or cert-manager.io/issuer alongside TLS configuration.
func BuildCertManagerCertificates(
	ingresses []scanner.IngressInfo,
	include func(scanner.IngressInfo) bool,
	relDir string,
	category string,
) []generator.GeneratedFile {
	type certKey struct {
		ns     string
		secret string
	}
	seen := make(map[certKey]bool)
	var files []generator.GeneratedFile

	for _, ing := range ingresses {
		if include != nil && !include(ing) {
			continue
		}
		if len(ing.TLS) == 0 {
			continue
		}

		clusterIssuer := strings.TrimSpace(ing.Annotations["cert-manager.io/cluster-issuer"])
		issuer := strings.TrimSpace(ing.Annotations["cert-manager.io/issuer"])
		if clusterIssuer == "" && issuer == "" {
			continue
		}

		issuerKind := "ClusterIssuer"
		issuerName := clusterIssuer
		if issuerName == "" {
			issuerKind = "Issuer"
			issuerName = issuer
		}

		for _, tls := range ing.TLS {
			if tls.SecretName == "" {
				continue
			}
			ck := certKey{ns: ing.Namespace, secret: tls.SecretName}
			if seen[ck] {
				continue
			}
			seen[ck] = true

			dnsNames := tls.Hosts
			if len(dnsNames) == 0 {
				dnsNames = ing.Hosts
			}
			commonName := strings.TrimSpace(ing.Annotations["cert-manager.io/common-name"])

			var b strings.Builder
			fmt.Fprintf(&b, `# NOTE: Remove cert-manager.io/* annotations from legacy NGINX Ingress %s/%s once cutover completes.
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: %s
  namespace: %s
spec:
  secretName: %s
  issuerRef:
    name: %s
    kind: %s
    group: cert-manager.io
`, ing.Namespace, ing.Name, tls.SecretName, ing.Namespace, tls.SecretName, issuerName, issuerKind)

			if commonName != "" {
				fmt.Fprintf(&b, "  commonName: %q\n", commonName)
			}
			if len(dnsNames) > 0 {
				b.WriteString("  dnsNames:\n")
				for _, h := range dnsNames {
					fmt.Fprintf(&b, "    - %q\n", h)
				}
			} else if commonName == "" {
				b.WriteString("  # TODO: populate dnsNames before applying\n  dnsNames: []\n")
			}

			files = append(files, generator.GeneratedFile{
				RelPath:     fmt.Sprintf("%s/cert-%s-%s.yaml", relDir, ing.Namespace, tls.SecretName),
				Content:     b.String(),
				Description: fmt.Sprintf("cert-manager Certificate for %s/%s (Secret %s)", ing.Namespace, ing.Name, tls.SecretName),
				Category:    category,
			})
		}
	}

	return files
}

// SnippetEffects captures decomposed directives from NGINX snippet annotations alongside any remaining manual lines.
type SnippetEffects struct {
	RequestHeaders        map[string]string
	ResponseHeaders       map[string]string
	RemoveResponseHeaders []string
	Redirect              *analyzer.SnippetRedirect
	Rewrite               *analyzer.SnippetRewrite
	UnhandledLines        []string
}

// ExtractIngressSnippets parses configuration-snippet, server-snippet, and snippets annotations
// into a cloned IngressInfo enriched with native annotation equivalents plus SnippetEffects.
func ExtractIngressSnippets(ing scanner.IngressInfo) (scanner.IngressInfo, SnippetEffects) {
	effects := SnippetEffects{
		RequestHeaders:  make(map[string]string),
		ResponseHeaders: make(map[string]string),
	}

	snippetKeys := []string{"configuration-snippet", "server-snippet", "snippets"}
	hasAny := false
	for _, k := range snippetKeys {
		if strings.TrimSpace(ing.NginxAnnotations[k]) != "" {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return ing, effects
	}

	cloned := ing
	cloned.NginxAnnotations = make(map[string]string, len(ing.NginxAnnotations))
	for k, v := range ing.NginxAnnotations {
		cloned.NginxAnnotations[k] = v
	}

	hideSet := make(map[string]bool)
	setIfMissing := func(key, val string) {
		if val == "" {
			return
		}
		if _, exists := cloned.NginxAnnotations[key]; !exists {
			cloned.NginxAnnotations[key] = val
		}
	}

	for _, k := range snippetKeys {
		raw := cloned.NginxAnnotations[k]
		if strings.TrimSpace(raw) == "" {
			continue
		}
		parsed := analyzer.ParseSnippet(raw)
		for hk, hv := range parsed.RequestHeaders {
			effects.RequestHeaders[hk] = hv
		}
		for hk, hv := range parsed.ResponseHeaders {
			effects.ResponseHeaders[hk] = hv
		}
		for _, rh := range parsed.RemoveResponseHeaders {
			hideSet[rh] = true
		}
		setIfMissing("proxy-body-size", parsed.BodySize)
		setIfMissing("proxy-read-timeout", parsed.ReadTimeout)
		setIfMissing("proxy-connect-timeout", parsed.ConnectTimeout)
		setIfMissing("proxy-send-timeout", parsed.SendTimeout)
		if parsed.RedirectToHTTPS {
			setIfMissing("ssl-redirect", "true")
		}
		if parsed.Redirect != nil && effects.Redirect == nil {
			effects.Redirect = parsed.Redirect
		}
		if parsed.Rewrite != nil && effects.Rewrite == nil {
			effects.Rewrite = parsed.Rewrite
		}
		effects.UnhandledLines = append(effects.UnhandledLines, parsed.UnhandledLines...)
	}

	for h := range hideSet {
		effects.RemoveResponseHeaders = append(effects.RemoveResponseHeaders, h)
	}
	sort.Strings(effects.RemoveResponseHeaders)
	return cloned, effects
}

// MergeRequestHeaders combines inline proxy-set-headers with snippet-extracted static request headers.
func MergeRequestHeaders(ing scanner.IngressInfo, snippetHeaders map[string]string) (map[string]string, string) {
	inline, cmRef := ParseProxySetHeaders(ing.NginxAnnotations["proxy-set-headers"])
	if len(snippetHeaders) == 0 {
		return inline, cmRef
	}
	merged := make(map[string]string, len(inline)+len(snippetHeaders))
	for k, v := range inline {
		merged[k] = v
	}
	for k, v := range snippetHeaders {
		if _, exists := merged[k]; !exists {
			merged[k] = v
		}
	}
	return merged, cmRef
}
