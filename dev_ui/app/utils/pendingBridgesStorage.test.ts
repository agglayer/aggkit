import type { Transaction } from '@/app/types/transaction';

import { beforeEach, describe, expect, it } from 'vitest';

import {
  PENDING_BRIDGES_STORAGE_KEY,
  readPendingBridges,
  writePendingBridges
} from './pendingBridgesStorage';

const MAX_AGE = 5 * 60 * 1000;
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

describe('pendingBridgesStorage', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  it('round-trips placeholders through sessionStorage, keyed by lowercased tx hash', () => {
    const transaction = makePlaceholder('0xABC');
    writePendingBridges({ '0xabc': { createdAt: NOW, transaction } });

    expect(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY)).not.toBeNull();
    expect(readPendingBridges(NOW + 1000, MAX_AGE)).toEqual({
      '0xabc': { createdAt: NOW, transaction }
    });
  });

  it('removes the key when nothing is left', () => {
    writePendingBridges({ '0xabc': { createdAt: NOW, transaction: makePlaceholder('0xabc') } });
    writePendingBridges({});

    expect(window.sessionStorage.getItem(PENDING_BRIDGES_STORAGE_KEY)).toBeNull();
  });

  it('drops entries at or past the maximum age, measured from their creation', () => {
    writePendingBridges({
      '0xfresh': { createdAt: NOW - MAX_AGE + 1, transaction: makePlaceholder('0xfresh') },
      '0xexpired': { createdAt: NOW - MAX_AGE, transaction: makePlaceholder('0xexpired') }
    });

    expect(Object.keys(readPendingBridges(NOW, MAX_AGE))).toEqual(['0xfresh']);
  });

  it('drops an entry created in the future', () => {
    writePendingBridges({
      '0xabc': { createdAt: NOW + 60_000, transaction: makePlaceholder('0xabc') }
    });

    expect(readPendingBridges(NOW, MAX_AGE)).toEqual({});
  });

  it.each([
    ['not JSON', '{not json'],
    ['a JSON string', '"hello"'],
    ['an array', '[1,2,3]'],
    ['null', 'null']
  ])('reads %s as nothing stored', (_label, raw) => {
    window.sessionStorage.setItem(PENDING_BRIDGES_STORAGE_KEY, raw);

    expect(readPendingBridges(NOW, MAX_AGE)).toEqual({});
  });

  it('keeps the well-formed entries and drops the malformed ones', () => {
    const good = makePlaceholder('0xgood');
    window.sessionStorage.setItem(
      PENDING_BRIDGES_STORAGE_KEY,
      JSON.stringify({
        '0xgood': { createdAt: NOW, transaction: good },
        noCreatedAt: { transaction: makePlaceholder('0x1') },
        badCreatedAt: { createdAt: 'yesterday', transaction: makePlaceholder('0x2') },
        noTransaction: { createdAt: NOW },
        noHash: { createdAt: NOW, transaction: { ...makePlaceholder('0x3'), transactionHash: '' } },
        notAPlaceholder: {
          createdAt: NOW,
          transaction: { ...makePlaceholder('0x4'), isPlaceholder: false }
        },
        badAmount: { createdAt: NOW, transaction: { ...makePlaceholder('0x5'), amount: 5 } },
        scalar: 42
      })
    );

    expect(readPendingBridges(NOW, MAX_AGE)).toEqual({
      '0xgood': { createdAt: NOW, transaction: good }
    });
  });

  it('re-keys by the transaction hash, whatever key the entry was stored under', () => {
    window.sessionStorage.setItem(
      PENDING_BRIDGES_STORAGE_KEY,
      JSON.stringify({ whatever: { createdAt: NOW, transaction: makePlaceholder('0xAbC') } })
    );

    expect(Object.keys(readPendingBridges(NOW, MAX_AGE))).toEqual(['0xabc']);
  });
});
