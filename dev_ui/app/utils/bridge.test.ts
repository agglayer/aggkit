import { describe, expect, it } from 'vitest';

import { getBridgeCtaState } from './bridge';

describe('getBridgeCtaState — INSUFFICIENT_GAS', () => {
  it('disables the CTA and names the gas token when its symbol is known', () => {
    expect(
      getBridgeCtaState({
        isConnected: true,
        isLoading: false,
        validationError: 'INSUFFICIENT_GAS',
        gasTokenSymbol: 'tTJR'
      })
    ).toEqual({ disabled: true, label: 'Insufficient tTJR for gas', action: 'bridge' });
  });

  it('disables the CTA with a generic label when the gas token symbol is unknown', () => {
    expect(
      getBridgeCtaState({
        isConnected: true,
        isLoading: false,
        validationError: 'INSUFFICIENT_GAS'
      })
    ).toEqual({ disabled: true, label: 'Insufficient gas', action: 'bridge' });
  });

  it('keeps INSUFFICIENT_BALANCE as its own, separate label', () => {
    expect(
      getBridgeCtaState({
        isConnected: true,
        isLoading: false,
        validationError: 'INSUFFICIENT_BALANCE',
        gasTokenSymbol: 'tTJR'
      })
    ).toEqual({ disabled: true, label: 'Insufficient balance', action: 'bridge' });
  });
});
