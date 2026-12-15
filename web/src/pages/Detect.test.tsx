import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import Detect from './Detect';
import { api } from '../api/client';
import { mockScanResult } from '../test/fixtures';

describe('Detect page', () => {
  it('scans the cluster on click and forwards result to onScanComplete', async () => {
    const user = userEvent.setup();
    const onScanComplete = vi.fn();
    vi.spyOn(api, 'scan').mockResolvedValue(mockScanResult);

    render(<Detect scanResult={null} onScanComplete={onScanComplete} />);

    await user.click(screen.getByRole('button', { name: /Scan Cluster/i }));

    expect(api.scan).toHaveBeenCalledTimes(1);
    expect(onScanComplete).toHaveBeenCalledWith(mockScanResult);
  });

  it('displays an error banner when cluster scan fails', async () => {
    const user = userEvent.setup();
    vi.spyOn(api, 'scan').mockRejectedValue(new Error('kubeconfig unreachable'));

    render(<Detect scanResult={null} onScanComplete={vi.fn()} />);

    await user.click(screen.getByRole('button', { name: /Scan Cluster/i }));

    expect(await screen.findByText('Scan failed')).toBeInTheDocument();
    expect(screen.getByText('kubeconfig unreachable')).toBeInTheDocument();
  });

  it('renders controller summary, complexity breakdown, and ingress table rows', () => {
    render(<Detect scanResult={mockScanResult} onScanComplete={vi.fn()} />);

    expect(screen.getByRole('button', { name: /Re-scan Cluster/i })).toBeInTheDocument();
    expect(screen.getByText(/2 ingresses found/)).toBeInTheDocument();
    expect(screen.getAllByText('ingress-nginx')).toHaveLength(2);
    expect(screen.getByText('v1.11.2')).toBeInTheDocument();

    expect(screen.getByText('web-ing')).toBeInTheDocument();
    expect(screen.getByText('app.example.com')).toBeInTheDocument();
    expect(screen.getByText('api-ing')).toBeInTheDocument();
    expect(screen.getByText('api.example.com')).toBeInTheDocument();
    expect(screen.getAllByText('50% of total')).toHaveLength(2);
    expect(screen.getByText('0% of total')).toBeInTheDocument();
  });
});
