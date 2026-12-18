import type { Hex } from 'viem';

export const ZERO_ADDRESS: Hex = '0x0000000000000000000000000000000000000000';

export type BridgeValidationError =
  | 'NOT_CONNECTED'
  | 'NO_TOKEN_SELECTED'
  | 'INVALID_AMOUNT'
  | 'INSUFFICIENT_BALANCE'
  | 'INSUFFICIENT_GAS'
  | 'SAME_CHAIN'
  | 'INVALID_DESTINATION';

export type BridgeStep = 'idle' | 'approving' | 'bridging' | 'success' | 'error';

// Machine-readable cause of a bridge failure, so the failure modal can name
// it instead of showing only generic copy -- same role as ClaimErrorCode. A
// failure with no code is "anything else".
// - INSUFFICIENT_GAS: the wallet couldn't pay for the transaction.
// - USER_REJECTED: the user dismissed the wallet prompt.
// - REVERTED: the transaction (or its simulation) reverted.
export type BridgeErrorCode = 'INSUFFICIENT_GAS' | 'USER_REJECTED' | 'REVERTED';

// Which transaction of the flow failed.
export type BridgeFailedStep = 'approving' | 'bridging';

export type BridgeExecutionError = {
  // The thrown error's own message (or a hand-authored one for the
  // reverted-receipt paths). Not user-facing copy.
  message: string;
  txHash?: Hex;
  code?: BridgeErrorCode;
  step?: BridgeFailedStep;
  // The raw text the wallet or node returned, for the modal's "Technical
  // details": viem's shortMessage plus details when available, otherwise the
  // error's message.
  details?: string;
  // The wallet's native balance (wei) on the source chain, re-read after the
  // failure. Undefined when that read failed or was not attempted (a
  // rejection, a reverted receipt).
  nativeGasBalance?: bigint;
};

export interface BridgeExecutionState {
  isExecuting: boolean;
  currentStep: BridgeStep;
  approvalTxHash?: Hex;
  bridgeTxHash?: Hex;
  error?: BridgeExecutionError;
}

export interface BridgeCtaState {
  disabled: boolean;
  label: string;
  action: 'connect' | 'bridge' | 'loading';
}
