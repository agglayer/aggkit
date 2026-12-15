package sources

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/stretchr/testify/require"
)

// headerRecordingBridgeService is a bridge service stand-in recording the X-API-Key values of
// every request it receives
type headerRecordingBridgeService struct {
	*httptest.Server

	mu      sync.Mutex
	apiKeys [][]string
}

func newHeaderRecordingBridgeService(t *testing.T) *headerRecordingBridgeService {
	t.Helper()
	s := &headerRecordingBridgeService{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.apiKeys = append(s.apiKeys, r.Header.Values("X-API-Key"))
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *headerRecordingBridgeService) received() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]string(nil), s.apiKeys...)
}

// TestBridgeServiceClientsSendNetworkHeaders checks that every bridge service client the sources
// build carries the headers the finder resolves for its network, and only those: a network without
// headers sends none, and two networks never share a client, not even when they resolve to the
// same URL
func TestBridgeServiceClientsSendNetworkHeaders(t *testing.T) {
	const keyOfNetwork1, keyOfNetwork3 = "key-of-network-1", "key-of-network-3"
	authenticated := newHeaderRecordingBridgeService(t)
	plain := newHeaderRecordingBridgeService(t)
	shared := newHeaderRecordingBridgeService(t)

	services := newBridgeServiceClients(staticURLs{
		1: {BridgeURL: authenticated.URL, BridgeHeaders: aggkitcommon.HTTPHeaders{"x-api-key": keyOfNetwork1}},
		2: {BridgeURL: plain.URL},
		3: {BridgeURL: shared.URL, BridgeHeaders: aggkitcommon.HTTPHeaders{"X-API-Key": keyOfNetwork3}},
		4: {BridgeURL: shared.URL},
	}, 0)

	call := func(networkID uint32) {
		t.Helper()
		c, err := services.aggkitBridgeClientFor(networkID)
		require.NoError(t, err)
		_, err = c.GetSyncStatus(t.Context())
		require.NoError(t, err)
	}

	call(1)
	call(1)
	require.Equal(t, [][]string{{keyOfNetwork1}, {keyOfNetwork1}}, authenticated.received())

	call(2)
	require.Equal(t, [][]string{nil}, plain.received(), "a network without headers sends none")

	call(3)
	call(4)
	call(3)
	require.Equal(t, [][]string{{keyOfNetwork3}, nil, {keyOfNetwork3}}, shared.received(),
		"same URL, different networks: each one sends its own headers")

	first, err := services.aggkitBridgeClientFor(1)
	require.NoError(t, err)
	again, err := services.aggkitBridgeClientFor(1)
	require.NoError(t, err)
	require.Same(t, first, again, "the client of a network is cached")

	// the l1-info-tree-index of a mainnet-originated bridge is asked to the destination's instance:
	// it must carry the destination's headers
	c, err := services.l1InfoTreeIndexClientFor(MainnetNetworkID, 1)
	require.NoError(t, err)
	require.Same(t, first, c)
}
