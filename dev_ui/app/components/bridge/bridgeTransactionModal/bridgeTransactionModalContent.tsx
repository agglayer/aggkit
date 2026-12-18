import type { StepState } from '@/app/components/bridge/bridgeTransactionModal/bridgeStep';
import type { AppChain } from '@/app/types/appMode';
import type {
  BridgeExecutionError,
  BridgeExecutionState,
  BridgeFailedStep,
  BridgeStep as BridgeStepType
} from '@/app/types/bridge';

import { getBridgeGasFailureMessage } from '@/app/utils/gas';

export type BridgeTransactionModalMode = 'pending' | 'success' | 'error';

export type BridgeTransactionModalContent = {
  mode: BridgeTransactionModalMode;
  headline: string;
  subheadline: string;
  showLoader: boolean;
  shouldAlternateHeadline: boolean;
  approveStepState: StepState;
  bridgeStepState: StepState;
  // Set only for an INSUFFICIENT_GAS failure on a source chain that declares
  // a nativeBridgeURL: where to get more of its gas token. The modal renders
  // it as a "Get more through its native bridge" link after `subheadline`.
  nativeBridgeUrl?: string;
  // Set for a failure, except a user rejection: what the modal's collapsible
  // "Technical details" section shows.
  technicalDetails?: BridgeErrorTechnicalDetails;
};

export type BridgeErrorTechnicalDetails = {
  // User-facing label of the transaction that failed.
  step?: string;
  // The raw text the wallet or node returned.
  text?: string;
  txHash?: string;
};

export type BridgeTransactionModalContext = {
  tokenSymbol: string;
  amount: string;
  fromChainName: string;
  toChainName: string;
  // The source chain, to explain an INSUFFICIENT_GAS failure (its gas token
  // and native bridge). Without it that failure keeps the generic copy.
  fromChain?: Pick<AppChain, 'name' | 'gasToken' | 'nativeCurrency' | 'nativeBridgeURL'>;
};

const getStepState = (
  step: 'approve' | 'bridge',
  currentStep: BridgeStepType,
  hasApprovalTx: boolean,
  hasBridgeTx: boolean
): StepState => {
  if (step === 'approve') {
    if (currentStep === 'approving') return 'pending';
    if (currentStep === 'error' && hasApprovalTx && !hasBridgeTx) return 'error';
    if (hasApprovalTx) return 'success';
    return 'idle';
  }
  if (currentStep === 'bridging') return 'pending';
  if (currentStep === 'success') return 'success';
  if (currentStep === 'error' && hasBridgeTx) return 'error';
  return 'idle';
};

const FAILED_STEP_LABELS: Record<BridgeFailedStep, string> = {
  approving: 'Approving the token',
  bridging: 'Sending the bridge transaction'
};

// An error with no code that still reads as a rejection -- the check this
// modal made before useBridgeExecution classified its failures.
const isRejectionMessage = (message?: string): boolean => {
  const normalized = message?.toLowerCase() ?? '';
  return normalized.includes('user rejected') || normalized.includes('rejected the request');
};

// The always-visible summary of a failure: a headline naming the cause and
// one line under it. Hand-authored copy only -- the raw error text is never
// shown here, it goes to "Technical details".
const resolveErrorSummary = (
  error: BridgeExecutionError | undefined,
  fromChain: BridgeTransactionModalContext['fromChain']
): { headline: string; subheadline: string; nativeBridgeUrl?: string } => {
  if (error?.code === 'INSUFFICIENT_GAS') {
    return {
      headline: 'Insufficient funds for gas',
      subheadline: fromChain
        ? `${getBridgeGasFailureMessage(fromChain, error.nativeGasBalance)}.`
        : "Your wallet can't pay for this transaction's gas.",
      nativeBridgeUrl: fromChain?.nativeBridgeURL
    };
  }
  if (error?.code === 'USER_REJECTED' || (!error?.code && isRejectionMessage(error?.message))) {
    return { headline: 'Request rejected', subheadline: 'You rejected the request.' };
  }
  if (error?.code === 'REVERTED') {
    return {
      headline: 'Transaction reverted',
      subheadline: 'The network reverted the transaction. Please try again.'
    };
  }
  return { headline: 'Transaction failed', subheadline: 'Something went wrong. Please try again.' };
};

const resolveTechnicalDetails = (
  error: BridgeExecutionError | undefined
): BridgeErrorTechnicalDetails | undefined => {
  if (!error) return undefined;
  if (error.code === 'USER_REJECTED' || (!error.code && isRejectionMessage(error.message))) {
    return undefined;
  }
  const text = error.details || error.message;
  if (!text && !error.step && !error.txHash) return undefined;
  return {
    step: error.step ? FAILED_STEP_LABELS[error.step] : undefined,
    text: text || undefined,
    txHash: error.txHash
  };
};

export const resolveBridgeTransactionModalContent = (
  state: BridgeExecutionState,
  context: BridgeTransactionModalContext
): BridgeTransactionModalContent => {
  const { tokenSymbol, amount, fromChainName, toChainName, fromChain } = context;
  const { currentStep, isExecuting, approvalTxHash, bridgeTxHash, error } = state;

  const hasApprovalTx = Boolean(approvalTxHash);
  const hasBridgeTx = Boolean(bridgeTxHash);
  const hasSubmittedTx = hasApprovalTx || hasBridgeTx;

  const approveStepState = getStepState('approve', currentStep, hasApprovalTx, hasBridgeTx);
  const bridgeStepState = getStepState('bridge', currentStep, hasApprovalTx, hasBridgeTx);

  if (currentStep === 'success') {
    return {
      mode: 'success',
      headline: 'Transaction successful',
      subheadline: 'Your assets are on the way.',
      showLoader: false,
      shouldAlternateHeadline: false,
      approveStepState,
      bridgeStepState
    };
  }

  if (currentStep === 'error') {
    const summary = resolveErrorSummary(error, fromChain);
    return {
      mode: 'error',
      headline: summary.headline,
      subheadline: summary.subheadline,
      showLoader: false,
      shouldAlternateHeadline: false,
      approveStepState,
      bridgeStepState,
      nativeBridgeUrl: summary.nativeBridgeUrl,
      technicalDetails: resolveTechnicalDetails(error)
    };
  }

  const bridgingDescription = `Bridging ${amount} ${tokenSymbol} from ${fromChainName} to ${toChainName}.`;
  const isAwaitingConfirmation = isExecuting && hasSubmittedTx;

  if (currentStep === 'approving') {
    return {
      mode: 'pending',
      headline: `Approve ${tokenSymbol}`,
      subheadline: bridgingDescription,
      showLoader: true,
      shouldAlternateHeadline: isAwaitingConfirmation,
      approveStepState,
      bridgeStepState
    };
  }

  if (currentStep === 'bridging') {
    return {
      mode: 'pending',
      headline: 'Bridging assets',
      subheadline: bridgingDescription,
      showLoader: true,
      shouldAlternateHeadline: isAwaitingConfirmation,
      approveStepState,
      bridgeStepState
    };
  }

  return {
    mode: 'pending',
    headline: 'Confirm in wallet',
    subheadline: bridgingDescription,
    showLoader: true,
    shouldAlternateHeadline: false,
    approveStepState,
    bridgeStepState
  };
};
