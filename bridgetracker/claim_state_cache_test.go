package bridgetracker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

var (
	testClaimKey       = ClaimStateKey{DestinationNetwork: 1, SourceNetwork: 0, DepositCount: 7}
	testClaimFrom      = common.HexToAddress("0x00000000000000000000000000000000000000aa")
	testClaimTxnSender = common.HexToAddress("0x00000000000000000000000000000000000000bb")
)

// countingFetcher is a ClaimStateFetcher answering claimed/err (settable between calls) and
// counting its calls
type countingFetcher struct {
	mu      sync.Mutex
	claimed bool
	err     error
	calls   atomic.Int32
}

func (f *countingFetcher) set(claimed bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimed, f.err = claimed, err
}

func (f *countingFetcher) fetch(_ context.Context, _ ClaimStateKey) (bool, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claimed, f.err
}

// newTestClaimStateCache returns a cache over f with a 10 s TTL and a settable clock
func newTestClaimStateCache(fetch ClaimStateFetcher) (*ClaimStateCache, *time.Time) {
	cache := NewClaimStateCache(10*time.Second, fetch)
	clock := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return clock }
	return cache, &clock
}

// blockingCall is one call of a blockingFetcher, answered by the test through reply
type blockingCall struct {
	reply chan claimStateReply
}

type claimStateReply struct {
	claimed bool
	err     error
}

// blockingFetcher hands each call to the test (calls) and blocks it until the test replies
type blockingFetcher struct {
	calls chan blockingCall
}

func newBlockingFetcher() *blockingFetcher {
	return &blockingFetcher{calls: make(chan blockingCall, 16)}
}

func (f *blockingFetcher) fetch(ctx context.Context, _ ClaimStateKey) (bool, error) {
	call := blockingCall{reply: make(chan claimStateReply, 1)}
	f.calls <- call
	select {
	case r := <-call.reply:
		return r.claimed, r.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (f *blockingFetcher) next(t *testing.T) blockingCall {
	t.Helper()
	select {
	case call := <-f.calls:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("no isClaimed() call was made")
		return blockingCall{}
	}
}

func (f *blockingFetcher) requireNoCall(t *testing.T) {
	t.Helper()
	select {
	case <-f.calls:
		t.Fatal("unexpected isClaimed() call")
	case <-time.After(50 * time.Millisecond):
	}
}

func requireNoChange(t *testing.T, changes <-chan ClaimStateChange) {
	t.Helper()
	select {
	case change := <-changes:
		t.Fatalf("unexpected change %+v", change)
	default:
	}
}

func requireChange(t *testing.T, changes <-chan ClaimStateChange) ClaimStateChange {
	t.Helper()
	select {
	case change := <-changes:
		return change
	case <-time.After(5 * time.Second):
		t.Fatal("no change notified")
		return ClaimStateChange{}
	}
}

func TestClaimStateCacheTrackerHitWithinTTL(t *testing.T) {
	f := &countingFetcher{claimed: true}
	cache, clock := newTestClaimStateCache(f.fetch)

	for range 3 {
		claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
		require.NoError(t, err)
		require.True(t, claimed)
		*clock = clock.Add(3 * time.Second)
	}
	require.Equal(t, int32(1), f.calls.Load(), "one RPC for every read within the TTL")

	// another key is another entry
	_, err := cache.IsClaimed(t.Context(), ClaimStateKey{DestinationNetwork: 1, DepositCount: 8})
	require.NoError(t, err)
	require.Equal(t, int32(2), f.calls.Load())
}

func TestClaimStateCacheTrackerExpiry(t *testing.T) {
	f := &countingFetcher{claimed: false}
	cache, clock := newTestClaimStateCache(f.fetch)

	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.False(t, claimed)

	f.set(true, nil)
	*clock = clock.Add(10*time.Second - time.Nanosecond)
	claimed, err = cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.False(t, claimed, "still within the TTL: the cached value")
	require.Equal(t, int32(1), f.calls.Load())

	*clock = clock.Add(time.Nanosecond)
	claimed, err = cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.True(t, claimed, "expired: asked again")
	require.Equal(t, int32(2), f.calls.Load())
}

// TestClaimStateCacheTrackerSingleFlight runs many concurrent tracker reads of a stale key: they
// share one on-chain call (run with -race)
func TestClaimStateCacheTrackerSingleFlight(t *testing.T) {
	f := newBlockingFetcher()
	cache, _ := newTestClaimStateCache(f.fetch)

	const readers = 20
	var wg sync.WaitGroup
	results := make(chan bool, readers)
	wg.Add(readers)
	for range readers {
		go func() {
			defer wg.Done()
			claimed, err := cache.IsClaimed(context.Background(), testClaimKey)
			if err == nil {
				results <- claimed
			}
		}()
	}
	call := f.next(t)
	// let every reader reach the cache before answering
	require.Eventually(t, func() bool {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		entry := cache.entries[testClaimKey]
		return entry != nil && entry.inflight != nil
	}, 5*time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	call.reply <- claimStateReply{claimed: true}
	wg.Wait()
	close(results)

	f.requireNoCall(t)
	count := 0
	for claimed := range results {
		require.True(t, claimed)
		count++
	}
	require.Equal(t, readers, count)
}

// TestClaimStateCacheErrorNotCached pins that a failed call stores nothing: the error goes back to
// the caller, the next read asks again, and the last known value is kept (no change is notified
// when the next successful call returns it again)
func TestClaimStateCacheErrorNotCached(t *testing.T) {
	f := &countingFetcher{claimed: true}
	cache, clock := newTestClaimStateCache(f.fetch)
	changes := cache.Subscribe(ClaimStateOriginActivity)

	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.True(t, claimed)

	*clock = clock.Add(time.Minute)
	f.set(false, errors.New("destination RPC unreachable"))
	_, err = cache.IsClaimed(t.Context(), testClaimKey)
	require.Error(t, err)
	_, err = cache.CheckFresh(t.Context(), testClaimKey, testClaimFrom, common.Address{})
	require.Error(t, err)
	_, err = cache.IsClaimed(t.Context(), testClaimKey)
	require.Error(t, err, "the error was not cached: asked again")
	require.Equal(t, int32(4), f.calls.Load())

	f.set(true, nil)
	claimed, err = cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.True(t, claimed)
	requireNoChange(t, changes)
}

// TestClaimStateCacheActivityAlwaysFresh pins the activity read: an on-chain call every time, even
// with a fresh entry, and its result is what the tracker reads within the TTL
func TestClaimStateCacheActivityAlwaysFresh(t *testing.T) {
	f := &countingFetcher{claimed: false}
	cache, clock := newTestClaimStateCache(f.fetch)

	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.False(t, claimed)

	f.set(true, nil)
	*clock = clock.Add(time.Second)
	claimed, err = cache.CheckFresh(t.Context(), testClaimKey, testClaimFrom, common.Address{})
	require.NoError(t, err)
	require.True(t, claimed, "fresh entry, yet asked on-chain")
	claimed, err = cache.CheckFresh(t.Context(), testClaimKey, testClaimFrom, common.Address{})
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, int32(3), f.calls.Load(), "every activity read is an RPC")

	*clock = clock.Add(9 * time.Second)
	claimed, err = cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.True(t, claimed, "the tracker serves the activity's result")
	require.Equal(t, int32(3), f.calls.Load(), "within the TTL of the activity's call: no RPC")
}

// TestClaimStateCacheActivityNeverJoinsOlderCall pins that an activity read is not served by a
// tracker call already in progress (it started before the activity asked)
func TestClaimStateCacheActivityNeverJoinsOlderCall(t *testing.T) {
	f := newBlockingFetcher()
	cache, _ := newTestClaimStateCache(f.fetch)

	trackerDone := make(chan bool, 1)
	go func() {
		claimed, _ := cache.IsClaimed(context.Background(), testClaimKey)
		trackerDone <- claimed
	}()
	trackerCall := f.next(t)

	activityDone := make(chan bool, 1)
	go func() {
		claimed, _ := cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{})
		activityDone <- claimed
	}()
	activityCall := f.next(t) // its own call, not the tracker's

	activityCall.reply <- claimStateReply{claimed: true}
	require.True(t, <-activityDone)
	trackerCall.reply <- claimStateReply{claimed: false}
	require.True(t, <-trackerDone, "the older tracker call is discarded: it gets the newer stored value")

	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.True(t, claimed, "the older tracker result did not overwrite the newer activity one")
}

// TestClaimStateCacheOutOfOrderResults pins that results are written in the order their calls
// started: an older call finishing last never overwrites a newer result, nor notifies a change
func TestClaimStateCacheOutOfOrderResults(t *testing.T) {
	f := newBlockingFetcher()
	cache, _ := newTestClaimStateCache(f.fetch)
	trackerChanges := cache.Subscribe(ClaimStateOriginTracker)

	// a known state first: claimed
	go func() { _, _ = cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{}) }()
	f.next(t).reply <- claimStateReply{claimed: true}
	require.Eventually(t, func() bool {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return cache.entries[testClaimKey].known
	}, 5*time.Second, time.Millisecond)

	// an older call (the claim is still there when it reads) and a newer one (reorged out)
	olderDone := make(chan struct{})
	go func() {
		defer close(olderDone)
		_, _ = cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{})
	}()
	older := f.next(t)
	newerDone := make(chan struct{})
	go func() {
		defer close(newerDone)
		_, _ = cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{})
	}()
	newer := f.next(t)

	newer.reply <- claimStateReply{claimed: false}
	<-newerDone
	change := requireChange(t, trackerChanges)
	require.False(t, change.Claimed)

	older.reply <- claimStateReply{claimed: true}
	<-olderDone
	requireNoChange(t, trackerChanges)
	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.False(t, claimed, "the older result was discarded")
	f.requireNoCall(t)
}

// TestClaimStateCacheNotifiesBothTransitions pins the change notification: unclaimed -> claimed
// and claimed -> unclaimed, each sent only to the subscribers of the other origin, with the
// from_address and txn_sender the activity engine gave
func TestClaimStateCacheNotifiesBothTransitions(t *testing.T) {
	f := &countingFetcher{claimed: false}
	cache, clock := newTestClaimStateCache(f.fetch)
	trackerChanges := cache.Subscribe(ClaimStateOriginTracker)
	activityChanges := cache.Subscribe(ClaimStateOriginActivity)

	// a first observation is not a change
	_, err := cache.CheckFresh(t.Context(), testClaimKey, testClaimFrom, testClaimTxnSender)
	require.NoError(t, err)
	requireNoChange(t, trackerChanges)
	requireNoChange(t, activityChanges)

	// seen claimed by activity first: the tracker is told
	f.set(true, nil)
	_, err = cache.CheckFresh(t.Context(), testClaimKey, testClaimFrom, testClaimTxnSender)
	require.NoError(t, err)
	require.Equal(t, ClaimStateChange{
		Key: testClaimKey, Claimed: true, FromAddress: testClaimFrom, TxnSender: testClaimTxnSender,
		Origin: ClaimStateOriginActivity,
	}, requireChange(t, trackerChanges))
	requireNoChange(t, activityChanges)

	// the claim is reorged out and the tracker sees it first: activity is told, with the sender
	f.set(false, nil)
	*clock = clock.Add(time.Minute)
	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.False(t, claimed)
	require.Equal(t, ClaimStateChange{
		Key: testClaimKey, Claimed: false, FromAddress: testClaimFrom, TxnSender: testClaimTxnSender,
		Origin: ClaimStateOriginTracker,
	}, requireChange(t, activityChanges))
	requireNoChange(t, trackerChanges)

	// no change, no notification
	_, err = cache.CheckFresh(t.Context(), testClaimKey, testClaimFrom, testClaimTxnSender)
	require.NoError(t, err)
	requireNoChange(t, trackerChanges)
}

// TestClaimStateCacheSubscriberNeverBlocks pins that a subscriber not reading its channel never
// blocks a call: changes beyond the buffer are dropped
func TestClaimStateCacheSubscriberNeverBlocks(t *testing.T) {
	f := &countingFetcher{}
	cache, _ := newTestClaimStateCache(f.fetch)
	_ = cache.Subscribe(ClaimStateOriginTracker)

	for i := range 2*claimStateChangesBuffer + 2 {
		f.set(i%2 == 0, nil)
		_, err := cache.CheckFresh(t.Context(), testClaimKey, testClaimFrom, common.Address{})
		require.NoError(t, err)
	}
}

// TestClaimStateCacheEvictsIdleEntries pins that an entry nobody used for claimStateEvictAfter is
// forgotten (memory bound), and simply asked on-chain again the next time
func TestClaimStateCacheEvictsIdleEntries(t *testing.T) {
	f := &countingFetcher{claimed: true}
	cache, clock := newTestClaimStateCache(f.fetch)

	_, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	*clock = clock.Add(claimStateEvictAfter)
	other := ClaimStateKey{DestinationNetwork: 2}
	_, err = cache.IsClaimed(t.Context(), other)
	require.NoError(t, err)

	cache.mu.Lock()
	_, kept := cache.entries[testClaimKey]
	cache.mu.Unlock()
	require.False(t, kept)
}

func TestNewClaimStateCacheDefaultTTL(t *testing.T) {
	require.Equal(t, DefaultEnginePollInterval, NewClaimStateCache(0, nil).ttl)
	require.Equal(t, 10*time.Second, DefaultClaimStateTTL)
}

// TestClaimStateCacheStaleResultNotReturned pins that a call whose answer is discarded (a newer call
// already stored its own) gives its callers the newer stored value, not its stale answer — here
// when the newer value equals the previous one, so no change notification could mask the race
func TestClaimStateCacheStaleResultNotReturned(t *testing.T) {
	f := newBlockingFetcher()
	cache, clock := newTestClaimStateCache(f.fetch)
	activityChanges := cache.Subscribe(ClaimStateOriginActivity)
	trackerChanges := cache.Subscribe(ClaimStateOriginTracker)

	// known: claimed
	go func() { _, _ = cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{}) }()
	f.next(t).reply <- claimStateReply{claimed: true}
	require.Eventually(t, func() bool {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return cache.entries[testClaimKey].known
	}, 5*time.Second, time.Millisecond)

	// an expired tracker read A starts, then a newer activity read B
	*clock = clock.Add(time.Minute)
	trackerDone := make(chan bool, 1)
	go func() {
		claimed, err := cache.IsClaimed(context.Background(), testClaimKey)
		if err == nil {
			trackerDone <- claimed
		}
	}()
	older := f.next(t)
	activityDone := make(chan bool, 1)
	go func() {
		claimed, _ := cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{})
		activityDone <- claimed
	}()
	newer := f.next(t)

	// B: still claimed (no change); A: a stale false (claim briefly reorged out and re-included)
	newer.reply <- claimStateReply{claimed: true}
	require.True(t, <-activityDone)
	older.reply <- claimStateReply{claimed: false}
	require.True(t, <-trackerDone, "A's stale answer is discarded: its caller gets B's newer value")

	requireNoChange(t, trackerChanges)
	requireNoChange(t, activityChanges)
	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.True(t, claimed)
	f.requireNoCall(t)
}

// TestClaimStateCacheInvalidateBridge pins that InvalidateBridge (flush_cache) makes the next
// tracker read ask on-chain again, within the TTL, and still notifies a change
func TestClaimStateCacheInvalidateBridge(t *testing.T) {
	f := &countingFetcher{claimed: false}
	cache, _ := newTestClaimStateCache(f.fetch)
	activityChanges := cache.Subscribe(ClaimStateOriginActivity)
	bridge := &BridgeInfo{NetworkID: testClaimKey.SourceNetwork, DestinationNetwork: testClaimKey.DestinationNetwork,
		DepositCount: testClaimKey.DepositCount}

	_, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	_, err = cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.Equal(t, int32(1), f.calls.Load())

	f.set(true, nil)
	cache.InvalidateBridge(bridge)
	cache.InvalidateBridge(nil) // no-op
	claimed, err := cache.IsClaimed(t.Context(), testClaimKey)
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, int32(2), f.calls.Load(), "invalidated: asked on-chain within the TTL")
	require.True(t, requireChange(t, activityChanges).Claimed)
}

// TestClaimStateCacheInitiatorContextDoesNotCancelJoiners pins that the shared call does not run
// under the context of the caller that started it: that caller's context ending stops only its
// own wait, and a caller that joined the call still gets the result
func TestClaimStateCacheInitiatorContextDoesNotCancelJoiners(t *testing.T) {
	f := newBlockingFetcher()
	cache, _ := newTestClaimStateCache(f.fetch)

	initiatorCtx, cancelInitiator := context.WithCancel(context.Background())
	initiatorErr := make(chan error, 1)
	go func() {
		_, err := cache.IsClaimed(initiatorCtx, testClaimKey)
		initiatorErr <- err
	}()
	call := f.next(t)

	joinerDone := make(chan claimStateReply, 1)
	go func() {
		claimed, err := cache.IsClaimed(context.Background(), testClaimKey)
		joinerDone <- claimStateReply{claimed: claimed, err: err}
	}()
	f.requireNoCall(t) // joined the initiator's call

	cancelInitiator()
	require.ErrorIs(t, <-initiatorErr, context.Canceled, "the initiator stops waiting on its own context")
	call.reply <- claimStateReply{claimed: true}
	joined := <-joinerDone
	require.NoError(t, joined.err, "the initiator's cancellation never reaches a joined caller")
	require.True(t, joined.claimed)

	// a joined caller whose own context ends gets its own error, the others are unaffected
	f2 := newBlockingFetcher()
	cache2, _ := newTestClaimStateCache(f2.fetch)
	first := make(chan claimStateReply, 1)
	go func() {
		claimed, err := cache2.IsClaimed(context.Background(), testClaimKey)
		first <- claimStateReply{claimed: claimed, err: err}
	}()
	call2 := f2.next(t)
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	_, err := cache2.IsClaimed(shortCtx, testClaimKey)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	call2.reply <- claimStateReply{claimed: true}
	got := <-first
	require.NoError(t, got.err)
	require.True(t, got.claimed)
}

// TestClaimStateCacheFetchHasItsOwnTimeout pins that a hanging on-chain call is bounded by the
// cache's own fetch timeout, not by whoever started it
func TestClaimStateCacheFetchHasItsOwnTimeout(t *testing.T) {
	f := newBlockingFetcher()
	cache, _ := newTestClaimStateCache(f.fetch)
	cache.fetchTimeout = 20 * time.Millisecond

	_, err := cache.IsClaimed(context.Background(), testClaimKey)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	f.next(t) // the call was made and never answered
}

// TestClaimStateCacheInvalidateBlocksEarlierCalls pins that a call started before
// InvalidateBridge and finishing after it cannot repopulate the entry: the next tracker read
// still goes on-chain
func TestClaimStateCacheInvalidateBlocksEarlierCalls(t *testing.T) {
	f := newBlockingFetcher()
	cache, clock := newTestClaimStateCache(f.fetch)
	bridge := &BridgeInfo{NetworkID: testClaimKey.SourceNetwork, DestinationNetwork: testClaimKey.DestinationNetwork,
		DepositCount: testClaimKey.DepositCount}

	// known: unclaimed
	go func() { _, _ = cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{}) }()
	f.next(t).reply <- claimStateReply{claimed: false}
	require.Eventually(t, func() bool {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return cache.entries[testClaimKey].known
	}, 5*time.Second, time.Millisecond)

	// a call starts before the flush and finishes after it
	*clock = clock.Add(time.Minute)
	preFlushDone := make(chan struct{})
	go func() {
		defer close(preFlushDone)
		_, _ = cache.IsClaimed(context.Background(), testClaimKey)
	}()
	preFlush := f.next(t)
	cache.InvalidateBridge(bridge)
	preFlush.reply <- claimStateReply{claimed: false}
	<-preFlushDone

	readDone := make(chan bool, 1)
	go func() {
		claimed, _ := cache.IsClaimed(context.Background(), testClaimKey)
		readDone <- claimed
	}()
	f.next(t).reply <- claimStateReply{claimed: true} // a new on-chain call, not the pre-flush answer
	require.True(t, <-readDone)
}

// TestClaimStateCacheInvalidateKeepsEarlierCallersAnswer pins that an invalidation is not itself a
// newer observation: a call started before it and finishing after it, with nothing newer stored,
// still gives its own answer to its callers (here false, while the invalidated entry kept true),
// without writing it; the next tracker read still goes on-chain
func TestClaimStateCacheInvalidateKeepsEarlierCallersAnswer(t *testing.T) {
	f := newBlockingFetcher()
	cache, clock := newTestClaimStateCache(f.fetch)
	bridge := &BridgeInfo{NetworkID: testClaimKey.SourceNetwork, DestinationNetwork: testClaimKey.DestinationNetwork,
		DepositCount: testClaimKey.DepositCount}

	// known: claimed
	go func() { _, _ = cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{}) }()
	f.next(t).reply <- claimStateReply{claimed: true}
	require.Eventually(t, func() bool {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return cache.entries[testClaimKey].known
	}, 5*time.Second, time.Millisecond)

	// an activity call A starts, the bridge is invalidated, A's RPC answers false (a reorg)
	*clock = clock.Add(time.Minute)
	activityDone := make(chan bool, 1)
	go func() {
		claimed, _ := cache.CheckFresh(context.Background(), testClaimKey, testClaimFrom, common.Address{})
		activityDone <- claimed
	}()
	a := f.next(t)
	cache.InvalidateBridge(bridge)
	a.reply <- claimStateReply{claimed: false}
	require.False(t, <-activityDone, "A gets its own answer, not the value the invalidation kept")

	// not written: the next tracker read goes on-chain
	readDone := make(chan bool, 1)
	go func() {
		claimed, _ := cache.IsClaimed(context.Background(), testClaimKey)
		readDone <- claimed
	}()
	f.next(t).reply <- claimStateReply{claimed: false}
	require.False(t, <-readDone)
}
