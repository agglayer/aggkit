package db

import (
	"context"
	"errors"
	"os"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// fakeBlockHashVerifier is a BlockHashVerifier stub for tests: canonical maps a block number to
// the hash CanonicalBlockHash reports for it, or err if set, forces every call to fail instead
type fakeBlockHashVerifier struct {
	canonical map[uint64]common.Hash
	err       error
}

// CanonicalBlockHash implements BlockHashVerifier
func (v *fakeBlockHashVerifier) CanonicalBlockHash(
	_ context.Context, _ uint32, blockNumber uint64,
) (common.Hash, error) {
	if v.err != nil {
		return common.Hash{}, v.err
	}
	return v.canonical[blockNumber], nil
}

const testTxHash = "0x1234567890123456789012345678901234567890123456789012345678901234"

var testHash = common.HexToHash(testTxHash)

// testBridgeInfo returns a BridgeInfo snapshot for tests (BridgeType derives to L2ToL1 since
// DestinationNetwork is the zero value, Mainnet)
func testBridgeInfo() *domain.BridgeInfo {
	return &domain.BridgeInfo{
		NetworkID: 1,
		LeafType:  types.BridgeLeafTypeAsset,
	}
}

// testAllSteps returns the expected-path snapshot matching testBridgeInfo, claimed or in progress
func testAllSteps(claimed bool) []domain.BridgeStepPath {
	step := types.StepPendingInclusion
	stepStatus := types.StepStatusInProgress
	if claimed {
		// a final claim: the only state a tracking is Finished (terminal) in, see
		// domain.TrackingData.IsFinal
		return []domain.BridgeStepPath{{Step: types.StepClaimed, Status: types.StepStatusDone, BlockFinalized: true}}
	}
	return []domain.BridgeStepPath{{Step: step, Status: stepStatus}}
}

// testErrorStep returns the ErrorStep snapshot for tests exercising a bridge the tracker gave
// up resolving (e.g. tx not found / not a bridge transaction)
func testErrorStep() *types.ErrorStep {
	return &types.ErrorStep{
		ErrorType:   types.StepErrorExhausted,
		RetryCount:  3,
		Description: []string{"bridge tx not found"},
	}
}

// publishStatus mirrors bridgetracker.BridgeTracker.Publish/publishStatus: it upserts info/
// allSteps through the store's fine-grained update methods, steps first (silent) then the tx
// last (which notifies), so subscribers see exactly one consistent, fully-merged snapshot
func publishStatus(
	store domain.SupervisedStore, id domain.TrackingID, info *domain.BridgeInfo, allSteps []domain.BridgeStepPath,
) error {
	tracking, err := store.Get(id, false)
	if err != nil {
		return err
	}
	for i, step := range allSteps {
		if err := store.UpdateTrackingStep(id, uint(i), step); err != nil {
			return err
		}
	}
	tx := tracking.BridgeTx()
	tx.Info = info
	return store.UpdateTrackingBridgeTx(id, tx)
}

// publishError mirrors bridgetracker.BridgeTracker.PublishError/publishError: it marks the
// bridge as terminally failed to resolve at all through the store
func publishError(store domain.SupervisedStore, id domain.TrackingID, errStep *types.ErrorStep) error {
	tracking, err := store.Get(id, false)
	if err != nil {
		return err
	}
	tx := tracking.BridgeTx()
	tx.Error = errStep
	return store.UpdateTrackingBridgeTx(id, tx)
}

// newTestSQLiteRegistry returns a sqliteRegistry backed by a fresh temp-dir DB file
func newTestSQLiteRegistry(t *testing.T) *sqliteRegistry {
	t.Helper()

	dbPath := path.Join(t.TempDir(), "bridgetracker_test.sqlite")
	registry, err := NewSQLiteRegistry(dbPath, 0, log.WithFields("module", "bridgetracker_test"), nil)
	require.NoError(t, err)
	r, ok := registry.(*sqliteRegistry)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	return r
}

// TestSQLiteRegistryGetSnapshot pins the basic lifecycle: a fresh id reads back as Registered, a
// published snapshot round-trips through the DB (by value, not by pointer identity — unlike the
// in-memory adapter, a SQLite-backed snapshot is always freshly decoded), and a terminal
// tx-level error on a never-resolved bridge reads back as Failed
func TestSQLiteRegistryGetSnapshot(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	tracking, err := r.Get(id, true)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusRegistered, tracking.TrackingStatus())
	require.Nil(t, tracking.Info())
	require.Nil(t, tracking.StepIndex())
	require.Nil(t, tracking.AllSteps())
	require.False(t, tracking.Failed())

	published := testBridgeInfo()
	publishedSteps := testAllSteps(false)
	require.NoError(t, publishStatus(r, id, published, publishedSteps))
	tracking, err = r.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusRunning, tracking.TrackingStatus())
	require.Equal(t, published, tracking.Info())
	require.Equal(t, 0, *tracking.StepIndex())
	require.Equal(t, publishedSteps, tracking.AllSteps())
	require.False(t, tracking.Failed())

	unresolved := domain.TrackingID{NetworkID: 1, TxHash: common.HexToHash("0x05")}
	_, err = r.Get(unresolved, true)
	require.NoError(t, err)
	terminal := testErrorStep()
	require.NoError(t, publishError(r, unresolved, terminal))
	tracking, err = r.Get(unresolved, false)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusError, tracking.TrackingStatus())
	require.Nil(t, tracking.Info())
	require.True(t, tracking.Failed())
	// unlike the in-memory adapter (which keeps the exact pointer passed to publishError), a
	// SQLite-backed snapshot always comes back freshly decoded from its JSON round-trip — which
	// is what populates ErrorTypeString in the first place (see ErrorStep.MarshalJSON)
	terminal.ErrorTypeString = terminal.ErrorType.String()
	require.Equal(t, terminal, tracking.Error())
}

// TestSQLiteRegistryGetNotFound pins that a never-registered id reports ErrTrackingNotFound
// when createIfNotExists is false, without creating it as a side effect
func TestSQLiteRegistryGetNotFound(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	_, err := r.Get(id, false)
	require.ErrorIs(t, err, domain.ErrTrackingNotFound)
	require.Equal(t, 0, r.GetNumTracker())
}

// TestSQLiteRegistryPersistsAcrossInstances pins the actual point of this adapter: a second
// sqliteRegistry opened over the same DB file sees exactly what the first one wrote, as if the
// process had restarted
func TestSQLiteRegistryPersistsAcrossInstances(t *testing.T) {
	dbPath := path.Join(t.TempDir(), "bridgetracker_test.sqlite")
	logger := log.WithFields("module", "bridgetracker_test")

	first, err := NewSQLiteRegistry(dbPath, 0, logger, nil)
	require.NoError(t, err)

	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err = first.Get(id, true)
	require.NoError(t, err)
	published := testBridgeInfo()
	steps := testAllSteps(true)
	require.NoError(t, publishStatus(first, id, published, steps))
	firstSQLite, ok := first.(*sqliteRegistry)
	require.True(t, ok)
	require.NoError(t, firstSQLite.Close())

	second, err := NewSQLiteRegistry(dbPath, 0, logger, nil)
	require.NoError(t, err)
	secondSQLite, ok := second.(*sqliteRegistry)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, secondSQLite.Close()) })

	tracking, err := second.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, published, tracking.Info())
	require.Equal(t, steps, tracking.AllSteps())
	require.Equal(t, types.TrackingStatusFinished, tracking.TrackingStatus())
	require.Equal(t, 1, second.GetNumTracker())
}

// TestSQLiteRegistryDiscardsReorgedRow pins the reorg check selectFreshRow adds on top of
// staleSchema: a persisted, already-resolved row whose origin block hash no longer matches what
// BlockHashVerifier reports for that block is discarded and re-registered fresh on reload,
// instead of being served forever as if the deposit were still on the canonical chain
func TestSQLiteRegistryDiscardsReorgedRow(t *testing.T) {
	dbPath := path.Join(t.TempDir(), "bridgetracker_test.sqlite")
	logger := log.WithFields("module", "bridgetracker_test")
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	first, err := NewSQLiteRegistry(dbPath, 0, logger, nil)
	require.NoError(t, err)
	published := testBridgeInfo()
	published.BlockNumber = 100
	published.BlockHash = common.HexToHash("0xaaaa")
	_, err = first.Get(id, true)
	require.NoError(t, err)
	require.NoError(t, publishStatus(first, id, published, testAllSteps(true)))
	firstSQLite, ok := first.(*sqliteRegistry)
	require.True(t, ok)
	require.NoError(t, firstSQLite.Close())

	// Reopen with a verifier reporting a different canonical hash at block 100: a reorg
	verifier := &fakeBlockHashVerifier{canonical: map[uint64]common.Hash{100: common.HexToHash("0xbbbb")}}
	second, err := NewSQLiteRegistry(dbPath, 0, logger, verifier)
	require.NoError(t, err)
	secondSQLite, ok := second.(*sqliteRegistry)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, secondSQLite.Close()) })

	tracking, err := second.Get(id, true)
	require.NoError(t, err)
	require.Nil(t, tracking.Info(), "a reorged-out row must be discarded and re-resolved from scratch")
	require.Equal(t, types.TrackingStatusRegistered, tracking.TrackingStatus())
}

// TestSQLiteRegistryTrustsRowOnVerifierError pins that a BlockHashVerifier error (e.g. the
// origin RPC briefly unreachable) is not itself evidence of a reorg: the persisted row is
// trusted as-is instead of discarding the whole cache over a transient hiccup
func TestSQLiteRegistryTrustsRowOnVerifierError(t *testing.T) {
	dbPath := path.Join(t.TempDir(), "bridgetracker_test.sqlite")
	logger := log.WithFields("module", "bridgetracker_test")
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	first, err := NewSQLiteRegistry(dbPath, 0, logger, nil)
	require.NoError(t, err)
	published := testBridgeInfo()
	published.BlockNumber = 100
	published.BlockHash = common.HexToHash("0xaaaa")
	_, err = first.Get(id, true)
	require.NoError(t, err)
	require.NoError(t, publishStatus(first, id, published, testAllSteps(true)))
	firstSQLite, ok := first.(*sqliteRegistry)
	require.True(t, ok)
	require.NoError(t, firstSQLite.Close())

	verifier := &fakeBlockHashVerifier{err: errors.New("rpc unavailable")}
	second, err := NewSQLiteRegistry(dbPath, 0, logger, verifier)
	require.NoError(t, err)
	secondSQLite, ok := second.(*sqliteRegistry)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, secondSQLite.Close()) })

	tracking, err := second.Get(id, false)
	require.NoError(t, err)
	require.NotNil(t, tracking.Info(), "a verifier error must not discard the persisted row")
	require.Equal(t, published.BlockHash, tracking.Info().BlockHash)
}

// TestSQLiteRegistrySchemaVersionMismatchIsAMiss pins that a row written under a different
// schema_version is treated exactly like a missing one: Get(id, false) reports
// ErrTrackingNotFound, and Get(id, true) resolves it as a fresh registration instead of
// attempting to decode the stale row
func TestSQLiteRegistrySchemaVersionMismatchIsAMiss(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	_, err := r.Get(id, true)
	require.NoError(t, err)
	require.NoError(t, publishStatus(r, id, testBridgeInfo(), testAllSteps(true)))

	_, err = r.db.Exec("UPDATE tracked_bridge SET schema_version = ? WHERE network_id = ? AND tx_hash = ?",
		trackedBridgeSchemaVersion+1, id.NetworkID, id.TxHash.Hex())
	require.NoError(t, err)

	_, err = r.Get(id, false)
	require.ErrorIs(t, err, domain.ErrTrackingNotFound)

	tracking, err := r.Get(id, true)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusRegistered, tracking.TrackingStatus(),
		"a stale row is discarded and re-registered from scratch, not decoded")
	require.Equal(t, 1, r.GetNumTracker(), "replacing a stale row must not double-count it")
}

// TestSQLiteRegistryUpdateTrackingBridgeTxAfterErrorRevives pins that a tx-level error on an
// already-resolved bridge (Info and AllSteps populated) is not terminal, and a later update
// fully applies
func TestSQLiteRegistryUpdateTrackingBridgeTxAfterErrorRevives(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)

	require.NoError(t, publishStatus(r, id, testBridgeInfo(), testAllSteps(false)))
	require.NoError(t, publishError(r, id, testErrorStep()))

	tracking, err := r.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusRunning, tracking.TrackingStatus())
	require.False(t, tracking.Failed())

	revived := testBridgeInfo()
	require.NoError(t, publishStatus(r, id, revived, testAllSteps(true)))

	tracking, err = r.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusFinished, tracking.TrackingStatus())
	require.Equal(t, revived, tracking.Info())
	require.False(t, tracking.Failed())
}

// TestSQLiteRegistryUpdateTrackingStepTerminallyFailedIsNoOp pins that UpdateTrackingStep is a
// no-op once the tx-level facts are a terminal give-up (Info nil, terminal error) — nothing may
// resurrect a bridge the tracker already gave up resolving
func TestSQLiteRegistryUpdateTrackingStepTerminallyFailedIsNoOp(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)
	require.NoError(t, publishError(r, id, testErrorStep()))

	require.NoError(t, r.UpdateTrackingStep(id, 0, domain.BridgeStepPath{Step: types.StepPendingInclusion}))

	tracking, err := r.Get(id, false)
	require.NoError(t, err)
	require.Nil(t, tracking.AllSteps(), "a terminally failed bridge's steps must stay untouched")
}

// TestSQLiteRegistryCapacity pins the maxEntries cap: a request that would exceed it is
// rejected outright, never evicting an existing entry to make room
func TestSQLiteRegistryCapacity(t *testing.T) {
	dbPath := path.Join(t.TempDir(), "bridgetracker_test.sqlite")
	registry, err := NewSQLiteRegistry(dbPath, 1, log.WithFields("module", "bridgetracker_test"), nil)
	require.NoError(t, err)
	r, ok := registry.(*sqliteRegistry)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, r.Close()) })

	_, err = r.Get(domain.TrackingID{NetworkID: 1, TxHash: testHash}, true)
	require.NoError(t, err)

	_, err = r.Get(domain.TrackingID{NetworkID: 1, TxHash: common.HexToHash("0x05")}, true)
	require.ErrorIs(t, err, domain.ErrRegistryFull)
	require.Equal(t, 1, r.GetNumTracker())
}

// TestSQLiteRegistryOverwritesStaleRowEvenAtCapacity pins that re-registering an id whose own
// row is stale (see rowIsStale) succeeds even when the registry is at capacity, as long as that
// id's stale row is the one being overwritten in place — the capacity gate must never reject an
// overwrite that cannot itself grow the table
func TestSQLiteRegistryOverwritesStaleRowEvenAtCapacity(t *testing.T) {
	dbPath := path.Join(t.TempDir(), "bridgetracker_test.sqlite")
	registry, err := NewSQLiteRegistry(dbPath, 1, log.WithFields("module", "bridgetracker_test"), nil)
	require.NoError(t, err)
	r, ok := registry.(*sqliteRegistry)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, r.Close()) })

	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err = r.Get(id, true)
	require.NoError(t, err)
	require.Equal(t, 1, r.GetNumTracker())

	_, err = r.db.Exec("UPDATE tracked_bridge SET schema_version = ? WHERE network_id = ? AND tx_hash = ?",
		trackedBridgeSchemaVersion+1, id.NetworkID, id.TxHash.Hex())
	require.NoError(t, err)

	tracking, err := r.Get(id, true)
	require.NoError(t, err, "the only row occupying capacity is id's own stale row, so overwriting it must not report ErrRegistryFull")
	require.Equal(t, types.TrackingStatusRegistered, tracking.TrackingStatus())
	require.Equal(t, 1, r.GetNumTracker(), "overwriting in place must not double-count the row")
}

// TestSQLiteRegistryPruneTerminalIsANoOp pins that PruneTerminal never deletes a persisted row:
// pruning/retention stays an in-memory-only concern for now (see sqliteRegistry.PruneTerminal)
func TestSQLiteRegistryPruneTerminalIsANoOp(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)
	require.NoError(t, publishStatus(r, id, testBridgeInfo(), testAllSteps(true)))

	pruned, err := r.PruneTerminal(r.now().Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, 0, pruned)
	require.Equal(t, 1, r.GetNumTracker(), "the terminal row must still be there")

	tracking, err := r.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusFinished, tracking.TrackingStatus())
}

// TestSQLiteRegistryPruneIdleIsANoOp pins that PruneIdle never deletes a persisted row either
// (same reasoning as PruneTerminal)
func TestSQLiteRegistryPruneIdleIsANoOp(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)

	pruned, err := r.PruneIdle(r.now().Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, 0, pruned)
	require.Equal(t, 1, r.GetNumTracker())

	_, err = r.Get(id, false)
	require.NoError(t, err, "the idle row must still be there")
}

// TestSQLiteRegistrySubscribeNotify pins that UpdateTrackingBridgeTx delivers the merged
// snapshot to an active subscriber, and that unsubscribing stops delivery
func TestSQLiteRegistrySubscribeNotify(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	ch, unsubscribe, err := r.Subscribe(id)
	require.NoError(t, err)

	require.NoError(t, publishStatus(r, id, testBridgeInfo(), testAllSteps(true)))

	select {
	case update := <-ch:
		require.Equal(t, types.TrackingStatusFinished, update.TrackingStatus())
	case <-time.After(time.Second):
		t.Fatal("expected a notification")
	}

	unsubscribe()
	require.NoError(t, publishStatus(r, id, testBridgeInfo(), testAllSteps(false)))
	select {
	case <-ch:
		t.Fatal("must not receive updates after unsubscribing")
	case <-time.After(50 * time.Millisecond):
	}
}

// TestSQLiteRegistryGetAndAwaitDeliversTriggeredUpdate pins that GetAndAwait on a fresh id
// receives the update the engine's trigger-driven resolution produces, without needing a
// regular poll tick — the whole point of Triggers()/signalTrigger
func TestSQLiteRegistryGetAndAwaitDeliversTriggeredUpdate(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case triggered := <-r.Triggers():
			require.Equal(t, id, triggered)
			require.NoError(t, publishStatus(r, triggered, testBridgeInfo(), testAllSteps(true)))
		case <-time.After(time.Second):
		}
	}()

	tracking, err := r.GetAndAwait(id, time.Second)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusFinished, tracking.TrackingStatus())
	<-done
}

// TestSQLiteRegistryGetNetworks mirrors the in-memory adapter's filtering behaviour
func TestSQLiteRegistryGetNetworks(t *testing.T) {
	r := newTestSQLiteRegistry(t)

	registered := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	finished := domain.TrackingID{NetworkID: 2, TxHash: common.HexToHash("0x05")}
	_, err := r.Get(registered, true)
	require.NoError(t, err)
	_, err = r.Get(finished, true)
	require.NoError(t, err)
	require.NoError(t, publishStatus(r, finished, testBridgeInfo(), testAllSteps(true)))

	networks, err := r.GetNetworks(nil)
	require.NoError(t, err)
	require.Equal(t, []uint32{1, 2}, networks)

	finishedStatus := types.TrackingStatusFinished
	networks, err = r.GetNetworks(&finishedStatus)
	require.NoError(t, err)
	require.Equal(t, []uint32{2}, networks)
}

// TestSQLiteRegistryGetTrackerActives pins that a terminal entry (Finished or Failed) is
// excluded, optionally filtered to one network
func TestSQLiteRegistryGetTrackerActives(t *testing.T) {
	r := newTestSQLiteRegistry(t)

	active := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	finished := domain.TrackingID{NetworkID: 2, TxHash: common.HexToHash("0x05")}
	_, err := r.Get(active, true)
	require.NoError(t, err)
	_, err = r.Get(finished, true)
	require.NoError(t, err)
	require.NoError(t, publishStatus(r, finished, testBridgeInfo(), testAllSteps(true)))

	actives, err := r.GetTrackerActives(nil)
	require.NoError(t, err)
	require.Len(t, actives, 1)
	require.Equal(t, active, actives[0].ID())

	networkTwo := uint32(2)
	actives, err = r.GetTrackerActives(&networkTwo)
	require.NoError(t, err)
	require.Empty(t, actives)
}

// TestSQLiteRegistryCorruptRowIsSkippedAndSelfHeals pins that a row whose data no longer
// decodes (e.g. corrupted by a partial write) is skipped — logged, not fatal to the whole call —
// by GetTrackerActives/GetNetworks instead of wedging every other row's result, and that Get
// self-heals it by discarding and re-registering fresh, exactly like a stale-schema row
func TestSQLiteRegistryCorruptRowIsSkippedAndSelfHeals(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)

	_, err = r.db.Exec("UPDATE tracked_bridge SET data = ? WHERE network_id = ? AND tx_hash = ?",
		[]byte("not json"), id.NetworkID, id.TxHash.Hex())
	require.NoError(t, err)

	actives, err := r.GetTrackerActives(nil)
	require.NoError(t, err, "an undecodable row must not fail the whole call")
	require.Empty(t, actives)

	registered := types.TrackingStatusRegistered
	networks, err := r.GetNetworks(&registered)
	require.NoError(t, err, "an undecodable row must not fail the whole call")
	require.Empty(t, networks)

	tracking, err := r.Get(id, true)
	require.NoError(t, err)
	require.Equal(t, types.TrackingStatusRegistered, tracking.TrackingStatus(),
		"a corrupt row is discarded and re-registered from scratch, not decoded")
	require.Equal(t, 1, r.GetNumTracker(), "self-healing must overwrite in place, not double-count")
}

// TestSQLiteRegistryUpdateTrackingBridgeTxDoesNotBumpLastAccess pins that an engine-driven write
// leaves last_access untouched: it is the idle-eviction anchor, stamped only by an actual read
// (Get/GetAndAwait/Subscribe), never by the tracking engine's own poll-tick writes — otherwise a
// bridge the engine keeps re-resolving every tick could never age out once PruneIdle is
// implemented on top of this column
func TestSQLiteRegistryUpdateTrackingBridgeTxDoesNotBumpLastAccess(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}

	fixedNow := time.Unix(1_000_000, 0)
	r.now = func() time.Time { return fixedNow }
	_, err := r.Get(id, true)
	require.NoError(t, err)

	row, err := r.selectRowIgnoringSchema(id)
	require.NoError(t, err)
	require.Equal(t, fixedNow.Unix(), row.LastAccess)

	later := fixedNow.Add(time.Hour)
	r.now = func() time.Time { return later }
	require.NoError(t, r.UpdateTrackingBridgeTx(id, domain.TrackingBridgeTx{Info: testBridgeInfo()}))

	row, err = r.selectRowIgnoringSchema(id)
	require.NoError(t, err)
	require.Equal(t, later.Unix(), row.UpdatedAt)
	require.Equal(t, fixedNow.Unix(), row.LastAccess, "an engine-driven write must not bump last_access")
}

// TestSQLiteRegistryUpdateMethodsPropagateRealDBErrors pins that UpdateTrackingBridgeTx and
// UpdateTrackingStep only translate a genuine "no such row" into domain.ErrTrackingNotFound: a
// real DB failure (here, the connection already being closed) must propagate as-is, not get
// laundered into the same not-found error a caller would otherwise read as "bridge not tracked"
func TestSQLiteRegistryUpdateMethodsPropagateRealDBErrors(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)

	require.NoError(t, r.db.Close())

	err = r.UpdateTrackingBridgeTx(id, domain.TrackingBridgeTx{})
	require.Error(t, err)
	require.NotErrorIs(t, err, domain.ErrTrackingNotFound)

	err = r.UpdateTrackingStep(id, 0, domain.BridgeStepPath{Step: types.StepPendingInclusion})
	require.Error(t, err)
	require.NotErrorIs(t, err, domain.ErrTrackingNotFound)
}

// TestSQLiteRegistryCacheStatsReportsNonZeroSize pins that CacheStats (see
// domain.CacheStatsProvider, used by the Prometheus sampler) returns the SQLite file's actual on-disk size
// rather than a hardcoded/zero value: writing a row must grow it
func TestSQLiteRegistryCacheStatsReportsNonZeroSize(t *testing.T) {
	r := newTestSQLiteRegistry(t)

	before, err := r.CacheStats()
	require.NoError(t, err)
	require.Positive(t, before.SizeBytes, "a freshly migrated SQLite file already has a non-zero page count")

	_, err = r.Get(domain.TrackingID{NetworkID: 1, TxHash: testHash}, true)
	require.NoError(t, err)

	after, err := r.CacheStats()
	require.NoError(t, err)
	require.GreaterOrEqual(t, after.SizeBytes, before.SizeBytes)
}

// TestSQLiteRegistryCacheStatsIncludesWALSidecar pins that CacheStats counts dbPath's "-wal"
// sidecar, not just the main file: NewSQLiteDB opens every connection in WAL mode (see
// db/sqlite.go), so a recent write can sit there, uncheckpointed, and PRAGMA page_count alone
// would silently under-report the cache's real on-disk footprint (agglayer/aggkit#1871 review)
func TestSQLiteRegistryCacheStatsIncludesWALSidecar(t *testing.T) {
	r := newTestSQLiteRegistry(t)

	withoutWAL, err := r.CacheStats()
	require.NoError(t, err)

	const walPayload = "pretend-wal-content-sized-to-be-clearly-non-zero"
	require.NoError(t, os.WriteFile(r.dbPath+"-wal", []byte(walPayload), 0o600))

	withWAL, err := r.CacheStats()
	require.NoError(t, err)
	require.Equal(t, withoutWAL.SizeBytes+int64(len(walPayload)), withWAL.SizeBytes)
}

// tornPersistSteps returns the before/after step snapshots of an L2->L2 bridge that crosses
// several steps in one engine tick: before, PendingInclusion is failing transiently (e.g. a
// rate-limited source) with every later step still pending; after, the tick got through and
// completed PendingInclusion..WaitingL1InfoLeafAvailable, opening WaitingClaim
func tornPersistSteps() (before, after []domain.BridgeStepPath) {
	path := domain.ExpectedPath(types.BridgeTypeL2ToL2)
	before = make([]domain.BridgeStepPath, len(path))
	for i, s := range path {
		before[i] = domain.BridgeStepPath{Step: s, Status: types.StepStatusPending}
	}
	before[0].Status = types.StepStatusDone
	before[1].Status = types.StepStatusError
	before[1].Error = &types.ErrorStep{
		ErrorType: types.StepErrorTransient, RetryCount: 30, Description: []string{"rate limited"},
	}

	after = append([]domain.BridgeStepPath(nil), before...)
	for i := 1; i <= 5; i++ {
		after[i].Status, after[i].Error = types.StepStatusDone, nil
	}
	after[6].Status = types.StepStatusInProgress // WaitingClaim
	return before, after
}

// TestSQLiteRegistryTornStepWritesNeverReadAsClaimed reproduces a reader (e.g. the activity
// refresh) loading a bridge's row between the per-step writes of one multi-step transition: a
// snapshot with steps done followed by steps still pending (nothing in progress) must never
// derive as claimed, and readyToClaim only once every step before WaitingClaim is done
func TestSQLiteRegistryTornStepWritesNeverReadAsClaimed(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 85, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)

	before, after := tornPersistSteps()
	for i, s := range before {
		require.NoError(t, r.UpdateTrackingStep(id, uint(i), s))
	}
	for i, s := range after {
		require.NoError(t, r.UpdateTrackingStep(id, uint(i), s))
		mid, err := r.Get(id, false)
		require.NoError(t, err)
		require.NotEqual(t, types.TrackerClaimStatusClaimed, mid.ClaimStatus(),
			"a partial write (after step %d) must not read as claimed", i)
		if i < 5 {
			// WaitingClaim may only read as current once WaitingL1InfoLeafAvailable (index 5) is done
			require.NotEqual(t, types.TrackerClaimStatusReadyToClaim, mid.ClaimStatus(),
				"WaitingClaim is not reachable yet after step %d", i)
		}
	}

	final, err := r.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, types.TrackerClaimStatusReadyToClaim, final.ClaimStatus())
}

// TestSQLiteRegistryUpdateTrackingIsAtomic pins that UpdateTracking writes a whole multi-step
// transition (and the tx) with one row update: a reader polling concurrently only ever sees the
// snapshot before or the one after, never a mix of the two
func TestSQLiteRegistryUpdateTrackingIsAtomic(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 85, TxHash: testHash}
	_, err := r.Get(id, true)
	require.NoError(t, err)

	before, after := tornPersistSteps()
	beforeTx := domain.TrackingBridgeTx{Info: testBridgeInfo()}
	require.NoError(t, r.UpdateTracking(id, beforeTx, before))

	statuses := func(steps []domain.BridgeStepPath) []types.StepStatus {
		out := make([]types.StepStatus, len(steps))
		for i, s := range steps {
			out[i] = s.Status
		}
		return out
	}
	beforeStatuses, afterStatuses := statuses(before), statuses(after)

	const rounds = 200
	done := make(chan struct{})
	var wg sync.WaitGroup
	var mixed []types.StepStatus
	var mixedClaim types.TrackerClaimStatus
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			snapshot, err := r.Get(id, false)
			if err != nil {
				continue
			}
			got := statuses(snapshot.AllSteps())
			if !equalStatuses(got, beforeStatuses) && !equalStatuses(got, afterStatuses) && mixed == nil {
				mixed, mixedClaim = got, snapshot.ClaimStatus()
			}
		}
	}()
	for i := 0; i < rounds; i++ {
		next, nextTx := after, domain.TrackingBridgeTx{Info: testBridgeInfo()}
		if i%2 == 1 {
			next = before
		}
		require.NoError(t, r.UpdateTracking(id, nextTx, next))
	}
	close(done)
	wg.Wait()
	require.Nil(t, mixed, "a reader saw a half-written snapshot (claim status %s)", mixedClaim)

	final, err := r.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, beforeStatuses, statuses(final.AllSteps()), "an even number of round trips ends on before")
}

// TestSQLiteRegistryUpdateTracking pins the rest of UpdateTracking's contract: tx and steps
// land together with one notification, steps beyond the written ones are kept, a terminally
// failed bridge's steps stay untouched, and an unknown id is not found
func TestSQLiteRegistryUpdateTracking(t *testing.T) {
	r := newTestSQLiteRegistry(t)
	id := domain.TrackingID{NetworkID: 1, TxHash: testHash}
	require.ErrorIs(t, r.UpdateTracking(id, domain.TrackingBridgeTx{}, nil), domain.ErrTrackingNotFound)

	_, err := r.Get(id, true)
	require.NoError(t, err)
	tail := domain.BridgeStepPath{Step: types.StepClaimed, Status: types.StepStatusPending}
	require.NoError(t, r.UpdateTrackingStep(id, 2, tail))

	ch, unsubscribe, err := r.Subscribe(id)
	require.NoError(t, err)
	defer unsubscribe()

	info := testBridgeInfo()
	steps := []domain.BridgeStepPath{
		{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusDone},
		{Step: types.StepWaitingClaim, Status: types.StepStatusInProgress},
	}
	require.NoError(t, r.UpdateTracking(id, domain.TrackingBridgeTx{Info: info}, steps))

	select {
	case update := <-ch:
		require.Equal(t, info, update.Info())
		require.Equal(t, types.TrackerClaimStatusReadyToClaim, update.ClaimStatus())
	case <-time.After(time.Second):
		t.Fatal("expected a notification")
	}
	select {
	case <-ch:
		t.Fatal("UpdateTracking must notify exactly once")
	case <-time.After(50 * time.Millisecond):
	}

	tracking, err := r.Get(id, false)
	require.NoError(t, err)
	require.Equal(t, append(append([]domain.BridgeStepPath(nil), steps...), tail), tracking.AllSteps())

	failedID := domain.TrackingID{NetworkID: 2, TxHash: testHash}
	_, err = r.Get(failedID, true)
	require.NoError(t, err)
	require.NoError(t, publishError(r, failedID, testErrorStep()))
	require.NoError(t, r.UpdateTracking(failedID, domain.TrackingBridgeTx{Error: testErrorStep()}, steps))
	failed, err := r.Get(failedID, false)
	require.NoError(t, err)
	require.Nil(t, failed.AllSteps(), "a terminally failed bridge's steps must stay untouched")
}

func equalStatuses(a, b []types.StepStatus) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
