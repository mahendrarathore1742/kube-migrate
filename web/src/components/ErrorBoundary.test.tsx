import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import ErrorBoundary from './ErrorBoundary';

function ProblemChild({ shouldThrow }: { shouldThrow: boolean }) {
  if (shouldThrow) {
    throw new Error('render explosion');
  }
  return <p>Healthy child</p>;
}

describe('ErrorBoundary', () => {
  it('renders fallback UI on error and recovers after Try Again', async () => {
    const user = userEvent.setup();
    vi.spyOn(console, 'error').mockImplementation(() => {});

    let broken = true;
    const { rerender } = render(
      <ErrorBoundary fallbackTitle="Widget crashed">
        <ProblemChild shouldThrow={broken} />
      </ErrorBoundary>,
    );

    expect(screen.getByText('Widget crashed')).toBeInTheDocument();
    expect(screen.getByText(/render explosion/)).toBeInTheDocument();

    broken = false;
    rerender(
      <ErrorBoundary fallbackTitle="Widget crashed">
        <ProblemChild shouldThrow={broken} />
      </ErrorBoundary>,
    );
    await user.click(screen.getByRole('button', { name: /Try Again/i }));

    expect(screen.getByText('Healthy child')).toBeInTheDocument();
  });
});
