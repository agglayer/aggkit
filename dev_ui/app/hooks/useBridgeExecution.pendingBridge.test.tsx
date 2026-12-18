import type { Token } from '@/app/types/token';

import '@testing-library/jest-dom/vitest';
import { act, render, screen, waitFor } from '@testing-library/react';
import { useState } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// The pending-bridge placeholder (agglayer/agglayer-dev-ui#92), exercised
// against the REAL PendingBridgesProvider: the point is where and when the
// placeholder is added, and that it outlives the component that bridged.
vi.mock('@/app/context/aggLayerSdk', () => ({
  useAggNative: vi.fn()
}));
vi.mock('@/app/context/appMode', () => ({
  useAppMode: vi.fn()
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
import { PendingBridgesProvider, usePendingBridges } from '@/app/context/pendingBridges';
import { useWallet } from '@/app/context/walletContext';
import { useSenderAccount } from '@/app/hooks/useSenderAccount';
import { PENDING_BRIDGES_STORAGE_KEY } from '@/app/utils/pendingBridgesStorage';
import { usePublicClient, useSendTransaction } from 'wagmi';

import { useBridgeExecution } from './useBridgeExecution';

const mkAddress = (suffix: string) => `0x${'0'.repeat(40 - suffix.length)}${suffix}`;
const ZERO_ADDRESS = mkAddress('0');
const BRIDGE_ADDRESS = mkAddress('bb');
const USER_ADDRESS = mkAddress('aa');
const RECIPIENT_ADDRESS = mkAddress('cc');
const FROM_CHAIN_ID = 1;
const TO_CHAIN_ID = 2;
const TX_HASH = '0xdeadbeef';

const makeChain = (id: number, networkId: number) => ({
  id,
  name: `Chain ${id}`,
  icon: '',
  explorer: '',
  networkId,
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
});

const nativeToken: Token = {
  chainId: FROM_CHAIN_ID,
  address: ZERO_ADDRESS,
  decimals: 18,
  symbol: 'ETH',
  name: 'Ether',
  isNative: true
};

type Receipt = { status: 'success' | 'reverted'; blockNumber?: bigint; gasUsed?: bigint };

// A receipt the test resolves by hand, so "before the receipt" is a state the
// test can stand in.
const setUpMocks = () => {
  let resolveReceipt: (receipt: Receipt) => void = () => {};
  const receipt = new Promise<Receipt>((resolve) => {
    resolveReceipt = resolve;
  });

  vi.mocked(useAppMode).mockReturnValue({
    chains: [makeChain(FROM_CHAIN_ID, 0), makeChain(TO_CHAIN_ID, 7)]
  } as unknown as ReturnType<typeof useAppMode>);
  vi.mocked(useWallet).mockReturnValue({
    address: USER_ADDRESS,
    status: 'connected'
  } as unknown as ReturnType<typeof useWallet>);
  vi.mocked(useSenderAccount).mockReturnValue(
    USER_ADDRESS as unknown as ReturnType<typeof useSenderAccount>
  );
  vi.mocked(usePublicClient).mockReturnValue({
    waitForTransactionReceipt: vi.fn().mockReturnValue(receipt)
  } as unknown as ReturnType<typeof usePublicClient>);
  vi.mocked(useSendTransaction).mockReturnValue({
    sendTransactionAsync: vi.fn().mockResolvedValue(TX_HASH)
  } as unknown as ReturnType<typeof useSendTransaction>);
  const buildBridgeAsset = vi
    .fn()
    .mockResolvedValue({ to: BRIDGE_ADDRESS, data: '0xabcdef', value: undefined });
  vi.mocked(useAggNative).mockReturnValue({
    bridge: vi.fn().mockReturnValue({ buildBridgeAsset }),
    erc20: vi.fn(),
    getNativeBalance: vi.fn().mockResolvedValue('1000000000000000000')
  } as unknown as ReturnType<typeof useAggNative>);

  return { resolveReceipt };
};

// Stands in for BridgeCard: owns the execution hook, starts a bridge, and can
// close the modal (reset).
const Bridger = () => {
  const execution = useBridgeExecution({ fromChainId: FROM_CHAIN_ID });
  return (
    <div>
      <span data-testid="step">{execution.state.currentStep}</span>
      <button
        onClick={() =>
          void execution.execute({
            toChainId: TO_CHAIN_ID,
            token: nativeToken,
            amountWei: BigInt(1000),
            destinationAddress: RECIPIENT_ADDRESS,
            needsApproval: false,
            isNative: true
          })
        }
      >
        bridge
      </button>
      <button onClick={execution.reset}>close modal</button>
    </div>
  );
};

// Stands in for /transactions: lists the placeholders.
const PendingList = () => {
  const { pendingBridges } = usePendingBridges();
  return (
    <ul>
      {pendingBridges.map((tx) => (
        <li key={tx.hubUID} data-testid="pending">
          {JSON.stringify(tx)}
        </li>
      ))}
    </ul>
  );
};

const App = () => {
  const [showBridger, setShowBridger] = useState(true);
  return (
    <PendingBridgesProvider>
      {showBridger && <Bridger />}
      <button onClick={() => setShowBridger(false)}>leave bridge page</button>
      <PendingList />
    </PendingBridgesProvider>
  );
};

const click = async (name: string) => {
  await act(async () => {
    screen.getByRole('button', { name }).click();
    await Promise.resolve();
  });
};

const pendingRows = () => screen.queryAllByTestId('pending');

describe('useBridgeExecution — pending bridge placeholder', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    window.sessionStorage.clear();
  });

  it('adds the placeholder as soon as the tx hash is known, before the receipt', async () => {
    setUpMocks();
    render(<App />);

    await click('bridge');

    await waitFor(() => expect(pendingRows()).toHaveLength(1));
    // Still waiting for the receipt.
    expect(screen.getByTestId('step')).toHaveTextContent('bridging');
    expect(JSON.parse(pendingRows()[0]!.textContent ?? '{}')).toMatchObject({
      hubUID: `pending-${TX_HASH}`,
      transactionHash: TX_HASH,
      fromAddress: USER_ADDRESS,
      receiverAddress: RECIPIENT_ADDRESS,
      sourceNetwork: 0,
      destinationNetwork: 7,
      amount: '1000',
      status: 'PENDING',
      originTokenAddress: ZERO_ADDRESS,
      isPlaceholder: true
    });
    expect(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY)).toContain(TX_HASH);
  });

  it('keeps the placeholder when the bridge page unmounts before the receipt', async () => {
    setUpMocks();
    render(<App />);
    await click('bridge');
    await waitFor(() => expect(pendingRows()).toHaveLength(1));

    await click('leave bridge page');

    expect(screen.queryByTestId('step')).toBeNull();
    expect(pendingRows()).toHaveLength(1);
  });

  it('keeps the placeholder when the modal is closed (reset), before or after the receipt', async () => {
    const { resolveReceipt } = setUpMocks();
    render(<App />);
    await click('bridge');
    await waitFor(() => expect(pendingRows()).toHaveLength(1));

    await click('close modal');
    expect(screen.getByTestId('step')).toHaveTextContent('idle');
    expect(pendingRows()).toHaveLength(1);

    await act(async () => {
      resolveReceipt({ status: 'success' });
      await Promise.resolve();
    });
    await waitFor(() => expect(screen.getByTestId('step')).toHaveTextContent('success'));
    await click('close modal');
    expect(pendingRows()).toHaveLength(1);
  });

  it('keeps a single placeholder once the receipt confirms the bridge', async () => {
    const { resolveReceipt } = setUpMocks();
    render(<App />);
    await click('bridge');
    await waitFor(() => expect(pendingRows()).toHaveLength(1));

    await act(async () => {
      resolveReceipt({ status: 'success' });
      await Promise.resolve();
    });

    await waitFor(() => expect(screen.getByTestId('step')).toHaveTextContent('success'));
    expect(pendingRows()).toHaveLength(1);
  });

  it('removes the placeholder when the receipt shows the bridge reverted', async () => {
    const { resolveReceipt } = setUpMocks();
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
    render(<App />);
    await click('bridge');
    await waitFor(() => expect(pendingRows()).toHaveLength(1));

    await act(async () => {
      resolveReceipt({ status: 'reverted', blockNumber: BigInt(42), gasUsed: BigInt(159792) });
      await Promise.resolve();
    });

    await waitFor(() => expect(screen.getByTestId('step')).toHaveTextContent('error'));
    expect(pendingRows()).toHaveLength(0);
    expect(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY)).toBeNull();
    consoleError.mockRestore();
  });

  it('adds nothing when the wallet never returns a tx hash', async () => {
    setUpMocks();
    vi.mocked(useSendTransaction).mockReturnValue({
      sendTransactionAsync: vi.fn().mockRejectedValue(new Error('User rejected the request.'))
    } as unknown as ReturnType<typeof useSendTransaction>);
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
    render(<App />);

    await click('bridge');

    await waitFor(() => expect(screen.getByTestId('step')).toHaveTextContent('error'));
    expect(pendingRows()).toHaveLength(0);
    consoleError.mockRestore();
  });
});
