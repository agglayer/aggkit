package claimer

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/agglayer/aggkit/aggkit/agglayer"
	aggkitgrpc "github.com/agglayer/aggkit/aggkit/grpc"
	"github.com/agglayer/aggkit/aggkit/log"
	exitcertificate "github.com/agglayer/aggkit/aggkit/tools/exit_certificate"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

// newCLIContext builds a urfave/cli context with the flags loadOrDeriveConfig/selectConfig read,
// parsed from args (e.g. []string{"--config", path}). Flags present in args report IsSet()==true.
func newCLIContext(t *testing.T, args []string) *cli.Context {
	t.Helper()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.String("config", "", "")
	fs.String("exit-certificate-config", "", "")
	fs.String("message-routes", "", "")
	fs.String("address", "", "")
	fs.Int("port", 0, "")
	require.NoError(t, fs.Parse(args))
	return cli.NewContext(nil, fs, nil)
}

func writeNativeClaimerConfig(t *testing.T) string {
	t.Helper()
	const cfg = `{
  "signedCertificatePath": "/c.json",
  "localExitTreeDBPath": "/l.sqlite",
  "l1InfoTreeDBPath": "/i.sqlite",
  "stepWaitResultPath": "/w.json"
}`
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte(cfg), 0o600))
	return path
}

func writeExitCertificateConfig(t *testing.T) string {
	t.Helper()
	const cfg = `{
  "l2RpcUrl": "http://localhost:8545",
  "l2BridgeAddress": "0x1111111111111111111111111111111111111111",
  "exitAddress": "0x2222222222222222222222222222222222222222",
  "targetBlock": "100",
  "options": {
    "useAgglayerAdminToStepFCheck": false
  }
}`
	path := filepath.Join(t.TempDir(), "exit-certificate.json")
	require.NoError(t, os.WriteFile(path, []byte(cfg), 0o600))
	return path
}

func TestSelectConfigNative(t *testing.T) {
	t.Parallel()
	c := newCLIContext(t, []string{"--config", writeNativeClaimerConfig(t)})
	cfg, err := selectConfig(context.Background(), c, log.GetDefaultLogger())
	require.NoError(t, err)
	require.Equal(t, defaultAddress, cfg.Address)
}

func TestSelectConfigMutuallyExclusive(t *testing.T) {
	t.Parallel()
	c := newCLIContext(t, []string{
		"--config", writeNativeClaimerConfig(t),
		"--exit-certificate-config", writeExitCertificateConfig(t),
	})
	_, err := selectConfig(context.Background(), c, log.GetDefaultLogger())
	require.ErrorContains(t, err, "mutually exclusive")
}

func TestSelectConfigDeriveBadPath(t *testing.T) {
	t.Parallel()
	c := newCLIContext(t, []string{"--exit-certificate-config", filepath.Join(t.TempDir(), "missing.json")})
	_, err := selectConfig(context.Background(), c, log.GetDefaultLogger())
	require.ErrorContains(t, err, "loading exit_certificate config")
}

func TestSelectConfigDeriveResolveRollupManagerFails(t *testing.T) {
	t.Parallel()
	// A valid exit_certificate config with no l1RpcUrl: deriving fails resolving RollupManager.
	c := newCLIContext(t, []string{"--exit-certificate-config", writeExitCertificateConfig(t)})
	_, err := selectConfig(context.Background(), c, log.GetDefaultLogger())
	require.ErrorContains(t, err, "l1RpcUrl is not set")
}

func TestLoadOrDeriveConfigAppliesCLIOverrides(t *testing.T) {
	t.Parallel()
	c := newCLIContext(t, []string{
		"--config", writeNativeClaimerConfig(t),
		"--address", "0.0.0.0",
		"--port", "12345",
	})
	cfg, err := loadOrDeriveConfig(context.Background(), c, log.GetDefaultLogger())
	require.NoError(t, err)
	require.Equal(t, "0.0.0.0", cfg.Address)
	require.Equal(t, 12345, cfg.Port)
}

func TestLoadOrDeriveConfigPropagatesError(t *testing.T) {
	t.Parallel()
	// Neither flag set: LoadConfig("") fails and the error propagates.
	c := newCLIContext(t, nil)
	_, err := loadOrDeriveConfig(context.Background(), c, log.GetDefaultLogger())
	require.Error(t, err)
}

func TestRunConfigError(t *testing.T) {
	// Run with no config flags set fails fast at config loading (before any data source is opened).
	c := newCLIContext(t, nil)
	require.Error(t, Run(c))
}

// newRollupManagerRPCStub serves the single eth_call RollupManager() makes, returning rollupManager
// left-padded to a 32-byte ABI word. ethclient dials it lazily, so no chainId handshake is needed.
func newRollupManagerRPCStub(t *testing.T, rollupManager common.Address) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		padded := make([]byte, 32)
		copy(padded[12:], rollupManager.Bytes())
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"result":  "0x" + common.Bytes2Hex(padded),
		}
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(resp))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDeriveFromExitCertificateSuccess(t *testing.T) {
	t.Parallel()
	rollupManager := common.HexToAddress("0x9999999999999999999999999999999999999999")
	srv := newRollupManagerRPCStub(t, rollupManager)

	ec := &exitcertificate.Config{
		L1RPCURL:                srv.URL,
		SovereignRollupAddr:     common.HexToAddress("0x3333333333333333333333333333333333333333"),
		L2NetworkID:             2,
		L1GlobalExitRootAddress: common.HexToAddress("0x4444444444444444444444444444444444444444"),
	}
	ec.Options.OutputDir = t.TempDir()
	ec.Options.L1StartBlock = 10
	ec.Options.BlockRange = 5000

	cfg, err := DeriveFromExitCertificate(context.Background(), ec)
	require.NoError(t, err)
	require.True(t, cfg.L1Sync.Enabled)
	require.Equal(t, srv.URL, cfg.L1Sync.RPCURL)
	require.Equal(t, rollupManager.Hex(), cfg.L1Sync.RollupManagerAddr)
	require.Equal(t, uint32(2), cfg.NetworkID)
	require.Equal(t, fmt.Sprintf("%d", ec.Options.L1StartBlock), fmt.Sprintf("%d", cfg.L1Sync.InitialBlock))
}

func TestLoadOrDeriveConfigMessageRoutesFlag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	routesPath := filepath.Join(t.TempDir(), "routes.toml")
	require.NoError(t, os.WriteFile(routesPath, []byte(circleRoutesTOML), 0o600))

	// --message-routes sets the routes of a config that has none.
	c := newCLIContext(t, []string{"--config", writeNativeClaimerConfig(t), "--message-routes", routesPath})
	cfg, err := loadOrDeriveConfig(ctx, c, log.GetDefaultLogger())
	require.NoError(t, err)
	require.Equal(t, []MessageRoute{circleRoute()}, cfg.MessageRoutes)

	// It replaces (does not merge with) the routes of the config file.
	other := circleRoute()
	other.OriginNetwork = 9
	rawCfg, err := json.Marshal(map[string]any{
		"signedCertificatePath": "/c.json", "localExitTreeDBPath": "/l.sqlite",
		"l1InfoTreeDBPath": "/i.sqlite", "stepWaitResultPath": "/w.json",
		"messageRoutes": []MessageRoute{other},
	})
	require.NoError(t, err)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(cfgPath, rawCfg, 0o600))
	c = newCLIContext(t, []string{"--config", cfgPath})
	cfg, err = loadOrDeriveConfig(ctx, c, log.GetDefaultLogger())
	require.NoError(t, err)
	require.Equal(t, []MessageRoute{other}, cfg.MessageRoutes)
	c = newCLIContext(t, []string{"--config", cfgPath, "--message-routes", routesPath})
	cfg, err = loadOrDeriveConfig(ctx, c, log.GetDefaultLogger())
	require.NoError(t, err)
	require.Equal(t, []MessageRoute{circleRoute()}, cfg.MessageRoutes)

	// An invalid file is refused.
	badPath := filepath.Join(t.TempDir(), "routes.json")
	require.NoError(t, os.WriteFile(badPath, []byte(`{"messageRoutes": [{"decoder": "x"}]}`), 0o600))
	c = newCLIContext(t, []string{"--config", cfgPath, "--message-routes", badPath})
	_, err = loadOrDeriveConfig(ctx, c, log.GetDefaultLogger())
	require.ErrorContains(t, err, "--message-routes")
	require.ErrorContains(t, err, "messageRoutes[0]")
}

func TestResolveRunSourceHeight(t *testing.T) {
	t.Parallel()

	newCfg := func() *Config {
		return &Config{
			RunSource:        "gs://bucket/runs",
			RunDataDir:       "/cache",
			L1InfoTreeDBPath: "/l1.sqlite",
			NetworkID:        1,
			AgglayerClient:   &agglayer.ClientConfig{GRPC: &aggkitgrpc.ClientConfig{URL: "agglayer.example:443"}},
		}
	}
	stub := func(height uint64, ok bool, err error) (agglayerSettledHeightFunc, *int) {
		calls := 0
		return func(_ context.Context, clientCfg agglayer.ClientConfig, networkID uint32) (uint64, bool, error) {
			calls++
			require.Equal(t, "agglayer.example:443", clientCfg.GRPC.URL)
			require.Equal(t, uint32(1), networkID)
			return height, ok, err
		}, &calls
	}

	t.Run("serves the run of the last settled certificate", func(t *testing.T) {
		t.Parallel()
		cfg := newCfg()
		settled, calls := stub(1261, true, nil)
		require.NoError(t, resolveRunSourceHeight(context.Background(), cfg, settled, log.GetDefaultLogger()))
		require.Equal(t, 1, *calls)
		require.Equal(t, uint64(1261), *cfg.RunSourceHeight)
		ref, err := cfg.runRef()
		require.NoError(t, err)
		require.Equal(t, "gs://bucket/runs/1/0000001261", ref.Location.String())
	})

	t.Run("no settled certificate", func(t *testing.T) {
		t.Parallel()
		settled, _ := stub(0, false, nil)
		err := resolveRunSourceHeight(context.Background(), newCfg(), settled, log.GetDefaultLogger())
		require.ErrorContains(t, err, "the agglayer has no settled certificate for network 1")
	})

	t.Run("agglayer error", func(t *testing.T) {
		t.Parallel()
		settled, _ := stub(0, false, fmt.Errorf("unavailable"))
		err := resolveRunSourceHeight(context.Background(), newCfg(), settled, log.GetDefaultLogger())
		require.ErrorContains(t, err, "ask the agglayer (agglayerClient)")
		require.ErrorContains(t, err, "unavailable")
	})

	t.Run("not asked with an explicit height, a run, or no agglayerClient", func(t *testing.T) {
		t.Parallel()
		height := uint64(3)
		withHeight := newCfg()
		withHeight.RunSourceHeight = &height
		run := newCfg()
		run.RunSource = "gs://bucket/runs/1/0000000005"
		noClient := newCfg()
		noClient.AgglayerClient = nil
		for _, cfg := range []*Config{withHeight, run, noClient, {}} {
			settled, calls := stub(9, true, nil)
			require.NoError(t, resolveRunSourceHeight(context.Background(), cfg, settled, log.GetDefaultLogger()))
			require.Zero(t, *calls)
		}
		require.Equal(t, uint64(3), *withHeight.RunSourceHeight)
	})
}
