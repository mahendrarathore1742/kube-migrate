package analyzer

import (
	"strings"
	"testing"

	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

func TestParseSnippet_StaticAndConditional(t *testing.T) {
	snippet := `
# Add security headers
add_header X-Frame-Options "DENY" always;
more_set_headers "Content-Security-Policy: default-src 'self'; img-src *";
proxy_set_header X-Internal-Token "tok-123";
proxy_hide_header X-Powered-By;
client_max_body_size 25m;
proxy_read_timeout 45s;
rewrite ^/old/(.*)$ /new/$1 break;

# Conditional block must NOT be unwrapped unconditionally
if ($http_user_agent ~* bot) {
  return 403;
}
`
	res := ParseSnippet(snippet)
	if res.ResponseHeaders["X-Frame-Options"] != "DENY" {
		t.Errorf("expected X-Frame-Options=DENY, got %+v", res.ResponseHeaders)
	}
	if res.ResponseHeaders["Content-Security-Policy"] != "default-src 'self'; img-src *" {
		t.Errorf("expected CSP semicolon inside quotes preserved, got %+v", res.ResponseHeaders)
	}
	if res.RequestHeaders["X-Internal-Token"] != "tok-123" {
		t.Errorf("expected static request header, got %+v", res.RequestHeaders)
	}
	if len(res.RemoveResponseHeaders) != 1 || res.RemoveResponseHeaders[0] != "X-Powered-By" {
		t.Errorf("expected RemoveResponseHeaders=[X-Powered-By], got %+v", res.RemoveResponseHeaders)
	}
	if res.BodySize != "25m" || res.ReadTimeout != "45s" {
		t.Errorf("expected BodySize=25m ReadTimeout=45s, got %q %q", res.BodySize, res.ReadTimeout)
	}
	if res.Rewrite == nil || res.Rewrite.Regex != "^/old/(.*)$" || res.Rewrite.Replacement != "/new/$1" {
		t.Errorf("expected parsed rewrite, got %+v", res.Rewrite)
	}
	if len(res.UnhandledLines) < 2 {
		t.Errorf("expected conditional if block preserved in UnhandledLines, got %+v", res.UnhandledLines)
	}
	for _, u := range res.UnhandledLines {
		if strings.Contains(u, "X-Frame-Options") || strings.Contains(u, "client_max_body_size") {
			t.Errorf("clean directive unexpectedly flagged unhandled: %q", u)
		}
	}
}

func TestParseSnippet_Redirects(t *testing.T) {
	httpsRes := ParseSnippet("return 301 https://$host$request_uri;")
	if !httpsRes.RedirectToHTTPS || len(httpsRes.UnhandledLines) != 0 {
		t.Errorf("expected HTTPS canonical redirect recognized cleanly: %+v", httpsRes)
	}

	extRes := ParseSnippet("return 301 https://new.example.com/v2;")
	if extRes.Redirect == nil || extRes.Redirect.StatusCode != 301 || extRes.Redirect.URL != "https://new.example.com/v2" {
		t.Errorf("expected static redirect parsed, got %+v", extRes)
	}
}

func TestAnalyze_SnippetDecompositionStatus(t *testing.T) {
	scan := &scanner.ScanResult{
		Ingresses: []scanner.IngressInfo{
			{
				Namespace: "prod",
				Name:      "clean-snippet",
				NginxAnnotations: map[string]string{
					"configuration-snippet": "add_header X-Content-Type-Options nosniff;\nproxy_read_timeout 60s;",
				},
			},
			{
				Namespace: "prod",
				Name:      "mixed-snippet",
				NginxAnnotations: map[string]string{
					"server-snippet": "add_header X-Frame-Options DENY;\nset $foo bar;",
				},
			},
		},
	}

	report := NewAnalyzer("traefik").Analyze(scan)
	if report.Summary.NeedsWorkaround != 1 || report.Summary.HasUnsupported != 1 {
		t.Fatalf("expected 1 workaround (fully decomposed snippet) and 1 unsupported (mixed), got %+v", report.Summary)
	}

	clean := report.IngressReports[0].Mappings[0]
	if clean.Status != "partial" || !strings.Contains(clean.TargetResource, "Headers") || !strings.Contains(clean.TargetResource, "ServersTransport") {
		t.Errorf("unexpected clean snippet mapping: %+v", clean)
	}

	mixed := report.IngressReports[1].Mappings[0]
	if mixed.Status != "unsupported" || !strings.Contains(mixed.Note, "Partially decomposed") || !strings.Contains(mixed.Note, "set $foo bar") {
		t.Errorf("unexpected mixed snippet mapping: %+v", mixed)
	}
}
