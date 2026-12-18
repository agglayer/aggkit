import { useAggNative } from '@/app/context/aggLayerSdk';
import { useAppMode } from '@/app/context/appMode';
import { useQuery } from '@tanstack/react-query';
import { useMemo } from 'react';

type UseNativeGasBalanceParams = {
  chainId?: number;
  userAddress?: string;
  enabled?: boolean;
};

// The wallet's REAL native balance on `chainId` -- what it pays gas with.
// Deliberately separate from useTokenBalance: on a custom gas token chain
// (currency.wethToken set) that hook reads the WETH ERC-20 for the chain's
// "native" token, so the balance the form displays there says nothing about
// whether the wallet can pay for a transaction.
//
// `balance` is undefined while loading AND when the read failed: callers must
// treat undefined as "unknown" and never block the user on it.
export const useNativeGasBalance = ({
  chainId,
  userAddress,
  enabled = true
}: UseNativeGasBalanceParams) => {
  const native = useAggNative();
  const { mode } = useAppMode();
  const canFetch = Boolean(enabled && userAddress && chainId);

  const { data, isLoading, isError } = useQuery({
    queryKey: ['native-gas-balance', mode, chainId, userAddress],
    enabled: canFetch,
    staleTime: 15_000,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchOnMount: false,
    retryOnMount: false,
    retry: 0,
    queryFn: async () => {
      if (!userAddress || !chainId) {
        throw new Error('MISSING_PARAMS');
      }
      return native.getNativeBalance(userAddress, chainId);
    }
  });

  const balance = useMemo(() => {
    if (data === undefined || isError) return undefined;
    try {
      return BigInt(data);
    } catch {
      return undefined;
    }
  }, [data, isError]);

  return { balance, isLoading, isError };
};
