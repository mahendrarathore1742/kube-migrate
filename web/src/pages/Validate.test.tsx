import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import Validate from './Validate';
import { api } from '../api/client';
import { mockScanResult, mockValidationResult } from '../test/fixtures';

describe('Validate page', () => {
  it('runs validation for selected target and renders phase, checks, and next steps', async () => {
    const user = userEvent.setup();
    const onValidateComplete = vi.fn();
    vi.spyOn(api, 'validate').mockResolvedValue(mockValidationResult);

    render(<Validate scanResult={mockScanResult} onValidateComplete={onValidateComplete} />);

    await user.click(screen.getByRole('button', { name: /Run Validation/i }));

    expect(api.validate).toHaveBeenCalledWith('gateway-api');
    expect(onValidateComplete).toHaveBeenCalledTimes(1);
    expect(await screen.findByText('Parallel Migration')).toBeInTheDocument();
    expect(screen.getByText('NGINX Running')).toBeInTheDocument();
    expect(screen.getByText('Envoy Running')).toBeInTheDocument();
    expect(screen.getByText('Gateway Status')).toBeInTheDocument();
    expect(screen.getByText('Gateway Programmed=True')).toBeInTheDocument();
    expect(screen.getByText('Shift DNS to Envoy Gateway LoadBalancer')).toBeInTheDocument();
  });

  it('displays validation error alert when API call fails', async () => {
    const user = userEvent.setup();
    vi.spyOn(api, 'validate').mockRejectedValue(new Error('timeout contacting apiserver'));

    render(<Validate scanResult={mockScanResult} />);

    await user.click(screen.getByRole('button', { name: /Traefik v3/i }));
    await user.click(screen.getByRole('button', { name: /Run Validation/i }));

    expect(api.validate).toHaveBeenCalledWith('traefik');
    expect(await screen.findByText('Validation failed')).toBeInTheDocument();
    expect(screen.getByText('timeout contacting apiserver')).toBeInTheDocument();
  });
});
