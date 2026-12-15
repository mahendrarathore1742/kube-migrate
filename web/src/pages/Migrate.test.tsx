import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import Migrate from './Migrate';
import { api } from '../api/client';
import { mockAnalysisReport, mockMigrateResponse, mockScanResult } from '../test/fixtures';

describe('Migrate page', () => {
  it('switches checklist steps between Gateway API and Traefik and runs generate/apply/zip', async () => {
    const user = userEvent.setup();
    vi.spyOn(api, 'migrate').mockResolvedValue(mockMigrateResponse);
    vi.spyOn(api, 'apply').mockResolvedValue({
      success: true,
      output: 'httproute.gateway.networking.k8s.io/web-ing configured (server dry run)',
      dryRun: true,
      applied: ['04-httproutes_web-ing.yaml'],
    });
    vi.spyOn(api, 'downloadZip').mockResolvedValue();

    render(<Migrate scanResult={mockScanResult} analysisReport={mockAnalysisReport} />);

    const dirInput = screen.getByDisplayValue('./migration');
    await user.clear(dirInput);
    await user.type(dirInput, './custom-out');

    await user.click(screen.getByRole('button', { name: /Generate Migration Files/i }));
    expect(api.migrate).toHaveBeenCalledWith('gateway-api', './custom-out');
    expect(await screen.findByText('Apply Gateway Resources')).toBeInTheDocument();

    // Dry-run HTTPRoutes step
    const dryRunButtons = screen.getAllByRole('button', { name: /Dry-run/i });
    await user.click(dryRunButtons[1]);
    expect(api.apply).toHaveBeenCalledWith({
      target: 'gateway-api',
      category: 'httproute',
      dryRun: true,
    });
    expect(await screen.findByText(/configured \(server dry run\)/)).toBeInTheDocument();

    // Switch target updates checklist steps to Traefik workflow
    await user.click(screen.getByRole('button', { name: /Traefik v3/i }));
    expect(screen.getByText('Apply Middlewares')).toBeInTheDocument();
    expect(screen.queryByText('Apply Gateway Resources')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /Download All \(ZIP\)/i }));
    expect(api.downloadZip).toHaveBeenCalledWith('traefik');
  });

  it('switches across Files and Gaps tabs and copies selected file contents', async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });
    vi.spyOn(api, 'migrate').mockResolvedValue(mockMigrateResponse);

    render(<Migrate scanResult={mockScanResult} analysisReport={mockAnalysisReport} />);

    await user.click(screen.getByRole('button', { name: /Generate Migration Files/i }));
    await user.click(await screen.findByRole('button', { name: /Files \(3\)/i }));

    await user.click(screen.getByRole('button', { name: '04-httproutes/web-ing.yaml' }));
    expect(screen.getByText('HTTPRoute for default/web-ing')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /Copy/i }));
    expect(writeText).toHaveBeenCalledWith(mockMigrateResponse.files[1].content);

    await user.click(screen.getByRole('button', { name: /Gaps \(2\)/i }));
    expect(screen.getByText('Unsupported Annotations')).toBeInTheDocument();
    expect(screen.getByText('Workaround Needed')).toBeInTheDocument();
    expect(screen.getByText('Manual EnvoyPatchPolicy / WASM')).toBeInTheDocument();
  });

  it('shows empty gaps banner when all annotations are supported', async () => {
    const user = userEvent.setup();
    vi.spyOn(api, 'migrate').mockResolvedValue(mockMigrateResponse);
    const cleanReport = {
      ...mockAnalysisReport,
      ingressReports: [mockAnalysisReport.ingressReports[0]],
    };

    render(<Migrate scanResult={mockScanResult} analysisReport={cleanReport} />);
    await user.click(screen.getByRole('button', { name: /Generate Migration Files/i }));
    await user.click(await screen.findByRole('button', { name: /Gaps \(0\)/i }));

    expect(
      screen.getByText('No migration gaps — all annotations are fully supported!'),
    ).toBeInTheDocument();
  });
});
