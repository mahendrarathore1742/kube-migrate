import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { api, getAuthToken } from './api/client';
import {
  mockAnalysisReport,
  mockMigrateResponse,
  mockScanResult,
  mockValidationResult,
} from './test/fixtures';

describe('App', () => {
  beforeEach(() => {
    sessionStorage.clear();
  });

  it('configures API Bearer token in header control and persists it', async () => {
    const user = userEvent.setup();
    render(<App />);

    await user.click(screen.getByRole('button', { name: /Auth/i }));
    const input = screen.getByLabelText('API Bearer token');
    await user.type(input, '  my-cluster-token  ');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(getAuthToken()).toBe('my-cluster-token');
    expect(screen.getByRole('button', { name: /Token set/i })).toBeInTheDocument();
  });

  it('requires a cluster scan before Analyze, Migrate, and Validate actions become available', async () => {
    const user = userEvent.setup();
    render(<App />);

    await user.click(screen.getAllByRole('button', { name: /Analyze/i })[0]);
    expect(screen.getByText('Scan required')).toBeInTheDocument();

    await user.click(screen.getAllByRole('button', { name: /Migrate/i })[0]);
    expect(screen.getByText('Scan required')).toBeInTheDocument();

    await user.click(screen.getAllByRole('button', { name: /Validate/i })[0]);
    expect(screen.getByText('Scan required')).toBeInTheDocument();
  });

  it('walks through the full 4-step workflow and updates sidebar migration status', async () => {
    const user = userEvent.setup();
    vi.spyOn(api, 'scan').mockResolvedValue(mockScanResult);
    vi.spyOn(api, 'analyze').mockResolvedValue(mockAnalysisReport);
    vi.spyOn(api, 'migrate').mockResolvedValue(mockMigrateResponse);
    vi.spyOn(api, 'validate').mockResolvedValue(mockValidationResult);

    render(<App />);

    // Step 1: Detect -> auto advances to Analyze
    await user.click(screen.getByRole('button', { name: '🔍 Scan Cluster' }));
    expect(await screen.findByRole('heading', { name: 'Analyze' })).toBeInTheDocument();
    expect(screen.getByText('Cluster scanned')).toHaveClass('text-slate-300');

    // Step 2: Analyze
    await user.click(screen.getByRole('button', { name: /Analyze Compatibility/i }));
    expect(await screen.findByText('Compatibility Score')).toBeInTheDocument();
    expect(screen.getByText('Compatibility analyzed')).toHaveClass('text-slate-300');

    // Step 3: Migrate
    await user.click(screen.getAllByRole('button', { name: /Migrate/i })[0]);
    await user.click(screen.getByRole('button', { name: /Generate Migration Files/i }));
    expect(await screen.findByText(/Files \(3\)/)).toBeInTheDocument();
    expect(screen.getByText('Files generated')).toHaveClass('text-slate-300');

    // Step 4: Validate
    await user.click(screen.getAllByRole('button', { name: /Validate/i })[0]);
    await user.click(screen.getByRole('button', { name: /Run Validation/i }));
    expect(await screen.findByText('Parallel Migration')).toBeInTheDocument();
    expect(screen.getByText('Migration validated')).toHaveClass('text-slate-300');
  });
});
