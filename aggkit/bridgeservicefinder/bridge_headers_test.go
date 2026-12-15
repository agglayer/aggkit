package bridgeservicefinder

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgeservicefinder/mocks"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/log"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	testAPIKeyHeader = "X-API-Key"
	testAPIKey       = "s3cr3t-value"
)

// probe is one request received by a test bridge service
type probe struct {
	path   string
	apiKey []string
}

// authBridgeService stands in for a bridge service behind an authenticating reverse proxy served
// under a path prefix: every route answers 401 without the API key, and with it only the routes of
// the bridge service exist ("/" is not one of them, it answers 404)
type authBridgeService struct {
	*httptest.Server

	mu     sync.Mutex
	probes []probe
}

func newAuthBridgeService(t *testing.T) *authBridgeService {
	t.Helper()
	s := &authBridgeService{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.probes = append(s.probes, probe{path: r.URL.Path, apiKey: r.Header.Values(testAPIKeyHeader)})
		s.mu.Unlock()

		if r.Header.Get(testAPIKeyHeader) != testAPIKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/prefix/bridge/v1/sync-status", "/prefix/health":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *authBridgeService) baseURL() string { return s.URL + "/prefix" }

func (s *authBridgeService) received() []probe {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]probe(nil), s.probes...)
}

func healthTestConfig() Config {
	return Config{
		HealthCheckPath:    DefaultHealthCheckPath,
		HealthCheckTimeout: types.Duration{Duration: 5 * time.Second},
	}
}

// TestHTTPHealthChecker_AuthenticatedBridgeService is the scenario of a bridge service behind an
// authenticating reverse proxy whose root answers 404: it is healthy only with the key AND a
// health path that exists.
func TestHTTPHealthChecker_AuthenticatedBridgeService(t *testing.T) {
	const networkID = uint32(7)
	headers := map[uint32]aggkitcommon.HTTPHeaders{networkID: {"x-api-key": testAPIKey}}

	testCases := []struct {
		name        string
		mutate      func(cfg *Config, baseURL string)
		wantHealthy bool
		wantPath    string
		wantKey     []string
	}{
		{
			name:     "no key, default path: 401",
			mutate:   func(*Config, string) {},
			wantPath: "/prefix/",
		},
		{
			name: "no key, overridden path: 401",
			mutate: func(cfg *Config, _ string) {
				cfg.HealthCheckPaths = map[uint32]string{networkID: "/bridge/v1/sync-status"}
			},
			wantPath: "/prefix/bridge/v1/sync-status",
		},
		{
			name: "key, default path: the root answers 404",
			mutate: func(cfg *Config, baseURL string) {
				cfg.BridgeURLs = map[uint32]string{networkID: baseURL}
				cfg.BridgeHeaders = headers
			},
			wantPath: "/prefix/",
			wantKey:  []string{testAPIKey},
		},
		{
			name: "wrong key, overridden path: 401",
			mutate: func(cfg *Config, baseURL string) {
				cfg.BridgeURLs = map[uint32]string{networkID: baseURL}
				cfg.BridgeHeaders = map[uint32]aggkitcommon.HTTPHeaders{networkID: {testAPIKeyHeader: "wrong"}}
				cfg.HealthCheckPaths = map[uint32]string{networkID: "/bridge/v1/sync-status"}
			},
			wantPath: "/prefix/bridge/v1/sync-status",
			wantKey:  []string{"wrong"},
		},
		{
			name: "key and overridden path: healthy",
			mutate: func(cfg *Config, baseURL string) {
				cfg.BridgeURLs = map[uint32]string{networkID: baseURL}
				cfg.BridgeHeaders = headers
				cfg.HealthCheckPaths = map[uint32]string{networkID: "/bridge/v1/sync-status"}
			},
			wantHealthy: true,
			wantPath:    "/prefix/bridge/v1/sync-status",
			wantKey:     []string{testAPIKey},
		},
		{
			name: "key and global path: healthy",
			mutate: func(cfg *Config, baseURL string) {
				cfg.BridgeURLs = map[uint32]string{networkID: baseURL}
				cfg.BridgeHeaders = headers
				cfg.HealthCheckPath = "/health"
			},
			wantHealthy: true,
			wantPath:    "/prefix/health",
			wantKey:     []string{testAPIKey},
		},
		{
			name: "the path override of another network is not used",
			mutate: func(cfg *Config, baseURL string) {
				cfg.BridgeURLs = map[uint32]string{networkID: baseURL}
				cfg.BridgeHeaders = headers
				cfg.HealthCheckPaths = map[uint32]string{networkID + 1: "/bridge/v1/sync-status"}
			},
			wantPath: "/prefix/",
			wantKey:  []string{testAPIKey},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			service := newAuthBridgeService(t)
			cfg := healthTestConfig()
			tc.mutate(&cfg, service.baseURL())
			require.NoError(t, cfg.Validate())

			checker := newHTTPHealthChecker(nil, cfg, testLogger())
			require.Equal(t, tc.wantHealthy, checker.IsHealthy(t.Context(), networkID, service.baseURL()))

			received := service.received()
			require.Len(t, received, 1)
			require.Equal(t, tc.wantPath, received[0].path)
			require.Equal(t, tc.wantKey, received[0].apiKey)
		})
	}
}

// TestHTTPHealthChecker_HeadersOnlyToTheirNetwork checks that the headers of a network are sent to
// the URL the config sets for that network and to nothing else.
func TestHTTPHealthChecker_HeadersOnlyToTheirNetwork(t *testing.T) {
	const withHeaders, withoutHeaders = uint32(1), uint32(2)
	authenticated := newAuthBridgeService(t)
	plain := newAuthBridgeService(t)
	elsewhere := newAuthBridgeService(t)

	cfg := healthTestConfig()
	cfg.BridgeURLs = map[uint32]string{withHeaders: authenticated.baseURL(), withoutHeaders: plain.baseURL()}
	cfg.BridgeHeaders = map[uint32]aggkitcommon.HTTPHeaders{withHeaders: {testAPIKeyHeader: testAPIKey}}
	cfg.HealthCheckPaths = map[uint32]string{withHeaders: "/health"}
	require.NoError(t, cfg.Validate())
	checker := newHTTPHealthChecker(nil, cfg, testLogger())

	require.True(t, checker.IsHealthy(t.Context(), withHeaders, authenticated.baseURL()))
	require.Equal(t, []probe{{path: "/prefix/health", apiKey: []string{testAPIKey}}}, authenticated.received())

	// a network without headers sends none, and is probed on the global path
	require.False(t, checker.IsHealthy(t.Context(), withoutHeaders, plain.baseURL()))
	require.Equal(t, []probe{{path: "/prefix/"}}, plain.received())

	// the network with headers probed on a URL that is not the configured one (as a URL resolved
	// on-chain would be): its path override applies, its headers are withheld
	require.False(t, checker.IsHealthy(t.Context(), withHeaders, elsewhere.baseURL()))
	require.Equal(t, []probe{{path: "/prefix/health"}}, elsewhere.received())

	// and another network probed on the URL of the network with headers gets none either
	require.False(t, checker.IsHealthy(t.Context(), withoutHeaders, authenticated.baseURL()))
	require.Equal(t, probe{path: "/prefix/"}, authenticated.received()[1])
}

// TestHTTPHealthChecker_HeadersDoNotFollowCrossOriginRedirect checks that a probe carrying headers
// is not redirected to another origin, while a probe without headers follows redirects as before.
func TestHTTPHealthChecker_HeadersDoNotFollowCrossOriginRedirect(t *testing.T) {
	const withHeaders, withoutHeaders = uint32(1), uint32(2)
	target := newAuthBridgeService(t)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.baseURL()+"/health", http.StatusFound)
	}))
	defer redirector.Close()

	cfg := healthTestConfig()
	cfg.BridgeURLs = map[uint32]string{withHeaders: redirector.URL}
	cfg.BridgeHeaders = map[uint32]aggkitcommon.HTTPHeaders{withHeaders: {testAPIKeyHeader: testAPIKey}}
	checker := newHTTPHealthChecker(nil, cfg, testLogger())

	require.False(t, checker.IsHealthy(t.Context(), withHeaders, redirector.URL))
	require.Empty(t, target.received(), "the headers must not follow a redirect to another origin")

	require.False(t, checker.IsHealthy(t.Context(), withoutHeaders, redirector.URL))
	require.Equal(t, []probe{{path: "/prefix/health"}}, target.received(), "no headers: redirect followed (401)")
}

func TestConfigValidate(t *testing.T) {
	valid := func() Config {
		return Config{
			BridgeURLs:       map[uint32]string{1: "https://bridge.example.com/prefix"},
			BridgeHeaders:    map[uint32]aggkitcommon.HTTPHeaders{1: {testAPIKeyHeader: testAPIKey}},
			HealthCheckPaths: map[uint32]string{1: "/bridge/v1/sync-status", 9: "/health"},
		}
	}
	testCases := []struct {
		name    string
		mutate  func(cfg *Config)
		wantErr string
	}{
		{name: "valid", mutate: func(*Config) {}},
		{name: "nothing configured", mutate: func(cfg *Config) { *cfg = Config{} }},
		{
			name:   "a network with an empty header set needs nothing",
			mutate: func(cfg *Config) { cfg.BridgeHeaders[5] = aggkitcommon.HTTPHeaders{} },
		},
		{
			name:    "headers without a BridgeURLs entry",
			mutate:  func(cfg *Config) { cfg.BridgeHeaders[2] = aggkitcommon.HTTPHeaders{testAPIKeyHeader: testAPIKey} },
			wantErr: "BridgeHeaders of network 2: the network has no BridgeURLs entry",
		},
		{
			name:    "headers with an empty BridgeURLs entry",
			mutate:  func(cfg *Config) { cfg.BridgeURLs[1] = "" },
			wantErr: "BridgeHeaders of network 1: the network has no BridgeURLs entry",
		},
		{
			name:    "empty header name",
			mutate:  func(cfg *Config) { cfg.BridgeHeaders[1] = aggkitcommon.HTTPHeaders{"": testAPIKey} },
			wantErr: "BridgeHeaders of network 1: invalid HTTP header name",
		},
		{
			name:    "empty header value",
			mutate:  func(cfg *Config) { cfg.BridgeHeaders[1] = aggkitcommon.HTTPHeaders{testAPIKeyHeader: ""} },
			wantErr: `BridgeHeaders of network 1: HTTP header "X-Api-Key" has an empty value`,
		},
		{
			name: "header value with a newline",
			mutate: func(cfg *Config) {
				cfg.BridgeHeaders[1] = aggkitcommon.HTTPHeaders{testAPIKeyHeader: testAPIKey + "\n"}
			},
			wantErr: "invalid value",
		},
		{
			name:    "health path without leading slash",
			mutate:  func(cfg *Config) { cfg.HealthCheckPaths[9] = "health" },
			wantErr: `HealthCheckPaths of network 9: "health" does not start with "/"`,
		},
		{
			name:    "empty health path",
			mutate:  func(cfg *Config) { cfg.HealthCheckPaths[9] = "" },
			wantErr: "HealthCheckPaths of network 9",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid()
			tc.mutate(&cfg)
			err := cfg.Validate()
			_, newErr := New(cfg, Options{RollupManager: mocks.NewRollupManagerQuerier(t), Logger: testLogger()})
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.NoError(t, newErr)
				return
			}
			require.ErrorIs(t, err, ErrInvalidConfig)
			require.ErrorContains(t, err, tc.wantErr)
			require.NotContains(t, err.Error(), testAPIKey, "an error must never carry a header value")
			require.ErrorIs(t, newErr, ErrInvalidConfig, "New rejects an invalid config")
		})
	}
}

func TestConfigHealthCheckPathFor(t *testing.T) {
	cfg := applyConfigDefaults(Config{HealthCheckPaths: map[uint32]string{3: "/health"}})
	require.Equal(t, "/health", cfg.healthCheckPathFor(3))
	require.Equal(t, DefaultHealthCheckPath, cfg.healthCheckPathFor(4), "falls back to HealthCheckPath")

	cfg.HealthCheckPath = "/bridge/v1/sync-status"
	require.Equal(t, "/health", cfg.healthCheckPathFor(3))
	require.Equal(t, "/bridge/v1/sync-status", cfg.healthCheckPathFor(4))
}

// TestFinder_BridgeHeadersEndToEnd starts a finder (default HTTP health checker) over two
// config-provided networks, one of them behind an authenticating reverse proxy whose root answers
// 404, and checks what GetURL serves and that no secret reaches the logs or any printed form of the
// config.
func TestFinder_BridgeHeadersEndToEnd(t *testing.T) {
	const authNetwork, plainNetwork = uint32(1), uint32(2)
	authenticated := newAuthBridgeService(t)
	plain := newHealthServer(t, true)

	logFile := filepath.Join(t.TempDir(), "finder.log")
	logger, _, err := log.NewLogger(log.Config{
		Environment: log.EnvironmentDevelopment, Level: "debug", Outputs: []string{logFile}})
	require.NoError(t, err)

	rm := mocks.NewRollupManagerQuerier(t)
	rm.EXPECT().RollupCount(mock.Anything).Return(uint32(0), nil)
	lf := mocks.NewLogFilterer(t)
	lf.EXPECT().CustomHeaderByNumber(mock.Anything, mock.Anything).
		Return(&aggkittypes.BlockHeader{Number: 100}, nil).Maybe()

	cfg := Config{
		BridgeURLs:               map[uint32]string{authNetwork: authenticated.baseURL(), plainNetwork: plain.Server.URL},
		BridgeHeaders:            map[uint32]aggkitcommon.HTTPHeaders{authNetwork: {"x-api-key": testAPIKey}},
		HealthCheckPaths:         map[uint32]string{authNetwork: "/bridge/v1/sync-status"},
		RequireAllHealthyOnStart: true,
	}
	f, err := New(cfg, Options{RollupManager: rm, LogFilterer: lf, Logger: logger})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.NoError(t, f.Start(ctx), "both networks must be healthy: RequireAllHealthyOnStart is set")

	authURLs, err := f.GetURL(authNetwork)
	require.NoError(t, err)
	require.Equal(t, authenticated.baseURL(), authURLs.BridgeURL)
	require.Equal(t, aggkitcommon.HTTPHeaders{"x-api-key": testAPIKey}, authURLs.BridgeHeaders)

	plainURLs, err := f.GetURL(plainNetwork)
	require.NoError(t, err)
	require.Equal(t, NetworkURLs{BridgeURL: plain.Server.URL}, plainURLs, "a network without headers gets none")

	require.Equal(t,
		[]probe{{path: "/prefix/bridge/v1/sync-status", apiKey: []string{testAPIKey}}}, authenticated.received())

	cancel()
	_ = logger.Sync()
	logged, err := os.ReadFile(logFile)
	require.NoError(t, err)
	require.NotContains(t, string(logged), testAPIKey, "a header value must never be logged")
	require.Contains(t, string(logged), "sending HTTP headers [X-Api-Key]", "the header names are logged")
	require.Contains(t, string(logged), "not HTTPS", "headers sent over plain HTTP are warned about")
	for _, verb := range []string{"%v", "%+v", "%#v"} {
		require.NotContains(t, fmt.Sprintf(verb, cfg), testAPIKey)
		printed := fmt.Sprintf(verb, authURLs)
		require.NotContains(t, printed, testAPIKey)
		require.Contains(t, printed, "X-Api-Key:"+aggkitcommon.MaskedSecret, "the NetworkURLs that carry the secret")
	}
}

// TestConfigBridgeHeadersFor checks the rule that keeps the headers away from any URL other than
// the one the config sets for their network.
func TestConfigBridgeHeadersFor(t *testing.T) {
	headers := aggkitcommon.HTTPHeaders{testAPIKeyHeader: testAPIKey}
	cfg := Config{
		BridgeURLs:    map[uint32]string{1: "https://bridge.example.com/prefix", 2: "https://other.example.com"},
		BridgeHeaders: map[uint32]aggkitcommon.HTTPHeaders{1: headers},
	}
	require.Equal(t, headers, cfg.bridgeHeadersFor(1, "https://bridge.example.com/prefix"))
	require.Nil(t, cfg.bridgeHeadersFor(1, "https://onchain.example.com"), "not the configured URL")
	require.Nil(t, cfg.bridgeHeadersFor(1, ""))
	require.Nil(t, cfg.bridgeHeadersFor(2, "https://other.example.com"), "a network without headers")
	require.Nil(t, cfg.bridgeHeadersFor(2, "https://bridge.example.com/prefix"), "another network, same URL")
	require.Nil(t, cfg.bridgeHeadersFor(3, "https://bridge.example.com/prefix"))
}
