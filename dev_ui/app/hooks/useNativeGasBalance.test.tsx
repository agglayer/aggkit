import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// Same setup as useTokenBalance.test.tsx. The point of this hook is that it
// ALWAYS reads the wallet's real native balance -- there is no token (and so
// no currency.wethToken override) in its inputs at all.
vi.mock('@/app/context/aggLayerSdk', () => ({
  useAggNative: vi.fn()
}));
vi.mock('@/app/context/appMode', () => ({
  useAppMode: vi.fn()
}));

import { useAggNative } from '@/app/context/aggLayerSdk';
import { useAppMode } from '@/app/context/appMode';

import { useNativeGasBalance } from './useNativeGasBalance';

const USER_ADDRESS = '0x00000000000000000000000000000000000000bb';
const CHAIN_ID = 7733;

const renderGasBalance = (params: { userAddress?: string } = { userAddress: USER_ADDRESS }) => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  );
  return renderHook(
    () => useNativeGasBalance({ chainId: CHAIN_ID, userAddress: params.userAddress }),
    { wrapper }
  );
};

const mockNative = (getNativeBalance: ReturnType<typeof vi.fn>) => {
  const erc20 = vi.fn();
  vi.mocked(useAggNative).mockReturnValue({
    getNativeBalance,
    erc20
  } as unknown as ReturnType<typeof useAggNative>);
  return { erc20 };
};

describe('useNativeGasBalance', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(useAppMode).mockReturnValue({ mode: 'testnet' } as unknown as ReturnType<
      typeof useAppMode
    >);
  });

  it("reads the wallet's native balance on the given chain, never an ERC-20", async () => {
    const getNativeBalance = vi.fn().mockResolvedValue('5000000000000');
    const { erc20 } = mockNative(getNativeBalance);

    const { result } = renderGasBalance();

    await waitFor(() => expect(result.current.balance).toBe(BigInt('5000000000000')));
    expect(getNativeBalance).toHaveBeenCalledWith(USER_ADDRESS, CHAIN_ID);
    expect(erc20).not.toHaveBeenCalled();
  });

  it('reports a zero balance as 0n, not as unknown', async () => {
    mockNative(vi.fn().mockResolvedValue('0'));

    const { result } = renderGasBalance();

    await waitFor(() => expect(result.current.balance).toBe(BigInt(0)));
  });

  it('leaves the balance undefined (unknown) when the read fails', async () => {
    mockNative(vi.fn().mockRejectedValue(new Error('HTTP error 403')));

    const { result } = renderGasBalance();

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.balance).toBeUndefined();
  });

  it('does not read anything without a wallet address', () => {
    const getNativeBalance = vi.fn();
    mockNative(getNativeBalance);

    const { result } = renderGasBalance({ userAddress: undefined });

    expect(getNativeBalance).not.toHaveBeenCalled();
    expect(result.current.balance).toBeUndefined();
  });
});
