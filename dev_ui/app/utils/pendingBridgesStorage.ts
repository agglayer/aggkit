import type { Transaction } from '@/app/types/transaction';

// Same prefix as app/utils/storage.ts's localStorage keys. A separate module
// because this lives in sessionStorage: a pending placeholder only has to
// survive a reload of the tab that submitted the bridge, and it must not
// outlive the session (the activity feed is the durable source).
export const PENDING_BRIDGES_STORAGE_KEY = 'bridge-hub-ui:pendingBridges';

export type StoredPendingBridge = {
  // Epoch ms when the placeholder was created -- what its expiry is measured
  // from, also after a reload.
  createdAt: number;
  transaction: Transaction;
};

// Keyed by lowercased transaction hash.
export type StoredPendingBridges = Record<string, StoredPendingBridge>;

const getSessionStorage = (): Storage | null => {
  try {
    if (typeof window === 'undefined' || typeof window.sessionStorage === 'undefined') return null;
    return window.sessionStorage;
  } catch {
    // Accessing sessionStorage itself can throw (blocked storage).
    return null;
  }
};

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

// Only what the app relies on to list, scope and clean up a placeholder is
// checked: storage is user-editable, so anything else is taken as written by
// writePendingBridges below.
const isStoredPendingBridge = (value: unknown): value is StoredPendingBridge => {
  if (!isRecord(value)) return false;
  const { createdAt, transaction } = value;
  if (typeof createdAt !== 'number' || !Number.isFinite(createdAt)) return false;
  if (!isRecord(transaction)) return false;
  return (
    transaction.isPlaceholder === true &&
    typeof transaction.transactionHash === 'string' &&
    transaction.transactionHash.length > 0 &&
    typeof transaction.hubUID === 'string' &&
    typeof transaction.fromAddress === 'string' &&
    typeof transaction.amount === 'string' &&
    typeof transaction.sourceNetwork === 'number' &&
    typeof transaction.destinationNetwork === 'number'
  );
};

// Reads the stored placeholders, dropping anything malformed and anything
// older than `maxAgeMs` at `now`. Never throws: unreadable or corrupt storage
// reads as "nothing stored".
export const readPendingBridges = (now: number, maxAgeMs: number): StoredPendingBridges => {
  const storage = getSessionStorage();
  if (!storage) return {};
  try {
    const raw = storage.getItem(PENDING_BRIDGES_STORAGE_KEY);
    if (!raw) return {};
    const parsed: unknown = JSON.parse(raw);
    if (!isRecord(parsed)) return {};

    const entries: StoredPendingBridges = {};
    for (const value of Object.values(parsed)) {
      if (!isStoredPendingBridge(value)) continue;
      const age = now - value.createdAt;
      // A createdAt in the future (clock change, tampering) is not trusted
      // either: it would never expire.
      if (age < 0 || age >= maxAgeMs) continue;
      entries[value.transaction.transactionHash.toLowerCase()] = value;
    }
    return entries;
  } catch {
    return {};
  }
};

// Best effort: a full or blocked storage only costs the reload survival.
export const writePendingBridges = (entries: StoredPendingBridges): void => {
  const storage = getSessionStorage();
  if (!storage) return;
  try {
    if (Object.keys(entries).length === 0) {
      storage.removeItem(PENDING_BRIDGES_STORAGE_KEY);
      return;
    }
    storage.setItem(PENDING_BRIDGES_STORAGE_KEY, JSON.stringify(entries));
  } catch {
    // ignore
  }
};
