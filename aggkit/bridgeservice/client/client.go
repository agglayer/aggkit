package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgeservice/feeestimate"
	"github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/ethereum/go-ethereum/common"
)

// ErrNotFound is returned when a resource is not found (HTTP 404)
var ErrNotFound = errors.New("not found")

// HTTPStatusError is the error the client returns when the bridge service answers a status
// other than 200 (404 answers on the doRequestAllowNotFound paths surface ErrNotFound instead).
// It exposes the HTTP status code so callers can act on the status semantics: e.g. the fee
// estimate endpoints answer 400 for a bad parameter and 503 when an estimate is unavailable
// (fail closed), which callers should treat as "no quote for this route" rather than a hard
// failure. Body holds the raw response body, the {"error": "..."} JSON the service writes for
// its errors. Error() keeps the client's historical message format, which log redaction also
// matches on (see common/redact.go).
type HTTPStatusError struct {
	StatusCode int
	Body       string
}

// Error returns the status code and the raw response body, in the client's historical format.
func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("unexpected status code %d: %s", e.StatusCode, e.Body)
}

const (
	// DefaultTimeout is the default HTTP client timeout
	DefaultTimeout = 30 * time.Second
)

// Client is a client for the bridgeservice REST API
type Client struct {
	baseURL    string
	httpClient *http.Client
	// headers are the extra headers sent on every request (see Config.Headers)
	headers aggkitcommon.HTTPHeaders
}

// Config contains configuration for the client
type Config struct {
	BaseURL string
	Timeout time.Duration
	// Headers are extra HTTP headers sent on every request, for a bridge service that sits behind
	// an authenticating reverse proxy (e.g. "X-API-Key"). Their values are secrets: the client never
	// logs them, and it refuses a redirect to another scheme or host, which would otherwise receive
	// them (see aggkitcommon.RefuseCrossOriginRedirect). Names are sent in their canonical form
	// (http.CanonicalHeaderKey). The caller validates them (aggkitcommon.HTTPHeaders.Validate).
	// Empty (the default) sends no extra header and follows redirects as before
	Headers aggkitcommon.HTTPHeaders
}

// New creates a new bridgeservice client
func New(cfg Config) *Client {
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}

	httpClient := &http.Client{
		Timeout: cfg.Timeout,
	}
	if len(cfg.Headers) > 0 {
		httpClient.CheckRedirect = aggkitcommon.RefuseCrossOriginRedirect
	}

	return &Client{
		baseURL:    strings.TrimSuffix(cfg.BaseURL, "/"),
		httpClient: httpClient,
		headers:    cfg.Headers.Clone(),
	}
}

// newGetRequest builds the GET request of path, with the headers every request carries
func (c *Client) newGetRequest(ctx context.Context, path string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	c.headers.Apply(req.Header)

	return req, nil
}

// GetBridgesParams contains parameters for GetBridges
type GetBridgesParams struct {
	NetworkID    uint32
	PageNumber   *uint32
	PageSize     *uint32
	DepositCount *uint64
	FromAddress  *string
	// TxnSender filters by the sender of the bridge transaction (tx.from), unlike FromAddress, which is the
	// direct caller of the bridge contract: both differ when the bridge is made through an intermediate contract
	TxnSender  *string
	NetworkIDs []uint32
}

// GetClaimsParams contains parameters for GetClaims
type GetClaimsParams struct {
	NetworkID        uint32
	PageNumber       *uint32
	PageSize         *uint32
	NetworkIDs       []uint32
	IncludeAllFields *bool
	GlobalIndex      *big.Int
}

// GetUnsetClaimsParams contains parameters for GetUnsetClaims
type GetUnsetClaimsParams struct {
	PageNumber  *int
	PageSize    *int
	GlobalIndex *big.Int
}

// GetSetClaimsParams contains parameters for GetSetClaims
type GetSetClaimsParams struct {
	PageNumber  *int
	PageSize    *int
	GlobalIndex *big.Int
}

// GetTokenMappingsParams contains parameters for GetTokenMappings
type GetTokenMappingsParams struct {
	NetworkID          int
	PageNumber         *int
	PageSize           *int
	OriginTokenAddress *string
}

// GetLegacyTokenMigrationsParams contains parameters for GetLegacyTokenMigrations
type GetLegacyTokenMigrationsParams struct {
	NetworkID  int
	PageNumber *int
	PageSize   *int
}

// GetRemoveGEREventsParams contains parameters for GetRemoveGEREvents
type GetRemoveGEREventsParams struct {
	GlobalExitRoot *string
	Limit          *int
}

// GetSettlementsParams contains parameters for GetSettlements
type GetSettlementsParams struct {
	PageNumber *uint32
	PageSize   *uint32
}

// HealthCheck performs a health check
func (c *Client) HealthCheck(ctx context.Context) (*types.HealthCheckResponse, error) {
	var resp types.HealthCheckResponse
	if err := c.doRequest(ctx, "/", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetBridges retrieves paginated bridge events
func (c *Client) GetBridges(ctx context.Context, params GetBridgesParams) (*types.BridgesResult, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(params.NetworkID), 10))

	if params.PageNumber != nil {
		query.Set("page_number", strconv.FormatUint(uint64(*params.PageNumber), 10))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.FormatUint(uint64(*params.PageSize), 10))
	}
	if params.DepositCount != nil {
		query.Set("deposit_count", strconv.FormatUint(*params.DepositCount, 10))
	}
	if params.FromAddress != nil {
		query.Set("from_address", *params.FromAddress)
	}
	if params.TxnSender != nil {
		query.Set("txn_sender", *params.TxnSender)
	}
	if len(params.NetworkIDs) > 0 {
		ids := make([]string, 0, len(params.NetworkIDs))
		for _, id := range params.NetworkIDs {
			ids = append(ids, strconv.FormatUint(uint64(id), 10))
		}
		query.Set("network_ids", strings.Join(ids, ","))
	}

	var resp types.BridgesResult
	if err := c.doRequest(ctx, "/bridge/v1/bridges?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("bridges", resp.Bridges); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetClaims retrieves paginated claims
func (c *Client) GetClaims(ctx context.Context, params GetClaimsParams) (*types.ClaimsResult, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(params.NetworkID), 10))

	if params.PageNumber != nil {
		query.Set("page_number", strconv.FormatUint(uint64(*params.PageNumber), 10))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.FormatUint(uint64(*params.PageSize), 10))
	}
	if len(params.NetworkIDs) > 0 {
		ids := make([]string, 0, len(params.NetworkIDs))
		for _, id := range params.NetworkIDs {
			ids = append(ids, strconv.FormatUint(uint64(id), 10))
		}
		query.Set("network_ids", strings.Join(ids, ","))
	}
	if params.IncludeAllFields != nil {
		query.Set("include_all_fields", strconv.FormatBool(*params.IncludeAllFields))
	}
	if params.GlobalIndex != nil {
		query.Set("global_index", params.GlobalIndex.String())
	}

	var resp types.ClaimsResult
	if err := c.doRequest(ctx, "/bridge/v1/claims?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("claims", resp.Claims); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetUnsetClaims retrieves unset claims (L2 only)
func (c *Client) GetUnsetClaims(ctx context.Context, params GetUnsetClaimsParams) (*types.UnsetClaimsResult, error) {
	query := url.Values{}

	if params.PageNumber != nil {
		query.Set("page_number", strconv.Itoa(*params.PageNumber))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.Itoa(*params.PageSize))
	}
	if params.GlobalIndex != nil {
		query.Set("global_index", params.GlobalIndex.String())
	}

	var resp types.UnsetClaimsResult
	if err := c.doRequest(ctx, "/bridge/v1/unset-claims?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("unset_claims", resp.UnsetClaims); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetSetClaims retrieves set claims (L2 only)
func (c *Client) GetSetClaims(ctx context.Context, params GetSetClaimsParams) (*types.SetClaimsResult, error) {
	query := url.Values{}

	if params.PageNumber != nil {
		query.Set("page_number", strconv.Itoa(*params.PageNumber))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.Itoa(*params.PageSize))
	}
	if params.GlobalIndex != nil {
		query.Set("global_index", params.GlobalIndex.String())
	}

	var resp types.SetClaimsResult
	if err := c.doRequest(ctx, "/bridge/v1/set-claims?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("set_claims", resp.SetClaims); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetTokenMappings retrieves token mappings
func (c *Client) GetTokenMappings(
	ctx context.Context, params GetTokenMappingsParams,
) (*types.TokenMappingsResult, error) {
	query := url.Values{}
	query.Set("network_id", strconv.Itoa(params.NetworkID))

	if params.PageNumber != nil {
		query.Set("page_number", strconv.Itoa(*params.PageNumber))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.Itoa(*params.PageSize))
	}
	if params.OriginTokenAddress != nil {
		query.Set("origin_token_address", *params.OriginTokenAddress)
	}

	var resp types.TokenMappingsResult
	if err := c.doRequest(ctx, "/bridge/v1/token-mappings?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("token_mappings", resp.TokenMappings); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetLegacyTokenMigrations retrieves legacy token migrations
func (c *Client) GetLegacyTokenMigrations(
	ctx context.Context, params GetLegacyTokenMigrationsParams,
) (*types.LegacyTokenMigrationsResult, error) {
	query := url.Values{}
	query.Set("network_id", strconv.Itoa(params.NetworkID))

	if params.PageNumber != nil {
		query.Set("page_number", strconv.Itoa(*params.PageNumber))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.Itoa(*params.PageSize))
	}

	var resp types.LegacyTokenMigrationsResult
	if err := c.doRequest(ctx, "/bridge/v1/legacy-token-migrations?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("legacy_token_migrations", resp.TokenMigrations); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetL1InfoTreeIndex retrieves the L1 Info Tree index for a bridge
//
// Uses doRequestAllowNotFound: when the deposit has not yet been indexed by the relevant
// syncers, the endpoint returns HTTP 404, surfaced here as ErrNotFound so callers can treat it
// as "retry later" rather than a hard error.
func (c *Client) GetL1InfoTreeIndex(ctx context.Context, networkID, depositCount int) (uint32, error) {
	query := url.Values{}
	query.Set("network_id", strconv.Itoa(networkID))
	query.Set("deposit_count", strconv.Itoa(depositCount))

	var index uint32
	if err := c.doRequestAllowNotFound(ctx, "/bridge/v1/l1-info-tree-index?"+query.Encode(), &index); err != nil {
		return 0, err
	}
	return index, nil
}

// GetInjectedL1InfoLeaf retrieves an injected L1 info tree leaf.
//
// Uses doRequestAllowNotFound: when the destination network has not yet injected a global exit
// root covering the requested leaf index, the endpoint returns HTTP 404, surfaced here as
// ErrNotFound so callers can treat it as "retry later" rather than a hard error.
func (c *Client) GetInjectedL1InfoLeaf(
	ctx context.Context, networkID, leafIndex int,
) (*types.L1InfoTreeLeafResponse, error) {
	query := url.Values{}
	query.Set("network_id", strconv.Itoa(networkID))
	query.Set("leaf_index", strconv.Itoa(leafIndex))

	var resp types.L1InfoTreeLeafResponse
	if err := c.doRequestAllowNotFound(ctx, "/bridge/v1/injected-l1-info-leaf?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetL1InfoTreeLeafByGER retrieves the L1 info tree leaf for the given Global Exit Root. The L1
// info tree only exists on L1, so this must always be called against the L1 bridge service
// (networkID 0).
//
// Uses doRequestAllowNotFound: a GER not yet part of the L1 info tree (e.g. still propagating)
// answers HTTP 404, surfaced here as ErrNotFound so callers can treat it as "retry later".
func (c *Client) GetL1InfoTreeLeafByGER(ctx context.Context, ger string) (*types.L1InfoTreeLeafResponse, error) {
	query := url.Values{}
	query.Set("network_id", strconv.Itoa(0))
	query.Set("global_exit_root", ger)

	var resp types.L1InfoTreeLeafResponse
	if err := c.doRequestAllowNotFound(ctx, "/bridge/v1/l1-info-tree-leaf-by-ger?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetClaimProof retrieves Merkle proofs for claim verification
//
// Uses doRequestAllowNotFound: when the underlying syncers have not yet indexed the data needed
// to build the proof, the endpoint returns HTTP 404, surfaced here as ErrNotFound so callers can
// treat it as "retry later" rather than a hard error.
func (c *Client) GetClaimProof(
	ctx context.Context, networkID, leafIndex, depositCount uint32,
) (*types.ClaimProof, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(networkID), 10))
	query.Set("leaf_index", strconv.FormatUint(uint64(leafIndex), 10))
	query.Set("deposit_count", strconv.FormatUint(uint64(depositCount), 10))

	var resp types.ClaimProof
	if err := c.doRequestAllowNotFound(ctx, "/bridge/v1/claim-proof?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetRootByLER resolves ler to the position (deposit-count index) it had in networkID's local
// exit tree when it was computed, letting a caller order two LERs (or compare a known deposit
// count against one) without walking or syncing the whole tree itself.
//
// Uses doRequestAllowNotFound: an unresolved ler (not synced yet by networkID's bridge service)
// results in ErrNotFound, which callers should treat as "retry later" rather than a hard error.
func (c *Client) GetRootByLER(ctx context.Context, networkID uint32, ler string) (*types.RootByLERResponse, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(networkID), 10))
	query.Set("ler", ler)

	var resp types.RootByLERResponse
	if err := c.doRequestAllowNotFound(ctx, "/bridge/v1/root-by-ler?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetSettlements retrieves a paginated list of the L1 events that settled a new local exit root
// for the network this bridge-service instance is bound to (see issue #1817), most recent first.
//
// Uses doRequestAllowNotFound: an older bridge-service instance that predates this endpoint
// answers HTTP 404 (no such route), surfaced here as ErrNotFound so callers can fall back to
// reading the same history straight off L1 instead (see bridgetracker/sources.CertificateSource.
// EarliestSettlementTxCovering).
func (c *Client) GetSettlements(ctx context.Context, params GetSettlementsParams) (*types.SettlementsResult, error) {
	query := url.Values{}
	if params.PageNumber != nil {
		query.Set("page_number", strconv.FormatUint(uint64(*params.PageNumber), 10))
	}
	if params.PageSize != nil {
		query.Set("page_size", strconv.FormatUint(uint64(*params.PageSize), 10))
	}

	var resp types.SettlementsResult
	if err := c.doRequestAllowNotFound(ctx, "/bridge/v1/settlements?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("settlements", resp.Settlements); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetLastReorgEvent retrieves the last reorganization event
func (c *Client) GetLastReorgEvent(ctx context.Context, networkID int) (*bridgesync.LastReorg, error) {
	query := url.Values{}
	query.Set("network_id", strconv.Itoa(networkID))

	var resp bridgesync.LastReorg
	if err := c.doRequest(ctx, "/bridge/v1/last-reorg-event?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetSyncStatus retrieves the bridge synchronization status
func (c *Client) GetSyncStatus(ctx context.Context) (*types.SyncStatus, error) {
	var resp types.SyncStatus
	if err := c.doRequest(ctx, "/bridge/v1/sync-status", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetRemoveGEREvents retrieves removed GER (Global Exit Root) events
func (c *Client) GetRemoveGEREvents(
	ctx context.Context, params GetRemoveGEREventsParams,
) (*types.RemoveGEREventsResult, error) {
	query := url.Values{}

	if params.GlobalExitRoot != nil {
		query.Set("global_exit_root", *params.GlobalExitRoot)
	}
	if params.Limit != nil {
		query.Set("limit", strconv.Itoa(*params.Limit))
	}

	var resp types.RemoveGEREventsResult
	if err := c.doRequest(ctx, "/bridge/v1/removed-gers?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("remove_ger_events", resp.RemoveGEREvents); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetBridgesByContentParams holds the content fields for GetBridgesByContent
type GetBridgesByContentParams struct {
	NetworkID          uint32
	LeafType           uint8
	OriginAddress      string
	DestinationNetwork uint32
	DestinationAddress string
	Amount             *big.Int
	Metadata           []byte
}

// GetClaimsByGER retrieves all claims matching the given global exit root (0x-prefixed hex hash)
// for the specified network (0 for L1, L2 network ID otherwise).
func (c *Client) GetClaimsByGER(ctx context.Context, networkID uint32, ger string) (*types.ClaimsByGERResult, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(networkID), 10))
	query.Set("global_exit_root", ger)

	var resp types.ClaimsByGERResult
	if err := c.doRequest(ctx, "/bridge/v1/claims-by-ger?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("claims", resp.Claims); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetBridgeByDepositCount retrieves the bridge for the given network and deposit count.
// Returns ErrNotFound if the bridge does not exist in bridge or bridge_archive.
func (c *Client) GetBridgeByDepositCount(
	ctx context.Context, networkID uint32, depositCount uint32,
) (*types.BridgeResponse, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(networkID), 10))
	query.Set("deposit_count", strconv.FormatUint(uint64(depositCount), 10))

	var resp types.BridgeResponse
	if err := c.doRequestAllowNotFound(ctx, "/bridge/v1/bridge-by-deposit-count?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetBridgesByContent retrieves bridges matching the given content fields for the specified network.
func (c *Client) GetBridgesByContent(
	ctx context.Context, params GetBridgesByContentParams,
) (*types.BridgesByContentResult, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(params.NetworkID), 10))
	query.Set("leaf_type", strconv.FormatUint(uint64(params.LeafType), 10))
	query.Set("origin_address", params.OriginAddress)
	query.Set("destination_network", strconv.FormatUint(uint64(params.DestinationNetwork), 10))
	query.Set("destination_address", params.DestinationAddress)
	if params.Amount != nil {
		query.Set("amount", params.Amount.String())
	} else {
		query.Set("amount", "0")
	}
	if len(params.Metadata) > 0 {
		query.Set("metadata", "0x"+hex.EncodeToString(params.Metadata))
	}

	var resp types.BridgesByContentResult
	if err := c.doRequest(ctx, "/bridge/v1/bridges-by-content?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	if err := requireNoNullEntries("bridges", resp.Bridges); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetClaimFeeEstimate retrieves the fee estimate for claiming a token on the destination
// network networkID (0 = L1, or the instance's L2 id): the cost of the claimAsset tx the
// destination runs, reported as separate first-claim (wrapper deployment) and repeat-claim
// estimates, exactly one of which is applicable. originNetwork is the network the token is
// bridged from and originToken its address there (0x0 is the origin's native gas token).
//
// The endpoint fails closed: a bad parameter answers 400, and an estimate that cannot be
// computed (no samples yet, an RPC failure, or no estimator configured) answers 503. Both
// surface as *HTTPStatusError, so callers can read the status with errors.As and treat 503 as
// "no quote for this route" rather than a hard failure.
func (c *Client) GetClaimFeeEstimate(
	ctx context.Context, networkID, originNetwork uint32, originToken common.Address,
) (*feeestimate.ClaimFeeEstimateResponse, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(networkID), 10))
	query.Set("origin_network", strconv.FormatUint(uint64(originNetwork), 10))
	query.Set("origin_token_address", originToken.Hex())

	var resp feeestimate.ClaimFeeEstimateResponse
	if err := c.doRequest(ctx, "/bridge/v1/claim-fee-estimate?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetBridgeFeeEstimate retrieves the fee estimate for bridging a token out of the origin
// network networkID (0 = L1, or the instance's L2 id): the cost of the bridgeAsset tx the
// origin runs, one estimate per bridging mechanism (native, erc20_lock or wrapped_burn), with
// no per-token breakdown. token is the token address on the origin network; 0x0 is the native
// gas token.
//
// The endpoint fails closed: a bad parameter answers 400, and an estimate that cannot be
// computed (no samples yet for the mechanism, an RPC failure, or no estimator configured)
// answers 503. Both surface as *HTTPStatusError, so callers can read the status with errors.As
// and treat 503 as "no quote for this route" rather than a hard failure.
func (c *Client) GetBridgeFeeEstimate(
	ctx context.Context, networkID uint32, token common.Address,
) (*feeestimate.BridgeFeeEstimateResponse, error) {
	query := url.Values{}
	query.Set("network_id", strconv.FormatUint(uint64(networkID), 10))
	query.Set("token_address", token.Hex())

	var resp feeestimate.BridgeFeeEstimateResponse
	if err := c.doRequest(ctx, "/bridge/v1/bridge-fee-estimate?"+query.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// doRequest performs an HTTP GET request and decodes the response
func (c *Client) doRequest(ctx context.Context, path string, result interface{}) error {
	req, err := c.newGetRequest(ctx, path)
	if err != nil {
		return err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Body:       string(respBody),
		}
	}

	if result != nil {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}

	return nil
}

// doRequestAllowNotFound performs an HTTP GET request and decodes the response.
// Returns ErrNotFound for HTTP 404 responses instead of an error with status code.
func (c *Client) doRequestAllowNotFound(ctx context.Context, path string, result interface{}) error {
	req, err := c.newGetRequest(ctx, path)
	if err != nil {
		return err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}

	if resp.StatusCode != http.StatusOK {
		return &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Body:       string(respBody),
		}
	}

	if result != nil {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}

	return nil
}
