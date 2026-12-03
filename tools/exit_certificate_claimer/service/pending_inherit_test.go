package claimer

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// pendingDepositCounts returns the deposit counts of the pending bridges the claimer serves.
func (c *followClaimer) pendingDepositCounts() []uint32 {
	pending := c.server.runs.current().claimer.pending
	counts := make([]uint32, 0, len(pending))
	for _, p := range pending {
		counts = append(counts, p.DepositCount)
	}
	return counts
}

// bridgesBody returns the body of /claimer/v2/bridges for followDest.
func (c *followClaimer) bridgesBody(t *testing.T) string {
	t.Helper()
	rec := doRequest(t, c.server, apiBasePathV2+"/bridges?address="+followDest.Hex())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

// A claimer started on a delta run (archived without step-pending-l2-bridges.json) serves the pending bridges
// a claimer started on the full run and followed up to it holds, a bridge a delta in between settles dropped.
func TestStartOnDeltaInheritsPendingBridges(t *testing.T) {
	t.Parallel()
	e := newFollowEnv(t)
	e.pending, e.writePending = 2, true
	e.archive(4) // pending bridges: deposit counts 0 and 1
	e.writePending = false
	e.archive(5)
	e.pending = 1 // the certificate of 6 covers deposit count 1
	e.archive(6)
	e.archive(7)

	followed := e.start(4, nil)
	require.Equal(t, 3, followed.follow.CheckPending(context.Background()))
	followed.requireServing(t, 7)

	started := e.start(7, nil)
	started.requireServing(t, 7)
	require.Equal(t, []uint32{0}, started.pendingDepositCounts())
	require.Equal(t, followed.pendingDepositCounts(), started.pendingDepositCounts())
	require.Equal(t, followed.bridgesBody(t), started.bridgesBody(t))
	from := started.health(t).Run.PendingBridgesFromHeight
	require.NotNil(t, from)
	require.Equal(t, uint64(4), *from)
	require.Equal(t, followed.health(t).Run.PendingBridgesFromHeight, from)

	// Started on the delta right after the full run: both pending bridges, as before the settling delta.
	next := e.start(5, nil)
	next.requireServing(t, 5)
	require.Equal(t, []uint32{0, 1}, next.pendingDepositCounts())

	// The walk back leaves nothing behind in the run data directory but the run served.
	entries, err := os.ReadDir(started.cfg.RunDataDir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "only the bucket directory of the run served")
}

// Every run in between is applied, not only the one served: a bridge a delta in between covers stays dropped
// even if the run served has an earlier first exit, exactly as follow mode does.
func TestStartOnDeltaAppliesEveryRunInBetween(t *testing.T) {
	t.Parallel()
	e := newFollowEnv(t)
	e.pending, e.writePending = 3, true
	e.archive(4) // pending bridges: deposit counts 0, 1 and 2
	e.writePending = false
	e.pending = 1
	e.archive(5) // covers 1 and 2
	e.pending = 2
	e.archive(6) // first exit at 2 again: does not bring 1 back

	followed := e.start(4, nil)
	require.Equal(t, 2, followed.follow.CheckPending(context.Background()))
	started := e.start(6, nil)
	require.Equal(t, []uint32{0}, followed.pendingDepositCounts())
	require.Equal(t, followed.pendingDepositCounts(), started.pendingDepositCounts())
}

// Without an earlier run with the file (the walk stops at the first height not archived) the claimer serves
// no pending bridges, as before.
func TestStartOnDeltaWithoutEarlierPendingBridges(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		archived []uint64
		start    uint64
	}{
		"no earlier run has the file":     {archived: []uint64{0, 1, 2}, start: 2},
		"a gap before the run with it":    {archived: []uint64{3, 5, 6}, start: 6},
		"nothing archived before the run": {archived: []uint64{4}, start: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newFollowEnv(t)
			e.pending = 1
			for i, h := range tc.archived {
				e.writePending = name == "a gap before the run with it" && i == 0
				e.archive(h)
			}
			c := e.start(tc.start, nil)
			require.Empty(t, c.pendingDepositCounts())
			require.Nil(t, c.health(t).Run.PendingBridgesFromHeight)
		})
	}
}
