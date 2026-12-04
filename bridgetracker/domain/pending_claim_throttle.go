package domain

import (
	"sync"
	"time"
)

const (
	// DefaultPendingClaimCheckAfter is how long a step must have been the current one, still
	// pending (see ErrStepPending), before ResolveSteps asks the destination network whether the
	// bridge is already claimed (agglayer/aggkit#2020): a step that completes within its usual
	// time never costs the extra isClaimed() call
	DefaultPendingClaimCheckAfter = time.Minute
	// DefaultPendingClaimCheckInterval is the minimum time between two such checks for the same
	// bridge. ResolveSteps runs on every engine tick for every tracked bridge and each check is
	// one RPC to the destination network, so this, not the tick period, is what bounds the cost:
	// at most one isClaimed() call per bridge per interval while one of its steps is pending
	DefaultPendingClaimCheckInterval = time.Minute
)

// PendingClaimThrottle decides when ResolveSteps may ask the destination network whether a
// bridge whose current step is merely pending (not failing) is already claimed, see
// ResolveSteps' own doc. It allows the check only once the step has been pending for at least
// after, and then at most once every interval per bridge. The time of the last check of each
// bridge is kept in memory only: after a restart the first check of a bridge is simply allowed
// again as soon as its step has been pending for after.
//
// Safe for concurrent use: the engine resolves several bridges at once
type PendingClaimThrottle struct {
	after    time.Duration
	interval time.Duration

	mu        sync.Mutex
	lastCheck map[TrackingID]time.Time
	lastSweep time.Time
}

// NewPendingClaimThrottle returns a PendingClaimThrottle allowing a check once a step has been
// pending for after, at most once every interval per bridge. A value <= 0 takes its default
// (DefaultPendingClaimCheckAfter / DefaultPendingClaimCheckInterval)
func NewPendingClaimThrottle(after, interval time.Duration) *PendingClaimThrottle {
	if after <= 0 {
		after = DefaultPendingClaimCheckAfter
	}
	if interval <= 0 {
		interval = DefaultPendingClaimCheckInterval
	}
	return &PendingClaimThrottle{after: after, interval: interval, lastCheck: make(map[TrackingID]time.Time)}
}

// Allow reports whether the bridge id, whose current step has been pending since pendingSince
// (the step's StartDate), may be checked now, and if so records now as its last check: the
// caller is expected to make the check right away, whatever its outcome (a failed check counts
// too, so a destination that does not answer is not asked again on every tick). It is false for
// a nil throttle (the check is disabled) and for a nil pendingSince (the step was never opened,
// so how long it has been pending is unknown)
func (t *PendingClaimThrottle) Allow(id TrackingID, pendingSince *time.Time, now time.Time) bool {
	if t == nil || pendingSince == nil || now.Sub(*pendingSince) < t.after {
		return false
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if last, ok := t.lastCheck[id]; ok && now.Sub(last) < t.interval {
		return false
	}
	t.sweep(now)
	t.lastCheck[id] = now
	return true
}

// sweep forgets, at most once every interval, the bridges last checked at least interval ago:
// such an entry no longer holds any check back, so dropping it changes nothing, and it keeps
// the map from growing with bridges that were claimed, finished or forgotten since. Called with
// mu held
func (t *PendingClaimThrottle) sweep(now time.Time) {
	if now.Sub(t.lastSweep) < t.interval {
		return
	}
	t.lastSweep = now
	for id, last := range t.lastCheck {
		if now.Sub(last) >= t.interval {
			delete(t.lastCheck, id)
		}
	}
}
