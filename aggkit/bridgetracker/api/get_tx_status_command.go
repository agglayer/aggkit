package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/gin-gonic/gin"
)

// compile-time check: getTxStatusCommand fulfils the command interface
var _ command = (*getTxStatusCommand)(nil)

// getTxStatusCommand registers (or looks up) the bridge identified by the request's network id
// and transaction hash in the supervised registry.
type getTxStatusCommand struct {
	supervised domain.SupervisedRegistry
	// resolveTimeout is how long Execute waits, the first time the tx is registered, for the
	// tracking engine's immediate resolution attempt to produce an update (see
	// domain.SupervisedStore.GetAndAwait); <= 0 disables the wait
	resolveTimeout time.Duration
	// developerMode enables the flush_cache query parameter (see flushCacheRequested)
	developerMode bool
	// claimStates, optional, is invalidated for the flushed bridge (see flushTracking)
	claimStates ClaimStateInvalidator
}

// Execute implements command: it parses the network_id/tx_hash path params (plus the optional
// log_index query param selecting one of the tx's BridgeEvents), registers the
// bridge in the supervised registry, and reports its TrackingData — BridgeStatus nil until
// the tracker resolves the bridge, or Error set if it gave up trying to resolve it at all. The
// first time a tx is registered, it waits up to resolveTimeout for the tracking engine's
// immediate resolution attempt to land, so this first response has a shot at real progress
// instead of the bare Registered state; a lookup of an already-registered tx never waits.
// In developer mode, ?flush_cache=true discards whatever the tracker already has for this tx
// first, so it is registered and resolved from scratch instead of reusing its previous snapshot;
// otherwise the parameter is ignored (see flushCacheRequested). 200 OK unless:
// invalid path parameters (ErrorData/400), or the registry is at capacity and this tx is not
// already registered (ErrorData/503, see domain.ErrRegistryFull)
//
// @Summary Get bridge status by transaction hash
// @Description Returns the current step of the bridge and the full path it is expected to
// @Description follow. Calling this endpoint adds the bridge to the list of supervised
// @Description bridges. The response is always a TrackingData: its bridge_status field is
// @Description null until the tracker resolves the bridge, so the client keeps polling (or
// @Description subscribes over the WebSocket) until it is populated. flush_cache=true discards
// @Description whatever is already cached for this tx first, forcing it to be re-registered and
// @Description resolved from scratch; it is a debugging aid, only honored when the service runs
// @Description in developer mode ([Tracker] DeveloperMode = true) and ignored otherwise. A tx
// @Description that emitted several BridgeEvents (e.g. a router performing two bridge calls) is
// @Description tracked one bridge at a time: log_index selects which one; without it such a tx
// @Description ends in a permanent error listing the candidate log indexes instead of reporting
// @Description one of them for all
// @Tags bridge-tracker
// @Produce json
// @Param network_id path uint32 true "Network where the bridge transaction was sent (0 -> Mainnet)"
// @Param tx_hash path string true "Hash of the transaction that created the bridge (bridgeAsset or bridgeMessage)"
// @Param log_index query uint32 false "BridgeEvent log index to track; needed only if the tx emitted several"
// @Param flush_cache query bool false "Developer mode only: discard the tracker's cached state for this tx first"
// @Success 200 {object} TrackingData "Bridge registered; bridge_status/error fill in once resolved"
// @Failure 400 {object} types.ErrorData "Invalid transaction hash, network id or log index"
// @Failure 503 {object} types.ErrorData "Supervised registry is at capacity"
// @Router /network/{network_id}/tx/{tx_hash} [get]
func (cmd *getTxStatusCommand) Execute(c *gin.Context) (int, any, *types.ErrorData) {
	req, err := parseBridgeRequest(c)
	if err != nil {
		return 0, nil, &types.ErrorData{Code: http.StatusBadRequest, Message: aggkitcommon.RedactError(err)}
	}

	id := trackingIDFrom(req)
	if flushCacheRequested(c, cmd.developerMode) {
		flushTracking(cmd.supervised, cmd.claimStates, id)
	}

	tracking, err := cmd.supervised.GetAndAwait(id, cmd.resolveTimeout)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, domain.ErrRegistryFull) {
			code = http.StatusServiceUnavailable
		}
		return 0, nil, &types.ErrorData{Code: code, Message: aggkitcommon.RedactError(err)}
	}

	return http.StatusOK, trackingDataFrom(tracking), nil
}
