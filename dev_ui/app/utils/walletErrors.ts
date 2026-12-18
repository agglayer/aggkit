import {
  BaseError,
  ContractFunctionRevertedError,
  ExecutionRevertedError,
  InsufficientFundsError,
  UserRejectedRequestError
} from 'viem';

// EIP-1193's "User Rejected Request" error code. Every injected wallet that
// implements the spec returns this when the user dismisses a prompt, and it
// is the machine-readable signal that does NOT depend on the wallet's error
// copy or the user's locale.
const EIP1193_USER_REJECTED = 4001;

// Fallback only -- see isUserRejectionError. Kept because the *displayed*
// error (ClaimResultModal) only ever receives an already-flattened
// `error.message` string, never the thrown object, so a substring match is
// the only check available at that layer.
const REJECTION_MESSAGE_FRAGMENTS = ['rejected', 'denied', 'user refused'];

// Message-only rejection check, for callers that hold nothing but a string
// (ClaimExecutionState.error.message). Necessarily approximate: a wallet
// that reports a rejection in a non-English message, or an unrelated error
// whose text happens to contain "rejected", both fool it. Prefer
// isUserRejectionError below wherever the thrown value itself is in scope.
export const isUserRejectionMessage = (message?: string): boolean => {
  if (!message) return false;
  const lowerMessage = message.toLowerCase();
  return REJECTION_MESSAGE_FRAGMENTS.some((fragment) => lowerMessage.includes(fragment));
};

const hasUserRejectedCode = (candidate: unknown): boolean =>
  typeof candidate === 'object' &&
  candidate !== null &&
  'code' in candidate &&
  (candidate as { code?: unknown }).code === EIP1193_USER_REJECTED;

// Walks a thrown value's `cause` chain, depth-bounded so a self-referential
// or pathologically deep chain can't spin. Used for raw EIP-1193 errors that
// viem did not wrap into one of its own classes (viem-wrapped ones are
// handled by BaseError.walk instead).
const someCause = (error: unknown, predicate: (candidate: unknown) => boolean): boolean => {
  let candidate: unknown = error;
  for (let depth = 0; depth < 10 && candidate !== null && candidate !== undefined; depth += 1) {
    if (predicate(candidate)) return true;
    candidate = (candidate as { cause?: unknown }).cause;
  }
  return false;
};

// Did the user dismiss the wallet prompt?
//
// Checked typed-first, per review comment 3862948256 (C7), which asked
// specifically for "viem's UserRejectedRequestError / code 4001":
//
//  1. `BaseError.walk` for viem's own `UserRejectedRequestError`. The walk
//     matters -- viem does NOT throw it at the top level: `sendTransaction`
//     surfaces a `TransactionExecutionError` with the rejection as its
//     `cause`, so a bare `instanceof UserRejectedRequestError` on the caught
//     value is always false.
//  2. A raw `code === 4001` anywhere down the `cause` chain, for a provider
//     error that reached us without viem mapping it.
//  3. Only then the message substrings, for anything that carries neither.
//
// Steps 1-2 are locale- and copy-independent, which the substring check is
// not: a wallet returning `{ code: 4001, message: 'Usuario canceló la
// solicitud' }` is a rejection that no English substring list can see.
export const isUserRejectionError = (error: unknown): boolean => {
  if (error instanceof BaseError && error.walk((e) => e instanceof UserRejectedRequestError)) {
    return true;
  }
  if (someCause(error, hasUserRejectedCode)) return true;
  return isUserRejectionMessage(error instanceof Error ? error.message : String(error));
};

// What nodes say when the sender can't pay for a transaction. Matched as a
// fallback for errors viem did not map to InsufficientFundsError -- e.g. the
// SDK's own eth_estimateGas failing with "gas required exceeds allowance
// (0)", which is how a wallet with no native balance fails on some chains.
const INSUFFICIENT_FUNDS_MESSAGE_FRAGMENTS = [
  'insufficient funds',
  'gas required exceeds allowance',
  'exceeds balance'
];

// A revert is never "insufficient funds", whatever its reason string says:
// an ERC-20 reports a transfer above the holder's TOKEN balance as
// "ERC20: transfer amount exceeds balance", and a missing approve as
// "ERC20: insufficient allowance" -- both about the bridged token, not gas.
// (Not to be confused with geth's "gas required exceeds allowance (0)",
// which is NOT a revert and has nothing to do with ERC-20 allowances: the
// "allowance" there is the gas the sender's balance can buy,
// balance / gasPrice.)
const REVERT_MESSAGE_FRAGMENT = 'revert';
const TOKEN_REVERT_FRAGMENTS = ['erc20', 'transfer amount exceeds balance'];

const errorTexts = (candidate: unknown): string[] => {
  if (typeof candidate !== 'object' || candidate === null) return [];
  const { message, details } = candidate as { message?: unknown; details?: unknown };
  return [message, details]
    .filter((text): text is string => typeof text === 'string')
    .map((text) => text.toLowerCase());
};

const hasRevertMessage = (candidate: unknown): boolean =>
  errorTexts(candidate).some((text) => text.includes(REVERT_MESSAGE_FRAGMENT));

const hasInsufficientFundsMessage = (candidate: unknown): boolean =>
  errorTexts(candidate).some((text) => {
    if (text.includes(REVERT_MESSAGE_FRAGMENT)) return false;
    if (TOKEN_REVERT_FRAGMENTS.some((fragment) => text.includes(fragment))) return false;
    return INSUFFICIENT_FUNDS_MESSAGE_FRAGMENTS.some((fragment) => text.includes(fragment));
  });

// Did a transaction fail because the sender can't pay for it (gas, or
// gas + value)? Typed-first like isUserRejectionError: viem's own
// InsufficientFundsError anywhere in the chain (it is a `cause`, never the
// top-level error), then the known node texts on any error in the `cause`
// chain. Approximate by nature -- a wallet with an opaque or localized
// message is invisible to it, which is why useBridgeExecution also re-reads
// the balance.
export const isInsufficientFundsError = (error: unknown): boolean => {
  if (error instanceof BaseError && error.walk((e) => e instanceof InsufficientFundsError)) {
    return true;
  }
  return someCause(error, hasInsufficientFundsMessage);
};

// Did the transaction, or the simulation run to estimate its gas, revert?
// viem's own revert classes first, then the word "revert" in any message of
// the `cause` chain (nodes say "execution reverted[: reason]").
export const isRevertError = (error: unknown): boolean => {
  if (
    error instanceof BaseError &&
    error.walk(
      (e) => e instanceof ContractFunctionRevertedError || e instanceof ExecutionRevertedError
    )
  ) {
    return true;
  }
  return someCause(error, hasRevertMessage);
};

// The raw text a wallet or node returned, for a "Technical details" section:
// viem's shortMessage plus its details (the node's own wording) when the
// error is a viem one -- its full `message` also carries request arguments
// and a docs link, which are noise there -- otherwise the error's message.
export const getRawErrorText = (error: unknown): string => {
  if (error instanceof BaseError) {
    const { shortMessage, details } = error;
    if (shortMessage && details && !shortMessage.includes(details)) {
      return `${shortMessage}\n${details}`;
    }
    return shortMessage || details || error.message;
  }
  if (error instanceof Error) return error.message;
  if (typeof error === 'object' && error !== null) {
    const { message } = error as { message?: unknown };
    if (typeof message === 'string') return message;
  }
  return String(error);
};
