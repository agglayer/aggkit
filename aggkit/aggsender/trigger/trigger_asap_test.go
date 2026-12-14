package trigger

import (
	"context"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/aggsender/config"
	"github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/stretchr/testify/require"
)

func TestASAPTrigger_DefaultDelay(t *testing.T) {
	require.Equal(t, 1*time.Second, defaultDelay, "defaultDelay should be 1 second")
}

func TestASAPTrigger_ForceTriggerEvent(t *testing.T) {
	logger := log.WithFields("aggsender-test", "ut")
	trigger, err := newASAPTrigger(logger, nil, nil)
	require.NoError(t, err, "Failed to create ASAP trigger")
	// Test when channel is nil
	trigger.ForceTriggerEvent() // Should log a warning, but no panic

	// Test with a valid channel
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := trigger.TriggerCh(ctx)

	go func() {
		trigger.ForceTriggerEvent()
	}()

	select {
	case event := <-ch:
		require.NotNil(t, event, "Expected a trigger event")
		asapEvent, ok := event.(*asapTriggerEvent)
		require.True(t, ok, "Expected event to be *asapTriggerEvent")
		require.Equal(t, uint(1), asapEvent.ID, "Expected event to have ID 1")
		require.Equal(t, "ForceTrigger", asapEvent.Source, "Expected source to be ForceTrigger")
	case <-time.After(2 * time.Second):
		t.Fatal("Expected a trigger event, but none received")
	}
}

func TestASAPTrigger_OnIdle(t *testing.T) {
	logger := log.WithFields("aggsender-test", "ut")
	trigger, err := newASAPTrigger(logger, nil, nil)
	require.NoError(t, err, "Failed to create ASAP trigger")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := trigger.TriggerCh(ctx)

	// Test sending a trigger
	trigger.OnIdle()

	select {
	case event := <-ch:
		require.NotNil(t, event, "Expected a trigger event")
		asapEvent, ok := event.(*asapTriggerEvent)
		require.True(t, ok, "Expected event to be *asapTriggerEvent")
		require.Equal(t, uint(1), asapEvent.ID, "Expected event to have ID 1")
		require.Equal(t, "Idle", asapEvent.Source, "Expected source to be Idle")
	case <-time.After(2 * time.Second):
		t.Fatal("Expected a trigger event, but none received")
	}

	// Test when trigger is already running
	trigger.OnIdle() // Should skip sending another trigger
}
func TestASAPTrigger_Status(t *testing.T) {
	logger := log.WithFields("aggsender-test", "ut")
	trigger, err := newASAPTrigger(logger, nil, nil)
	require.NoError(t, err, "Failed to create ASAP trigger")

	status := trigger.Status()
	require.Equal(t, "ASAP Runner: cfg: DelayBetweenCertificates: 1s, MinimumNewCertificateInterval: 1h0m0s, OnNewL2Bridge: false", status, "Unexpected status message")
}

func TestASAPTrigger_MinInterval(t *testing.T) {
	logger := log.WithFields("aggsender-test", "ut")
	cfg := config.NewTriggerASAPConfigDefault()
	cfg.MinimumNewCertificateInterval = types.Duration{
		Duration: 2 * time.Millisecond,
	}
	trigger, err := newASAPTrigger(logger, cfg, nil)
	require.NoError(t, err, "Failed to create ASAP trigger")
	ch := trigger.TriggerCh(t.Context())
	event := <-ch
	require.NotNil(t, event, "Expected a trigger event")
}
