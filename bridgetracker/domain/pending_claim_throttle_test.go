package domain

import (
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

func TestPendingClaimThrottleAllow(t *testing.T) {
	t.Parallel()

	const (
		after    = 2 * time.Minute
		interval = 5 * time.Minute
	)
	start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	id := TrackingID{NetworkID: 0, TxHash: common.Hash{1}}
	other := TrackingID{NetworkID: 0, TxHash: common.Hash{2}}

	throttle := NewPendingClaimThrottle(after, interval)

	require.False(t, throttle.Allow(id, nil, start.Add(time.Hour)), "a step never opened: pending for an unknown time")
	require.False(t, throttle.Allow(id, &start, start), "just opened")
	require.False(t, throttle.Allow(id, &start, start.Add(after-time.Second)), "not pending for long enough yet")

	first := start.Add(after)
	require.True(t, throttle.Allow(id, &start, first), "pending for `after`: first check")
	require.False(t, throttle.Allow(id, &start, first), "already checked this tick")
	require.False(t, throttle.Allow(id, &start, first.Add(interval-time.Second)), "within the interval")
	require.True(t, throttle.Allow(other, &start, first.Add(time.Second)), "the interval is per bridge")

	second := first.Add(interval)
	require.True(t, throttle.Allow(id, &start, second), "one interval later")
	require.False(t, throttle.Allow(id, &start, second.Add(time.Second)))

	// a step reopened later (e.g. by a reorg) has to wait `after` again, whatever the last check
	reopened := second.Add(time.Hour)
	require.False(t, throttle.Allow(id, &reopened, reopened.Add(after-time.Second)))
	require.True(t, throttle.Allow(id, &reopened, reopened.Add(after)))
}

func TestPendingClaimThrottleNilNeverAllows(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	var throttle *PendingClaimThrottle
	require.False(t, throttle.Allow(TrackingID{}, &start, start.Add(24*time.Hour)))
}

func TestNewPendingClaimThrottleDefaults(t *testing.T) {
	t.Parallel()

	throttle := NewPendingClaimThrottle(0, -time.Second)
	require.Equal(t, DefaultPendingClaimCheckAfter, throttle.after)
	require.Equal(t, DefaultPendingClaimCheckInterval, throttle.interval)
}

// TestPendingClaimThrottleForgetsOldChecks pins that the last-check map does not grow with every
// bridge ever checked: an entry older than the interval no longer holds any check back and is
// dropped by the next allowed check
func TestPendingClaimThrottleForgetsOldChecks(t *testing.T) {
	t.Parallel()

	const interval = time.Minute
	start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	throttle := NewPendingClaimThrottle(time.Second, interval)

	now := start.Add(time.Minute)
	for i := range 10 {
		require.True(t, throttle.Allow(TrackingID{NetworkID: uint32(i)}, &start, now))
	}
	require.Len(t, throttle.lastCheck, 10)

	recent := TrackingID{NetworkID: 100}
	require.True(t, throttle.Allow(recent, &start, now.Add(interval-time.Second)))
	require.Len(t, throttle.lastCheck, 11, "nothing is older than the interval yet")

	latest := TrackingID{NetworkID: 101}
	require.True(t, throttle.Allow(latest, &start, now.Add(interval)))
	require.Len(t, throttle.lastCheck, 2, "the 10 checks one interval old are forgotten")
	require.Contains(t, throttle.lastCheck, recent)
	require.Contains(t, throttle.lastCheck, latest)
}
