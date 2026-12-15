package bridgetracker

import (
	"context"
	"sync"
	"testing"
	"time"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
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

// TestActivityCache_OwnersOfOneAddressAreIndependent pins that the same address looked up as
// from_address and as txn_sender is two owners sharing nothing: entries, revision, readiness,
// warnings, the includeTracking flag, last access (idle pruning) and flush_cache are all per owner
func TestActivityCache_OwnersOfOneAddressAreIndependent(t *testing.T) {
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
	cache := newTestActivityCache(scanner, unclaimedActivityClaims{})
	start := time.Unix(1_700_000_000, 0)
	cache.now = func() time.Time { return start }

	ready, err := cache.RegisterAndAwait(from, false, 0)
	require.NoError(t, err)
	require.False(t, ready)
	ready, err = cache.RegisterAndAwait(txnSender, true, 0)
	require.NoError(t, err)
	require.False(t, ready)

	owners, err := cache.GetActiveAddresses()
	require.NoError(t, err)
	require.ElementsMatch(t, []domain.ActivityOwner{from, txnSender}, owners)
	require.ElementsMatch(t, []domain.ActivityOwner{from, txnSender}, drainActivityTriggers(cache.Triggers()),
		"each new owner is triggered on its own")

	// readiness: refreshing one owner does not make the other ready
	require.NoError(t, cache.RefreshAddress(t.Context(), from))
	require.Equal(t, []domain.ActivityOwner{from}, scanner.scanned, "the refresh scans its own owner only")
	ready, err = cache.RegisterAndAwait(from, false, 0)
	require.NoError(t, err)
	require.True(t, ready)
	ready, err = cache.RegisterAndAwait(txnSender, false, 0)
	require.NoError(t, err)
	require.False(t, ready, "the txn_sender lookup of the same address has not been refreshed yet")
	require.NoError(t, cache.RefreshAddress(t.Context(), txnSender))

	// entries, warnings and revision
	fromEntries, fromTotal, fromWarnings, err := cache.GetActivity(t.Context(), from, false,
		types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, 1, fromTotal)
	require.Equal(t, uint32(1), fromEntries[0].Bridge.DepositCount)
	require.Empty(t, fromWarnings)
	txnEntries, txnTotal, txnWarnings, err := cache.GetActivity(t.Context(), txnSender, false,
		types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, 2, txnTotal)
	require.Len(t, txnEntries, 2)
	require.Equal(t, []domain.ActivityWarning{{NetworkID: 7, Message: "network 7 down"}}, txnWarnings)
	fromRevision, err := cache.GetActivityRevision(t.Context(), from)
	require.NoError(t, err)
	txnRevision, err := cache.GetActivityRevision(t.Context(), txnSender)
	require.NoError(t, err)
	require.NotEqual(t, fromRevision, txnRevision)

	// includeTracking is sticky per owner
	cache.mu.Lock()
	require.False(t, cache.byOwner[from].wantsTracking)
	require.True(t, cache.byOwner[txnSender].wantsTracking)
	cache.mu.Unlock()

	// flush_cache of one owner leaves the other as it is
	cache.FlushActivity(from)
	_, fromTotal, _, err = cache.GetActivity(t.Context(), from, false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Zero(t, fromTotal)
	_, txnTotal, _, err = cache.GetActivity(t.Context(), txnSender, false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, 2, txnTotal)
	revision, err := cache.GetActivityRevision(t.Context(), txnSender)
	require.NoError(t, err)
	require.Equal(t, txnRevision, revision)

	// idle pruning: only the owner not accessed since the cutoff goes
	_, err = cache.RegisterAndAwait(from, false, 0)
	require.NoError(t, err)
	later := start.Add(time.Hour)
	cache.now = func() time.Time { return later }
	_, err = cache.RegisterAndAwait(from, false, 0)
	require.NoError(t, err)
	pruned, err := cache.PruneIdle(later.Add(-time.Minute))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)
	owners, err = cache.GetActiveAddresses()
	require.NoError(t, err)
	require.Equal(t, []domain.ActivityOwner{from}, owners)
}

// drainActivityTriggers returns every owner currently buffered in triggers
func drainActivityTriggers(triggers <-chan domain.ActivityOwner) []domain.ActivityOwner {
	var out []domain.ActivityOwner
	for {
		select {
		case owner := <-triggers:
			out = append(out, owner)
		default:
			return out
		}
	}
}
