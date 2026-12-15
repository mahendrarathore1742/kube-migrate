package validator

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
)

// ParityResult captures a single HTTP/HTTPS response comparison between NGINX and the target controller.
type ParityResult struct {
	Host        string `json:"host"`
	Path        string `json:"path"`
	Scheme      string `json:"scheme"`
	OldStatus   int    `json:"oldStatus,omitempty"`
	NewStatus   int    `json:"newStatus,omitempty"`
	OldLocation string `json:"oldLocation,omitempty"`
	NewLocation string `json:"newLocation,omitempty"`
	Status      string `json:"status"` // pass | fail | skip
	Detail      string `json:"detail"`
}

func runHTTPParity(ctx context.Context, ingresses []networkingv1.Ingress, discoveredOldAddr, discoveredNewAddr string, opts Options) (Check, []ParityResult) {
	oldAddr := strings.TrimSpace(opts.OldAddress)
	if oldAddr == "" {
		oldAddr = discoveredOldAddr
	}
	newAddr := strings.TrimSpace(opts.NewAddress)
	if newAddr == "" {
		newAddr = discoveredNewAddr
	}

	if oldAddr == "" || newAddr == "" {
		return Check{
			Name:   "HTTP Parity",
			Status: "skip",
			Detail: fmt.Sprintf("Missing LoadBalancer/override IP for comparison (old=%q, new=%q)", oldAddr, newAddr),
		}, nil
	}

	targets := collectProbeTargets(ingresses)
	if len(targets) == 0 {
		return Check{
			Name:   "HTTP Parity",
			Status: "skip",
			Detail: "No concrete host/path Ingress rules found to probe",
		}, nil
	}

	timeout := opts.RequestTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	clientFn := opts.HTTPClientFn
	if clientFn == nil {
		clientFn = defaultParityHTTPClient
	}
	oldClient := clientFn(oldAddr, opts.InsecureTLS, timeout)
	newClient := clientFn(newAddr, opts.InsecureTLS, timeout)

	results := make([]ParityResult, 0, len(targets))
	passCount := 0
	failCount := 0
	for _, tgt := range targets {
		res := probeAndCompare(ctx, tgt, oldClient, newClient)
		switch res.Status {
		case "pass":
			passCount++
		case "fail":
			failCount++
		}
		results = append(results, res)
	}

	if failCount > 0 {
		return Check{
			Name:   "HTTP Parity",
			Status: "fail",
			Detail: fmt.Sprintf("%d matched, %d mismatched across %d probed route(s)", passCount, failCount, len(results)),
		}, results
	}
	if passCount == 0 {
		return Check{
			Name:   "HTTP Parity",
			Status: "skip",
			Detail: fmt.Sprintf("All %d route(s) skipped (wildcard host or regex path)", len(results)),
		}, results
	}
	return Check{
		Name:   "HTTP Parity",
		Status: "pass",
		Detail: fmt.Sprintf("%d/%d concrete route(s) match between NGINX (%s) and target (%s)", passCount, passCount, oldAddr, newAddr),
	}, results
}

type probeTarget struct {
	Scheme string
	Host   string
	Path   string
	Skip   string
}

func collectProbeTargets(ingresses []networkingv1.Ingress) []probeTarget {
	type key struct {
		scheme string
		host   string
		path   string
	}
	seen := make(map[key]bool)
	var out []probeTarget

	for _, ing := range ingresses {
		tlsHosts := make(map[string]bool)
		for _, t := range ing.Spec.TLS {
			for _, h := range t.Hosts {
				tlsHosts[h] = true
			}
		}

		for _, rule := range ing.Spec.Rules {
			host := rule.Host
			if host == "" {
				continue
			}
			scheme := "http"
			if tlsHosts[host] {
				scheme = "https"
			}
			paths := []string{"/"}
			if rule.HTTP != nil && len(rule.HTTP.Paths) > 0 {
				paths = paths[:0]
				for _, p := range rule.HTTP.Paths {
					path := p.Path
					if path == "" {
						path = "/"
					}
					paths = append(paths, path)
				}
			}

			for _, path := range paths {
				k := key{scheme: scheme, host: host, path: path}
				if seen[k] {
					continue
				}
				seen[k] = true

				skipReason := ""
				if strings.HasPrefix(host, "*.") {
					skipReason = "wildcard host requires concrete subdomain"
				} else if strings.ContainsAny(path, "()|[]^$") || strings.Contains(path, ".*") {
					skipReason = "regex path skipped"
				}
				out = append(out, probeTarget{
					Scheme: scheme,
					Host:   host,
					Path:   path,
					Skip:   skipReason,
				})
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		if out[i].Scheme != out[j].Scheme {
			return out[i].Scheme < out[j].Scheme
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func probeAndCompare(ctx context.Context, tgt probeTarget, oldClient, newClient *http.Client) ParityResult {
	res := ParityResult{
		Host:   tgt.Host,
		Path:   tgt.Path,
		Scheme: tgt.Scheme,
	}
	if tgt.Skip != "" {
		res.Status = "skip"
		res.Detail = tgt.Skip
		return res
	}

	targetURL := fmt.Sprintf("%s://%s%s", tgt.Scheme, tgt.Host, tgt.Path)
	oldStatus, oldLoc, oldErr := doProbe(ctx, oldClient, targetURL)
	newStatus, newLoc, newErr := doProbe(ctx, newClient, targetURL)

	res.OldStatus = oldStatus
	res.NewStatus = newStatus
	res.OldLocation = oldLoc
	res.NewLocation = newLoc

	if oldErr != nil || newErr != nil {
		res.Status = "fail"
		res.Detail = fmt.Sprintf("probe error (old=%v, new=%v)", oldErr, newErr)
		return res
	}

	if oldStatus != newStatus {
		res.Status = "fail"
		res.Detail = fmt.Sprintf("status mismatch: NGINX=%d, target=%d", oldStatus, newStatus)
		return res
	}
	if oldLoc != newLoc {
		res.Status = "fail"
		res.Detail = fmt.Sprintf("Location redirect mismatch: NGINX=%q, target=%q", oldLoc, newLoc)
		return res
	}

	res.Status = "pass"
	res.Detail = fmt.Sprintf("matched HTTP %d", newStatus)
	return res
}

func doProbe(ctx context.Context, client *http.Client, targetURL string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location"), nil
}

func defaultParityHTTPClient(targetAddr string, insecure bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialTarget := targetAddr
			if _, _, err := net.SplitHostPort(targetAddr); err != nil {
				_, port, splitErr := net.SplitHostPort(addr)
				if splitErr != nil || port == "" {
					port = "80"
				}
				dialTarget = net.JoinHostPort(targetAddr, port)
			}
			return dialer.DialContext(ctx, network, dialTarget)
		},
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: insecure, //nolint:gosec // user-controlled opt-in for pre-cutover testing
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
