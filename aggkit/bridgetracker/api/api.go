// @title Bridge Tracker API
// @version 1.0
// @description API documentation for the bridge tracker service

// @contact.name API Support
// @contact.url https://polygon.technology/

// @license.name MIT
// @license.url https://opensource.org/licenses/MIT

// @BasePath /tracker/v1

package api

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/api/docs"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/ethereum/go-ethereum/common"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	swaggerfiles "github.com/swaggo/files"
	ginswagger "github.com/swaggo/gin-swagger"
)

const (
	// TrackerV1Prefix is the url prefix for the bridge tracker service
	TrackerV1Prefix = "/tracker/v1"

	txHashParam      = "tx_hash"
	networkIDParam   = "network_id"
	fromAddressParam = "from_address"
	txnSenderParam   = "txn_sender"

	// includeTrackingQueryParam, when set to "true", makes the activity endpoint additionally
	// register every still-unclaimed bridge it finds with the bridge tracker (see
	// activityCommand.Execute)
	includeTrackingQueryParam = "includeTracking"

	// filterBridgesQueryParam selects which bridges the activity endpoint returns: "all"
	// (default), "claimed", "pending", "readyToClaim" or "error" (see types.ActivityFilter)
	filterBridgesQueryParam = "filterBridges"

	// flushCacheQueryParam, when set to "true", discards whatever is already cached for this
	// request's key before answering it — the activity endpoints' per-owner cache (the lookup
	// kind of the route plus the address, see domain.ActivityOwner and
	// domain.ActivityQuerier.FlushActivity: flushing /activity/from/{a} never touches
	// /activity/txn_sender/{a}), or the tracker's supervised entry for this network_id/tx_hash
	// (see domain.SupervisedStore.Forget) — forcing a fresh recheck instead of reusing cached
	// state. Supported by the tracker's REST endpoint, its WebSocket endpoint, and both activity
	// endpoints. It is a debugging aid, only honored in developer mode (see flushCacheRequested)
	flushCacheQueryParam = "flush_cache"

	// logIndexQueryParam selects, on the tracker's REST and WebSocket endpoints, which of the
	// tx's BridgeEvents to track by the index of its log (see types.BridgeRequest.LogIndex).
	// Optional: without it the tx must have emitted a single BridgeEvent
	logIndexQueryParam = "log_index"

	// pageNumberQueryParam/pageSizeQueryParam paginate the activity endpoints' result, same
	// parameter names and 1-based page numbering as the bridge service's own paginated
	// endpoints (see bridgeservice.pageNumberParam/pageSizeParam)
	pageNumberQueryParam = "page_number"
	pageSizeQueryParam   = "page_size"

	// queryValueTrue is the only value that turns on a boolean query flag (includeTracking,
	// flush_cache): anything else, including its absence, is treated as false
	queryValueTrue = "true"

	decimalBase   = 10
	uint32BitSize = 32
)

// API is the HTTP service of the bridge tracker: the REST and WebSocket endpoints served on
// the shared HTTP server. Each endpoint's business logic is built once, at construction time,
// into its own command/handler object below — the API struct only wires routes to them, it
// does not hold the supervised registry, logger or instance identity itself.
type API struct {
	getTxStatusCmd *getTxStatusCommand
	healthCmd      *healthCommand
	wsHandler      *wsHandler
	// activityFromCmd serves GET /activity/from/{from_address} and activityTxnSenderCmd
	// GET /activity/txn_sender/{txn_sender}: the same command over the same registry, each
	// parameterised by its route's lookup kind (see domain.ActivityLookupKind); both nil (when
	// NewAPI is given a nil activity) leaves both routes unregistered entirely — see RegisterRoutes
	activityFromCmd      *activityCommand
	activityTxnSenderCmd *activityCommand
	// bridgeAddressCmd serves GET /bridge-address and GET /bridge-address/{network_id}; nil
	// (when NewAPI is given a nil bridgeAddressResolver) leaves both routes unregistered
	// entirely — see RegisterRoutes
	bridgeAddressCmd *bridgeAddressCommand
}

// NewAPI returns the tracker HTTP service serving the given supervised registry.
// registerResolveTimeout is how long GetTxStatus waits, the first time a tx is registered, for
// the tracking engine's immediate resolution attempt to produce an update before answering (see
// getTxStatusCommand); <= 0 disables the wait. activityRegisterResolveTimeout is the same idea
// for the activity endpoints' first request for a freshly registered owner (see activityCommand);
// <= 0 disables that wait. activityPollInterval is the activity engine's own background refresh
// cadence, reported as the Retry-After value of a 503 response when that
// wait elapses with nothing ready yet. cors governs which origins may open the WebSocket
// endpoint (see wsHandler). activity may be nil, in which case neither
// GET /activity/from/{from_address} nor GET /activity/txn_sender/{txn_sender} is registered at all
// (see RegisterRoutes).
// bridgeAddressResolver may be nil, in which case neither GET /bridge-address nor
// GET /bridge-address/{network_id} is registered at all (see RegisterRoutes). pendingLister may
// be nil, in which case the health endpoint simply omits pending_networks. developerMode enables
// the flush_cache query parameter on the four endpoints that accept it (see
// flushCacheRequested); false, the production setting, makes them ignore it. claimStates may be
// nil; set, the tracker endpoints' flush also forces a fresh claim check (see flushTracking).
func NewAPI(
	logger aggkitcommon.Logger,
	configSHA1 string,
	supervised domain.SupervisedRegistry,
	activity domain.ActivityRegistry,
	bridgeAddressResolver domain.BridgeAddressResolver,
	registerResolveTimeout time.Duration,
	activityRegisterResolveTimeout time.Duration,
	activityPollInterval time.Duration,
	cors aggkitcommon.CORSConfig,
	pendingLister PendingNetworksLister,
	developerMode bool,
	claimStates ClaimStateInvalidator,
) *API {
	api := &API{
		getTxStatusCmd: &getTxStatusCommand{
			supervised: supervised, resolveTimeout: registerResolveTimeout, developerMode: developerMode,
			claimStates: claimStates,
		},
		healthCmd: &healthCommand{
			// instanceID is a UUID generated at startup, exposed by the health endpoint to
			// tell instances (and restarts of the same instance) apart; startDate is the
			// instant that identity came into being, which is what pending_networks is relative to
			instanceID:    uuid.NewString(),
			startDate:     time.Now().UTC(),
			configSHA1:    configSHA1,
			pendingLister: pendingLister,
		},
		wsHandler: newWSHandler(logger, supervised, cors, developerMode, claimStates),
	}
	if activity != nil {
		newActivityCmd := func(kind domain.ActivityLookupKind) *activityCommand {
			return &activityCommand{
				kind: kind, registry: activity, resolveTimeout: activityRegisterResolveTimeout,
				pollInterval: activityPollInterval, developerMode: developerMode,
			}
		}
		api.activityFromCmd = newActivityCmd(domain.ActivityLookupFrom)
		api.activityTxnSenderCmd = newActivityCmd(domain.ActivityLookupTxnSender)
	}
	if bridgeAddressResolver != nil {
		api.bridgeAddressCmd = &bridgeAddressCommand{resolver: bridgeAddressResolver}
	}
	return api
}

// ClaimStateInvalidator is the optional port the tracker endpoints' flush_cache uses to make the
// next claim check of the flushed bridge go on-chain (see bridgetracker.ClaimStateCache)
type ClaimStateInvalidator interface {
	// InvalidateBridge makes the next tracker read of bridge's claim state ask on-chain again
	InvalidateBridge(bridge *domain.BridgeInfo)
}

// flushTracking discards the tracker's cached state for id: its supervised entry and, when the
// bridge is resolved and claimStates is set, the freshness of its shared claim state, so the
// tracking is resolved from scratch, isClaimed() included
func flushTracking(supervised domain.SupervisedRegistry, claimStates ClaimStateInvalidator, id domain.TrackingID) {
	if claimStates != nil {
		if tracking, err := supervised.Get(id, false); err == nil && tracking != nil {
			claimStates.InvalidateBridge(tracking.Info())
		}
	}
	supervised.Forget(id)
}

// flushCacheRequested reports whether the request asks to discard the cached state behind it
// (flush_cache=true) and the service is allowed to do it. flush_cache is a debugging aid, so it
// is only honored in developer mode (bridgetracker.Config.DeveloperMode); otherwise the parameter
// is ignored, whatever its value, and the request is served from the cache like any other
func flushCacheRequested(c *gin.Context, developerMode bool) bool {
	return developerMode && c.Query(flushCacheQueryParam) == queryValueTrue
}

// RegisterRoutes registers all bridge tracker routes on router. Route-level documentation
// (see swagger.json/swagger.yaml, generated via `make generate-swagger-docs`) lives on the
// actual handler each route dispatches to: getTxStatusCommand.Execute, healthCommand.Execute,
// wsHandler.TxStatusWSHandler, and API.activityFrom/API.activityTxnSender (one documented handler
// per activity route, both running the same activityCommand)
func (a *API) RegisterRoutes(router gin.IRouter) {
	trackerGroup := router.Group(TrackerV1Prefix)
	{
		trackerGroup.GET("/health", func(c *gin.Context) { runCommand(c, a.healthCmd) })
		trackerGroup.GET("/network/:"+networkIDParam+"/tx/:"+txHashParam,
			func(c *gin.Context) { runCommand(c, a.getTxStatusCmd) })
		trackerGroup.GET("/network/:"+networkIDParam+"/tx/:"+txHashParam+"/ws", a.wsHandler.TxStatusWSHandler)
		if a.activityFromCmd != nil {
			trackerGroup.GET("/activity/from/:"+fromAddressParam, a.activityFrom)
			trackerGroup.GET("/activity/txn_sender/:"+txnSenderParam, a.activityTxnSender)
		}
		if a.bridgeAddressCmd != nil {
			trackerGroup.GET("/bridge-address",
				func(c *gin.Context) { runCommand(c, a.bridgeAddressCmd) })
			trackerGroup.GET("/bridge-address/:"+networkIDParam,
				func(c *gin.Context) { runCommand(c, a.bridgeAddressCmd) })
		}

		// Swagger docs endpoint. InstanceName must match the docs package's own
		// SwaggerInfobridgetracker.InstanceName() (see bridgetracker/api/docs/bridgetracker_docs.go,
		// generated with `make generate-swagger-docs`'s --instanceName bridgetracker) — the
		// default ("swagger") collides with bridgeservice/docs' own swag.Register call once both
		// packages are linked into the same binary (as they are here), which panics at process
		// start.
		trackerGroup.GET("/swagger/*any", ginswagger.WrapHandler(
			swaggerfiles.Handler,
			ginswagger.InstanceName(docs.SwaggerInfobridgetracker.InstanceName()),
		))

		// Redirect to the Swagger UI
		trackerGroup.GET("/swagger", func(ctx *gin.Context) {
			ctx.Redirect(http.StatusFound, TrackerV1Prefix+"/swagger/index.html")
		})
	}
}

// command is the interface every bridgetracker API command implements: it runs its business
// logic against the request and returns the HTTP status code and body to write, or the
// ErrorData to write instead
type command interface {
	// Execute returns the status and the body to write (obj nil: no body), or errData
	Execute(c *gin.Context) (code int, obj any, errData *types.ErrorData)
}

// runCommand executes cmd and writes its result (or error) as the gin response. A nil obj with
// no error is a response with no body (e.g. the activity endpoint's 304 Not Modified): only the
// status and the headers the command set are written
func runCommand(c *gin.Context, cmd command) {
	code, obj, errData := cmd.Execute(c)
	if errData != nil {
		c.JSON(errData.Code, errData)
		return
	}
	if obj == nil {
		c.Status(code)
		c.Writer.WriteHeaderNow()
		return
	}
	c.JSON(code, obj)
}

// parseBridgeRequest builds a BridgeRequest from the network_id and tx_hash path parameters
// plus the optional log_index query parameter
func parseBridgeRequest(c *gin.Context) (*types.BridgeRequest, error) {
	networkID, err := strconv.ParseUint(c.Param(networkIDParam), decimalBase, uint32BitSize)
	if err != nil {
		return nil, fmt.Errorf("invalid %s parameter", networkIDParam)
	}

	txHashStr := c.Param(txHashParam)
	if !common.IsHexHash(txHashStr) {
		return nil, fmt.Errorf("invalid %s parameter", txHashParam)
	}

	req := &types.BridgeRequest{
		NetworkID: uint32(networkID),
		TxHash:    common.HexToHash(txHashStr),
	}
	if logIndexStr, ok := c.GetQuery(logIndexQueryParam); ok {
		logIndex, err := strconv.ParseUint(logIndexStr, decimalBase, uint32BitSize)
		if err != nil {
			return nil, fmt.Errorf("invalid %s parameter", logIndexQueryParam)
		}
		idx := uint32(logIndex)
		req.LogIndex = &idx
	}
	return req, nil
}

// trackingIDFrom builds the TrackingID a BridgeRequest asks for: tx-only unless it selects a
// log index
func trackingIDFrom(req *types.BridgeRequest) domain.TrackingID {
	id := domain.TrackingID{NetworkID: req.NetworkID, TxHash: req.TxHash}
	if req.LogIndex != nil {
		id.Log = domain.LogIndex(*req.LogIndex)
	}
	return id
}
