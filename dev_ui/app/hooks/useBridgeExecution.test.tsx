import type { Token } from '@/app/types/token';

import { act, renderHook, waitFor } from '@testing-library/react';
import { InsufficientFundsError, TransactionExecutionError } from 'viem';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// This suite's whole job is the `token` param useBridgeExecution passes to
// buildBridgeAsset for a native-currency bridge: ZERO_ADDRESS by default, or
// the source chain's nativeCurrency.wethToken when configured -- see
// config/configSchema.mjs's wethToken comment and AgglayerBridge.sol
// (agglayer/agglayer-contracts v12.2.3): a network whose gas token isn't
// ether deploys a WETHToken contract, and bridging it out must pass its
// address as `token` (bridgeAsset special-cases `token === WETHToken` into a
// privileged burn requiring msg.value === 0, unlike token === address(0)
// which requires msg.value === amount). It never touches the approval path
// (never exercised for a native bridge) or the plain-ERC20 path.
vi.mock('@/app/context/aggLayerSdk', () => ({
  useAggNative: vi.fn()
}));
vi.mock('@/app/context/appMode', () => ({
  useAppMode: vi.fn()
}));
// The pending-bridge placeholder has its own suite, against the real
// provider: useBridgeExecution.pendingBridge.test.tsx.
vi.mock('@/app/context/pendingBridges', () => ({
  usePendingBridges: () => ({
    pendingBridges: [],
    addPendingBridge: vi.fn(),
    removePendingBridge: vi.fn()
  })
}));
vi.mock('@/app/context/walletContext', () => ({
  useWallet: vi.fn()
}));
vi.mock('@/app/hooks/useSenderAccount', () => ({
  useSenderAccount: vi.fn()
}));
vi.mock('wagmi', () => ({
  usePublicClient: vi.fn(),
  useSendTransaction: vi.fn()
}));

import { useAggNative } from '@/app/context/aggLayerSdk';
import { useAppMode } from '@/app/context/appMode';
import { useWallet } from '@/app/context/walletContext';
import { useSenderAccount } from '@/app/hooks/useSenderAccount';
import { BRIDGE_GAS_BUFFER } from '@/app/utils/transaction';
import { usePublicClient, useSendTransaction } from 'wagmi';

import { useBridgeExecution } from './useBridgeExecution';

const mkAddress = (suffix: string) => `0x${'0'.repeat(40 - suffix.length)}${suffix}`;

const ZERO_ADDRESS = mkAddress('0');
const WETH_ADDRESS = mkAddress('3f');
const BRIDGE_ADDRESS = mkAddress('bb');
const USER_ADDRESS = mkAddress('aa');
const ERC20_ADDRESS = mkAddress('cc');

const FROM_CHAIN_ID = 1;
const TO_CHAIN_ID = 2;

const makeChain = (overrides: { wethToken?: string } = {}) => [
  {
    id: FROM_CHAIN_ID,
    name: 'From',
    icon: '',
    explorer: '',
    networkId: 1,
    isTestnet: true,
    rpcUrl: 'https://rpc.example',
    etaL1Minutes: 1,
    etaL2Minutes: 1,
    bridgeAddress: BRIDGE_ADDRESS,
    nativeCurrency: {
      address: ZERO_ADDRESS,
      decimals: 18,
      name: 'Ether',
      symbol: 'ETH',
      logoURI: '',
      wethToken: overrides.wethToken ?? ZERO_ADDRESS
    }
  },
  {
    id: TO_CHAIN_ID,
    name: 'To',
    icon: '',
    explorer: '',
    networkId: 2,
    isTestnet: true,
    rpcUrl: 'https://rpc.example',
    etaL1Minutes: 1,
    etaL2Minutes: 1,
    bridgeAddress: BRIDGE_ADDRESS,
    nativeCurrency: {
      address: ZERO_ADDRESS,
      decimals: 18,
      name: 'Ether',
      symbol: 'ETH',
      logoURI: '',
      wethToken: ZERO_ADDRESS
    }
  }
];

const nativeToken: Token = {
  chainId: FROM_CHAIN_ID,
  address: ZERO_ADDRESS,
  decimals: 18,
  symbol: 'ETH',
  name: 'Ether',
  isNative: true
};

const erc20Token: Token = {
  chainId: FROM_CHAIN_ID,
  address: ERC20_ADDRESS,
  decimals: 18,
  symbol: 'USDC',
  name: 'USD Coin'
};

const setUpMocks = (
  wethToken?: string,
  // The wallet's real native balance on the source chain, re-read by the
  // hook after a failure. Defaults to a balance that pays for gas.
  getNativeBalance: ReturnType<typeof vi.fn> = vi.fn().mockResolvedValue('1000000000000000000')
) => {
  vi.mocked(useAppMode).mockReturnValue({
    chains: makeChain({ wethToken })
  } as unknown as ReturnType<typeof useAppMode>);
  vi.mocked(useWallet).mockReturnValue({
    address: USER_ADDRESS,
    status: 'connected'
  } as unknown as ReturnType<typeof useWallet>);
  vi.mocked(useSenderAccount).mockReturnValue(
    USER_ADDRESS as unknown as ReturnType<typeof useSenderAccount>
  );
  vi.mocked(usePublicClient).mockReturnValue({
    waitForTransactionReceipt: vi.fn().mockResolvedValue({ status: 'success' })
  } as unknown as ReturnType<typeof usePublicClient>);

  const sendTransactionAsync = vi.fn().mockResolvedValue('0xhash');
  vi.mocked(useSendTransaction).mockReturnValue({ sendTransactionAsync } as unknown as ReturnType<
    typeof useSendTransaction
  >);

  const buildBridgeAsset = vi
    .fn()
    .mockResolvedValue({ to: BRIDGE_ADDRESS, data: '0xabcdef', value: undefined });
  const bridge = vi.fn().mockReturnValue({ buildBridgeAsset });
  const getBalance = vi.fn().mockResolvedValue('0');
  const bridgeTo = vi
    .fn()
    .mockResolvedValue({ to: BRIDGE_ADDRESS, data: '0xabcdef', value: undefined });
  const erc20 = vi.fn().mockReturnValue({ getBalance, bridgeTo, buildApprove: vi.fn() });
  vi.mocked(useAggNative).mockReturnValue({
    bridge,
    erc20,
    getNativeBalance
  } as unknown as ReturnType<typeof useAggNative>);

  return { bridge, buildBridgeAsset, erc20, sendTransactionAsync, getNativeBalance };
};

describe('useBridgeExecution — native bridge token param', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('passes ZERO_ADDRESS as the bridgeAsset token when the source chain has no wethToken configured', async () => {
    const { buildBridgeAsset } = setUpMocks(ZERO_ADDRESS);
    const { result } = renderHook(() => useBridgeExecution({ fromChainId: FROM_CHAIN_ID }));

    await act(async () => {
      await result.current.execute({
        toChainId: TO_CHAIN_ID,
        token: nativeToken,
        amountWei: BigInt(1000),
        needsApproval: false,
        isNative: true
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('success'));
    expect(buildBridgeAsset).toHaveBeenCalledWith(
      expect.objectContaining({ token: ZERO_ADDRESS }),
      USER_ADDRESS
    );
  });

  it("passes the source chain's wethToken as the bridgeAsset token when configured", async () => {
    const { buildBridgeAsset } = setUpMocks(WETH_ADDRESS);
    const { result } = renderHook(() => useBridgeExecution({ fromChainId: FROM_CHAIN_ID }));

    await act(async () => {
      await result.current.execute({
        toChainId: TO_CHAIN_ID,
        token: nativeToken,
        amountWei: BigInt(1000),
        needsApproval: false,
        isNative: true
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('success'));
    expect(buildBridgeAsset).toHaveBeenCalledWith(
      expect.objectContaining({ token: WETH_ADDRESS }),
      USER_ADDRESS
    );
  });

  it('never calls buildBridgeAsset for a plain ERC-20 bridge, wethToken configured or not', async () => {
    const { buildBridgeAsset, erc20 } = setUpMocks(WETH_ADDRESS);
    const { result } = renderHook(() => useBridgeExecution({ fromChainId: FROM_CHAIN_ID }));

    await act(async () => {
      await result.current.execute({
        toChainId: TO_CHAIN_ID,
        token: erc20Token,
        amountWei: BigInt(1000),
        needsApproval: false,
        isNative: false
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('success'));
    expect(buildBridgeAsset).not.toHaveBeenCalled();
    expect(erc20).toHaveBeenCalledWith(ERC20_ADDRESS, FROM_CHAIN_ID);
  });
});

// Findings C5 and §5.4 of loadtest/CAPACITY-REPORT.md. Two separate
// regressions are guarded here, both of which shipped silently once already:
// the bridge send losing its gas headroom, and the reverted-receipt branch
// losing its only diagnostic.
describe('useBridgeExecution — bridge send gas buffer and revert diagnostics', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('adds BRIDGE_GAS_BUFFER to the SDK gas on the bridge send', async () => {
    const { buildBridgeAsset, sendTransactionAsync } = setUpMocks(ZERO_ADDRESS);
    // 164359 is a real bufferless estimate from a bridge that reverted on the
    // devnet with an out-of-gas inner updateGlobalExitRoot.
    buildBridgeAsset.mockResolvedValue({
      to: BRIDGE_ADDRESS,
      data: '0xabcdef',
      value: undefined,
      gas: '164359'
    });
    const { result } = renderHook(() => useBridgeExecution({ fromChainId: FROM_CHAIN_ID }));

    await act(async () => {
      await result.current.execute({
        toChainId: TO_CHAIN_ID,
        token: nativeToken,
        amountWei: BigInt(1000),
        needsApproval: false,
        isNative: true
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('success'));
    expect(sendTransactionAsync).toHaveBeenCalledWith(
      expect.objectContaining({ gas: BigInt(164359) + BRIDGE_GAS_BUFFER })
    );
    // The buffered limit must clear the largest gas a successful bridgeAsset
    // was actually measured consuming (240,603) -- the whole point of C5.
    const sent = sendTransactionAsync.mock.calls[0][0] as { gas: bigint };
    expect(sent.gas).toBeGreaterThan(BigInt(240603));
  });

  it('logs the tx hash when the bridge receipt reverts, instead of failing silently', async () => {
    const { sendTransactionAsync } = setUpMocks(ZERO_ADDRESS);
    sendTransactionAsync.mockResolvedValue('0xdeadbeef');
    vi.mocked(usePublicClient).mockReturnValue({
      waitForTransactionReceipt: vi.fn().mockResolvedValue({
        status: 'reverted',
        blockNumber: BigInt(42),
        gasUsed: BigInt(159792)
      })
    } as unknown as ReturnType<typeof usePublicClient>);
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
    const { result } = renderHook(() => useBridgeExecution({ fromChainId: FROM_CHAIN_ID }));

    await act(async () => {
      await result.current.execute({
        toChainId: TO_CHAIN_ID,
        token: nativeToken,
        amountWei: BigInt(1000),
        needsApproval: false,
        isNative: true
      });
    });

    await waitFor(() => expect(result.current.state.currentStep).toBe('error'));
    // The modal's own message stays deliberately generic; the log is what
    // makes the failure diagnosable, and the HASH is the part that matters --
    // an out-of-gas inner call reverts with gasUsed BELOW the limit, so only a
    // callTracer trace of this hash can identify it after the fact.
    expect(consoleError).toHaveBeenCalledWith(
      '[bridge-execution] bridge transaction reverted',
      expect.objectContaining({ txHash: '0xdeadbeef' })
    );
    expect(result.current.state.error).toEqual({
      message: 'Bridge transaction reverted',
      txHash: '0xdeadbeef',
      code: 'REVERTED',
      step: 'bridging'
    });
    consoleError.mockRestore();
  });
});

describe('useBridgeExecution — classifying a failure', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  const failBridge = async (params: {
    error: unknown;
    getNativeBalance?: ReturnType<typeof vi.fn>;
    // Fail in the SDK's build step (its own eth_estimateGas) instead of at
    // the wallet send.
    failAtBuild?: boolean;
  }) => {
    const mocks = setUpMocks(WETH_ADDRESS, params.getNativeBalance);
    if (params.failAtBuild) mocks.buildBridgeAsset.mockRejectedValue(params.error);
    else mocks.sendTransactionAsync.mockRejectedValue(params.error);
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
    const { result } = renderHook(() => useBridgeExecution({ fromChainId: FROM_CHAIN_ID }));

    await act(async () => {
      await result.current.execute({
        toChainId: TO_CHAIN_ID,
        token: nativeToken,
        amountWei: BigInt(1000),
        needsApproval: false,
        isNative: true
      });
    });
    await waitFor(() => expect(result.current.state.currentStep).toBe('error'));
    consoleError.mockRestore();
    return { error: result.current.state.error, ...mocks };
  };

  it("classifies viem's InsufficientFundsError and records the re-read balance", async () => {
    const thrown = new TransactionExecutionError(new InsufficientFundsError(), {
      account: null,
      chain: undefined
    } as unknown as ConstructorParameters<typeof TransactionExecutionError>[1]);
    const getNativeBalance = vi.fn().mockResolvedValue('100000000000000');

    const { error } = await failBridge({ error: thrown, getNativeBalance });

    expect(error?.code).toBe('INSUFFICIENT_GAS');
    expect(error?.step).toBe('bridging');
    expect(error?.nativeGasBalance).toBe(BigInt('100000000000000'));
    // The raw text for "Technical details": viem's shortMessage + details,
    // without the request dump of its full message.
    expect(error?.details).toContain('exceeds the balance of the account');
    expect(error?.details).not.toContain('Request Arguments');
    // The wallet's REAL native balance on the source chain, not WETH.
    expect(getNativeBalance).toHaveBeenCalledWith(USER_ADDRESS, FROM_CHAIN_ID);
  });

  it("classifies a node's known wording, also when the SDK's own estimate fails", async () => {
    const { error, sendTransactionAsync } = await failBridge({
      error: new Error('gas required exceeds allowance (0)'),
      failAtBuild: true
    });

    expect(error?.code).toBe('INSUFFICIENT_GAS');
    expect(sendTransactionAsync).not.toHaveBeenCalled();
  });

  it('classifies an opaque failure when the re-read native balance is 0', async () => {
    const { error } = await failBridge({
      error: new Error('Internal JSON-RPC error.'),
      getNativeBalance: vi.fn().mockResolvedValue('0')
    });

    expect(error?.code).toBe('INSUFFICIENT_GAS');
    expect(error?.nativeGasBalance).toBe(BigInt(0));
    expect(error?.message).toBe('Internal JSON-RPC error.');
    expect(error?.details).toBe('Internal JSON-RPC error.');
  });

  it('leaves an opaque failure unclassified when the wallet does hold gas', async () => {
    const { error } = await failBridge({ error: new Error('Internal JSON-RPC error.') });

    expect(error?.code).toBeUndefined();
    expect(error?.message).toBe('Internal JSON-RPC error.');
    expect(error?.details).toBe('Internal JSON-RPC error.');
    expect(error?.step).toBe('bridging');
  });

  it('classifies a reverted simulation as REVERTED, never as insufficient funds', async () => {
    // A missing approve surfaces like this; "allowance" here is the ERC-20
    // one, unrelated to geth's "gas required exceeds allowance" gas cap.
    const { error } = await failBridge({
      error: new Error('execution reverted: ERC20: insufficient allowance'),
      failAtBuild: true
    });

    expect(error?.code).toBe('REVERTED');
    expect(error?.details).toBe('execution reverted: ERC20: insufficient allowance');
  });

  it('changes nothing when the balance re-read fails', async () => {
    const opaque = await failBridge({
      error: new Error('Internal JSON-RPC error.'),
      getNativeBalance: vi.fn().mockRejectedValue(new Error('HTTP error 403'))
    });
    expect(opaque.error).toEqual({
      message: 'Internal JSON-RPC error.',
      txHash: undefined,
      step: 'bridging',
      details: 'Internal JSON-RPC error.'
    });

    // ...and an error that is recognisable on its own is still classified.
    const recognised = await failBridge({
      error: new Error('insufficient funds for gas * price + value'),
      getNativeBalance: vi.fn().mockRejectedValue(new Error('HTTP error 403'))
    });
    expect(recognised.error?.code).toBe('INSUFFICIENT_GAS');
    expect(recognised.error?.nativeGasBalance).toBeUndefined();
  });

  it('classifies a user rejection as such, without re-reading the balance, even with no gas', async () => {
    const getNativeBalance = vi.fn().mockResolvedValue('0');

    const { error } = await failBridge({
      error: new Error('User rejected the request.'),
      getNativeBalance
    });

    expect(error).toEqual({
      message: 'User rejected the request.',
      txHash: undefined,
      step: 'bridging',
      details: 'User rejected the request.',
      code: 'USER_REJECTED'
    });
    expect(getNativeBalance).not.toHaveBeenCalled();
  });
});
