package bridgetracker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit"
	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/api"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	testTxHash     = "0x1234567890123456789012345678901234567890123456789012345678901234"
	testConfigSHA1 = "2ef7bde608ce5404e97d5f042f95f89f1c232871"
)

func newTestTracker(t *testing.T) (*BridgeTracker, *gin.Engine) {
	t.Helper()
	return newTestTrackerWithDeveloperMode(t, false)
}

// newTestTrackerWithDeveloperMode is like newTestTracker, with Config.DeveloperMode set as given
// (it enables the flush_cache query parameter)
func newTestTrackerWithDeveloperMode(t *testing.T, developerMode bool) (*BridgeTracker, *gin.Engine) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:        log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1:    testConfigSHA1,
		DeveloperMode: developerMode,
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)
	return tracker, router
}

func performRequest(t *testing.T, router *gin.Engine, method, path string) *httptest.ResponseRecorder {
	t.Helper()

	req, err := http.NewRequest(method, path, nil)
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder
}

// primeActivity registers addr and runs one refresh directly against the tracker's activity
// subsystem, standing in for what ActivityEngine would otherwise do in the background (these
// handler tests never start one — see runTracker/NewActivityEngine, which only production
// wiring constructs). GET /activity/from/{addr} itself only ever registers and reads the cache
// (see activityCommand.Execute); a test that wants a populated response must prime it first,
// exactly like a real first request does once the engine's own background refresh catches up.
func primeActivity(t *testing.T, tracker *BridgeTracker, addr common.Address) {
	t.Helper()

	activity := tracker.Activity()
	require.NotNil(t, activity, "test must configure ActivityScanner/ActivityClaims")
	_, err := activity.RegisterAndAwait(domain.FromOwner(addr), false, 0)
	require.NoError(t, err)
	require.NoError(t, activity.RefreshAddress(t.Context(), domain.FromOwner(addr)))
}

// testBridgeInfo returns a BridgeInfo snapshot for tests (BridgeType derives to L2ToL1 since
// DestinationNetwork is the zero value, Mainnet). The matching TrackingStatus (Running or
// Finished), step index (always 0: the single entry testAllSteps returns) and steps
// (testAllSteps) are the caller's responsibility to pass alongside it to Publish
func testBridgeInfo() *BridgeInfo {
	return &BridgeInfo{
		NetworkID: 1,
		LeafType:  types.BridgeLeafTypeAsset,
	}
}

// testAllSteps returns the expected-path snapshot matching testBridgeInfo, claimed or in progress
func testAllSteps(claimed bool) []BridgeStepPath {
	step := types.StepPendingInclusion
	stepStatus := types.StepStatusInProgress
	if claimed {
		// a final claim: the only state a tracking is Finished (terminal) in, see
		// domain.TrackingData.IsFinal
		return []BridgeStepPath{{Step: types.StepClaimed, Status: types.StepStatusDone, BlockFinalized: true}}
	}
	return []BridgeStepPath{{Step: step, Status: stepStatus}}
}

// testAllStepsWithError returns an expected-path snapshot with its in-progress step still
// retrying a transient error, for tests exercising a step-level error the tracker keeps
// retrying (as opposed to a terminal resolution failure — see testAllStepsWithPermanentError)
func testAllStepsWithError() []BridgeStepPath {
	return []BridgeStepPath{{
		Step: types.StepPendingInclusion, Status: types.StepStatusError,
		Error: &types.ErrorStep{
			ErrorType:   types.StepErrorTransient,
			RetryCount:  1,
			Description: []string{"source temporarily unavailable"},
		},
	}}
}

// testAllStepsWithPermanentError returns an expected-path snapshot with its in-progress step
// failed for a reason retrying cannot fix, for tests exercising a step-level terminal failure
// (as opposed to testAllStepsWithError's still-retryable transient one)
func testAllStepsWithPermanentError() []BridgeStepPath {
	return []BridgeStepPath{{
		Step: types.StepPendingInclusion, Status: types.StepStatusError,
		Error: &types.ErrorStep{
			ErrorType:   types.StepErrorPermanent,
			Description: []string{"unrecoverable step failure"},
		},
	}}
}

// testErrorStep returns the ErrorStep snapshot for tests exercising a bridge the tracker
// gave up resolving (e.g. tx not found / not a bridge transaction)
func testErrorStep() *types.ErrorStep {
	return &types.ErrorStep{
		ErrorType:   types.StepErrorExhausted,
		RetryCount:  3,
		Description: []string{"bridge tx not found"},
	}
}

func TestGetTxStatusHandlerInvalidTxHash(t *testing.T) {
	_, router := newTestTracker(t)

	invalidHashes := []string{
		"foo",
		"0x1234",                        // too short
		"0x" + strings.Repeat("z", 64),  // right length, not hex
		"00" + strings.Repeat("12", 32), // 66 chars but no 0x prefix
	}
	for _, hash := range invalidHashes {
		resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/network/1/tx/"+hash)
		require.Equal(t, http.StatusBadRequest, resp.Code, "hash: %q", hash)

		var errData types.ErrorData
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &errData))
		require.Equal(t, http.StatusBadRequest, errData.Code)
		require.Contains(t, errData.Message, "tx_hash")
	}
}

func TestGetTxStatusHandlerInvalidNetworkID(t *testing.T) {
	_, router := newTestTracker(t)

	txHash := testTxHash
	testCases := []struct {
		name      string
		networkID string
	}{
		{name: "non-numeric network_id", networkID: "foo"},
		{name: "negative network_id", networkID: "-1"},
		{name: "network_id overflows uint32", networkID: "4294967296"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := performRequest(t, router, http.MethodGet,
				api.TrackerV1Prefix+"/network/"+tc.networkID+"/tx/"+txHash)
			require.Equal(t, http.StatusBadRequest, resp.Code)

			var errData types.ErrorData
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &errData))
			require.Equal(t, http.StatusBadRequest, errData.Code)
			require.Contains(t, errData.Message, "network_id")
		})
	}
}

func TestGetTxStatusHandlerMissingNetworkID(t *testing.T) {
	_, router := newTestTracker(t)

	// without the network segment the route does not exist
	txHash := testTxHash
	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/tx/"+txHash)
	require.Equal(t, http.StatusNotFound, resp.Code)
}

// TestGetTxStatusHandlerRegisters pins the supervised-list semantics: every call answers
// 200 OK with a TrackingData body; its bridge_status field is null until the tracking
// engine publishes a status, and carries the full BridgeStatus from then on
func TestGetTxStatusHandlerRegisters(t *testing.T) {
	tracker, router := newTestTracker(t)

	path := api.TrackerV1Prefix + "/network/1/tx/" + testTxHash

	// first call: registered, no info yet -> 200 + TrackingData with bridge_status: null
	resp := performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)

	var tracking struct {
		TrackingStatus string          `json:"tracking_status"`
		NetworkID      uint32          `json:"network_id"`
		TxHash         string          `json:"tx_hash"`
		BridgeStatus   json.RawMessage `json:"bridge_status"`
		StepIndex      int             `json:"step_index"`
		AllSteps       json.RawMessage `json:"all_steps"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "registered", tracking.TrackingStatus)
	require.Equal(t, uint32(1), tracking.NetworkID)
	require.Equal(t, testTxHash, tracking.TxHash)
	require.Equal(t, "null", string(tracking.BridgeStatus))
	require.Equal(t, "null", string(tracking.AllSteps))

	// still no info: polling keeps answering bridge_status: null
	resp = performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "null", string(tracking.BridgeStatus))

	// the tracking engine publishes a status -> tracking_status/bridge_status are populated
	tracker.Publish(TrackingID{NetworkID: 1, TxHash: common.HexToHash(testTxHash)}, testBridgeInfo(), testAllSteps(false))
	resp = performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "running", tracking.TrackingStatus)

	var status struct {
		BridgeType string `json:"bridge_type"`
		Event      struct {
			LeafType string `json:"leaf_type"`
		} `json:"event"`
	}
	require.NoError(t, json.Unmarshal(tracking.BridgeStatus, &status))
	require.Equal(t, "L2->L1", status.BridgeType)
	require.Equal(t, "Asset", status.Event.LeafType)

	var allSteps []struct {
		StepName string `json:"step_name"`
	}
	require.NoError(t, json.Unmarshal(tracking.AllSteps, &allSteps))
	require.Equal(t, "PendingInclusion", allSteps[tracking.StepIndex].StepName)
}

// TestGetTxStatusHandlerResolvesWithinRegisterResolveTimeout pins the end-to-end wiring of
// Config.RegisterResolveTimeout: with a live tracking engine sharing the same registry, the
// very first response for a freshly registered tx already carries the resolved status instead
// of the bare Registered state a caller would otherwise have to poll for
func TestGetTxStatusHandlerResolvesWithinRegisterResolveTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:                 log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1:             testConfigSHA1,
		RegisterResolveTimeout: DefaultRegisterResolveTimeout,
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)

	f := &fakeSources{bridge: l2ToL2Bridge()}
	engine, err := NewEngine(
		EngineConfig{PollInterval: time.Hour}, // far in the future: only the trigger path can resolve in time
		log.WithFields("module", "bridgetracker_test"), tracker.supervised, f.engineSources())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine.Start(ctx)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/network/1/tx/"+testTxHash)
	require.Equal(t, http.StatusOK, resp.Code)

	var tracking struct {
		TrackingStatus string          `json:"tracking_status"`
		BridgeStatus   json.RawMessage `json:"bridge_status"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "running", tracking.TrackingStatus)
	require.NotEqual(t, "null", string(tracking.BridgeStatus))
}

// TestGetTxStatusHandlerTerminalError pins the terminal-resolution-failure semantics: when
// the tracking engine gives up trying to resolve the bridge (e.g. the tx does not exist or
// is not a bridge tx), polling keeps answering 200 OK with tracking_status: error and the
// reason in TrackingData.Error — no 404, no separate error shape
func TestGetTxStatusHandlerTerminalError(t *testing.T) {
	tracker, router := newTestTracker(t)

	path := api.TrackerV1Prefix + "/network/1/tx/" + testTxHash
	resp := performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)

	tracker.PublishError(TrackingID{NetworkID: 1, TxHash: common.HexToHash(testTxHash)}, testErrorStep())

	resp = performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)

	var tracking struct {
		TrackingStatus string          `json:"tracking_status"`
		BridgeStatus   json.RawMessage `json:"bridge_status"`
		Error          struct {
			ErrorTypeString string   `json:"error_type_string"`
			RetryCount      int      `json:"retry_count"`
			Description     []string `json:"description"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "error", tracking.TrackingStatus)
	require.Equal(t, "null", string(tracking.BridgeStatus), "the bridge was never resolved")
	require.Equal(t, "exhausted", tracking.Error.ErrorTypeString)
	require.Equal(t, 3, tracking.Error.RetryCount)
	require.Equal(t, []string{"bridge tx not found"}, tracking.Error.Description)
}

// TestGetTxStatusHandlerErrorDescriptionRedacted pins that the REST JSON body never carries a
// raw backend URL in error.description[], even when the stored ErrorStep itself was built with
// one — the defensive ErrorStep.MarshalJSON layer (bridgetracker/types/status.go) redacts it
// regardless of how the description made it into the store
func TestGetTxStatusHandlerErrorDescriptionRedacted(t *testing.T) {
	tracker, router := newTestTracker(t)

	path := api.TrackerV1Prefix + "/network/1/tx/" + testTxHash
	resp := performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)

	tracker.PublishError(TrackingID{NetworkID: 1, TxHash: common.HexToHash(testTxHash)}, &types.ErrorStep{
		ErrorType:  types.StepErrorExhausted,
		RetryCount: 1,
		Description: []string{
			`Post "http://1.2.3.4:8545": dial tcp 1.2.3.4:8545: connect: no route to host`,
		},
	})

	resp = performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)

	require.NotContains(t, resp.Body.String(), "://")
	require.NotContains(t, resp.Body.String(), "1.2.3.4")

	var tracking struct {
		Error struct {
			Description []string `json:"description"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, []string{
		"Post <redacted-url>: dial tcp <redacted-host>: connect: no route to host",
	}, tracking.Error.Description)
}

// TestGetTxStatusHandlerFlushCacheForcesClaimCheck verifies ?flush_cache=true (developer mode) also
// makes the next claim check of the flushed bridge go on-chain, instead of reusing the shared claim
// state for its TTL; without the flush it is reused
func TestGetTxStatusHandlerFlushCacheForcesClaimCheck(t *testing.T) {
	var rpcCalls atomic.Int32
	states := NewClaimStateCache(time.Hour, func(context.Context, ClaimStateKey) (bool, error) {
		rpcCalls.Add(1)
		return false, nil
	})
	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger: log.WithFields("module", "bridgetracker_test"), ConfigSHA1: testConfigSHA1,
		DeveloperMode: true, ClaimStates: states,
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)

	path := api.TrackerV1Prefix + "/network/1/tx/" + testTxHash
	require.Equal(t, http.StatusOK, performRequest(t, router, http.MethodGet, path).Code)
	info := testBridgeInfo()
	tracker.Publish(TrackingID{NetworkID: 1, TxHash: common.HexToHash(testTxHash)}, info, testAllSteps(false))
	checker := cacheClaimChecker{states: states}
	_, err := checker.IsClaimed(t.Context(), info)
	require.NoError(t, err)
	require.Equal(t, int32(1), rpcCalls.Load())

	require.Equal(t, http.StatusOK, performRequest(t, router, http.MethodGet, path).Code)
	_, err = checker.IsClaimed(t.Context(), info)
	require.NoError(t, err)
	require.Equal(t, int32(1), rpcCalls.Load(), "no flush: the shared claim state is reused")

	require.Equal(t, http.StatusOK, performRequest(t, router, http.MethodGet, path+"?flush_cache=true").Code)
	_, err = checker.IsClaimed(t.Context(), info)
	require.NoError(t, err)
	require.Equal(t, int32(2), rpcCalls.Load(), "flushed: the next claim check goes on-chain")
}

// TestGetTxStatusHandlerFlushCacheResetsTracking verifies ?flush_cache=true discards the
// tracker's existing entry for the tx before answering, so a bridge already resolved to
// "running" reads back as freshly "registered" (bridge_status null) again, exactly as if it had
// never been requested before; a plain call right after still sees that same fresh entry
func TestGetTxStatusHandlerFlushCacheResetsTracking(t *testing.T) {
	tracker, router := newTestTrackerWithDeveloperMode(t, true)

	path := api.TrackerV1Prefix + "/network/1/tx/" + testTxHash
	resp := performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)

	tracker.Publish(TrackingID{NetworkID: 1, TxHash: common.HexToHash(testTxHash)}, testBridgeInfo(), testAllSteps(false))

	var tracking struct {
		TrackingStatus string          `json:"tracking_status"`
		BridgeStatus   json.RawMessage `json:"bridge_status"`
	}
	resp = performRequest(t, router, http.MethodGet, path)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "running", tracking.TrackingStatus, "resolved before flushing")

	resp = performRequest(t, router, http.MethodGet, path+"?flush_cache=true")
	require.Equal(t, http.StatusOK, resp.Code)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "registered", tracking.TrackingStatus, "flushed: starts over as freshly registered")
	require.Equal(t, "null", string(tracking.BridgeStatus))

	// a plain call right after still sees the freshly re-registered entry, not the old one
	resp = performRequest(t, router, http.MethodGet, path)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &tracking))
	require.Equal(t, "registered", tracking.TrackingStatus)
}

// TestGetTxStatusHandlerUnprefixedTxHash pins the tx-hash validation behaviour inherited from
// common.IsHexHash: the 0x prefix is optional, so a bare 64-char hex hash is accepted and is
// registered in the supervised list (200) instead of failing validation
func TestGetTxStatusHandlerUnprefixedTxHash(t *testing.T) {
	_, router := newTestTracker(t)

	resp := performRequest(t, router, http.MethodGet,
		api.TrackerV1Prefix+"/network/1/tx/"+strings.TrimPrefix(testTxHash, "0x"))
	require.Equal(t, http.StatusOK, resp.Code)
}

func TestHealthHandler(t *testing.T) {
	_, router := newTestTracker(t)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/health")
	require.Equal(t, http.StatusOK, resp.Code)

	var health types.HealthResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &health))
	require.Equal(t, types.HealthStatusOK, health.Status)
	require.Equal(t, api.CurrentAPIRevision, health.APIRevision)
	require.Equal(t, testConfigSHA1, health.ConfigSHA1)
	_, err := uuid.Parse(health.InstanceID)
	require.NoError(t, err, "instance_id must be a valid UUID")
	require.False(t, health.StartDate.IsZero(), "start_date must report when the instance started")
	require.False(t, health.StartDate.After(time.Now()), "start_date must not be in the future")
	require.Contains(t, resp.Body.String(), `"start_date"`)
	require.Equal(t, aggkit.Version, health.Version.Version)
	require.NotEmpty(t, health.Version.GoVersion)
	require.NotEmpty(t, health.Version.OS)
	require.NotEmpty(t, health.Version.Arch)
}

// TestHealthHandlerInstanceIDPerInstance verifies the instance id changes across instances
// and stays stable within one instance
func TestHealthHandlerInstanceIDPerInstance(t *testing.T) {
	_, router1 := newTestTracker(t)
	_, router2 := newTestTracker(t)

	getInstanceID := func(router *gin.Engine) string {
		resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/health")
		require.Equal(t, http.StatusOK, resp.Code)
		var health types.HealthResponse
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &health))
		return health.InstanceID
	}

	id1 := getInstanceID(router1)
	require.Equal(t, id1, getInstanceID(router1), "same instance must keep its id")
	require.NotEqual(t, id1, getInstanceID(router2), "different instances must have different ids")
}

// TestHealthHandlerNoSideEffects verifies the health endpoint does not register anything in
// the supervised list
func TestHealthHandlerNoSideEffects(t *testing.T) {
	tracker, router := newTestTracker(t)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/health")
	require.Equal(t, http.StatusOK, resp.Code)

	reg, ok := tracker.supervised.(*memoryRegistry)
	require.True(t, ok, "default registry must be the in-memory adapter")
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	require.Empty(t, reg.bridges)
}

// TestActivityHandlerNotRegisteredWithoutSources verifies the activity endpoint is absent
// (404) when Config.ActivityScanner/ActivityClaims are left nil, exactly like every tracker
// built before this endpoint existed
func TestActivityHandlerNotRegisteredWithoutSources(t *testing.T) {
	_, router := newTestTracker(t)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/activity/from/"+testFromAddress.Hex())
	require.Equal(t, http.StatusNotFound, resp.Code)
}

// TestActivityHandlerInvalidAddress verifies an invalid from_address is rejected with 400
func TestActivityHandlerInvalidAddress(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:          log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1:      testConfigSHA1,
		ActivityScanner: &fakeActivityScanner{},
		ActivityClaims:  &fakeActivityClaims{},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/activity/from/not-an-address")
	require.Equal(t, http.StatusBadRequest, resp.Code)
}

// TestActivityHandlerHappyPath verifies the activity endpoint reports the bridges found by the
// wired sources, in the ActivityResponse wire shape
func TestActivityHandlerHappyPath(t *testing.T) {
	bridge := testBridge(1)
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}

	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:     log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1: testConfigSHA1,
		ActivityScanner: &fakeActivityScanner{
			bridges: []*domain.ScannedBridge{scannedBridge(bridge, testScannedNetworkID)},
		},
		ActivityClaims: &fakeActivityClaims{
			isClaimed: []bool{true},
			claimInfo: []*bridgeservicetypes.ClaimResponse{claim},
		},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)
	primeActivity(t, tracker, testFromAddress)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/activity/from/"+testFromAddress.Hex())
	require.Equal(t, http.StatusOK, resp.Code)

	var body api.ActivityResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Equal(t, &testFromAddress, body.FromAddress)
	require.Nil(t, body.TxnSender)
	require.Len(t, body.Bridges, 1)
	require.Equal(t, "claimed", body.Bridges[0].ClaimStatus)
	require.Equal(t, testScannedNetworkID, body.Bridges[0].BridgeNetworkID)
	require.Equal(t, claim.TxHash, body.Bridges[0].Claim.TxHash)
	require.Equal(t, bridge.DestinationNetwork, body.Bridges[0].ClaimNetworkID)
	require.NotZero(t, body.Bridges[0].CreationTimestamp)
	require.NotZero(t, body.Bridges[0].LastUpdatedTimestamp)
}

// TestActivityHandlerScannerWarningsSurfaceInResponse verifies a network the scanner could not
// reach never fails the request: the bridges found on every other network are still returned,
// and the unreachable network is reported in the ActivityResponse's "warnings" field.
func TestActivityHandlerScannerWarningsSurfaceInResponse(t *testing.T) {
	bridge := testBridge(1)

	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:     log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1: testConfigSHA1,
		ActivityScanner: &fakeActivityScanner{
			bridges:  []*domain.ScannedBridge{scannedBridge(bridge, testScannedNetworkID)},
			warnings: []domain.ActivityWarning{{NetworkID: 7, Message: "bridge service unreachable"}},
		},
		ActivityClaims: &fakeActivityClaims{isClaimed: []bool{false}},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)
	primeActivity(t, tracker, testFromAddress)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/activity/from/"+testFromAddress.Hex())
	require.Equal(t, http.StatusOK, resp.Code)

	var body api.ActivityResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Len(t, body.Bridges, 1)
	require.Len(t, body.Warnings, 1)
	require.Equal(t, uint32(7), body.Warnings[0].NetworkID)
	require.Equal(t, "bridge service unreachable", body.Warnings[0].Message)
}

// TestActivityHandlerIsClaimedFailureReportsErrorStatusAndMessage verifies a failed isClaimed()
// check surfaces as claimed="error" plus the failure message under errors["claim"], instead of
// being silently reported as unclaimed.
func TestActivityHandlerIsClaimedFailureReportsErrorStatusAndMessage(t *testing.T) {
	bridge := testBridge(1)
	wantErrMsg := "no bridge contract address configured for network 2"

	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:     log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1: testConfigSHA1,
		ActivityScanner: &fakeActivityScanner{
			bridges: []*domain.ScannedBridge{scannedBridge(bridge, testScannedNetworkID)},
		},
		ActivityClaims: &fakeActivityClaims{
			isClaimed:     []bool{false},
			isClaimedErrs: []error{errors.New(wantErrMsg)},
		},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)
	primeActivity(t, tracker, testFromAddress)

	resp := performRequest(t, router, http.MethodGet, api.TrackerV1Prefix+"/activity/from/"+testFromAddress.Hex())
	require.Equal(t, http.StatusOK, resp.Code)

	var body api.ActivityResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Len(t, body.Bridges, 1)
	require.Equal(t, "error", body.Bridges[0].ClaimStatus)
	require.Nil(t, body.Bridges[0].Claim)
	require.Equal(t, wantErrMsg, body.Bridges[0].Errors["claim"])
}

// TestActivityHandlerFlushCacheForcesRecheck verifies ?flush_cache=true discards whatever the
// activity endpoint already cached for from_address before scanning, so a bridge already
// settled (claimed + indexed, normally never rechecked) is fetched again instead of being
// reused untouched
func TestActivityHandlerFlushCacheForcesRecheck(t *testing.T) {
	bridge := testBridge(1)
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}

	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:        log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1:    testConfigSHA1,
		DeveloperMode: true, // flush_cache is only honored in developer mode
		ActivityScanner: &fakeActivityScanner{
			bridges: []*domain.ScannedBridge{scannedBridge(bridge, testScannedNetworkID)},
		},
		// two isClaimed/claimInfo entries: a third would panic on out-of-range, proving
		// flush_cache causes exactly one extra recheck
		ActivityClaims: &fakeActivityClaims{
			isClaimed: []bool{true, true},
			claimInfo: []*bridgeservicetypes.ClaimResponse{claim, claim},
		},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)
	primeActivity(t, tracker, testFromAddress)

	path := api.TrackerV1Prefix + "/activity/from/" + testFromAddress.Hex()
	resp := performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)
	var body api.ActivityResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Equal(t, "claimed", body.Bridges[0].ClaimStatus)

	// ?flush_cache=true itself only discards the cache and re-registers the address, resetting
	// its readiness exactly like a never-before-seen address (see activityCommand.Execute) — the
	// actual recheck is, like any other background refresh, the engine's job (see primeActivity's
	// doc). With no engine running in this test and a zero resolveTimeout, this request answers
	// 503 (not ready) with a Retry-After header instead of a stale/empty 200; simulate that
	// engine pass directly, then a plain follow-up read observes the second, otherwise-
	// out-of-range isClaimed/claimInfo consultation configured above, proving flush_cache forced
	// a genuine recheck instead of reusing the settled entry untouched (see
	// TestActivityHandlerHappyPath's isClaimed/claimInfo being consulted only once without it)
	resp = performRequest(t, router, http.MethodGet, path+"?flush_cache=true")
	require.Equal(t, http.StatusServiceUnavailable, resp.Code)
	require.NotEmpty(t, resp.Header().Get("Retry-After"))

	require.NoError(t, tracker.Activity().RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	resp = performRequest(t, router, http.MethodGet, path)
	require.Equal(t, http.StatusOK, resp.Code)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Equal(t, "claimed", body.Bridges[0].ClaimStatus)
	require.Equal(t, claim.TxHash, body.Bridges[0].Claim.TxHash)
}

// TestActivityHandlerInvalidFilterBridges verifies an unrecognized filterBridges value is
// rejected with 400
func TestActivityHandlerInvalidFilterBridges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:          log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1:      testConfigSHA1,
		ActivityScanner: &fakeActivityScanner{},
		ActivityClaims:  &fakeActivityClaims{},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)

	resp := performRequest(t, router, http.MethodGet,
		api.TrackerV1Prefix+"/activity/from/"+testFromAddress.Hex()+"?filterBridges=bogus")
	require.Equal(t, http.StatusBadRequest, resp.Code)
}

// TestActivityHandlerFilterBridgesPendingExcludesClaimed verifies ?filterBridges=pending
// excludes an already-claimed bridge from the response
func TestActivityHandlerFilterBridgesPendingExcludesClaimed(t *testing.T) {
	claimedBridge := testBridge(1)
	pendingBridge := testBridge(2)
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}

	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:     log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1: testConfigSHA1,
		ActivityScanner: &fakeActivityScanner{
			bridges: []*domain.ScannedBridge{
				scannedBridge(claimedBridge, testScannedNetworkID),
				scannedBridge(pendingBridge, testScannedNetworkID),
			},
		},
		ActivityClaims: &fakeActivityClaims{
			isClaimed: []bool{true, false},
			claimInfo: []*bridgeservicetypes.ClaimResponse{claim},
		},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)
	primeActivity(t, tracker, testFromAddress)

	resp := performRequest(t, router, http.MethodGet,
		api.TrackerV1Prefix+"/activity/from/"+testFromAddress.Hex()+"?filterBridges=pending")
	require.Equal(t, http.StatusOK, resp.Code)

	var body api.ActivityResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Len(t, body.Bridges, 1)
	require.Equal(t, "pending", body.Bridges[0].ClaimStatus)
}

// TestActivityHandlerFilterBridgesReadyToClaimExcludesPending verifies
// ?filterBridges=readyToClaim excludes a still-pending bridge from the response, returning only
// the one ready to be claimed
func TestActivityHandlerFilterBridgesReadyToClaimExcludesPending(t *testing.T) {
	pendingBridge := testBridge(1)
	readyBridge := testBridge(2)

	gin.SetMode(gin.TestMode)
	tracker := New(&Config{
		Logger:     log.WithFields("module", "bridgetracker_test"),
		ConfigSHA1: testConfigSHA1,
		ActivityScanner: &fakeActivityScanner{
			bridges: []*domain.ScannedBridge{
				scannedBridge(pendingBridge, testScannedNetworkID),
				scannedBridge(readyBridge, testScannedNetworkID),
			},
		},
		ActivityClaims: &fakeActivityClaims{
			isClaimed:     []bool{false, false},
			readyToClaims: []bool{false, true},
		},
	})
	router := gin.New()
	tracker.API().RegisterRoutes(router)
	primeActivity(t, tracker, testFromAddress)

	resp := performRequest(t, router, http.MethodGet,
		api.TrackerV1Prefix+"/activity/from/"+testFromAddress.Hex()+"?filterBridges=readyToClaim")
	require.Equal(t, http.StatusOK, resp.Code)

	var body api.ActivityResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Len(t, body.Bridges, 1)
	require.Equal(t, "readyToClaim", body.Bridges[0].ClaimStatus)
}
