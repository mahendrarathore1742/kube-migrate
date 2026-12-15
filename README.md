<p align="center">
  <img src="assets/logo.svg" alt="kube-migrate logo" width="600" />
</p>

<p align="center">
  <strong>Kubernetes Ingress Migration Tool</strong> — Scan, analyze, and migrate from Ingress NGINX to <strong>Traefik v3</strong> or <strong>Gateway API (Envoy Gateway)</strong> with zero downtime.
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.22+-00ADD8?logo=go&logoColor=white" alt="Go" />
  <img src="https://img.shields.io/badge/React-18-61DAFB?logo=react&logoColor=black" alt="React" />
  <img src="https://img.shields.io/badge/TypeScript-5.6-3178C6?logo=typescript&logoColor=white" alt="TypeScript" />
  <img src="https://img.shields.io/badge/License-MIT-green" alt="License" />
</p>

---

## Why kube-migrate?

With the [NGINX Ingress Controller sunset](https://kubernetes.io/blog/2025/01/07/ingress-nginx-end-of-an-era/), teams need to migrate to a supported controller. `kube-migrate` automates the 4-step workflow:

<p align="center">
  <img src="assets/architecture.svg" alt="kube-migrate workflow" width="800" />
</p>

1. **🔍 Detect** — Scan a live cluster or local YAML/Helm manifests to discover the ingress controller, global `ConfigMap`, and Ingress resources
2. **🔬 Analyze** — Map every NGINX annotation (including decomposed snippet directives & global ConfigMap keys) to the target controller
3. **🚀 Migrate** — Generate numbered, step-by-step YAML manifests and optional GitOps `kustomization.yaml` overlays for parallel migration
4. **✅ Validate** — Verify controller readiness, TLS secrets, CRD status conditions, and live HTTP parity before cutover

## Features

- **50+ NGINX annotation mappings** for both Traefik v3 and Gateway API (Envoy Gateway)
- **Offline & GitOps support** — scan local YAML directories (`--from-dir`), files or stdin (`-f -`), and emit `kustomization.yaml` trees (`--kustomize`) without requiring a live cluster
- **Ecosystem awareness** — discovers `ingress-nginx` global `ConfigMap` settings, filters by `--ingress-class`, generates `cert-manager.io/v1` `Certificate` CRDs for migrated routes, and preserves `external-dns` annotations
- **Best-effort snippet decomposition** — extracts static `proxy_set_header`, `add_header`, `more_set_headers`, `proxy_hide_header`, body size, timeouts, and simple redirects/rewrites from NGINX snippets while flagging dynamic/conditional blocks for manual review
- **Deep validation & HTTP parity (`validate`)** — checks controller pods, LoadBalancer IPs, TLS secret expiry, Traefik/Gateway API CRD statuses & cross-references, and optionally compares live HTTP responses (`--compare --strict`)
- **Zero-downtime migration** — new controller runs alongside NGINX until DNS cutover
- **CLI + Web UI** — single Go binary embedding the interactive React dashboard (`kube-migrate ui`)

## Quick Start

### Install

```bash
# From source
make build

# Docker
docker build -t kube-migrate .
docker run --rm -v ~/.kube:/root/.kube kube-migrate scan
```

### Build

```bash
# Build everything (UI + Go binary)
make build

# Or build separately
make build-ui    # Builds React frontend
make build-go    # Builds Go binary with embedded UI
```

### Usage

```bash
# Scan live cluster for all ingresses (or filter by class / namespace)
kube-migrate scan
kube-migrate scan --ingress-class nginx --namespace production

# Offline mode: scan local YAML or Helm manifests without a cluster
kube-migrate scan --from-dir ./examples
kube-migrate analyze --from-dir ./examples --target gateway-api
cat ./examples/11-full-featured.yaml | kube-migrate migrate -f - --target traefik --output-dir ./migration

# Generate migration files + GitOps Kustomize overlays
kube-migrate migrate --target traefik --kustomize --output-dir ./migration
kube-migrate migrate --target gateway-api --kustomize --output-dir ./migration

# Validate migration readiness, CRD statuses, TLS secrets, and live HTTP parity
kube-migrate validate --target gateway-api
kube-migrate validate --target gateway-api --compare --strict

# Open the visual migration dashboard
kube-migrate ui
```

### Web UI

```bash
# Start the UI server on port 8080
kube-migrate ui

# Custom port
kube-migrate ui --port 3000
```

The UI provides an interactive 4-step wizard with:
- Cluster scanning with ingress resource table
- Annotation compatibility matrix with filtering + expand/collapse (✅⚠️❌)
- Dependency graph showing host clusters and shared annotation patterns
- File generation with categorized file viewer
- Per-step dry-run & apply buttons (`kubectl apply` from the UI)
- Download all migration files as a ZIP
- Migration gaps view highlighting unsupported and workaround annotations
- Migration validation with phase detection and next-step recommendations

## Architecture

```
kube-migrate
├── cmd/                        # Cobra CLI commands
│   ├── root.go                 # Global flags (--from-dir, -f, --ingress-class, --controller-namespace)
│   ├── scan.go                 # Cluster / offline scan command
│   ├── analyze.go              # Annotation compatibility analysis command
│   ├── migrate.go              # Manifest & GitOps file generation (--kustomize)
│   ├── validate.go             # Readiness, CRD status & HTTP parity command (--compare)
│   └── ui.go                   # Start web UI server
├── pkg/
│   ├── scanner/                # Live cluster & offline manifest scanning
│   │   ├── scanner.go          # Core scanning logic
│   │   ├── offline.go          # Offline YAML/JSON/stdin manifest loader
│   │   ├── controller.go       # Controller + global ConfigMap detection
│   │   ├── config.go           # .kube-migrate.yaml config loading
│   │   └── types.go            # Data types
│   ├── analyzer/               # Annotation compatibility mapping
│   │   ├── analyzer.go         # Analysis engine + ConfigMap analysis
│   │   ├── compatibility.go    # 50+ annotation mappings
│   │   └── snippets.go         # NGINX snippet directive decomposition
│   ├── migrator/
│   │   ├── types.go            # Migrator interface
│   │   ├── helpers.go          # Shared unit/canary/TLS/snippet helpers
│   │   ├── traefik/            # Traefik v3 migration generation
│   │   │   ├── migrator.go     # IngressRoute & updated Ingress generation
│   │   │   └── middlewares.go  # Middleware & ServersTransport CRDs
│   │   └── gatewayapi/         # Gateway API / Envoy Gateway generation
│   │       ├── migrator.go     # GatewayClass, Gateway & HTTPRoute generation
│   │       └── policies.go     # SecurityPolicy, BackendTrafficPolicy & BackendTLSPolicy
│   ├── generator/              # Output file writing & GitOps bundles
│   │   ├── output.go           # Write files, ZIP archive & markdown report
│   │   └── kustomize.go        # Per-directory & root kustomization.yaml builder
│   ├── validator/              # Migration & HTTP parity verification
│   │   ├── validator.go        # Controller, TLS, CRD status & ref checks
│   │   └── parity.go           # Live HTTP/HTTPS response parity prober
│   └── server/                 # HTTP API server + embedded React UI
│       ├── server.go           # REST API handlers + auth/CORS middleware
│       ├── guides.go           # Annotation migration guides
│       ├── validate.go         # Validation API adapter
│       └── dist/               # Embedded React build output
├── web/                        # React 18 + TypeScript + Tailwind CSS + Vitest
│   ├── src/
│   │   ├── App.tsx             # Main app with sidebar navigation
│   │   ├── pages/              # Detect, Analyze, Migrate, Validate pages
│   │   ├── components/         # AnnotationMatrix, DependencyGraph, FileViewer, MigrationGaps, ErrorBoundary
│   │   ├── types/              # TypeScript type definitions
│   │   └── api/                # API client
│   └── vite.config.ts          # Vite build config
├── examples/                   # Sample NGINX Ingress YAML files
├── main.go                     # Entry point
├── go.mod                      # Go module
└── Makefile                    # Build & test targets
```

## Migration Targets

### Traefik v3

Generates:
- Helm install script + `values.yaml` (reflecting ConfigMap settings like `use-forwarded-headers` and `proxy-real-ip-cidr`)
- `Middleware` CRDs (rate-limit, in-flight requests, IP allowlist, forward auth, CORS/HSTS/decomposed headers, SSL redirect, buffering, regex rewrites/redirects, custom errors)
- `ServersTransport` CRDs (timeouts, backend TLS / skipping verification)
- `IngressRoute` CRDs and updated `Ingress` resources (`ingressClassName: traefik`, sticky cookies, canary weights/headers/cookies)
- `cert-manager.io/v1` `Certificate` CRDs & preserved `external-dns` annotations
- Optional `kustomization.yaml` overlays (`--kustomize`), verification script, DNS guide & cleanup script

### Gateway API (Envoy Gateway)

Generates:
- Gateway API CRD install script + Envoy Gateway Helm install & `values.yaml`
- `GatewayClass`, `Gateway` (per-host HTTPS listeners), `ReferenceGrant`, and `cert-manager.io/v1` `Certificate` CRDs
- `HTTPRoute` resources (path rewrites, regex matching, header/redirect filters, weighted & header canary splits, decomposed static headers/redirects)
- Envoy Gateway `BackendTrafficPolicy` (rate-limit, connection limit, timeouts, session persistence, consistent hashing), `SecurityPolicy` (ext-auth, CORS, IP allow/deny), and `BackendTLSPolicy`
- Optional `kustomization.yaml` overlays (`--kustomize`), verification script & cleanup script

## Annotation Coverage

Status reflects direct mapping (`✅`), workaround / behavioral nuance (`⚠️`), and conditional/unsupported manual cases (`❌`):

| Category | Annotations | Traefik | Gateway API |
|----------|------------|---------|-------------|
| SSL/TLS & Headers | `ssl-redirect`, `force-ssl-redirect`, `hsts*` | ✅ | ✅ |
| Authentication | `auth-url`, `auth-response-headers`, `auth-signin` | ✅ | ✅ / ⚠️ |
| Rate Limiting | `limit-rps`, `limit-connections` | ✅ | ✅ |
| CORS | `enable-cors`, `cors-allow-origin`, `cors-allow-methods`, `cors-allow-headers` | ✅ | ⚠️ |
| IP Filtering | `whitelist-source-range`, `denylist-source-range` | ✅ / ⚠️ | ⚠️ |
| URL Rewriting | `rewrite-target`, `use-regex` | ✅ | ✅ |
| Timeouts | `proxy-read-timeout`, `proxy-send-timeout`, `proxy-connect-timeout` | ✅ | ✅ / ⚠️ |
| Session Affinity | `affinity`, `session-cookie-*` | ✅ | ⚠️ |
| WebSocket / gRPC | `proxy-http-version`, `backend-protocol` | ✅ | ✅ |
| Body Size | `proxy-body-size`, `client-body-buffer-size` | ⚠️ | ❌ |
| Snippets / WAF | `configuration-snippet`, `server-snippet`, `snippets`, `modsecurity-snippet` | ⚠️ / ❌ | ⚠️ / ❌ |
| Canary | `canary`, `canary-weight`, `canary-by-header`, `canary-by-cookie` | ⚠️ | ✅ / ⚠️ |

## Development

```bash
# Frontend dev server (hot reload)
make dev-ui

# Run Go tests with race detector
make test

# Run frontend TypeScript check & Vitest unit tests
make typecheck-ui
make test-ui

# Run full lint, vet, frontend & backend test suite
make check

# Run full build
make build
```

## Examples

The `examples/` directory contains 11 production-realistic NGINX Ingress YAML files covering:
- Basic routing
- TLS termination
- Rate limiting + IP allowlist
- OAuth2 / external authentication
- URL rewriting
- CORS
- WebSocket
- gRPC
- Canary deployments
- Session affinity
- Full-featured (all annotations combined)

## Configuration

Create a `.kube-migrate.yaml` in your project root (see [`.kube-migrate.yaml.example`](.kube-migrate.yaml.example)):

```yaml
target: gateway-api
outputDir: ./migration
namespace: ""
ingressClass: ""
controllerNamespace: ""
fromDir: ""
kustomize: false
ignoreAnnotations:
  - "custom-internal-annotation"
```

## License

MIT
