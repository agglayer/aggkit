package db

import (
	"context"
	"path"
	"sync"
	"testing"
	"time"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/stretchr/testify/require"
)

// ownerActivityScanner is an ActivityBridgeScanner returning, for each owner, the bridges and
// warnings configured for that very owner (kind and address), so a test can tell which lookup a
// refresh scanned for. scanned records every owner it was called for
type ownerActivityScanner struct {
	bridges  map[domain.ActivityOwner][]*domain.ScannedBridge
	warnings map[domain.ActivityOwner][]domain.ActivityWarning

	mu      sync.Mutex
	scanned []domain.ActivityOwner
}

func (s *ownerActivityScanner) BridgesFrom(
	_ context.Context, owner domain.ActivityOwner, known map[domain.BridgeKey]domain.KnownBridge,
) ([]*domain.ScannedBridge, []domain.BridgeKey, []domain.ActivityWarning, error) {
	s.mu.Lock()
	s.scanned = append(s.scanned, owner)
	s.mu.Unlock()
	var out []*domain.ScannedBridge
	for _, b := range s.bridges[owner] {
		if _, ok := known[b.Key()]; !ok {
			out = append(out, b)
		}
	}
	return out, nil, s.warnings[owner], nil
}

// unclaimedActivityClaims reports every bridge unclaimed and not ready to claim, however many
// times it is asked
type unclaimedActivityClaims struct{}

func (unclaimedActivityClaims) IsClaimed(context.Context, *domain.ScannedBridge) (bool, error) {
	return false, nil
}

func (unclaimedActivityClaims) ClaimInfo(context.Context, *domain.ScannedBridge) (
	*bridgeservicetypes.ClaimResponse, error) {
	return nil, nil
}

func (unclaimedActivityClaims) IsReadyToClaim(context.Context, *domain.ScannedBridge) (bool, error) {
	return false, nil
}

// TestSQLiteActivityStoreOwnersOfOneAddressAreIndependent pins that the same address looked up as
// from_address and as txn_sender is two owners sharing no row: entries, revision, readiness,
// warnings, the include_tracking flag, last access (idle pruning) and flush_cache are all per owner,
// and a restart keeps each owner's rows under its own lookup kind
func TestSQLiteActivityStoreOwnersOfOneAddressAreIndependent(t *testing.T) {
	from, txnSender := domain.FromOwner(testFromAddress), domain.TxnSenderOwner(testFromAddress)
	scanner := &ownerActivityScanner{
		bridges: map[domain.ActivityOwner][]*domain.ScannedBridge{
			from:      {testScannedBridge(1)},
			txnSender: {testScannedBridge(2), testScannedBridge(3)},
		},
		warnings: map[domain.ActivityOwner][]domain.ActivityWarning{
			txnSender: {{NetworkID: 7, Message: "network 7 down"}},
		},
	}
	dbPath := path.Join(t.TempDir(), "bridgetracker_test.sqlite")
	logger := log.WithFields("module", "activity_test")
	supervised, err := NewSQLiteRegistry(dbPath, 10, logger, nil)
	require.NoError(t, err)
	open := func() *sqliteActivityStore {
		t.Helper()
		store, err := NewSQLiteActivityStore(dbPath, scanner, unclaimedActivityClaims{}, supervised,
			reportedFinality(), logger)
		require.NoError(t, err)
		s, ok := store.(*sqliteActivityStore)
		require.True(t, ok)
		return s
	}
	store := open()
	start := time.Unix(1_700_000_000, 0)
	store.now = func() time.Time { return start }

	ready, err := store.RegisterAndAwait(from, false, 0)
	require.NoError(t, err)
	require.False(t, ready)
	ready, err = store.RegisterAndAwait(txnSender, true, 0)
	require.NoError(t, err)
	require.False(t, ready)
	owners, err := store.GetActiveAddresses()
	require.NoError(t, err)
	require.ElementsMatch(t, []domain.ActivityOwner{from, txnSender}, owners)
	require.Equal(t, 2, store.numAddresses, "the capacity counts owners")

	// readiness: refreshing one owner does not make the other ready
	require.NoError(t, store.RefreshAddress(t.Context(), from))
	require.Equal(t, []domain.ActivityOwner{from}, scanner.scanned, "the refresh scans its own owner only")
	require.True(t, store.isRefreshed(from))
	require.False(t, store.isRefreshed(txnSender), "the txn_sender lookup has not been refreshed yet")
	require.NoError(t, store.RefreshAddress(t.Context(), txnSender))

	requireOwnerActivity := func(s *sqliteActivityStore, owner domain.ActivityOwner, depositCounts []uint32,
		warnings []domain.ActivityWarning) string {
		t.Helper()
		entries, total, gotWarnings, err := s.GetActivity(t.Context(), owner, false, types.ActivityFilterAll,
			allActivity)
		require.NoError(t, err)
		require.Equal(t, len(depositCounts), total)
		got := make([]uint32, 0, len(entries))
		for _, e := range entries {
			got = append(got, e.Bridge.DepositCount)
		}
		require.ElementsMatch(t, depositCounts, got)
		require.Equal(t, warnings, gotWarnings)
		revision, err := s.GetActivityRevision(t.Context(), owner)
		require.NoError(t, err)
		return revision
	}
	txnWarnings := []domain.ActivityWarning{{NetworkID: 7, Message: "network 7 down"}}
	fromRevision := requireOwnerActivity(store, from, []uint32{1}, nil)
	txnRevision := requireOwnerActivity(store, txnSender, []uint32{2, 3}, txnWarnings)
	require.NotEqual(t, fromRevision, txnRevision)

	// include_tracking is sticky per owner
	fromRow, err := store.selectAddressRow(from)
	require.NoError(t, err)
	require.False(t, fromRow.IncludeTracking)
	txnRow, err := store.selectAddressRow(txnSender)
	require.NoError(t, err)
	require.True(t, txnRow.IncludeTracking)

	// a restart keeps every owner's rows under its own lookup kind
	require.NoError(t, store.Close())
	store = open()
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	store.now = func() time.Time { return start }
	require.Equal(t, 2, store.numAddresses)
	require.Equal(t, fromRevision, requireOwnerActivity(store, from, []uint32{1}, nil))
	require.Equal(t, txnRevision, requireOwnerActivity(store, txnSender, []uint32{2, 3}, txnWarnings))
	require.True(t, store.isRefreshed(from))
	require.True(t, store.isRefreshed(txnSender))

	// flush_cache of one owner leaves the other as it is
	store.FlushActivity(from)
	requireOwnerActivity(store, from, nil, nil)
	require.Equal(t, txnRevision, requireOwnerActivity(store, txnSender, []uint32{2, 3}, txnWarnings))
	require.Equal(t, 1, store.numAddresses)

	// idle pruning: only the owner not accessed since the cutoff goes
	_, err = store.RegisterAndAwait(from, false, 0)
	require.NoError(t, err)
	later := start.Add(time.Hour)
	store.now = func() time.Time { return later }
	_, err = store.RegisterAndAwait(from, false, 0)
	require.NoError(t, err)
	pruned, err := store.PruneIdle(later.Add(-time.Minute))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)
	owners, err = store.GetActiveAddresses()
	require.NoError(t, err)
	require.Equal(t, []domain.ActivityOwner{from}, owners)
}

// TestSQLiteActivityStorePruneIdleSparesAWaitingOwnerOnly pins that a RegisterAndAwait waiter
// protects its own owner from idle pruning, not the same address under the other lookup kind
func TestSQLiteActivityStorePruneIdleSparesAWaitingOwnerOnly(t *testing.T) {
	store := newTestSQLiteActivityStore(t, &fakeActivityScanner{}, &fakeActivityClaims{})
	from, txnSender := domain.FromOwner(testFromAddress), domain.TxnSenderOwner(testFromAddress)
	for _, owner := range []domain.ActivityOwner{from, txnSender} {
		_, err := store.RegisterAndAwait(owner, false, 0)
		require.NoError(t, err)
	}
	ch := make(chan struct{})
	store.subMu.Lock()
	store.addWaiterLocked(txnSender, ch)
	store.subMu.Unlock()
	t.Cleanup(func() { store.removeWaiter(txnSender, ch) })

	pruned, err := store.PruneIdle(store.now().Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)
	owners, err := store.GetActiveAddresses()
	require.NoError(t, err)
	require.Equal(t, []domain.ActivityOwner{txnSender}, owners)
}
