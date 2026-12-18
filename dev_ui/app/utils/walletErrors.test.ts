import {
  BaseError,
  InsufficientFundsError,
  InternalRpcError,
  TransactionExecutionError,
  UserRejectedRequestError
} from 'viem';
import { describe, expect, it } from 'vitest';

import {
  getRawErrorText,
  isInsufficientFundsError,
  isRevertError,
  isUserRejectionError,
  isUserRejectionMessage
} from './walletErrors';

describe('isUserRejectionMessage', () => {
  it('is false for no message', () => {
    expect(isUserRejectionMessage(undefined)).toBe(false);
    expect(isUserRejectionMessage('')).toBe(false);
  });

  it.each([
    'User rejected the request.',
    'MetaMask Tx Signature: User denied transaction signature.',
    'The user refused to sign'
  ])('matches the wallet rejection copy %#', (message) => {
    expect(isUserRejectionMessage(message)).toBe(true);
  });

  it('does not match an on-chain revert', () => {
    // The AlreadyClaimed race path -- "reverted" must NOT read as
    // "rejected", or useClaimExecution would skip the isClaimed backoff
    // that exists precisely for it.
    expect(isUserRejectionMessage('Execution reverted for an unknown reason')).toBe(false);
  });
});

describe('isUserRejectionError', () => {
  it('detects viem rejections nested in the error viem actually throws', () => {
    // sendTransaction surfaces a TransactionExecutionError with the
    // rejection as its `cause`, so `instanceof UserRejectedRequestError` on
    // the caught value is false -- hence BaseError.walk rather than a bare
    // instanceof. (The substring fallback would also catch THIS one, since
    // viem stamps its own fixed "User rejected the request." shortMessage
    // into the wrapper's message. The genuinely substring-invisible case is
    // the unmapped raw code 4001 below.)
    const rejection = new UserRejectedRequestError(new Error('provider said no'));
    const thrown = new TransactionExecutionError(rejection, { account: null });

    expect(thrown instanceof UserRejectedRequestError).toBe(false);
    expect(thrown instanceof BaseError).toBe(true);
    expect(isUserRejectionError(thrown)).toBe(true);
  });

  it('detects a raw EIP-1193 code 4001 whose message no substring list can match', () => {
    // A wallet reporting the rejection in another locale: code 4001 is the
    // only signal, and it is the one the reviewer asked for.
    expect(isUserRejectionError({ code: 4001, message: 'Usuario canceló la solicitud' })).toBe(
      true
    );
  });

  it('detects a code 4001 nested down the cause chain', () => {
    const thrown = new Error('Failed to send transaction', {
      cause: { code: 4001, message: 'ユーザーが要求を拒否しました' }
    });
    expect(isUserRejectionError(thrown)).toBe(true);
  });

  it('falls back to the message when nothing is typed', () => {
    expect(isUserRejectionError(new Error('User denied transaction signature'))).toBe(true);
    expect(isUserRejectionError('User rejected the request')).toBe(true);
  });

  it('is false for an unrelated viem error', () => {
    const thrown = new TransactionExecutionError(new InternalRpcError(new Error('boom')), {
      account: null
    });
    expect(isUserRejectionError(thrown)).toBe(false);
  });

  it('is false for an on-chain revert and for non-error values', () => {
    expect(isUserRejectionError(new Error('Execution reverted for an unknown reason'))).toBe(false);
    expect(isUserRejectionError(undefined)).toBe(false);
    expect(isUserRejectionError(null)).toBe(false);
    expect(isUserRejectionError({})).toBe(false);
  });

  it('terminates on a self-referential cause chain', () => {
    const cyclic: { message: string; cause?: unknown } = { message: 'boom' };
    cyclic.cause = cyclic;
    expect(isUserRejectionError(cyclic)).toBe(false);
  });
});

describe('isInsufficientFundsError', () => {
  it("detects viem's InsufficientFundsError nested in the error viem actually throws", () => {
    // Like a rejection, it is the `cause` of a TransactionExecutionError,
    // never the top-level error.
    const error = new TransactionExecutionError(new InsufficientFundsError(), {
      account: null,
      chain: undefined
    } as unknown as ConstructorParameters<typeof TransactionExecutionError>[1]);

    expect(error).not.toBeInstanceOf(InsufficientFundsError);
    expect(isInsufficientFundsError(error)).toBe(true);
  });

  it.each([
    'insufficient funds for gas * price + value',
    'err: Insufficient Funds for transfer',
    'gas required exceeds allowance (0)',
    'sender balance too low: max fee exceeds balance'
  ])('matches the node wording %#', (message) => {
    expect(isInsufficientFundsError(new Error(message))).toBe(true);
  });

  it('matches the node wording on a cause, or in a details field', () => {
    const cause = new Error('gas required exceeds allowance (0)');
    expect(isInsufficientFundsError(new Error('Failed to estimate gas', { cause }))).toBe(true);
    expect(
      isInsufficientFundsError({ message: 'RPC error', details: 'insufficient funds for gas' })
    ).toBe(true);
  });

  it.each([
    'ERC20: transfer amount exceeds balance',
    // A missing approve: an execution revert about the TOKEN allowance, not
    // geth's "gas required exceeds allowance" gas cap.
    'execution reverted: ERC20: insufficient allowance',
    'ERC20: insufficient allowance',
    'execution reverted: amount exceeds balance'
  ])('does not match a revert about the bridged token %#', (message) => {
    expect(isInsufficientFundsError(new Error(message))).toBe(false);
    expect(isInsufficientFundsError(new Error('Failed', { cause: new Error(message) }))).toBe(
      false
    );
  });

  it('does not match a rejection, an unrelated revert, or a non-error', () => {
    expect(isInsufficientFundsError(new Error('User rejected the request.'))).toBe(false);
    expect(isInsufficientFundsError(new Error('Execution reverted for an unknown reason'))).toBe(
      false
    );
    expect(isInsufficientFundsError(new BaseError('Something else'))).toBe(false);
    expect(isInsufficientFundsError(undefined)).toBe(false);
    expect(isInsufficientFundsError('insufficient funds')).toBe(false);
  });
});

describe('isRevertError', () => {
  it('matches a node revert, with or without a reason, anywhere in the cause chain', () => {
    expect(isRevertError(new Error('execution reverted'))).toBe(true);
    expect(isRevertError(new Error('execution reverted: ERC20: insufficient allowance'))).toBe(
      true
    );
    expect(
      isRevertError(new Error('Failed to estimate gas', { cause: new Error('Execution reverted') }))
    ).toBe(true);
    expect(isRevertError({ message: 'RPC error', details: 'execution reverted' })).toBe(true);
  });

  it('does not match insufficient funds, a rejection, or an unrelated failure', () => {
    expect(isRevertError(new Error('gas required exceeds allowance (0)'))).toBe(false);
    expect(isRevertError(new Error('insufficient funds for gas * price + value'))).toBe(false);
    expect(isRevertError(new Error('User rejected the request.'))).toBe(false);
    expect(isRevertError(new Error('Internal JSON-RPC error.'))).toBe(false);
    expect(isRevertError(undefined)).toBe(false);
  });
});

describe('getRawErrorText', () => {
  it("uses viem's shortMessage plus details, not its full message", () => {
    const error = new BaseError('Transaction creation failed.', {
      details: 'insufficient funds for gas * price + value',
      docsPath: '/docs/actions/wallet/sendTransaction'
    });

    expect(getRawErrorText(error)).toBe(
      'Transaction creation failed.\ninsufficient funds for gas * price + value'
    );
    // viem's own `message` also carries the docs link and version.
    expect(error.message).toContain('Docs:');
    expect(getRawErrorText(error)).not.toContain('Docs:');
  });

  it("uses viem's shortMessage alone when there are no details", () => {
    expect(getRawErrorText(new BaseError('Something failed.'))).toBe('Something failed.');
  });

  it("uses a plain error's message, a raw provider error's message, or the value itself", () => {
    expect(getRawErrorText(new Error('Internal JSON-RPC error.'))).toBe('Internal JSON-RPC error.');
    expect(getRawErrorText({ code: -32000, message: 'gas required exceeds allowance (0)' })).toBe(
      'gas required exceeds allowance (0)'
    );
    expect(getRawErrorText('boom')).toBe('boom');
  });
});
