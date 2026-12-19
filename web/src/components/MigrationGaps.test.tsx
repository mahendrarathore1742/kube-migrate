import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import MigrationGaps from './MigrationGaps';
import { api } from '../api/client';

describe('MigrationGaps', () => {
  it('renders empty celebration state when there are no gaps', () => {
    render(<MigrationGaps gaps={[]} target="gateway-api" />);

    expect(
      screen.getByText('No migration gaps — all annotations are fully supported!'),
    ).toBeInTheDocument();
  });

  it('separates unsupported and partial gaps, renders YAML previews, and handles bulk apply/errors', async () => {
    const user = userEvent.setup();
    vi.spyOn(api, 'apply')
      .mockResolvedValueOnce({
        success: true,
        output: 'middleware.traefik.io/app-rl configured (dry run)',
        dryRun: true,
        applied: ['02-middlewares_app.yaml'],
      })
      .mockRejectedValueOnce(new Error('forbidden: missing RBAC permission'));

    const gaps = [
      {
        ingress: 'default/api-ing',
        mapping: {
          originalKey: 'nginx.ingress.kubernetes.io/modsecurity-snippet',
          originalValue: 'SecRuleEngine On',
          status: 'unsupported' as const,
          targetResource: 'External WAF',
          note: 'ModSecurity requires external WAF',
        },
      },
      {
        ingress: 'default/api-ing',
        mapping: {
          originalKey: 'nginx.ingress.kubernetes.io/proxy-body-size',
          originalValue: '50m',
          status: 'partial' as const,
          targetResource: 'Middleware (Buffering)',
          generatedYaml: 'apiVersion: traefik.io/v1alpha1\nkind: Middleware',
          note: 'Max request body size mapped to Buffering middleware',
        },
      },
    ];

    render(<MigrationGaps gaps={gaps} target="traefik" />);

    expect(screen.getByText('Unsupported Annotations')).toBeInTheDocument();
    expect(screen.getByText('Workaround Needed')).toBeInTheDocument();
    expect(screen.getByText(/SecRuleEngine On/)).toBeInTheDocument();
    expect(screen.getByText(/apiVersion: traefik\.io\/v1alpha1/)).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: '🧪 Dry-run middleware' }));
    expect(api.apply).toHaveBeenCalledWith({
      target: 'traefik',
      category: 'middleware',
      dryRun: true,
    });
    expect(await screen.findByText(/configured \(dry run\)/)).toBeInTheDocument();
    expect(screen.getByText('Applied: 02-middlewares_app.yaml')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: '🚀 Apply policy' }));
    expect(await screen.findByText('forbidden: missing RBAC permission')).toBeInTheDocument();
  });
});
