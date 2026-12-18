import type { AppChain } from '@/app/types/appMode';
import type { Token } from '@/app/types/token';

import '@testing-library/jest-dom/vitest';
import { render } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { BridgeFromSection } from './bridgeFromSection';

const ZERO_ADDRESS = '0x0000000000000000000000000000000000000000';
const WETH_ADDRESS = '0x0000003f0000003F0000003F0000003f0000003f';
const ONE = BigInt(10) ** BigInt(18);

const makeChain = (
  overrides: { wethToken?: string; gasToken?: AppChain['gasToken'] } = {}
): Pick<AppChain, 'gasToken' | 'nativeCurrency'> => ({
  gasToken: overrides.gasToken,
  nativeCurrency: {
    address: ZERO_ADDRESS,
    decimals: 18,
    name: 'Ether',
    symbol: 'ETH',
    logoURI: '',
    wethToken: overrides.wethToken ?? ZERO_ADDRESS
  }
});

const standardChain = makeChain();
const customGasTokenChain = makeChain({
  wethToken: WETH_ADDRESS,
  gasToken: { symbol: 'tTJR', decimals: 18 }
});

const nativeToken: Token = {
  chainId: 7733,
  address: ZERO_ADDRESS,
  decimals: 18,
  symbol: 'ETH',
  name: 'Ether',
  logoURI: 'https://icon.example/eth.svg',
  isNative: true
};

const renderSection = (props: {
  fromChain?: Pick<AppChain, 'gasToken' | 'nativeCurrency'>;
  nativeGasBalance?: bigint;
  nativeGasBalanceLoading?: boolean;
}) =>
  render(
    <BridgeFromSection
      chainOptions={[{ value: '7733', label: 'tajir-testnet' }]}
      selectedChainId={7733}
      onSelectChain={() => {}}
      amount=""
      onAmountChange={() => {}}
      // The balance the form displays for the selected token: 0.000005 (WETH
      // on a custom gas token chain).
      rawBalance="5000000000000"
      balancesLoading={false}
      selectedToken={nativeToken}
      onOpenTokenSelector={() => {}}
      {...props}
    />
  );

const gasBalance = (container: HTMLElement) =>
  container.querySelector('[data-test-id="native-gas-balance"]');

describe('BridgeFromSection — native gas balance line', () => {
  it('shows the gas token balance on a custom gas token chain, next to the token balance', () => {
    const { container } = renderSection({
      fromChain: customGasTokenChain,
      nativeGasBalance: BigInt(5) * ONE
    });

    expect(gasBalance(container)).toHaveTextContent('Gas balance: 5 tTJR');
    // The selected token's own balance is still there, and is a different one.
    expect(container).toHaveTextContent('Balance: 0.000005');
  });

  it('shows a zero gas balance as 0, not as nothing', () => {
    const { container } = renderSection({
      fromChain: customGasTokenChain,
      nativeGasBalance: BigInt(0)
    });

    expect(gasBalance(container)).toHaveTextContent('Gas balance: 0 tTJR');
  });

  it('uses the generic label when the chain declares no gasToken', () => {
    const { container } = renderSection({
      fromChain: makeChain({ wethToken: WETH_ADDRESS }),
      nativeGasBalance: ONE
    });

    expect(gasBalance(container)).toHaveTextContent('Native gas token balance: 1');
    expect(gasBalance(container)).not.toHaveTextContent('ETH');
  });

  it('shows "..." while the gas balance is loading', () => {
    const { container } = renderSection({
      fromChain: customGasTokenChain,
      nativeGasBalanceLoading: true
    });

    expect(gasBalance(container)).toHaveTextContent('Gas balance: ...');
  });

  it('shows nothing when the gas balance is unknown (not connected, or its read failed)', () => {
    const { container } = renderSection({ fromChain: customGasTokenChain });

    expect(gasBalance(container)).toBeNull();
  });

  it('is never shown on a standard chain, even with a balance or while loading', () => {
    const withBalance = renderSection({ fromChain: standardChain, nativeGasBalance: ONE });
    expect(gasBalance(withBalance.container)).toBeNull();
    withBalance.unmount();

    const loading = renderSection({ fromChain: standardChain, nativeGasBalanceLoading: true });
    expect(gasBalance(loading.container)).toBeNull();
    loading.unmount();

    // Not even when a standard chain declares gasToken.
    const declared = renderSection({
      fromChain: makeChain({ gasToken: { symbol: 'POL', decimals: 18 } }),
      nativeGasBalance: ONE
    });
    expect(gasBalance(declared.container)).toBeNull();
  });

  it('is not shown when the source chain is unknown', () => {
    const { container } = renderSection({ nativeGasBalance: ONE });

    expect(gasBalance(container)).toBeNull();
  });
});
