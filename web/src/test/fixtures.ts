import type {
  AnalysisReport,
  MigrateResponse,
  ScanResult,
  ValidationResult,
} from '../types';

export const mockScanResult: ScanResult = {
  controller: {
    type: 'ingress-nginx',
    version: 'v1.11.2',
    namespace: 'ingress-nginx',
    podName: 'ingress-nginx-controller-abc123',
  },
  ingresses: [
    {
      namespace: 'default',
      name: 'web-ing',
      ingressClassName: 'nginx',
      hosts: ['app.example.com'],
      tls: [{ hosts: ['app.example.com'], secretName: 'app-tls' }],
      rules: [
        {
          host: 'app.example.com',
          paths: [
            { path: '/', pathType: 'Prefix', serviceName: 'web-svc', servicePort: 80 },
          ],
        },
      ],
      annotations: { 'nginx.ingress.kubernetes.io/ssl-redirect': 'true' },
      nginxAnnotations: { 'nginx.ingress.kubernetes.io/ssl-redirect': 'true' },
      complexity: 'simple',
    },
    {
      namespace: 'payments',
      name: 'api-ing',
      ingressClassName: 'nginx',
      hosts: ['api.example.com'],
      tls: [{ hosts: ['api.example.com'], secretName: 'api-tls' }],
      rules: [
        {
          host: 'api.example.com',
          paths: [
            { path: '/v1', pathType: 'Prefix', serviceName: 'api-svc', servicePort: 8080 },
          ],
        },
      ],
      annotations: {
        'nginx.ingress.kubernetes.io/ssl-redirect': 'true',
        'nginx.ingress.kubernetes.io/limit-rps': '50',
        'nginx.ingress.kubernetes.io/configuration-snippet': 'if ($request_uri ~* test) { return 403; }',
      },
      nginxAnnotations: {
        'nginx.ingress.kubernetes.io/ssl-redirect': 'true',
        'nginx.ingress.kubernetes.io/limit-rps': '50',
        'nginx.ingress.kubernetes.io/configuration-snippet': 'if ($request_uri ~* test) { return 403; }',
      },
      complexity: 'complex',
    },
  ],
};

export const mockAnalysisReport: AnalysisReport = {
  target: 'gateway-api',
  summary: {
    total: 2,
    fullyCompatible: 1,
    needsWorkaround: 0,
    hasUnsupported: 1,
  },
  ingressReports: [
    {
      namespace: 'default',
      name: 'web-ing',
      hosts: ['app.example.com'],
      overallStatus: 'ready',
      mappings: [
        {
          originalKey: 'nginx.ingress.kubernetes.io/ssl-redirect',
          originalValue: 'true',
          status: 'supported',
          targetResource: 'HTTPRoute RequestRedirect',
          note: 'Converted to HTTPS redirect filter',
        },
      ],
    },
    {
      namespace: 'payments',
      name: 'api-ing',
      hosts: ['api.example.com'],
      overallStatus: 'breaking',
      mappings: [
        {
          originalKey: 'nginx.ingress.kubernetes.io/ssl-redirect',
          originalValue: 'true',
          status: 'supported',
          targetResource: 'HTTPRoute RequestRedirect',
          note: 'Converted to HTTPS redirect filter',
        },
        {
          originalKey: 'nginx.ingress.kubernetes.io/limit-rps',
          originalValue: '50',
          status: 'partial',
          targetResource: 'BackendTrafficPolicy',
          generatedYaml: 'kind: BackendTrafficPolicy\nmetadata:\n  name: api-ing-btp',
          note: 'Uses Envoy Gateway rateLimit extension',
        },
        {
          originalKey: 'nginx.ingress.kubernetes.io/configuration-snippet',
          originalValue: 'if ($request_uri ~* test) { return 403; }',
          status: 'unsupported',
          targetResource: 'Manual EnvoyPatchPolicy / WASM',
          note: 'Conditional NGINX logic requires manual review',
        },
      ],
    },
  ],
};

export const mockMigrateResponse: MigrateResponse = {
  summary: mockAnalysisReport.summary,
  files: [
    {
      relPath: '00-migration-report.md',
      content: '# Migration Report\nSummary details here.',
      description: 'Complete migration report',
      category: 'guide',
    },
    {
      relPath: '04-httproutes/web-ing.yaml',
      content: 'apiVersion: gateway.networking.k8s.io/v1\nkind: HTTPRoute\nmetadata:\n  name: web-ing\n',
      description: 'HTTPRoute for default/web-ing',
      category: 'httproute',
    },
    {
      relPath: '02-middlewares/api-ing.yaml',
      content: 'apiVersion: traefik.io/v1alpha1\nkind: Middleware\nmetadata:\n  name: api-ing-rl\n',
      description: 'Traefik Middleware for payments/api-ing',
      category: 'middleware',
    },
  ],
};

export const mockValidationResult: ValidationResult = {
  phase: 'migrating',
  target: 'gateway-api',
  targetRunning: true,
  nginxRunning: true,
  checks: [
    { name: 'NGINX Controller', status: 'pass', detail: '1 controller pod running' },
    { name: 'Gateway Status', status: 'pass', detail: 'Gateway Programmed=True' },
    { name: 'HTTP Parity', status: 'skip', detail: 'Skipped without --probe flag' },
  ],
  nextSteps: [
    'Test routes via Gateway LoadBalancer IP',
    'Shift DNS to Envoy Gateway LoadBalancer',
  ],
};
