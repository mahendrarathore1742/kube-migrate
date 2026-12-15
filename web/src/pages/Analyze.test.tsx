import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import Analyze from './Analyze';
import { api } from '../api/client';
import { mockAnalysisReport, mockScanResult } from '../test/fixtures';

describe('Analyze page', () => {
  it('submits the chosen target controller when analyzing compatibility', async () => {
    const user = userEvent.setup();
    const onAnalysisComplete = vi.fn();
    vi.spyOn(api, 'analyze').mockResolvedValue({ ...mockAnalysisReport, target: 'traefik' });

    render(
      <Analyze
        scanResult={mockScanResult}
        onAnalysisComplete={onAnalysisComplete}
        analysisReport={null}
      />,
    );

    await user.click(screen.getByRole('button', { name: /Traefik v3/i }));
    await user.click(screen.getByRole('button', { name: /Analyze Compatibility/i }));

    expect(api.analyze).toHaveBeenCalledWith('traefik');
    expect(onAnalysisComplete).toHaveBeenCalledWith({
      ...mockAnalysisReport,
      target: 'traefik',
    });
  });

  it('filters AnnotationMatrix rows, expands accordions, and switches to DependencyGraph', async () => {
    const user = userEvent.setup();

    render(
      <Analyze
        scanResult={mockScanResult}
        onAnalysisComplete={vi.fn()}
        analysisReport={mockAnalysisReport}
      />,
    );

    expect(screen.getByText('50% direct')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Expand all' }));
    expect(screen.getAllByText('nginx.ingress.kubernetes.io/ssl-redirect')).toHaveLength(2);
    expect(screen.getByText('nginx.ingress.kubernetes.io/configuration-snippet')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /Unsupported\s+1/ }));
    expect(screen.queryByText('nginx.ingress.kubernetes.io/ssl-redirect')).not.toBeInTheDocument();
    expect(screen.getByText('nginx.ingress.kubernetes.io/configuration-snippet')).toBeInTheDocument();
    expect(screen.getByText('No annotations match the current filter.')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /Dependency Graph/i }));
    expect(screen.getByText('app.example.com')).toBeInTheDocument();
    expect(screen.getByText('api.example.com')).toBeInTheDocument();
    expect(screen.getByText('Shared Annotation Patterns')).toBeInTheDocument();
    expect(screen.getByText('nginx.ingress.kubernetes.io/ssl-redirect')).toBeInTheDocument();
  });
});
