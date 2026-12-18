import type { Token } from '@/app/types/token';

import { act, renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

// Two derivations are covered here, each in its own describe block:
// - `nativeBridgeUrl`: advisory-only, surfaced ONLY when bridging native ETH
//   (isNative) FROM mainnet (fromChain.networkId === 0) TO a chain that
//   declares its own nativeBridgeURL -- see config/configSchema.mjs's
//   nativeBridgeURL comment.
// - the INSUFFICIENT_GAS validation error: the wallet's real native balance
//   on the source chain can't pay for the bridge transaction.
// Every other dependency (allowance, gas estimate, token and native gas
// balances) is mocked out so this stays scoped to those derivations.
vi.mock('@/app/context/appMode', () => ({
  useAppMode: vi.fn()
}));
vi.mock('@/app/context/token', () => ({
  useTokens: vi.fn()
}));
vi.mock('@/app/context/walletContext', () => ({
  useWallet: vi.fn()
}));
vi.mock('@/app/hooks/useCheckAllowance', () => ({
  useCheckAllowance: vi.fn()
}));
vi.mock('@/app/hooks/useGasEstimate', () => ({
  useGasEstimate: vi.fn()
}));
vi.mock('@/app/hooks/useNativeGasBalance', () => ({
  useNativeGasBalance: vi.fn()
}));
vi.mock('@/app/hooks/useTokenBalance', () => ({
  useTokenBalance: vi.fn()
}));

import { useAppMode } from '@/app/context/appMode';
import { useTokens } from '@/app/context/token';
import { useWallet } from '@/app/context/walletContext';
import { useCheckAllowance } from '@/app/hooks/useCheckAllowance';
import { useGasEstimate } from '@/app/hooks/useGasEstimate';
import { useNativeGasBalance } from '@/app/hooks/useNativeGasBalance';
import { useTokenBalance } from '@/app/hooks/useTokenBalance';

import { useBridge } from './useBridge';

const mkAddress = (suffix: string) => `0x${'0'.repeat(40 - suffix.length)}${suffix}`;
const ZERO_ADDRESS = mkAddress('0');
const NATIVE_BRIDGE_URL = 'https://bridge.example.com';

const L1_CHAIN_ID = 1;
const L2_CHAIN_ID = 2;
const L2_OTHER_CHAIN_ID = 3;

const makeChain = (overrides: Record<string, unknown> = {}) => ({
  id: L2_CHAIN_ID,
  name: 'L2',
  icon: '',
  explorer: '',
  networkId: 1,
  isTestnet: true,
  rpcUrl: 'https://rpc.example',
  etaL1Minutes: 1,
  etaL2Minutes: 1,
  bridgeAddress: mkAddress('bb'),
  nativeCurrency: {
    address: ZERO_ADDRESS,
    decimals: 18,
    name: 'Ether',
    symbol: 'ETH',
    logoURI: '',
    wethToken: ZERO_ADDRESS
  },
  ...overrides
});

const l1Chain = makeChain({ id: L1_CHAIN_ID, name: 'L1', networkId: 0 });
const l2ChainWithNativeBridge = makeChain({
  id: L2_CHAIN_ID,
  name: 'L2',
  networkId: 1,
  nativeBridgeURL: NATIVE_BRIDGE_URL
});
const l2ChainWithoutNativeBridge = makeChain({ id: L2_CHAIN_ID, name: 'L2', networkId: 1 });
const l2OtherChain = makeChain({ id: L2_OTHER_CHAIN_ID, name: 'L2 other', networkId: 2 });

const nativeToken: Token = {
  chainId: L1_CHAIN_ID,
  address: ZERO_ADDRESS,
  decimals: 18,
  symbol: 'ETH',
  name: 'Ether',
  isNative: true
};

const erc20Token: Token = {
  chainId: L1_CHAIN_ID,
  address: mkAddress('cc'),
  decimals: 18,
  symbol: 'USDC',
  name: 'USD Coin'
};

const setUpMocks = (chains: unknown[], tokens: Token[]) => {
  vi.mocked(useAppMode).mockReturnValue({
    chains,
    defaultFromChainId: L1_CHAIN_ID,
    defaultToChainId: L2_CHAIN_ID
  } as unknown as ReturnType<typeof useAppMode>);
  vi.mocked(useTokens).mockReturnValue({
    listTokens: () => tokens
  } as unknown as ReturnType<typeof useTokens>);
  vi.mocked(useWallet).mockReturnValue({
    address: undefined,
    status: 'disconnected'
  } as unknown as ReturnType<typeof useWallet>);
  vi.mocked(useCheckAllowance).mockReturnValue({
    needsApproval: false,
    loading: false,
    refetchAllowance: vi.fn()
  } as unknown as ReturnType<typeof useCheckAllowance>);
  vi.mocked(useGasEstimate).mockReturnValue({
    maxAmount: BigInt(0),
    feeWei: BigInt(0),
    feeFormatted: '',
    isLoading: false
  } as unknown as ReturnType<typeof useGasEstimate>);
  vi.mocked(useNativeGasBalance).mockReturnValue({
    balance: undefined,
    isLoading: false,
    isError: false
  });
  vi.mocked(useTokenBalance).mockReturnValue({
    rawBalance: undefined,
    isLoading: false,
    isError: false
  } as unknown as ReturnType<typeof useTokenBalance>);
};

describe('useBridge — nativeBridgeUrl', () => {
  it('surfaces the URL when bridging native ETH from mainnet to a chain that declares one', () => {
    setUpMocks([l1Chain, l2ChainWithNativeBridge], [nativeToken]);
    const { result } = renderHook(() => useBridge());

    expect(result.current.derived.nativeBridgeUrl).toBe(NATIVE_BRIDGE_URL);
  });

  it('stays undefined when the destination chain declares no nativeBridgeURL', () => {
    setUpMocks([l1Chain, l2ChainWithoutNativeBridge], [nativeToken]);
    const { result } = renderHook(() => useBridge());

    expect(result.current.derived.nativeBridgeUrl).toBeUndefined();
  });

  it('stays undefined when the source chain is not mainnet, even with a native token selected', () => {
    // Origin is L2 (networkId 1), not mainnet (networkId 0).
    setUpMocks(
      [l2ChainWithoutNativeBridge, l2OtherChain],
      [{ ...nativeToken, chainId: L2_CHAIN_ID }]
    );
    const { result } = renderHook(() => useBridge());

    expect(result.current.derived.nativeBridgeUrl).toBeUndefined();
  });

  it('stays undefined when the selected token is a plain ERC-20, not native ETH', () => {
    setUpMocks([l1Chain, l2ChainWithNativeBridge], [erc20Token]);
    const { result } = renderHook(() => useBridge());

    expect(result.current.derived.nativeBridgeUrl).toBeUndefined();
  });
});

// A connected wallet with everything else valid, so the only thing left for
// validationError to report is the balance/gas outcome under test.
const WALLET_ADDRESS = mkAddress('aa');
const WETH_ADDRESS = mkAddress('3f');
const ONE = BigInt(10) ** BigInt(18);
// What useGasEstimate reports for one bridge transaction: for a native bridge
// (no approval) `feeWei` and `maxAmount` are the same figure.
const GAS_COST = BigInt(10) ** BigInt(15);

const customGasTokenChain = makeChain({
  id: L2_CHAIN_ID,
  name: 'tajir-testnet',
  networkId: 1,
  gasToken: { symbol: 'tTJR', decimals: 18 },
  nativeCurrency: {
    address: ZERO_ADDRESS,
    decimals: 18,
    name: 'Ether',
    symbol: 'ETH',
    logoURI: '',
    wethToken: WETH_ADDRESS
  }
});

const setUpGasMocks = (params: {
  chains: unknown[];
  token: Token;
  // The balance the form displays for `token` (WETH on a custom gas token
  // chain), in wei.
  tokenBalance: bigint;
  // The wallet's real native balance on the source chain; undefined = the
  // read failed / is still loading.
  nativeGasBalance: bigint | undefined;
  // 0 = the gas price couldn't be read, so there is no estimate.
  gasCost?: bigint;
}) => {
  const { chains, token, tokenBalance, nativeGasBalance, gasCost = GAS_COST } = params;
  setUpMocks(chains, [token]);
  vi.mocked(useAppMode).mockReturnValue({
    chains,
    defaultFromChainId: token.chainId,
    defaultToChainId: token.chainId === L1_CHAIN_ID ? L2_CHAIN_ID : L1_CHAIN_ID
  } as unknown as ReturnType<typeof useAppMode>);
  vi.mocked(useWallet).mockReturnValue({
    address: WALLET_ADDRESS,
    status: 'connected'
  } as unknown as ReturnType<typeof useWallet>);
  vi.mocked(useTokenBalance).mockReturnValue({
    rawBalance: tokenBalance.toString(),
    isLoading: false,
    isError: false
  } as unknown as ReturnType<typeof useTokenBalance>);
  vi.mocked(useGasEstimate).mockReturnValue({
    maxAmount: gasCost,
    feeWei: gasCost,
    feeFormatted: '',
    isLoading: false
  } as unknown as ReturnType<typeof useGasEstimate>);
  vi.mocked(useNativeGasBalance).mockReturnValue({
    balance: nativeGasBalance,
    isLoading: false,
    isError: false
  });
};

const renderWithAmount = (amount: string) => {
  const rendered = renderHook(() => useBridge());
  act(() => rendered.result.current.actions.setAmount(amount));
  return rendered;
};

describe('useBridge — INSUFFICIENT_GAS', () => {
  it("reads the gas balance as the wallet's native balance on the source chain", () => {
    setUpGasMocks({
      chains: [l1Chain, customGasTokenChain],
      token: { ...nativeToken, chainId: L2_CHAIN_ID, wethToken: WETH_ADDRESS },
      tokenBalance: ONE,
      nativeGasBalance: ONE
    });
    renderWithAmount('0.5');

    expect(vi.mocked(useNativeGasBalance)).toHaveBeenLastCalledWith({
      chainId: L2_CHAIN_ID,
      userAddress: WALLET_ADDRESS,
      enabled: true
    });
  });

  it('reports INSUFFICIENT_GAS when the native balance is 0', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: erc20Token,
      tokenBalance: ONE,
      nativeGasBalance: BigInt(0)
    });
    const { result } = renderWithAmount('0.5');

    expect(result.current.status.validationError).toBe('INSUFFICIENT_GAS');
    expect(result.current.status.isValid).toBe(false);
    expect(result.current.status.showGasWarning).toBe(true);
    expect(result.current.balance.nativeGas).toBe(BigInt(0));
    expect(result.current.derived.gasTokenSymbol).toBe('ETH');
  });

  it('only warns, without blocking, when the native balance is positive but below the approximate gas cost', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: erc20Token,
      tokenBalance: ONE,
      nativeGasBalance: GAS_COST - BigInt(1)
    });
    const { result } = renderWithAmount('0.5');

    expect(result.current.status.validationError).toBeNull();
    expect(result.current.status.isValid).toBe(true);
    expect(result.current.status.showGasWarning).toBe(true);
    expect(result.current.balance.nativeGas).toBe(GAS_COST - BigInt(1));
  });

  it('is valid when the native balance covers the estimated gas cost', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: erc20Token,
      tokenBalance: ONE,
      nativeGasBalance: GAS_COST
    });
    const { result } = renderWithAmount('0.5');

    expect(result.current.status.validationError).toBeNull();
    expect(result.current.status.showGasWarning).toBe(false);
  });

  it('reports INSUFFICIENT_GAS, not INSUFFICIENT_BALANCE, on a custom gas token chain with WETH > 0 and native = 0', () => {
    setUpGasMocks({
      chains: [l1Chain, customGasTokenChain],
      token: { ...nativeToken, chainId: L2_CHAIN_ID, wethToken: WETH_ADDRESS },
      tokenBalance: BigInt(5) * BigInt(10) ** BigInt(12),
      nativeGasBalance: BigInt(0)
    });
    const { result } = renderWithAmount('0.000005');

    expect(result.current.status.validationError).toBe('INSUFFICIENT_GAS');
    expect(result.current.derived.gasTokenSymbol).toBe('tTJR');
  });

  it('does not add the amount to the gas requirement on a custom gas token chain (WETH is burned, msg.value is 0)', () => {
    setUpGasMocks({
      chains: [l1Chain, customGasTokenChain],
      token: { ...nativeToken, chainId: L2_CHAIN_ID, wethToken: WETH_ADDRESS },
      tokenBalance: ONE,
      // Enough for gas, far below the bridged amount.
      nativeGasBalance: GAS_COST
    });
    const { result } = renderWithAmount('1');

    expect(result.current.status.validationError).toBeNull();
  });

  it('neither warns nor blocks on a positive balance when there is no gas estimate', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: erc20Token,
      tokenBalance: ONE,
      nativeGasBalance: BigInt(1),
      gasCost: BigInt(0)
    });
    const { result } = renderWithAmount('0.5');
    expect(result.current.status.validationError).toBeNull();
    expect(result.current.status.showGasWarning).toBe(false);

    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: erc20Token,
      tokenBalance: ONE,
      nativeGasBalance: BigInt(0),
      gasCost: BigInt(0)
    });
    const { result: zeroResult } = renderWithAmount('0.5');
    expect(zeroResult.current.status.validationError).toBe('INSUFFICIENT_GAS');
  });

  it('never blocks when the native balance could not be read', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: erc20Token,
      tokenBalance: ONE,
      nativeGasBalance: undefined
    });
    const { result } = renderWithAmount('0.5');

    expect(result.current.status.validationError).toBeNull();
    expect(result.current.status.showGasWarning).toBe(false);
    expect(result.current.balance.nativeGas).toBeUndefined();
  });

  it('does not block a native bridge on a standard chain on the approximation (left to the balance / "Max" logic)', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: nativeToken,
      tokenBalance: ONE,
      nativeGasBalance: ONE
    });
    // The whole balance: covered by it, leaving nothing for gas. Same as
    // before this check existed -- the wallet reports it at signing.
    const { result } = renderWithAmount('1');

    expect(result.current.status.validationError).toBeNull();
    expect(result.current.status.showGasWarning).toBe(false);
  });

  it('accepts the "Max" native amount, which already reserves the gas estimate', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: nativeToken,
      tokenBalance: ONE,
      nativeGasBalance: ONE
    });
    const { result } = renderHook(() => useBridge());
    const max = result.current.balance.maxNativeAmount;
    act(() => result.current.actions.setAmount(max));

    expect(max).toBe('0.999');
    expect(result.current.status.validationError).toBeNull();
  });

  it('still reports INSUFFICIENT_BALANCE when the amount exceeds the token balance', () => {
    setUpGasMocks({
      chains: [l1Chain, l2ChainWithoutNativeBridge],
      token: erc20Token,
      tokenBalance: ONE,
      nativeGasBalance: BigInt(0)
    });
    const { result } = renderWithAmount('2');

    expect(result.current.status.validationError).toBe('INSUFFICIENT_BALANCE');
    // The warning itself doesn't depend on the amount: no gas at all.
    expect(result.current.status.showGasWarning).toBe(true);
  });
});
