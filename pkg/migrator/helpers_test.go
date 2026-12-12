package migrator

import (
	"testing"

	"github.com/kube-migrate/kube-migrate/pkg/scanner"
)

func TestParseNginxByteSize(t *testing.T) {
	tests := []struct {
		input  string
		want   int64
		wantOK bool
	}{
		{"0", 0, true},
		{"1048576", 1048576, true},
		{"512k", 512 * 1024, true},
		{"10M", 10 * 1024 * 1024, true},
		{"2Gi", 2 * 1024 * 1024 * 1024, true},
		{"-1m", 0, false},
		{"invalid", 0, false},
		{"", 0, false},
	}

	for _, tt := range tests {
		got, ok := ParseNginxByteSize(tt.input)
		if ok != tt.wantOK || got != tt.want {
			t.Errorf("ParseNginxByteSize(%q) = (%d, %v), want (%d, %v)", tt.input, got, ok, tt.want, tt.wantOK)
		}
	}
}

func TestNormalizeDuration(t *testing.T) {
	tests := []struct {
		input  string
		want   string
		wantOK bool
	}{
		{"60", "60s", true},
		{"30s", "30s", true},
		{"2m", "2m", true},
		{"0", "", false},
		{"-5s", "", false},
		{"bad", "", false},
	}

	for _, tt := range tests {
		got, ok := NormalizeDuration(tt.input)
		if ok != tt.wantOK || got != tt.want {
			t.Errorf("NormalizeDuration(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantOK)
		}
	}
}

func TestParseProxySetHeaders(t *testing.T) {
	hdrs, cm := ParseProxySetHeaders("default/custom-headers")
	if len(hdrs) != 0 || cm != "default/custom-headers" {
		t.Errorf("expected ConfigMap ref, got headers=%v cm=%q", hdrs, cm)
	}

	hdrs, cm = ParseProxySetHeaders("X-Url: https://example.com\nX-Env=prod")
	if cm != "" || hdrs["X-Url"] != "https://example.com" || hdrs["X-Env"] != "prod" {
		t.Errorf("unexpected parsed headers=%v cm=%q", hdrs, cm)
	}
}

func TestHSTSEnabled(t *testing.T) {
	if HSTSEnabled(scanner.IngressInfo{NginxAnnotations: map[string]string{"hsts": "false", "hsts-max-age": "31536000"}}) {
		t.Error("expected hsts=false to disable HSTS even when hsts-max-age is set")
	}
	if !HSTSEnabled(scanner.IngressInfo{NginxAnnotations: map[string]string{"hsts": "true"}}) {
		t.Error("expected hsts=true to enable HSTS")
	}
}

func TestBuildCanaryPlans(t *testing.T) {
	ingresses := []scanner.IngressInfo{
		{
			Namespace: "prod",
			Name:      "web",
			Rules: []scanner.RuleInfo{
				{Host: "app.example.com", Paths: []scanner.PathInfo{{Path: "/", ServiceName: "web-v1", ServicePort: 80}}},
			},
		},
		{
			Namespace:        "prod",
			Name:             "web-canary",
			NginxAnnotations: map[string]string{"canary": "true", "canary-weight": "30"},
			Rules: []scanner.RuleInfo{
				{Host: "app.example.com", Paths: []scanner.PathInfo{{Path: "/", ServiceName: "web-v2", ServicePort: 8080}}},
			},
		},
	}

	plan := BuildCanaryPlans(ingresses)
	if !plan.MergedWeighted[IngressKey{Namespace: "prod", Name: "web-canary"}] {
		t.Error("expected prod/web-canary to be marked MergedWeighted")
	}
	attachments := plan.PrimaryTargets[IngressKey{Namespace: "prod", Name: "web"}][RouteMatchKey{Host: "app.example.com", Path: "/"}]
	if len(attachments) != 1 || attachments[0].Weight != 30 {
		t.Errorf("unexpected attachments: %+v", attachments)
	}
}
