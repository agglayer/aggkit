package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ownerRecordingRegistry is a fakeActivityRegistry that also serves a revision per owner and
// records the owner of every registry call, in order, so a test can tell which lookup a request
// reached the registry with
type ownerRecordingRegistry struct {
	*fakeActivityRegistry
	revisions map[domain.ActivityOwner]string
	owners    []domain.ActivityOwner
}

func newOwnerRecordingRegistry() *ownerRecordingRegistry {
	return &ownerRecordingRegistry{
		fakeActivityRegistry: newFakeActivityRegistry(), revisions: make(map[domain.ActivityOwner]string),
	}
}

func (r *ownerRecordingRegistry) RegisterAndAwait(
	owner domain.ActivityOwner, includeTracking bool, timeout time.Duration,
) (bool, error) {
	r.owners = append(r.owners, owner)
	return r.fakeActivityRegistry.RegisterAndAwait(owner, includeTracking, timeout)
}

func (r *ownerRecordingRegistry) GetActivity(
	ctx context.Context, owner domain.ActivityOwner, includeTracking bool, filter types.ActivityFilter,
	page domain.ActivityPage,
) ([]*domain.ActivityEntry, int, []domain.ActivityWarning, error) {
	r.owners = append(r.owners, owner)
	return r.fakeActivityRegistry.GetActivity(ctx, owner, includeTracking, filter, page)
}

func (r *ownerRecordingRegistry) FlushActivity(owner domain.ActivityOwner) {
	r.owners = append(r.owners, owner)
	r.fakeActivityRegistry.FlushActivity(owner)
}

func (r *ownerRecordingRegistry) GetActivityRevision(_ context.Context, owner domain.ActivityOwner) (string, error) {
	r.owners = append(r.owners, owner)
	if revision, ok := r.revisions[owner]; ok {
		return revision, nil
	}
	return domain.EmptyActivityRevision, nil
}

// activityTestRouter registers the tracker routes over registry, with developerMode and a 30s
// activity poll interval (the Retry-After of a not-ready 503)
func activityTestRouter(registry domain.ActivityRegistry, developerMode bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewAPI(nil, "sha1", nil, registry, nil, 0, 0, 30*time.Second, aggkitcommon.CORSConfig{}, nil, developerMode,
		nil).RegisterRoutes(router)
	return router
}

// getActivityRoute sends GET target (with If-None-Match when not empty) to router
func getActivityRoute(router *gin.Engine, target, ifNoneMatch string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if ifNoneMatch != "" {
		request.Header.Set(ifNoneMatchHeader, ifNoneMatch)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// TestActivityTxnSenderRoute verifies GET /activity/txn_sender/{txn_sender}: the request reaches
// the registry as the txn_sender lookup of the address, the body carries txn_sender and no
// from_address, and the owner's revision is served as body revision and ETag, with 304 on a match
func TestActivityTxnSenderRoute(t *testing.T) {
	registry := newOwnerRecordingRegistry()
	owner := domain.TxnSenderOwner(testActivityFromAddress)
	registry.revisions[owner] = etagTestRevision
	registry.getActivityEntries = []*domain.ActivityEntry{activityEntryAt("1", time.Unix(1_700_000_000, 0))}
	router := activityTestRouter(registry, false)
	target := TrackerV1Prefix + "/activity/txn_sender/" + testActivityFromAddress.Hex()

	first := getActivityRoute(router, target+"?includeTracking=true&filterBridges=pending&page_size=5", "")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &raw))
	require.JSONEq(t, `"`+testActivityFromAddress.Hex()+`"`, string(raw["txn_sender"]))
	require.NotContains(t, raw, "from_address", "the txn_sender endpoint does not report a from_address")
	var body ActivityResponse
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &body))
	require.Equal(t, &testActivityFromAddress, body.TxnSender)
	require.Nil(t, body.FromAddress)
	require.Equal(t, 1, body.Count)
	require.Equal(t, etagTestRevision, body.Revision)
	require.Equal(t, etagTestETag, first.Header().Get(etagHeader))
	require.Equal(t, []domain.ActivityOwner{owner, owner, owner}, registry.owners,
		"RegisterAndAwait, GetActivityRevision and GetActivity all get the txn_sender lookup")
	require.True(t, registry.lastRegisterIncludeTracking)
	require.Equal(t, types.ActivityFilterPending, registry.lastGetFilter)
	require.Equal(t, domain.ActivityPage{PageNumber: 1, PageSize: 5}, registry.lastGetPage)

	notModified := getActivityRoute(router, target, etagTestETag)
	require.Equal(t, http.StatusNotModified, notModified.Code)
	require.Zero(t, notModified.Body.Len())
	require.Equal(t, etagTestETag, notModified.Header().Get(etagHeader))
}

// TestActivityRoutesUseDistinctOwners verifies a from_address request and a txn_sender request for
// the same address reach the registry with different owners, and each endpoint serves its own
// owner's revision
func TestActivityRoutesUseDistinctOwners(t *testing.T) {
	registry := newOwnerRecordingRegistry()
	from, txnSender := domain.FromOwner(testActivityFromAddress), domain.TxnSenderOwner(testActivityFromAddress)
	registry.revisions[from] = etagTestRevision
	registry.revisions[txnSender] = etagTestOtherRevision
	router := activityTestRouter(registry, true)
	addr := testActivityFromAddress.Hex()

	fromResponse := getActivityRoute(router, TrackerV1Prefix+"/activity/from/"+addr+"?flush_cache=true", "")
	require.Equal(t, http.StatusOK, fromResponse.Code)
	require.Equal(t, []domain.ActivityOwner{from, from, from, from}, registry.owners,
		"flush, register, revision and read of the from_address lookup")
	require.Equal(t, `"`+etagTestRevision+`"`, fromResponse.Header().Get(etagHeader))

	registry.owners = nil
	txnResponse := getActivityRoute(router, TrackerV1Prefix+"/activity/txn_sender/"+addr+"?flush_cache=true", "")
	require.Equal(t, http.StatusOK, txnResponse.Code)
	require.Equal(t, []domain.ActivityOwner{txnSender, txnSender, txnSender, txnSender}, registry.owners,
		"flush, register, revision and read of the txn_sender lookup: the from_address one is not touched")
	require.Equal(t, `"`+etagTestOtherRevision+`"`, txnResponse.Header().Get(etagHeader))

	// the ETag of one endpoint is not a match on the other
	require.Equal(t, http.StatusOK,
		getActivityRoute(router, TrackerV1Prefix+"/activity/txn_sender/"+addr, `"`+etagTestRevision+`"`).Code)
}

// TestActivityTxnSenderRouteErrors verifies an invalid txn_sender is a 400 naming that parameter,
// and a txn_sender lookup not refreshed yet is a 503 with Retry-After, like the from_address one
func TestActivityTxnSenderRouteErrors(t *testing.T) {
	registry := newOwnerRecordingRegistry()
	router := activityTestRouter(registry, false)

	invalid := getActivityRoute(router, TrackerV1Prefix+"/activity/txn_sender/0xnotanaddress", "")
	require.Equal(t, http.StatusBadRequest, invalid.Code)
	var errData types.ErrorData
	require.NoError(t, json.Unmarshal(invalid.Body.Bytes(), &errData))
	require.Equal(t, "invalid txn_sender parameter", errData.Message)
	require.Empty(t, registry.owners, "nothing is registered for an invalid address")

	registry.registerAndAwaitReady = false
	notReady := getActivityRoute(router, TrackerV1Prefix+"/activity/txn_sender/"+testActivityFromAddress.Hex(), "")
	require.Equal(t, http.StatusServiceUnavailable, notReady.Code)
	require.Equal(t, "30", notReady.Header().Get(retryAfterHeader))
	require.Empty(t, notReady.Header().Get(etagHeader))
	require.Equal(t, []domain.ActivityOwner{domain.TxnSenderOwner(testActivityFromAddress)}, registry.owners)
}

// TestActivityFromRouteJSONIsUnchanged pins the exact body of GET /activity/from/{from_address}:
// adding the txn_sender endpoint (and the optional txn_sender field of ActivityResponse) must not
// change a byte of it — from_address first and always present, no txn_sender key
func TestActivityFromRouteJSONIsUnchanged(t *testing.T) {
	registry := newOwnerRecordingRegistry()
	registry.revisions[domain.FromOwner(testActivityFromAddress)] = etagTestRevision
	created := time.Unix(1_700_000_000, 0)
	from := bridgeservicetypes.Address(testActivityFromAddress.Hex())
	registry.getActivityEntries = []*domain.ActivityEntry{{
		Bridge: &bridgeservicetypes.BridgeResponse{
			BlockNum: 10, BlockPos: 2, FromAddress: &from, TxHash: "0xabc", GlobalIndex: "5", BlockTimestamp: 1_700_000_000,
			LeafType: 0, OriginNetwork: 1, OriginAddress: "0x01", DestinationNetwork: 2, DestinationAddress: "0x02",
			Amount: "100", Metadata: "0x", DepositCount: 5, BridgeHash: "0xdef", TxnSender: from, ToAddress: "0x03",
		},
		BridgeNetworkID: 1, Source: domain.ActivitySourceBridgeService,
		TrackerClaimStatus: types.TrackerClaimStatusPending, CreatedAt: created, UpdatedAt: created.Add(time.Minute),
	}}
	registry.getActivityWarnings = []domain.ActivityWarning{{NetworkID: 3, Message: "network 3 down"}}
	router := activityTestRouter(registry, false)

	response := getActivityRoute(router, TrackerV1Prefix+"/activity/from/"+testActivityFromAddress.Hex(), "")
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, `{"from_address":"0x1111111111111111111111111111111111111111","bridges":[{"bridge":{`+
		`"block_num":10,"block_pos":2,"from_address":"0x1111111111111111111111111111111111111111","tx_hash":"0xabc",`+
		`"global_index":"5","block_timestamp":1700000000,"leaf_type":0,"origin_network":1,"origin_address":"0x01",`+
		`"destination_network":2,"destination_address":"0x02","amount":"100","metadata":"0x","deposit_count":5,`+
		`"bridge_hash":"0xdef","txn_sender":"0x1111111111111111111111111111111111111111","to_address":"0x03"},`+
		`"bridge_network_id":1,"source":"bridge","claim_status":"pending","finalized":false,`+
		`"creation_timestamp":1700000000,"last_updated_timestamp":1700000060}],"count":1,`+
		`"revision":"`+etagTestRevision+`","warnings":[{"network_id":3,"message":"network 3 down"}]}`,
		response.Body.String())
}
