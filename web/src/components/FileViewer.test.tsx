import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import FileViewer from './FileViewer';
import DependencyGraph from './DependencyGraph';
import type { GeneratedFile, IngressReport } from '../types';

describe('FileViewer', () => {
  it('syncs selected file when props update after target switch', () => {
    const firstBatch: GeneratedFile[] = [
      { relPath: '04-httproutes/web.yaml', content: 'kind: HTTPRoute', description: 'Route', category: 'httproute' },
    ];
    const secondBatch: GeneratedFile[] = [
      { relPath: '03-ingresses/web.yaml', content: 'kind: Ingress', description: 'Traefik Ingress', category: 'ingress' },
    ];

    const { rerender } = render(<FileViewer files={firstBatch} />);
    expect(screen.getByText('kind: HTTPRoute')).toBeInTheDocument();

    rerender(<FileViewer files={secondBatch} />);
    expect(screen.getByText('kind: Ingress')).toBeInTheDocument();
    expect(screen.getByText('Traefik Ingress')).toBeInTheDocument();
  });
});

describe('DependencyGraph', () => {
  it('handles ingress reports with undefined mappings gracefully', () => {
    const reports: IngressReport[] = [
      {
        namespace: 'default',
        name: 'plain-ing',
        hosts: ['plain.example.com'],
        overallStatus: 'ready',
        mappings: undefined as unknown as IngressReport['mappings'],
      },
    ];

    render(<DependencyGraph ingressReports={reports} />);
    expect(screen.getByText('plain.example.com')).toBeInTheDocument();
    expect(screen.getByText('0 annotations')).toBeInTheDocument();
  });
});
