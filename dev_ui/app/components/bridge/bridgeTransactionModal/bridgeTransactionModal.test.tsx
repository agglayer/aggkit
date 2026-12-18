import type { AppChain } from '@/app/types/appMode';
import type { BridgeExecutionError } from '@/app/types/bridge';
import type { Token } from '@/app/types/token';

import '@testing-library/jest-dom/vitest';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { BridgeTransactionModal } from './bridgeTransactionModal';

const ZERO_ADDRESS = '0x0000000000000000000000000000000000000000';

const token: Token = {
  chainId: 7733,
  address: ZERO_ADDRESS,
  decimals: 18,
  symbol: 'ETH',
  name: 'Ether',
  isNative: true
};

const fromChain: AppChain = {
  id: 7733,
  name: 'tajir-testnet',
  icon: '',
  explorer: 'https://explorer.example',
  networkId: 62,
  isTestnet: true,
  rpcUrl: 'https://rpc.example',
  etaL1Minutes: 1,
  etaL2Minutes: 1,
  bridgeAddress: '0x00000000000000000000000000000000000000bb',
  nativeBridgeURL: 'https://bridge.example.com',
  gasToken: { symbol: 'tTJR', decimals: 18 },
  nativeCurrency: {
    address: ZERO_ADDRESS,
    decimals: 18,
    name: 'Ether',
    symbol: 'ETH',
    logoURI: '',
    wethToken: '0x0000003f0000003F0000003F0000003f0000003f'
  }
};

const renderModal = (error: BridgeExecutionError) =>
  render(
    <BridgeTransactionModal
      open
      onClose={() => {}}
      state={{ isExecuting: false, currentStep: 'error', error }}
      token={token}
      fromChainName={fromChain.name}
      toChainName="Sepolia"
      amount="0.000005"
      needsApproval={false}
      explorerUrl={fromChain.explorer}
      fromChain={fromChain}
    />
  );

const getDetails = () =>
  document.querySelector<HTMLDetailsElement>('[data-test-id="bridge-error-details"]');

describe('BridgeTransactionModal — failed bridge', () => {
  it('says the failure was gas, with the balance, the native bridge link and the raw error collapsed', () => {
    renderModal({
      message: 'gas required exceeds allowance (0)',
      details: 'gas required exceeds allowance (0)',
      code: 'INSUFFICIENT_GAS',
      step: 'bridging',
      nativeGasBalance: BigInt(0)
    });

    expect(screen.getByText('Insufficient funds for gas')).toBeInTheDocument();
    expect(
      screen.getByText('You have 0 tTJR on tajir-testnet to pay for gas.')
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'native bridge' })).toHaveAttribute(
      'href',
      'https://bridge.example.com'
    );
    expect(screen.queryByText('Transaction failed')).not.toBeInTheDocument();

    const details = getDetails();
    expect(details).not.toBeNull();
    // Collapsed by default: the summary line is all that shows.
    expect(details).not.toHaveAttribute('open');
    expect(details).toHaveTextContent('Technical details');
    expect(details).toHaveTextContent('Step: Sending the bridge transaction');
    expect(details).toHaveTextContent('Error: gas required exceeds allowance (0)');
  });

  it('shows the generic summary for any other failure, with the raw error and tx hash collapsed', () => {
    renderModal({
      message: 'Internal JSON-RPC error.',
      details: 'An internal error was received.\nInternal JSON-RPC error.',
      step: 'approving',
      txHash: '0xdeadbeef'
    });

    expect(screen.getByText('Transaction failed')).toBeInTheDocument();
    expect(screen.getByText('Something went wrong. Please try again.')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'native bridge' })).toBeNull();

    const details = getDetails();
    expect(details).not.toHaveAttribute('open');
    expect(details).toHaveTextContent('Step: Approving the token');
    expect(details).toHaveTextContent('Internal JSON-RPC error.');
    expect(details).toHaveTextContent('Transaction: 0xdeadbeef');
  });

  it('names a revert', () => {
    renderModal({ message: 'Bridge transaction reverted', code: 'REVERTED', step: 'bridging' });

    expect(screen.getByText('Transaction reverted')).toBeInTheDocument();
    expect(getDetails()).toHaveTextContent('Error: Bridge transaction reverted');
  });

  it('names a rejection and shows no technical details for it', () => {
    renderModal({
      message: 'User rejected the request.',
      details: 'User rejected the request.',
      code: 'USER_REJECTED',
      step: 'bridging'
    });

    expect(screen.getByText('Request rejected')).toBeInTheDocument();
    expect(screen.getByText('You rejected the request.')).toBeInTheDocument();
    expect(getDetails()).toBeNull();
  });
});
