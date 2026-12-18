import type { AppChain } from '@/app/types/appMode';
import type { Transaction } from '@/app/types/transaction';

import { act, renderHook, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// Mirrors useBridgeExecution.test.tsx's setup: mock every context/hook
// useClaimExecution reads from directly so the suite only has to reason
// about the claim flow itself.
vi.mock('@/app/context/aggLayerSdk', () => ({
  useAggNative: vi.fn(),
  useAggkitAggregator: vi.fn()
}));
vi.mock('@/app/context/walletContext', () => ({
  useWallet: vi.fn()
}));
vi.mock('@/app/hooks/useSenderAccount', () => ({
  useSenderAccount: vi.fn()
}));
vi.mock('@wagmi/core', () => ({
  getPublicClient: vi.fn()
}));
vi.mock('wagmi', () => ({
  useConfig: vi.fn(),
  useSendTransaction: vi.fn()
}));

import { useAggkitAggregator, useAggNative } from '@/app/context/aggLayerSdk';
import { useWallet } from '@/app/context/walletContext';
import { useSenderAccount } from '@/app/hooks/useSenderAccount';
import { getPublicClient } from '@wagmi/core';
import { useConfig, useSendTransaction } from 'wagmi';

import { useClaimExecution } from './useClaimExecution';

const mkAddress = (suffix: string) => `0x${'0'.repeat(40 - suffix.length)}${suffix}`;

const BRIDGE_ADDRESS = mkAddress('bb');
const USER_ADDRESS = mkAddress('aa');
const DESTINATION_CHAIN_ID = 2;

const chains: AppChain[] = [
  {
    id: DESTINATION_CHAIN_ID,
    name: 'Destination',
    icon: '',
    explorer: '',
    networkId: 2,
    isTestnet: true,
    rpcUrl: 'https://rpc.example',
    etaL1Minutes: 1,
    etaL2Minutes: 1,
    bridgeAddress: BRIDGE_ADDRESS,
    nativeCurrency: {
      address: mkAddress('0'),
      decimals: 18,
      name: 'Ether',
      symbol: 'ETH',
      logoURI: '',
      wethToken: mkAddress('0')
    }
  }
];

const makeTransaction = (overrides: Partial<Transaction> = {}): Transaction =>
  ({
    hubUID: 'bridge-1',
    txSender: USER_ADDRESS,
    fromAddress: USER_ADDRESS,
    receiverAddress: USER_ADDRESS,
    sourceNetwork: 0,
    destinationNetwork: DESTINATION_CHAIN_ID,
    amount: '1',
    status: 'READY_TO_CLAIM',
    lastUpdatedAt: 0,
    bridgeHash: 'bridge-1',
    metadata: '0x',
    leafType: 'asset',
    depositCount: 1,
    transactionIndex: 0,
    transactionHash: '0xdeposit',
    blockNumber: 0,
    originTokenAddress: mkAddress('0'),
    originTokenNetwork: 0,
    timestamp: 0,
    leafIndex: 1,
    // buildClaimAssetParams now reads this straight off the SDK's own
    // AggkitTransaction.globalIndex instead of re-deriving it -- an
    // arbitrary numeric string is fine here, the flow below never asserts
    // its value.
    globalIndex: '1',
    ...overrides
  }) as Transaction;

const claimProof = {
  proof_local_exit_root: ['0x1'],
  proof_rollup_exit_root: ['0x2'],
  l1_info_tree_leaf: {
    block_num: 1,
    block_pos: 0,
    l1_info_tree_index: 1,
    previous_block_hash: '0x0',
    timestamp: 0,
    mainnet_exit_root: '0x3',
    rollup_exit_root: '0x4',
    global_exit_root: '0x5',
    hash: '0x6'
  }
};

const setUpMocks = (params: {
  isClaimed: ReturnType<typeof vi.fn>;
  sendTransactionAsync: ReturnType<typeof vi.fn>;
  // The wallet's real native balance on the destination chain. Defaults to a
  // balance that comfortably pays for gas, so suites about other parts of the
  // flow never trip the gas check.
  getNativeBalance?: ReturnType<typeof vi.fn>;
  // What the SDK's buildClaimAsset resolves to; `gas` is its own estimate.
  claimTx?: Record<string, unknown>;
}) => {
  const {
    isClaimed,
    sendTransactionAsync,
    getNativeBalance = vi.fn().mockResolvedValue('1000000000000000000'),
    claimTx = { to: BRIDGE_ADDRESS, data: '0xabcdef', value: undefined }
  } = params;

  vi.mocked(useWallet).mockReturnValue({ address: USER_ADDRESS } as unknown as ReturnType<
    typeof useWallet
  >);
  vi.mocked(useSenderAccount).mockReturnValue(
    USER_ADDRESS as unknown as ReturnType<typeof useSenderAccount>
  );
  vi.mocked(useConfig).mockReturnValue({} as unknown as ReturnType<typeof useConfig>);
  vi.mocked(useSendTransaction).mockReturnValue({ sendTransactionAsync } as unknown as ReturnType<
    typeof useSendTransaction
  >);

  const buildClaimAsset = vi.fn().mockResolvedValue(claimTx);
  const bridge = vi.fn().mockReturnValue({ isClaimed, buildClaimAsset });
  vi.mocked(useAggNative).mockReturnValue({ bridge, getNativeBalance } as unknown as ReturnType<
    typeof useAggNative
  >);

  const getClaimInputs = vi.fn().mockResolvedValue({ claimable: true, proof: claimProof });
  vi.mocked(useAggkitAggregator).mockReturnValue({ getClaimInputs } as unknown as ReturnType<
    typeof useAggkitAggregator
  >);

  return { bridge, buildClaimAsset, getClaimInputs };
};

describe('useClaimExecution — AlreadyClaimed race recheck', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('skips the isClaimed backoff loop entirely when the wallet rejects the claim transaction', async () => {
    const isClaimed = vi.fn().mockResolvedValue(false); // pre-flight check only
    const sendTransactionAsync = vi.fn().mockRejectedValue(new Error('User rejected the request'));
    setUpMocks({ isClaimed, sendTransactionAsync });

    const { result } = renderHook(() => useClaimExecution({ chains }));

    await act(async () => {
      await result.current.execute({
        transaction: makeTransaction(),
        destinationChainId: DESTINATION_CHAIN_ID
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('error'));
    // Exactly the single pre-flight call, not the extra 400ms/1000ms backoff
    // re-checks -- proves the loop never ran instead of merely resolving
    // fast.
    expect(isClaimed).toHaveBeenCalledTimes(1);
    expect(result.current.state.error?.message).toBe('User rejected the request');
    expect(result.current.state.error?.message).not.toBe('This deposit has already been claimed');
  });

  it('skips the backoff loop for a raw code-4001 rejection whose message matches no substring', async () => {
    // The case the message-substring check genuinely cannot see, and why
    // review comment 3862948256 (C7) asked for code 4001 specifically. Note
    // a viem-MAPPED rejection was already caught by the substrings, because
    // viem overwrites the wallet's copy with its own fixed "User rejected
    // the request." shortMessage. This is the unmapped path: a provider
    // error that reaches the catch block as-is, reporting the rejection
    // only via its EIP-1193 code.
    const rawRejection = { code: 4001, message: 'Usuario cancelo la solicitud' };
    const isClaimed = vi.fn().mockResolvedValue(false); // pre-flight check only
    const sendTransactionAsync = vi.fn().mockRejectedValue(rawRejection);
    setUpMocks({ isClaimed, sendTransactionAsync });

    const { result } = renderHook(() => useClaimExecution({ chains }));

    await act(async () => {
      await result.current.execute({
        transaction: makeTransaction(),
        destinationChainId: DESTINATION_CHAIN_ID
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('error'));
    expect(isClaimed).toHaveBeenCalledTimes(1);
    expect(result.current.state.error?.message).not.toBe('This deposit has already been claimed');
  });

  it('still runs the isClaimed backoff loop and reports the race for a non-rejection failure', async () => {
    const isClaimed = vi
      .fn()
      .mockResolvedValueOnce(false) // pre-flight check
      .mockResolvedValueOnce(true); // backoff loop's first (0ms) re-check
    const sendTransactionAsync = vi
      .fn()
      .mockRejectedValue(new Error('Execution reverted for an unknown reason'));
    setUpMocks({ isClaimed, sendTransactionAsync });

    const { result } = renderHook(() => useClaimExecution({ chains }));

    await act(async () => {
      await result.current.execute({
        transaction: makeTransaction(),
        destinationChainId: DESTINATION_CHAIN_ID
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('error'));
    expect(isClaimed).toHaveBeenCalledTimes(2);
    expect(result.current.state.error?.message).toBe('This deposit has already been claimed');
  });
});

describe('useClaimExecution — gas check on the destination chain', () => {
  // 10 gwei, so the claim's cost (0.0026) is well above LOW_BALANCE below.
  const GAS_PRICE = BigInt(10_000_000_000);
  const LOW_BALANCE = BigInt(10) ** BigInt(14);
  const CLAIM_GAS = BigInt(200_000);
  // What the send actually carries: the SDK's estimate + CLAIM_GAS_BUFFER.
  const CLAIM_GAS_COST = (CLAIM_GAS + BigInt(60_000)) * GAS_PRICE;
  const claimTxWithGas = {
    to: BRIDGE_ADDRESS,
    data: '0xabcdef',
    value: undefined,
    gas: CLAIM_GAS.toString()
  };

  const mockGasPrice = (getGasPrice: ReturnType<typeof vi.fn>) => {
    vi.mocked(getPublicClient).mockReturnValue({
      getGasPrice,
      // Never resolves: these tests only care about what happens up to the
      // send, not about the receipt.
      waitForTransactionReceipt: vi.fn().mockReturnValue(new Promise(() => {}))
    } as unknown as ReturnType<typeof getPublicClient>);
  };

  const customGasTokenChains: AppChain[] = [
    {
      ...chains[0]!,
      name: 'tajir-testnet',
      gasToken: { symbol: 'tTJR', decimals: 18 },
      nativeCurrency: { ...chains[0]!.nativeCurrency, wethToken: mkAddress('3f') }
    }
  ];

  const runClaim = async (claimChains: AppChain[] = chains) => {
    const onComplete = vi.fn();
    const { result } = renderHook(() => useClaimExecution({ chains: claimChains, onComplete }));
    await act(async () => {
      void result.current.execute({
        transaction: makeTransaction(),
        destinationChainId: DESTINATION_CHAIN_ID
      });
      await Promise.resolve();
    });
    return { result, onComplete };
  };

  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(getPublicClient).mockReset();
  });

  it('stops before building the claim when the native balance is 0, naming the gas token and chain', async () => {
    const sendTransactionAsync = vi.fn();
    const getNativeBalance = vi.fn().mockResolvedValue('0');
    const { buildClaimAsset } = setUpMocks({
      isClaimed: vi.fn().mockResolvedValue(false),
      sendTransactionAsync,
      getNativeBalance
    });

    const { result, onComplete } = await runClaim(customGasTokenChains);

    await waitFor(() => expect(result.current.state.currentStep).toBe('error'));
    expect(getNativeBalance).toHaveBeenCalledWith(USER_ADDRESS, DESTINATION_CHAIN_ID);
    expect(result.current.state.error).toEqual({
      message: "You have 0 tTJR on tajir-testnet, not enough to pay for this claim's gas",
      step: 'checking-gas-balance',
      code: 'INSUFFICIENT_GAS'
    });
    expect(buildClaimAsset).not.toHaveBeenCalled();
    expect(sendTransactionAsync).not.toHaveBeenCalled();
    expect(onComplete).toHaveBeenCalledWith(
      expect.objectContaining({
        status: 'error',
        error: expect.objectContaining({ code: 'INSUFFICIENT_GAS' })
      })
    );
  });

  it('stops before sending when the native balance is below the estimated claim cost', async () => {
    const sendTransactionAsync = vi.fn();
    mockGasPrice(vi.fn().mockResolvedValue(GAS_PRICE));
    setUpMocks({
      isClaimed: vi.fn().mockResolvedValue(false),
      sendTransactionAsync,
      // 0.0001 of the gas token: positive, but below the claim's cost.
      getNativeBalance: vi.fn().mockResolvedValue(LOW_BALANCE.toString()),
      claimTx: claimTxWithGas
    });

    const { result } = await runClaim();

    await waitFor(() => expect(result.current.state.currentStep).toBe('error'));
    expect(result.current.state.error).toEqual({
      message: "You have 0.0001 ETH on Destination, not enough to pay for this claim's gas",
      step: 'checking-gas-balance',
      code: 'INSUFFICIENT_GAS'
    });
    expect(sendTransactionAsync).not.toHaveBeenCalled();
  });

  it('sends the claim when the native balance covers the estimated claim cost', async () => {
    const sendTransactionAsync = vi.fn().mockResolvedValue('0xclaim');
    mockGasPrice(vi.fn().mockResolvedValue(GAS_PRICE));
    setUpMocks({
      isClaimed: vi.fn().mockResolvedValue(false),
      sendTransactionAsync,
      getNativeBalance: vi.fn().mockResolvedValue(CLAIM_GAS_COST.toString()),
      claimTx: claimTxWithGas
    });

    await runClaim();

    await waitFor(() => expect(sendTransactionAsync).toHaveBeenCalledTimes(1));
  });

  it('falls back to the zero-balance rule when the gas price cannot be read', async () => {
    const sendTransactionAsync = vi.fn().mockResolvedValue('0xclaim');
    mockGasPrice(vi.fn().mockRejectedValue(new Error('HTTP error 503')));
    setUpMocks({
      isClaimed: vi.fn().mockResolvedValue(false),
      sendTransactionAsync,
      // Non-zero, but far below any real claim cost.
      getNativeBalance: vi.fn().mockResolvedValue('1'),
      claimTx: claimTxWithGas
    });

    await runClaim();

    await waitFor(() => expect(sendTransactionAsync).toHaveBeenCalledTimes(1));
  });

  it('falls back to the zero-balance rule when the SDK supplies no gas estimate', async () => {
    const sendTransactionAsync = vi.fn().mockResolvedValue('0xclaim');
    const getGasPrice = vi.fn().mockResolvedValue(GAS_PRICE);
    mockGasPrice(getGasPrice);
    setUpMocks({
      isClaimed: vi.fn().mockResolvedValue(false),
      sendTransactionAsync,
      getNativeBalance: vi.fn().mockResolvedValue('1')
    });

    await runClaim();

    await waitFor(() => expect(sendTransactionAsync).toHaveBeenCalledTimes(1));
    expect(getGasPrice).not.toHaveBeenCalled();
  });

  it('never blocks the claim when the native balance cannot be read', async () => {
    const sendTransactionAsync = vi.fn().mockResolvedValue('0xclaim');
    mockGasPrice(vi.fn().mockResolvedValue(GAS_PRICE));
    setUpMocks({
      isClaimed: vi.fn().mockResolvedValue(false),
      sendTransactionAsync,
      getNativeBalance: vi.fn().mockRejectedValue(new Error('HTTP error 403')),
      claimTx: claimTxWithGas
    });

    await runClaim();

    await waitFor(() => expect(sendTransactionAsync).toHaveBeenCalledTimes(1));
  });
});
