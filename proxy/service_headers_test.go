package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/agglayer/aggkit/bridgeservicefinder"
	aggkitcommon "github.com/agglayer/aggkit/common"
	"github.com/stretchr/testify/require"
)

const (
	testAPIKeyHeader = "X-API-Key"
	testAPIKey       = "s3cr3t-value"
)

// headersResolver is a fixed networkID -> NetworkURLs NetworkURLResolver, for tests that need the
// bridge service headers fakeResolver cannot carry
type headersResolver map[uint32]bridgeservicefinder.NetworkURLs

func (h headersResolver) GetURL(networkID uint32) (bridgeservicefinder.NetworkURLs, error) {
	urls, ok := h[networkID]
	if !ok {
		return bridgeservicefinder.NetworkURLs{},
			fmt.Errorf("%w: %d", bridgeservicefinder.ErrURLNotFound, networkID)
	}
	return urls, nil
}

// authBackend stands in for a bridge service behind an authenticating reverse proxy: 401 without
// the API key. It records the X-API-Key values of every request and, to prove the proxy never
// lets the secret back out, echoes the key it received in a response header
type authBackend struct {
	*httptest.Server

	mu      sync.Mutex
	apiKeys [][]string
}

func newAuthBackend(t *testing.T) *authBackend {
	t.Helper()
	b := &authBackend{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.apiKeys = append(b.apiKeys, r.Header.Values(testAPIKeyHeader))
		b.mu.Unlock()

		for _, value := range r.Header.Values(testAPIKeyHeader) {
			w.Header().Add(testAPIKeyHeader, value)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get(testAPIKeyHeader) != testAPIKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		_, _ = w.Write([]byte(`{"path":"` + r.URL.Path + `"}`))
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *authBackend) received() [][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([][]string(nil), b.apiKeys...)
}

// forward sends a request to the proxy with the given client headers and returns the response
// (status, headers, body)
func forward(
	t *testing.T, server *httptest.Server, method, path string, clientHeaders http.Header,
) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, http.NoBody)
	require.NoError(t, err)
	for name, values := range clientHeaders {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(body)
}

// TestForwardHandlerSendsNetworkHeaders checks the requests forwarded to a bridge service behind
// an authenticating reverse proxy served under a path prefix: they carry the headers of their
// network on every forwarded route and method
func TestForwardHandlerSendsNetworkHeaders(t *testing.T) {
	backend := newAuthBackend(t)
	server, _ := newTestProxy(t, headersResolver{
		1: {BridgeURL: backend.URL + "/prefix", BridgeHeaders: aggkitcommon.HTTPHeaders{"x-api-key": testAPIKey}},
	})

	// the routes of the manual-claim flow, among others
	for _, route := range []string{
		"/bridge/v1/l1-info-tree-index", "/bridge/v1/injected-l1-info-leaf", "/bridge/v1/claim-proof",
		"/bridge/v1/bridges",
	} {
		status, headers, body := forward(t, server, http.MethodGet, route+"?network_id=1", nil)
		require.Equal(t, http.StatusOK, status, route)
		require.JSONEq(t, `{"path":"/prefix`+route+`"}`, body)
		require.Empty(t, headers.Values(testAPIKeyHeader), "%s: the key must not be echoed to the client", route)
	}
	status, headers, _ := forward(t, server, http.MethodHead, "/bridge/v1/bridges?network_id=1", nil)
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, headers.Values(testAPIKeyHeader))

	received := backend.received()
	require.Len(t, received, 5)
	for _, apiKeys := range received {
		require.Equal(t, []string{testAPIKey}, apiKeys)
	}
}

// TestForwardHandlerClientCannotOverrideNetworkHeaders checks that a header of the same name sent
// by the client is dropped: it neither replaces the configured value nor travels next to it, and
// nothing of it or of the configured value comes back
func TestForwardHandlerClientCannotOverrideNetworkHeaders(t *testing.T) {
	backend := newAuthBackend(t)
	server, _ := newTestProxy(t, headersResolver{
		1: {BridgeURL: backend.URL, BridgeHeaders: aggkitcommon.HTTPHeaders{testAPIKeyHeader: testAPIKey}},
	})

	for _, clientHeaders := range []http.Header{
		{"X-Api-Key": {"from-the-client"}},
		{"X-Api-Key": {"from-the-client", "another-one"}},
		{"X-Api-Key": {""}},
		{"x-api-key": {"non-canonical-name"}}, // a raw map key: sent as written, canonicalized by the server
	} {
		status, headers, body := forward(t, server, http.MethodGet, "/bridge/v1/bridges?network_id=1", clientHeaders)
		require.Equal(t, http.StatusOK, status, "%v", clientHeaders)
		require.Empty(t, headers.Values(testAPIKeyHeader), "%v", clientHeaders)
		require.NotContains(t, body, testAPIKey)
	}
	for _, apiKeys := range backend.received() {
		require.Equal(t, []string{testAPIKey}, apiKeys, "only the configured value reaches the bridge service")
	}
}

// TestForwardHandlerNetworkHeadersOnlyToTheirNetwork checks that the headers of a network are not
// sent to the bridge service of another one, even one resolved to the same URL, and that a network
// without headers is forwarded exactly as before (client headers included)
func TestForwardHandlerNetworkHeadersOnlyToTheirNetwork(t *testing.T) {
	authenticated := newAuthBackend(t)
	plain := newAuthBackend(t)
	server, svc := newTestProxy(t, headersResolver{
		1: {BridgeURL: authenticated.URL, BridgeHeaders: aggkitcommon.HTTPHeaders{testAPIKeyHeader: testAPIKey}},
		2: {BridgeURL: plain.URL},
		3: {BridgeURL: authenticated.URL},
	})

	status, _, _ := forward(t, server, http.MethodGet, "/bridge/v1/bridges?network_id=1", nil)
	require.Equal(t, http.StatusOK, status)

	status, _, _ = forward(t, server, http.MethodGet, "/bridge/v1/bridges?network_id=2", nil)
	require.Equal(t, http.StatusUnauthorized, status, "no headers configured: none sent")
	require.Equal(t, [][]string{nil}, plain.received())

	status, _, _ = forward(t, server, http.MethodGet, "/bridge/v1/bridges?network_id=3", nil)
	require.Equal(t, http.StatusUnauthorized, status, "same URL as network 1, but not its headers")
	require.Equal(t, [][]string{{testAPIKey}, nil}, authenticated.received())

	// unchanged behaviour for a network without headers: what the client sends is relayed as is
	status, headers, _ := forward(t, server, http.MethodGet, "/bridge/v1/bridges?network_id=2",
		http.Header{"X-Api-Key": {"from-the-client"}})
	require.Equal(t, http.StatusUnauthorized, status)
	require.Equal(t, []string{"from-the-client"}, plain.received()[1])
	require.Equal(t, []string{"from-the-client"}, headers.Values(testAPIKeyHeader))

	require.Len(t, svc.proxies, 3, "one proxy per network and URL")
}
