import '@testing-library/jest-dom/vitest';
import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

vi.mock('@/app/config', () => ({
  getExternalLinks: () => ({ CONTACT_SUPPORT: '' })
}));

import { ClaimResultModal } from './claimResultModal';

const GAS_MESSAGE = "You have 0.0001 tTJR on tajir-testnet, not enough to pay for this claim's gas";

describe('ClaimResultModal — INSUFFICIENT_GAS', () => {
  it('shows the gas message verbatim, with the native bridge link when configured', () => {
    render(
      <ClaimResultModal
        open
        onClose={() => {}}
        status="error"
        errorMessage={GAS_MESSAGE}
        errorStep="checking-gas-balance"
        errorCode="INSUFFICIENT_GAS"
        nativeBridgeUrl="https://bridge.example.com"
      />
    );

    expect(screen.getByText('Not enough gas')).toBeInTheDocument();
    expect(screen.getByText(new RegExp(GAS_MESSAGE))).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'native bridge' })).toHaveAttribute(
      'href',
      'https://bridge.example.com'
    );
    expect(screen.queryByText('Claim failed')).not.toBeInTheDocument();
  });

  it('shows no link when the chain has no nativeBridgeURL', () => {
    render(
      <ClaimResultModal
        open
        onClose={() => {}}
        status="error"
        errorMessage={GAS_MESSAGE}
        errorCode="INSUFFICIENT_GAS"
      />
    );

    expect(screen.getByText(new RegExp(GAS_MESSAGE))).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'native bridge' })).toBeNull();
  });

  it('keeps the generic copy for any other error', () => {
    render(
      <ClaimResultModal
        open
        onClose={() => {}}
        status="error"
        errorMessage="Execution reverted for an unknown reason"
        errorStep="sending-transaction"
      />
    );

    expect(screen.getByText('Claim failed')).toBeInTheDocument();
    expect(screen.getByText('Something went wrong. Please try again.')).toBeInTheDocument();
  });
});
