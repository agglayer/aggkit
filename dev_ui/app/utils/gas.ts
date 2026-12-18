import type { AppChain } from '@/app/types/appMode';

import { ZERO_ADDRESS } from '@/app/types/bridge';
import { formatTokenAmount, normalize } from '@/app/utils/format';
import { formatUnits } from 'viem';

type GasTokenChain = Pick<AppChain, 'gasToken' | 'nativeCurrency'>;

// Wording used when a chain's gas token can't be named: a custom gas token
// chain (currency.wethToken set) that doesn't declare `gasToken`.
export const GENERIC_GAS_TOKEN_LABEL = 'the native gas token';

// True on a custom gas token chain, i.e. when config.json's
// chains.<key>.currency.wethToken is set to a non-zero address. On such a
// chain `nativeCurrency` describes the bridge's WETH, NOT the token the
// wallet pays gas in -- see config/configSchema.mjs's wethToken comment.
export const hasCustomGasToken = (chain: Pick<AppChain, 'nativeCurrency'>): boolean =>
  Boolean(chain.nativeCurrency.wethToken) &&
  normalize(chain.nativeCurrency.wethToken) !== normalize(ZERO_ADDRESS);

// The token a wallet pays gas in on `chain`. `symbol` is undefined when it
// can't be known: config.json's chains.<key>.gasToken wins when set;
// otherwise `currency` is the gas token as long as currency.wethToken is
// unset; otherwise (custom gas token chain without `gasToken`) the symbol is
// unknown and callers fall back to GENERIC_GAS_TOKEN_LABEL.
export const getGasToken = (chain: GasTokenChain): { symbol?: string; decimals: number } => {
  if (chain.gasToken) return chain.gasToken;
  if (!hasCustomGasToken(chain)) {
    return { symbol: chain.nativeCurrency.symbol, decimals: chain.nativeCurrency.decimals };
  }
  return { decimals: chain.nativeCurrency.decimals };
};

// `balance` (wei of the chain's native gas token) as user-facing text:
// "0.0001 tTJR", or "0.0001 of the native gas token" when the gas token
// can't be named.
const formatGasBalance = (chain: GasTokenChain, balance: bigint): string => {
  const { symbol, decimals } = getGasToken(chain);
  const amount = formatTokenAmount(formatUnits(balance, decimals));
  return symbol ? `${amount} ${symbol}` : `${amount} of ${GENERIC_GAS_TOKEN_LABEL}`;
};

// The bridge form's always-visible gas balance line on a custom gas token
// chain: "Gas balance: 5 tTJR", or "Native gas token balance: 5" when the gas
// token can't be named.
export const getGasBalanceLabel = (chain: GasTokenChain, balance: bigint): string => {
  const { symbol, decimals } = getGasToken(chain);
  const amount = formatTokenAmount(formatUnits(balance, decimals));
  return symbol ? `Gas balance: ${amount} ${symbol}` : `Native gas token balance: ${amount}`;
};

// Hand-authored, user-facing: the bridge form's "not enough gas" warning.
// States what the wallet holds rather than what the transaction would cost:
// the form has no real estimate to quote, only a fixed-gas approximation.
export const getGasBalanceMessage = (
  chain: GasTokenChain & Pick<AppChain, 'name'>,
  balance: bigint
): string => `You have ${formatGasBalance(chain, balance)} on ${chain.name} to pay for gas`;

// Hand-authored, user-facing: the bridge failure modal, for a bridge that
// failed because the wallet couldn't pay for it. Same sentence as the form's
// warning when the balance is known; when it could not be re-read, it only
// names the gas token.
export const getBridgeGasFailureMessage = (
  chain: GasTokenChain & Pick<AppChain, 'name'>,
  balance: bigint | undefined
): string =>
  balance === undefined
    ? `You don't have enough ${getGasToken(chain).symbol ?? `of ${GENERIC_GAS_TOKEN_LABEL}`} on ${chain.name} to pay for gas`
    : getGasBalanceMessage(chain, balance);

// Hand-authored, user-facing: shown verbatim by the manual claim's result
// modal when the wallet's `balance` on the destination chain can't pay for
// the claim.
export const getInsufficientClaimGasMessage = (
  chain: GasTokenChain & Pick<AppChain, 'name'>,
  balance: bigint
): string =>
  `You have ${formatGasBalance(chain, balance)} on ${chain.name}, not enough to pay for this claim's gas`;

// Copy of the bridge form's advisory shown when bridging native ETH from
// mainnet to `chain`, a destination that declares a nativeBridgeURL (see
// app/hooks/useBridge.ts's nativeBridgeUrl): the AggLayer bridge mints WETH
// there, never the chain's own native token -- which is NOT necessarily ETH
// (a custom gas token chain), so it is named through getGasToken. The message
// is `${body} ${linkLead} <link>native bridge</link>.`; the link itself is
// rendered by app/components/bridge/bridgeCard.tsx.
export const getNativeBridgeAdvisory = (
  chain: GasTokenChain & Pick<AppChain, 'name'>
): { title: string; body: string; linkLead: string } => {
  const { symbol } = getGasToken(chain);
  const minted = `Bridging ETH to ${chain.name} this way mints wrapped ETH (WETH) there`;
  return {
    title: `You'll receive WETH on ${chain.name}`,
    body: symbol
      ? `${minted}. ${chain.name}'s native token, used to pay for gas, is ${symbol}.`
      : `${minted}, not ${chain.name}'s native token, which is used to pay for gas.`,
    linkLead: `To get ${symbol ?? GENERIC_GAS_TOKEN_LABEL}, use its`
  };
};

// Whether a wallet holding `nativeBalance` (wei of the REAL native gas token
// on the chain sending the transaction) can't pay for a transaction that
// costs `gasCost` in gas.
//
// - Unknown balance (still loading, or the read failed): never insufficient.
//   A failed read must not block the user.
// - Zero balance: always insufficient -- no transaction can be paid for.
// - Otherwise insufficient only when the balance is below gasCost. An
//   unknown/failed estimate is passed as `gasCost` undefined (or 0), which
//   reduces this to the "zero balance" rule above.
export const isGasInsufficient = (params: {
  nativeBalance: bigint | undefined;
  gasCost?: bigint;
}): boolean => {
  const { nativeBalance, gasCost = BigInt(0) } = params;
  if (nativeBalance === undefined) return false;
  if (nativeBalance === BigInt(0)) return true;
  return nativeBalance < gasCost;
};
