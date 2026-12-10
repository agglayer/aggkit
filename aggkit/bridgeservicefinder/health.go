package bridgeservicefinder

import (
	"context"
	"net/http"
	"strings"
	"time"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
)

// httpHealthChecker is the default HealthChecker. It issues an HTTP GET against baseURL + the
// network's health path, carrying the network's headers, and reports healthy iff the response
// status is in the 2xx range. The underlying http.Client and its per-request timeout are injectable
// so tests can stub behaviour.
type httpHealthChecker struct {
	client *http.Client
	// authClient is client for the probes that carry headers: it refuses a redirect to another
	// origin, which would otherwise receive them (see aggkitcommon.RefuseCrossOriginRedirect).
	authClient *http.Client
	// cfg gives the per-network health path and headers (healthCheckPathFor / bridgeHeadersFor).
	cfg     Config
	timeout time.Duration
	logger  aggkitcommon.Logger
}

// newHTTPHealthChecker builds the default HealthChecker out of cfg: HealthCheckPath,
// HealthCheckPaths, HealthCheckTimeout and BridgeHeaders (with BridgeURLs). If client is nil a client
// with the configured timeout is created.
func newHTTPHealthChecker(client *http.Client, cfg Config, logger aggkitcommon.Logger) *httpHealthChecker {
	timeout := cfg.HealthCheckTimeout.Duration
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	authClient := *client
	authClient.CheckRedirect = aggkitcommon.RefuseCrossOriginRedirect

	return &httpHealthChecker{
		client:     client,
		authClient: &authClient,
		cfg:        cfg,
		timeout:    timeout,
		logger:     logger,
	}
}

// IsHealthy reports whether the bridge service of networkID reachable at baseURL is healthy. It
// never blocks longer than its configured timeout and returns false (rather than an error) for any
// failure so callers can use the boolean directly in the health-gating rule. The network's headers
// are only sent when baseURL is the URL the config sets for it (see Config.bridgeHeadersFor), and
// they are never logged.
func (h *httpHealthChecker) IsHealthy(ctx context.Context, networkID uint32, baseURL string) bool {
	if baseURL == "" {
		return false
	}

	reqCtx := ctx
	if h.timeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, h.timeout)
		defer cancel()
	}

	target := strings.TrimRight(baseURL, "/") + h.cfg.healthCheckPathFor(networkID)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, http.NoBody)
	if err != nil {
		h.logger.Debugf("failed to build health check request for %s: %v", target, err)
		return false
	}

	client := h.client
	if headers := h.cfg.bridgeHeadersFor(networkID, baseURL); len(headers) > 0 {
		headers.Apply(req.Header)
		client = h.authClient
	}

	resp, err := client.Do(req)
	if err != nil {
		h.logger.Debugf("health check request to %s failed: %v", target, err)
		return false
	}
	defer resp.Body.Close()

	healthy := resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices
	if !healthy {
		h.logger.Debugf("health check to %s returned non-2xx status %d", target, resp.StatusCode)
	}

	return healthy
}
