import type { BridgeExecutionState } from '@/app/types/bridge';

import { describe, expect, it } from 'vitest';

import { resolveBridgeTransactionModalContent } from './bridgeTransactionModalContent';

const ZERO_ADDRESS = '0x0000000000000000000000000000000000000000';

const fromChain = {
  name: 'tajir-testnet',
  gasToken: { symbol: 'tTJR', decimals: 18 },
  nativeBridgeURL: 'https://bridge.example.com',
  nativeCurrency: {
    address: ZERO_ADDRESS,
    decimals: 18,
    name: 'Ether',
    symbol: 'ETH',
    logoURI: '',
    wethToken: '0x0000003f0000003F0000003F0000003f0000003f'
  }
};

const context = {
  tokenSymbol: 'ETH',
  amount: '0.000005',
  fromChainName: 'tajir-testnet',
  toChainName: 'Sepolia',
  fromChain
};

const errorState = (error: BridgeExecutionState['error']): BridgeExecutionState => ({
  isExecuting: false,
  currentStep: 'error',
  error
});

describe('resolveBridgeTransactionModalContent — failed bridge', () => {
  it("summarises INSUFFICIENT_GAS with the wallet's balance and the native bridge", () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({
        message: 'gas required exceeds allowance (0)',
        details: 'gas required exceeds allowance (0)',
        code: 'INSUFFICIENT_GAS',
        step: 'bridging',
        nativeGasBalance: BigInt(0)
      }),
      context
    );

    expect(content).toMatchObject({
      mode: 'error',
      headline: 'Insufficient funds for gas',
      subheadline: 'You have 0 tTJR on tajir-testnet to pay for gas.',
      nativeBridgeUrl: 'https://bridge.example.com',
      technicalDetails: {
        step: 'Sending the bridge transaction',
        text: 'gas required exceeds allowance (0)'
      }
    });
  });

  it('has no native bridge link when the source chain declares no nativeBridgeURL', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({
        message: 'x',
        code: 'INSUFFICIENT_GAS',
        nativeGasBalance: BigInt(10) ** BigInt(14)
      }),
      { ...context, fromChain: { ...fromChain, nativeBridgeURL: undefined } }
    );

    expect(content.headline).toBe('Insufficient funds for gas');
    expect(content.subheadline).toBe('You have 0.0001 tTJR on tajir-testnet to pay for gas.');
    expect(content.nativeBridgeUrl).toBeUndefined();
  });

  it('only names the gas token when the balance could not be re-read', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({ message: 'insufficient funds', code: 'INSUFFICIENT_GAS' }),
      context
    );

    expect(content.subheadline).toBe("You don't have enough tTJR on tajir-testnet to pay for gas.");
  });

  it('still names the cause for INSUFFICIENT_GAS when the source chain is unknown', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({ message: 'x', code: 'INSUFFICIENT_GAS', nativeGasBalance: BigInt(0) }),
      { ...context, fromChain: undefined }
    );

    expect(content.headline).toBe('Insufficient funds for gas');
    expect(content.subheadline).toBe("Your wallet can't pay for this transaction's gas.");
    expect(content.nativeBridgeUrl).toBeUndefined();
  });

  it('summarises a rejection and hides the technical details', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({
        message: 'User rejected the request.',
        details: 'User rejected the request.',
        code: 'USER_REJECTED',
        step: 'bridging'
      }),
      context
    );

    expect(content.headline).toBe('Request rejected');
    expect(content.subheadline).toBe('You rejected the request.');
    expect(content.technicalDetails).toBeUndefined();
  });

  it('treats an uncoded error that reads as a rejection the same way', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({ message: 'User rejected the request.' }),
      context
    );

    expect(content.headline).toBe('Request rejected');
    expect(content.technicalDetails).toBeUndefined();
  });

  it('summarises a revert, with the step and the tx hash in the technical details', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({
        message: 'Approval transaction reverted',
        code: 'REVERTED',
        step: 'approving',
        txHash: '0xdeadbeef'
      }),
      context
    );

    expect(content).toMatchObject({
      headline: 'Transaction reverted',
      subheadline: 'The network reverted the transaction. Please try again.',
      technicalDetails: {
        step: 'Approving the token',
        text: 'Approval transaction reverted',
        txHash: '0xdeadbeef'
      }
    });
    expect(content.nativeBridgeUrl).toBeUndefined();
  });

  it('keeps the generic summary for anything else, with the raw text in the technical details', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({
        message: 'An internal error was received.\n\nRequest Arguments: ...',
        details: 'An internal error was received.\nInternal JSON-RPC error.',
        step: 'bridging',
        nativeGasBalance: BigInt(5)
      }),
      context
    );

    expect(content).toMatchObject({
      mode: 'error',
      headline: 'Transaction failed',
      subheadline: 'Something went wrong. Please try again.',
      technicalDetails: {
        step: 'Sending the bridge transaction',
        // viem's shortMessage + details, preferred over the full message.
        text: 'An internal error was received.\nInternal JSON-RPC error.'
      }
    });
    expect(content.nativeBridgeUrl).toBeUndefined();
  });

  it('falls back to the error message when there is no separate raw text', () => {
    const content = resolveBridgeTransactionModalContent(
      errorState({ message: 'Wallet not ready' }),
      context
    );

    expect(content.headline).toBe('Transaction failed');
    expect(content.technicalDetails).toEqual({
      step: undefined,
      text: 'Wallet not ready',
      txHash: undefined
    });
  });
});
