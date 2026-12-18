import type { BridgeCtaState, BridgeValidationError } from '@/app/types/bridge';

const ERROR_LABELS: Record<BridgeValidationError, string> = {
  NOT_CONNECTED: 'Connect wallet',
  NO_TOKEN_SELECTED: 'Select a token',
  INVALID_AMOUNT: 'Enter an amount',
  INSUFFICIENT_BALANCE: 'Insufficient balance',
  INSUFFICIENT_GAS: 'Insufficient gas',
  SAME_CHAIN: 'Select different chains',
  INVALID_DESTINATION: 'Invalid destination'
};

export const getBridgeCtaState = (params: {
  isConnected: boolean;
  isLoading: boolean;
  validationError: BridgeValidationError | null;
  // Symbol of the source chain's gas token, when known -- only used to make
  // the INSUFFICIENT_GAS label specific (see app/utils/gas.ts's getGasToken).
  gasTokenSymbol?: string;
}): BridgeCtaState => {
  const { isConnected, isLoading, validationError, gasTokenSymbol } = params;

  if (!isConnected) {
    return { disabled: false, label: 'Connect wallet', action: 'connect' };
  }

  if (isLoading) {
    return { disabled: true, label: 'Loading...', action: 'loading' };
  }

  if (validationError === 'INSUFFICIENT_GAS' && gasTokenSymbol) {
    return { disabled: true, label: `Insufficient ${gasTokenSymbol} for gas`, action: 'bridge' };
  }

  if (validationError) {
    return { disabled: true, label: ERROR_LABELS[validationError], action: 'bridge' };
  }

  return { disabled: false, label: 'Bridge', action: 'bridge' };
};
