'use client';

import type { Transaction } from '@/app/types/transaction';
import type { ReactNode } from 'react';

import { readPendingBridges, writePendingBridges } from '@/app/utils/pendingBridgesStorage';
import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react';

// Pure safety net: a placeholder is normally dropped by useTransactions the
// moment fetchActivity's response includes a matching transactionHash (see
// that hook's merge). This bound only matters if the tracker/activity
// endpoint never picks the bridge up at all (e.g. an upstream indexing
// failure) -- without it a bad placeholder would otherwise linger in the
// list forever.
// Measured from the placeholder's creation, also for one restored from
// sessionStorage after a reload.
export const PENDING_BRIDGE_TIMEOUT = 5 * 60 * 1000;

type PendingBridgesContextValue = {
  // Locally-synthesized rows for bridges the user just submitted, kept only
  // until the real activity feed reports the same transactionHash -- see
  // useTransactions.ts's merge. Ordered most-recent-first.
  pendingBridges: Transaction[];
  addPendingBridge: (transaction: Transaction) => void;
  removePendingBridge: (transactionHash: string) => void;
};

const PendingBridgesContext = createContext<PendingBridgesContextValue | null>(null);

// Mounted once at the provider root (see app/providers.tsx) so a placeholder
// added while bridging survives navigating to /transactions -- the two live
// in different route trees and don't otherwise share state. Placeholders are
// also mirrored to sessionStorage (app/utils/pendingBridgesStorage.ts) so
// they survive a reload of the tab.
export const PendingBridgesProvider = ({ children }: { children: ReactNode }) => {
  const [pendingBridges, setPendingBridges] = useState<Transaction[]>([]);
  const timeoutsRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map());

  const removePendingBridge = useCallback((transactionHash: string) => {
    const key = transactionHash.toLowerCase();
    const timeout = timeoutsRef.current.get(key);
    if (timeout) {
      clearTimeout(timeout);
      timeoutsRef.current.delete(key);
    }
    setPendingBridges((prev) => prev.filter((tx) => tx.transactionHash.toLowerCase() !== key));

    const stored = readPendingBridges(Date.now(), PENDING_BRIDGE_TIMEOUT);
    delete stored[key];
    writePendingBridges(stored);
  }, []);

  const scheduleExpiry = useCallback(
    (transactionHash: string, delayMs: number) => {
      const key = transactionHash.toLowerCase();
      const existingTimeout = timeoutsRef.current.get(key);
      if (existingTimeout) clearTimeout(existingTimeout);
      timeoutsRef.current.set(
        key,
        setTimeout(() => removePendingBridge(transactionHash), delayMs)
      );
    },
    [removePendingBridge]
  );

  const addPendingBridge = useCallback(
    (transaction: Transaction) => {
      const key = transaction.transactionHash.toLowerCase();
      setPendingBridges((prev) => [
        transaction,
        ...prev.filter((tx) => tx.transactionHash.toLowerCase() !== key)
      ]);
      scheduleExpiry(transaction.transactionHash, PENDING_BRIDGE_TIMEOUT);

      const now = Date.now();
      const stored = readPendingBridges(now, PENDING_BRIDGE_TIMEOUT);
      stored[key] = { createdAt: now, transaction };
      writePendingBridges(stored);
    },
    [scheduleExpiry]
  );

  // Restore what a previous load of this tab left in sessionStorage. Done in
  // an effect, not as initial state: the app is statically exported, so the
  // first render must match the server-rendered (empty) one. Entries that
  // are malformed or already past PENDING_BRIDGE_TIMEOUT are dropped by
  // readPendingBridges; the rest expire at their ORIGINAL deadline, not a
  // fresh one. Writing the cleaned set back drops the stale ones from
  // storage too.
  useEffect(() => {
    const now = Date.now();
    const stored = readPendingBridges(now, PENDING_BRIDGE_TIMEOUT);
    writePendingBridges(stored);
    const restored = Object.values(stored).sort((a, b) => b.createdAt - a.createdAt);
    if (restored.length === 0) return;

    setPendingBridges((prev) => {
      const known = new Set(prev.map((tx) => tx.transactionHash.toLowerCase()));
      return [
        ...prev,
        ...restored
          .map((entry) => entry.transaction)
          .filter((tx) => !known.has(tx.transactionHash.toLowerCase()))
      ];
    });
    restored.forEach(({ createdAt, transaction }) => {
      if (timeoutsRef.current.has(transaction.transactionHash.toLowerCase())) return;
      scheduleExpiry(transaction.transactionHash, PENDING_BRIDGE_TIMEOUT - (now - createdAt));
    });
  }, [scheduleExpiry]);

  // Timers must not outlive the provider.
  useEffect(() => {
    const timeouts = timeoutsRef.current;
    return () => {
      timeouts.forEach((timeout) => clearTimeout(timeout));
      timeouts.clear();
    };
  }, []);

  return (
    <PendingBridgesContext.Provider
      value={{ pendingBridges, addPendingBridge, removePendingBridge }}
    >
      {children}
    </PendingBridgesContext.Provider>
  );
};

export const usePendingBridges = (): PendingBridgesContextValue => {
  const context = useContext(PendingBridgesContext);
  if (!context) throw new Error('usePendingBridges must be used within PendingBridgesProvider');
  return context;
};
