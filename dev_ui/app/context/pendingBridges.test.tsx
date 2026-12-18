import type { Transaction } from '@/app/types/transaction';
import type { ReactNode } from 'react';

import { PENDING_BRIDGES_STORAGE_KEY } from '@/app/utils/pendingBridgesStorage';
import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  PENDING_BRIDGE_TIMEOUT,
  PendingBridgesProvider,
  usePendingBridges
} from './pendingBridges';

const NOW = 1_800_000_000_000;

const makePlaceholder = (hash: string): Transaction =>
  ({
    hubUID: `pending-${hash}`,
    txSender: '0xsender',
    fromAddress: '0xsender',
    receiverAddress: '0xsender',
    sourceNetwork: 0,
    destinationNetwork: 1,
    amount: '1000',
    status: 'PENDING',
    lastUpdatedAt: 0,
    bridgeHash: `pending-${hash}`,
    metadata: '0x',
    leafType: 'asset',
    depositCount: 0,
    transactionIndex: 0,
    transactionHash: hash,
    blockNumber: 0,
    originTokenAddress: '0x0000000000000000000000000000000000000000',
    originTokenNetwork: 0,
    timestamp: 0,
    leafIndex: 0,
    isPlaceholder: true
  }) as Transaction;

const wrapper = ({ children }: { children: ReactNode }) => (
  <PendingBridgesProvider>{children}</PendingBridgesProvider>
);

const mountProvider = () => renderHook(() => usePendingBridges(), { wrapper });

const storedHashes = (): string[] =>
  Object.keys(JSON.parse(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY) ?? '{}'));

describe('PendingBridgesProvider — sessionStorage persistence', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('persists an added placeholder and removes it from storage when it is removed', () => {
    const { result } = mountProvider();

    act(() => result.current.addPendingBridge(makePlaceholder('0xAAA')));
    expect(result.current.pendingBridges).toHaveLength(1);
    expect(storedHashes()).toEqual(['0xaaa']);

    act(() => result.current.removePendingBridge('0xaaa'));
    expect(result.current.pendingBridges).toHaveLength(0);
    expect(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY)).toBeNull();
  });

  it('restores placeholders on mount, as after a reload', () => {
    const first = mountProvider();
    act(() => first.result.current.addPendingBridge(makePlaceholder('0xaaa')));
    first.unmount();

    const second = mountProvider();

    expect(second.result.current.pendingBridges.map((tx) => tx.transactionHash)).toEqual(['0xaaa']);
  });

  it('expires a restored placeholder at its ORIGINAL deadline, not a fresh one', () => {
    const first = mountProvider();
    act(() => first.result.current.addPendingBridge(makePlaceholder('0xaaa')));
    first.unmount();

    // Reload four minutes in: one minute of the five is left.
    vi.setSystemTime(NOW + 4 * 60 * 1000);
    const second = mountProvider();
    expect(second.result.current.pendingBridges).toHaveLength(1);

    act(() => {
      vi.advanceTimersByTime(60 * 1000 - 1);
    });
    expect(second.result.current.pendingBridges).toHaveLength(1);

    act(() => {
      vi.advanceTimersByTime(1);
    });
    expect(second.result.current.pendingBridges).toHaveLength(0);
    expect(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY)).toBeNull();
  });

  it('drops an already-expired placeholder on restore, from state and from storage', () => {
    const first = mountProvider();
    act(() => first.result.current.addPendingBridge(makePlaceholder('0xold')));
    vi.setSystemTime(NOW + 60 * 1000);
    act(() => first.result.current.addPendingBridge(makePlaceholder('0xnew')));
    first.unmount();

    // The first one is exactly at its timeout; the second has a minute left.
    vi.setSystemTime(NOW + PENDING_BRIDGE_TIMEOUT);
    const second = mountProvider();

    expect(second.result.current.pendingBridges.map((tx) => tx.transactionHash)).toEqual(['0xnew']);
    expect(storedHashes()).toEqual(['0xnew']);
  });

  it('still expires a placeholder that was never reloaded', () => {
    const { result } = mountProvider();
    act(() => result.current.addPendingBridge(makePlaceholder('0xaaa')));

    act(() => {
      vi.advanceTimersByTime(PENDING_BRIDGE_TIMEOUT);
    });

    expect(result.current.pendingBridges).toHaveLength(0);
    expect(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY)).toBeNull();
  });

  it('starts empty, without throwing, on malformed storage', () => {
    window.sessionStorage.setItem(PENDING_BRIDGES_STORAGE_KEY, '{not json');

    const { result } = mountProvider();

    expect(result.current.pendingBridges).toEqual([]);
    // ...and stays usable.
    act(() => result.current.addPendingBridge(makePlaceholder('0xaaa')));
    expect(storedHashes()).toEqual(['0xaaa']);
  });
});
