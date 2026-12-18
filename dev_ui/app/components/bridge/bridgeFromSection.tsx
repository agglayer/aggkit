'use client';

import type { DropdownOption } from '@/app/components/ui/dropdown';
import type { AppChain } from '@/app/types/appMode';
import type { Token } from '@/app/types/token';

import { AmountInput } from '@/app/components/ui/amountInput';
import { BadgeImageFallback } from '@/app/components/ui/badgeImageFallback';
import { Dropdown } from '@/app/components/ui/dropdown';
import { ZERO_ADDRESS } from '@/app/types/bridge';
import { normalize, summarizeError } from '@/app/utils/format';
import { getGasBalanceLabel, hasCustomGasToken } from '@/app/utils/gas';
import { formatTokenBalance, getTokenLogoUrl, portionOfBalance } from '@/app/utils/tokens';
import { useMemo } from 'react';

interface BridgeFromSectionProps {
  chainOptions: DropdownOption[];
  selectedChainId: number;
  onSelectChain: (chainId: number) => void;
  amount: string;
  onAmountChange: (value: string) => void;
  rawBalance?: string;
  balancesLoading: boolean;
  balanceError?: unknown;
  selectedToken?: Token;
  onOpenTokenSelector: () => void;
  maxNativeAmount?: string;
  // The source chain and the wallet's REAL native balance on it (wei;
  // undefined while unknown), for the gas balance line below. Only used on a
  // custom gas token chain -- see nativeGasBalanceText.
  fromChain?: Pick<AppChain, 'gasToken' | 'nativeCurrency'>;
  nativeGasBalance?: bigint;
  nativeGasBalanceLoading?: boolean;
}

export const BridgeFromSection = ({
  chainOptions,
  selectedChainId,
  onSelectChain,
  amount,
  onAmountChange,
  rawBalance,
  balancesLoading,
  balanceError,
  selectedToken,
  onOpenTokenSelector,
  maxNativeAmount,
  fromChain,
  nativeGasBalance,
  nativeGasBalanceLoading = false
}: BridgeFromSectionProps) => {
  const balanceText = selectedToken ? formatTokenBalance(selectedToken, rawBalance) : '0';

  // On a custom gas token chain (currency.wethToken set) the balance above,
  // for the chain's "native" token, is WETH: the token that actually pays for
  // gas is not selectable and its balance would otherwise be invisible. Show
  // it on its own line. Never on a standard chain, where the native token IS
  // the selectable one and this would just repeat its balance. Nothing when
  // the balance is unknown (not connected, or its read failed).
  const nativeGasBalanceText = useMemo(() => {
    if (!fromChain || !hasCustomGasToken(fromChain)) return undefined;
    if (nativeGasBalanceLoading) return 'Gas balance: ...';
    if (nativeGasBalance === undefined) return undefined;
    return getGasBalanceLabel(fromChain, nativeGasBalance);
  }, [fromChain, nativeGasBalance, nativeGasBalanceLoading]);

  const quickActions = useMemo(() => {
    if (!selectedToken) return [];
    const isNativeToken =
      selectedToken.isNative || normalize(selectedToken.address) === normalize(ZERO_ADDRESS);
    const maxValue =
      isNativeToken && maxNativeAmount
        ? maxNativeAmount
        : portionOfBalance(selectedToken, rawBalance, 1);
    return [
      { label: '25%', value: portionOfBalance(selectedToken, rawBalance, 0.25) },
      { label: '50%', value: portionOfBalance(selectedToken, rawBalance, 0.5) },
      { label: 'MAX', value: maxValue }
    ];
  }, [rawBalance, selectedToken, maxNativeAmount]);

  return (
    <section className="space-y-2">
      <div className="flex items-center justify-between">
        <span className="text-sm font-semibold text-muted">Bridge from</span>
      </div>

      <div className="grid grid-cols-1 md:grid-cols-[240px,1fr] gap-3">
        <Dropdown
          options={chainOptions}
          selectedValue={selectedChainId.toString()}
          onSelect={(option) => onSelectChain(Number(option.value))}
          testId="from-chain-selector"
        />

        <AmountInput
          value={amount}
          onChange={onAmountChange}
          placeholder="0"
          balanceText={balancesLoading ? '...' : balanceText}
          balanceError={balanceError ? summarizeError(balanceError) : undefined}
          inputTestId="bridge-amount-input"
          tokenLabel={selectedToken?.symbol ?? 'Select token'}
          tokenButtonTestId="token-selector-trigger"
          tokenIcon={
            selectedToken ? (
              <BadgeImageFallback
                src={
                  selectedToken.logoURI ||
                  getTokenLogoUrl({
                    chainId: selectedToken.chainId,
                    address: selectedToken.address
                  })
                }
                size="sm"
                fallbackText={selectedToken.symbol}
              />
            ) : undefined
          }
          onClick={onOpenTokenSelector}
          quickActions={quickActions}
        />
      </div>

      {nativeGasBalanceText && (
        <div className="px-1 text-right text-sm text-grey" data-test-id="native-gas-balance">
          {nativeGasBalanceText}
        </div>
      )}
    </section>
  );
};
