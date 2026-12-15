package cmd

import (
	"fmt"
	"os"

	"github.com/kube-migrate/kube-migrate/pkg/scanner"
	"github.com/spf13/cobra"
)

var (
	kubeconfig          string
	kubecontext         string
	namespace           string
	ingressClass        string
	controllerNamespace string
	outputFormat        string
)

// Version is set at build time via -ldflags.
var Version = "dev"

var rootCmd = &cobra.Command{
	Use:     "kube-migrate",
	Short:   "Kubernetes Ingress migration tool — scan, analyze, and migrate from Ingress NGINX",
	Version: Version,
	Long: `kube-migrate is a single-stop solution for migrating Kubernetes Ingress resources
away from the retiring Ingress NGINX controller.

It scans your cluster, analyzes annotation compatibility, generates migration
manifests for Traefik or Gateway API, and provides a local UI to visualize the
migration plan.

Examples:
  # Scan cluster for all ingresses
  kube-migrate scan

  # Analyze compatibility with Traefik
  kube-migrate analyze --target traefik

  # Generate migration files for Gateway API
  kube-migrate migrate --target gateway-api --output-dir ./migration

  # Open local UI
  kube-migrate ui`,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		return applyConfigDefaults(cmd)
	},
}

func applyConfigDefaults(cmd *cobra.Command) error {
	cfg, err := scanner.LoadConfig()
	if err != nil {
		return err
	}
	if !cmd.Flags().Changed("namespace") && cfg.Namespace != "" {
		namespace = cfg.Namespace
	}
	if !cmd.Flags().Changed("ingress-class") && cfg.IngressClass != "" {
		ingressClass = cfg.IngressClass
	}
	if !cmd.Flags().Changed("controller-namespace") && cfg.ControllerNamespace != "" {
		controllerNamespace = cfg.ControllerNamespace
	}
	if f := cmd.Flags().Lookup("target"); f != nil && !f.Changed && cfg.Target != "" {
		if err := f.Value.Set(cfg.Target); err != nil {
			return err
		}
	}
	if f := cmd.Flags().Lookup("output-dir"); f != nil && !f.Changed && cfg.OutputDir != "" {
		if err := f.Value.Set(cfg.OutputDir); err != nil {
			return err
		}
	}
	return nil
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func init() {
	rootCmd.PersistentFlags().StringVar(&kubeconfig, "kubeconfig", "", "Path to kubeconfig file (default: $KUBECONFIG or ~/.kube/config)")
	rootCmd.PersistentFlags().StringVar(&kubecontext, "context", "", "Kubernetes context to use")
	rootCmd.PersistentFlags().StringVarP(&namespace, "namespace", "n", "", "Namespace to scan (default: all namespaces)")
	rootCmd.PersistentFlags().StringVar(&ingressClass, "ingress-class", "", "Filter Ingresses by ingressClassName or kubernetes.io/ingress.class (default: all)")
	rootCmd.PersistentFlags().StringVar(&controllerNamespace, "controller-namespace", "", "Override namespace to inspect for source ingress controller (default: auto-detect)")
}
