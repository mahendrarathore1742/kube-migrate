import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import AnnotationMatrix from './AnnotationMatrix';
import type { IngressReport } from '../types';
import { mockAnalysisReport } from '../test/fixtures';

describe('AnnotationMatrix', () => {
  it('toggles individual ingress accordions and expands/collapses all', async () => {
    const user = userEvent.setup();
    render(<AnnotationMatrix ingressReports={mockAnalysisReport.ingressReports} />);

    // Initially collapsed
    expect(screen.queryByText('Annotation')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /web-ing/ }));
    expect(screen.getByText('Converted to HTTPS redirect filter')).toBeInTheDocument();
    expect(screen.queryByText('nginx.ingress.kubernetes.io/configuration-snippet')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Expand all' }));
    expect(screen.getByText('nginx.ingress.kubernetes.io/configuration-snippet')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Collapse all' }));
    expect(screen.queryByText('Converted to HTTPS redirect filter')).not.toBeInTheDocument();
  });

  it('filters mappings cleanly and tolerates nullish inputs safely', async () => {
    const user = userEvent.setup();
    const defensiveReports: IngressReport[] = [
      ...mockAnalysisReport.ingressReports,
      {
        namespace: 'empty-ns',
        name: 'bare-ing',
        overallStatus: 'ready',
        mappings: undefined as unknown as IngressReport['mappings'],
      },
    ];

    render(<AnnotationMatrix ingressReports={defensiveReports} />);

    await user.click(screen.getByRole('button', { name: 'Expand all' }));
    await user.click(screen.getByRole('button', { name: /Workaround\s+1/ }));

    expect(screen.getByText('nginx.ingress.kubernetes.io/limit-rps')).toBeInTheDocument();
    expect(screen.queryByText('nginx.ingress.kubernetes.io/configuration-snippet')).not.toBeInTheDocument();
    expect(screen.getAllByText('No annotations match the current filter.')).toHaveLength(2);
  });
});
