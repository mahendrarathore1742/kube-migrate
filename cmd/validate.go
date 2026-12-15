package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/kube-migrate/kube-migrate/pkg/scanner"
	"github.com/kube-migrate/kube-migrate/pkg/validator"
	"github.com/spf13/cobra"
)

var (
	validateTarget   string
	validateCompare  bool
	validateOldIP    string
	validateNewIP    string
	validateInsecure bool
	validateStrict   bool
	validateTimeout  time.Duration
)

var validateCmd = &cobra.Command{
	Use:   "validate",
	Short: "Validate migration readiness, CRD statuses, TLS secrets, and HTTP parity",
	Long: `Inspects the cluster and verifies migration readiness for Traefik or Gateway API:
  - Source NGINX and target controller pod readiness
  - LoadBalancer IP/hostname assignment
  - Referenced Ingress TLS secret existence and certificate expiration
  - Target CRD readiness (Gateways, HTTPRoutes, ReferenceGrants, Policies, or Traefik IngressRoutes/Middlewares)
  - Optional live HTTP parity comparison between NGINX and the target controller (--compare)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runValidate(cmd)
	},
}

func init() {
	validateCmd.Flags().StringVar(&validateTarget, "target", "", "Target controller: traefik|gateway-api (or set in .kube-migrate.yaml)")
	validateCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "Output format: table|json")
	validateCmd.Flags().BoolVar(&validateCompare, "compare", false, "Probe every Ingress host/path against both NGINX and the target controller")
	validateCmd.Flags().StringVar(&validateOldIP, "old-ip", "", "Override NGINX address (ip or host:port) for --compare")
	validateCmd.Flags().StringVar(&validateNewIP, "new-ip", "", "Override target controller address (ip or host:port) for --compare")
	validateCmd.Flags().BoolVar(&validateInsecure, "insecure", false, "Skip TLS certificate verification during HTTP parity probes")
	validateCmd.Flags().BoolVar(&validateStrict, "strict", false, "Exit non-zero if any check or HTTP parity probe fails")
	validateCmd.Flags().DurationVar(&validateTimeout, "timeout", 5*time.Second, "Timeout per HTTP parity probe")
	rootCmd.AddCommand(validateCmd)
}

func runValidate(_ *cobra.Command) error {
	if validateTarget == "" {
		return fmt.Errorf(`required flag(s) "target" not set (pass --target or set target in .kube-migrate.yaml)`)
	}
	if validateTarget != "traefik" && validateTarget != "gateway-api" {
		return fmt.Errorf("invalid target %q: must be 'traefik' or 'gateway-api'", validateTarget)
	}

	s, err := scanner.NewScanner(kubeconfig, kubecontext)
	if err != nil {
		return fmt.Errorf("connecting to cluster: %w", err)
	}

	result := validator.Validate(context.Background(), s, validateTarget, validator.Options{
		Namespace:           namespace,
		IngressClass:        ingressClass,
		ControllerNamespace: controllerNamespace,
		CompareHTTP:         validateCompare,
		OldAddress:          validateOldIP,
		NewAddress:          validateNewIP,
		InsecureTLS:         validateInsecure,
		RequestTimeout:      validateTimeout,
	})

	switch outputFormat {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			return err
		}
	default:
		if err := printValidationResult(result); err != nil {
			return err
		}
	}

	if validateStrict && result.HasFailures() {
		return fmt.Errorf("validation reported failing checks or HTTP parity mismatches")
	}
	return nil
}

func printValidationResult(r *validator.ValidationResult) error {
	fmt.Printf("\n✅ Migration Validation Report (target: %s)\n", r.Target)
	fmt.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n\n")

	fmt.Printf("  Phase:          %s\n", r.Phase)
	fmt.Printf("  NGINX running:  %t", r.NginxRunning)
	if r.NginxAddress != "" {
		fmt.Printf(" (%s)", r.NginxAddress)
	}
	fmt.Println()
	fmt.Printf("  Target running: %t", r.TargetRunning)
	if r.TargetAddress != "" {
		fmt.Printf(" (%s)", r.TargetAddress)
	}
	fmt.Printf("\n\n")

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintf(w, "  CHECK\tSTATUS\tDETAIL\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "  ─────\t──────\t──────\n"); err != nil {
		return err
	}
	for _, c := range r.Checks {
		icon := statusIcon(c.Status)
		if _, err := fmt.Fprintf(w, "  %s\t%s %s\t%s\n", c.Name, icon, c.Status, c.Detail); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}

	if len(r.ParityResults) > 0 {
		fmt.Printf("\n  HTTP Parity Probes:\n")
		pw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintf(pw, "  URL\tNGINX\tTARGET\tSTATUS\tDETAIL\n"); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(pw, "  ───\t─────\t──────\t──────\t──────\n"); err != nil {
			return err
		}
		for _, p := range r.ParityResults {
			urlStr := fmt.Sprintf("%s://%s%s", p.Scheme, p.Host, p.Path)
			if _, err := fmt.Fprintf(pw, "  %s\t%d\t%d\t%s %s\t%s\n",
				urlStr, p.OldStatus, p.NewStatus, statusIcon(p.Status), p.Status, p.Detail); err != nil {
				return err
			}
		}
		if err := pw.Flush(); err != nil {
			return err
		}
	}

	if len(r.NextSteps) > 0 {
		fmt.Printf("\n  Next steps:\n")
		for i, step := range r.NextSteps {
			fmt.Printf("  %d. %s\n", i+1, step)
		}
	}
	fmt.Println()
	return nil
}

func statusIcon(status string) string {
	switch status {
	case "pass":
		return "✅"
	case "fail":
		return "❌"
	default:
		return "⏭️"
	}
}
