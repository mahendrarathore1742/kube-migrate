import { H1, H2, P, Code, Table } from '../components/Markdown';

export default function CLI() {
  return (
    <div className="max-w-3xl">
      <H1>💻 CLI Reference</H1>
      <P>
        kube-migrate provides a full command-line interface powered by Cobra. All core migration
        steps available in the Web UI are also accessible via the CLI, including offline manifest scanning.
      </P>

      <H2 id="global-flags">Global Flags</H2>
      <Table
        headers={['Flag', 'Default', 'Description']}
        rows={[
          ['--kubeconfig', '~/.kube/config', 'Path to kubeconfig file'],
          ['--context', '(current)', 'Kubernetes context to use'],
          ['-n, --namespace', '(all)', 'Target namespace (empty = all namespaces)'],
          ['--ingress-class', '(all)', 'Filter Ingresses by ingressClassName or kubernetes.io/ingress.class'],
          ['--controller-namespace', '(auto)', 'Override namespace inspected for the source ingress controller'],
          ['--from-dir', '', 'Scan local YAML/Helm manifest directory instead of connecting to a cluster'],
          ['-f, --file', '', 'Scan local manifest file(s) or "-" for stdin instead of a live cluster'],
          ['--version', '', 'Print version and exit'],
        ]}
      />

      <H2 id="scan">kube-migrate scan</H2>
      <P>Scan the cluster (or offline manifests) for the ingress controller, global ConfigMap, and Ingress resources.</P>
      <Code>{`kube-migrate scan [flags]

# Examples
kube-migrate scan
kube-migrate scan --namespace production --ingress-class nginx
kube-migrate scan --from-dir ./examples
kube-migrate scan -f manifest.yaml --output json`}</Code>
      <Table
        headers={['Flag', 'Default', 'Description']}
        rows={[
          ['-o, --output', 'table', 'Output format: "table" or "json"'],
        ]}
      />

      <H2 id="analyze">kube-migrate analyze</H2>
      <P>Analyze annotation compatibility, global ConfigMap settings, and NGINX snippet directives.</P>
      <Code>{`kube-migrate analyze --target <traefik|gateway-api> [flags]

# Examples
kube-migrate analyze --target gateway-api
kube-migrate analyze --from-dir ./examples --target traefik -o json`}</Code>
      <Table
        headers={['Flag', 'Required', 'Description']}
        rows={[
          ['--target', 'Yes', 'Migration target: "traefik" or "gateway-api"'],
          ['-o, --output', 'No', 'Output format: "table" or "json" (default: table)'],
        ]}
      />

      <H2 id="migrate">kube-migrate migrate</H2>
      <P>Generate migration files (and optional GitOps Kustomize overlays) for the chosen target.</P>
      <Code>{`kube-migrate migrate --target <traefik|gateway-api> [flags]

# Examples
kube-migrate migrate --target gateway-api --output-dir output/
kube-migrate migrate --target traefik --kustomize --output-dir traefik-migration/
cat ./examples/11-full-featured.yaml | kube-migrate migrate -f - --target gateway-api`}</Code>
      <Table
        headers={['Flag', 'Required', 'Description']}
        rows={[
          ['--target', 'Yes', 'Migration target: "traefik" or "gateway-api"'],
          ['--output-dir', 'No', 'Output directory for generated files (default: ./migration)'],
          ['--kustomize', 'No', 'Generate kustomization.yaml files for GitOps (default: false)'],
        ]}
      />

      <H2 id="validate">kube-migrate validate</H2>
      <P>Verify controller readiness, TLS secret validity, target CRD status, and optional HTTP parity.</P>
      <Code>{`kube-migrate validate --target <traefik|gateway-api> [flags]

# Examples
kube-migrate validate --target gateway-api
kube-migrate validate --target gateway-api --compare --strict
kube-migrate validate --target traefik --compare --old-ip 10.0.0.10 --new-ip 10.0.0.20`}</Code>
      <Table
        headers={['Flag', 'Default', 'Description']}
        rows={[
          ['--target', '(required)', 'Target controller: "traefik" or "gateway-api"'],
          ['-o, --output', 'table', 'Output format: "table" or "json"'],
          ['--compare', 'false', 'Probe every Ingress host/path against both NGINX and the target controller'],
          ['--old-ip', '', 'Override NGINX address (ip or host:port) for --compare'],
          ['--new-ip', '', 'Override target controller address (ip or host:port) for --compare'],
          ['--insecure', 'false', 'Skip TLS certificate verification during HTTP parity probes'],
          ['--strict', 'false', 'Exit non-zero if any check or HTTP parity probe fails'],
          ['--timeout', '5s', 'Timeout per HTTP parity probe'],
        ]}
      />

      <H2 id="ui">kube-migrate ui</H2>
      <P>Launch the interactive Web UI dashboard.</P>
      <Code>{`kube-migrate ui [flags]

# Examples
kube-migrate ui
kube-migrate ui --port 3000`}</Code>
      <Table
        headers={['Flag', 'Default', 'Description']}
        rows={[
          ['--port', '8080', 'Port to serve the Web UI on'],
        ]}
      />

      <H2 id="environment-variables">Environment Variables</H2>
      <Table
        headers={['Variable', 'Description']}
        rows={[
          ['KUBE_MIGRATE_CORS=1', 'Enable CORS headers (for development with separate frontend)'],
          ['KUBE_MIGRATE_TOKEN', 'Require Authorization: Bearer <token> header for /api/* endpoints'],
          ['KUBE_MIGRATE_GATEWAY_API_VERSION', 'Override Gateway API CRD version in install script (default: v1.2.0)'],
          ['KUBE_MIGRATE_ENVOY_GATEWAY_VERSION', 'Override Envoy Gateway Helm chart version (default: v1.3.0)'],
        ]}
      />
    </div>
  );
}
