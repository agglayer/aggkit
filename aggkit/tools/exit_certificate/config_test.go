package exit_certificate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	signertypes "github.com/agglayer/go_signer/signer/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

func TestLoadConfig_FileNotFound(t *testing.T) {
	t.Parallel()
	_, err := LoadConfig("/nonexistent/path/parameters.json")
	require.Error(t, err)
	require.Contains(t, err.Error(), "read config file")
}

func TestLoadConfig_InvalidJSON(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(path, []byte("{not valid json}"), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "parse config JSON")
}

func TestLoadConfig_MissingL2RPCURL(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing.json")
	data := `{"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe", "targetBlock": "100"}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "l2RpcUrl")
}

func TestLoadConfig_MissingL2BridgeAddress(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing.json")
	data := `{"l2RpcUrl": "http://localhost:8545", "targetBlock": "100"}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "l2BridgeAddress")
}

func TestLoadConfig_MissingExitAddress(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"targetBlock": "100"
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exitAddress")
}

func TestLoadConfig_ZeroExitAddress(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "zero.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000000",
		"targetBlock": "100"
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exitAddress")
	require.Contains(t, err.Error(), "zero address")
}

func TestLoadConfig_InvalidExitAddress(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "invalid.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "not-an-address",
		"targetBlock": "100"
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exitAddress")
	require.Contains(t, err.Error(), "not a valid hex address")
}

// skipSCLockedTestConfig builds a minimal config with the given exitAddress line (empty to omit it)
// and options.skipSCLockedValue set to the given literal.
func skipSCLockedTestConfig(exitAddressLine, skipSCLockedValue string) string {
	return fmt.Sprintf(`{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		%s
		"targetBlock": "100",
		"options": {"useAgglayerAdminToStepFCheck": false, "skipSCLockedValue": %s}
	}`, exitAddressLine, skipSCLockedValue)
}

func TestLoadConfig_SkipSCLockedValue(t *testing.T) {
	t.Parallel()

	// Default: unset skipSCLockedValue resolves to false.
	pathDefault := filepath.Join(t.TempDir(), "default.json")
	require.NoError(t, os.WriteFile(pathDefault, fmt.Appendf(nil, optionsTestConfigBase, ""), 0o600))
	cfg, err := LoadConfig(pathDefault)
	require.NoError(t, err)
	require.False(t, cfg.Options.SkipSCLockedValue)

	// An explicit true must survive the merge.
	pathTrue := filepath.Join(t.TempDir(), "true.json")
	require.NoError(t, os.WriteFile(pathTrue,
		fmt.Appendf(nil, optionsTestConfigBase, `, "skipSCLockedValue": true`), 0o600))
	cfg, err = LoadConfig(pathTrue)
	require.NoError(t, err)
	require.True(t, cfg.Options.SkipSCLockedValue)

	// exitAddress is optional when the flag is enabled.
	pathNoExit := filepath.Join(t.TempDir(), "no-exit.json")
	require.NoError(t, os.WriteFile(pathNoExit, []byte(skipSCLockedTestConfig("", "true")), 0o600))
	cfg, err = LoadConfig(pathNoExit)
	require.NoError(t, err)
	require.Equal(t, common.Address{}, cfg.ExitAddress)

	// The zero address is tolerated when the flag is enabled (the value is unused).
	pathZeroExit := filepath.Join(t.TempDir(), "zero-exit.json")
	require.NoError(t, os.WriteFile(pathZeroExit, []byte(skipSCLockedTestConfig(
		`"exitAddress": "0x0000000000000000000000000000000000000000",`, "true")), 0o600))
	_, err = LoadConfig(pathZeroExit)
	require.NoError(t, err)

	// A malformed exitAddress is still rejected even when the flag is enabled (typo detection).
	pathBadExit := filepath.Join(t.TempDir(), "bad-exit.json")
	require.NoError(t, os.WriteFile(pathBadExit, []byte(skipSCLockedTestConfig(
		`"exitAddress": "not-an-address",`, "true")), 0o600))
	_, err = LoadConfig(pathBadExit)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a valid hex address")

	// With the flag explicitly disabled, a missing exitAddress is still an error.
	pathStillRequired := filepath.Join(t.TempDir(), "still-required.json")
	require.NoError(t, os.WriteFile(pathStillRequired, []byte(skipSCLockedTestConfig("", "false")), 0o600))
	_, err = LoadConfig(pathStillRequired)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exitAddress")
}

// optionsTestConfigBase is a minimal valid config with a %s slot for extra options fields.
const optionsTestConfigBase = `{
	"l2RpcUrl": "http://localhost:8545",
	"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
	"exitAddress": "0x0000000000000000000000000000000000000001",
	"targetBlock": "100",
	"options": {"useAgglayerAdminToStepFCheck": false%s}
}`

func TestLoadConfig_CapMode(t *testing.T) {
	t.Parallel()

	base := optionsTestConfigBase

	// Default: unset capMode resolves to "none" (capping forbidden).
	pathDefault := filepath.Join(t.TempDir(), "default.json")
	require.NoError(t, os.WriteFile(pathDefault, fmt.Appendf(nil, base, ""), 0o600))
	cfg, err := LoadConfig(pathDefault)
	require.NoError(t, err)
	require.Equal(t, CapModeNone, cfg.Options.CapMode)
	// nativeSCLockedFromContracts defaults to true; an explicit false must survive the merge.
	require.True(t, cfg.Options.NativeSCLockedFromContracts)
	pathNoNative := filepath.Join(t.TempDir(), "no-native.json")
	require.NoError(t, os.WriteFile(pathNoNative,
		fmt.Appendf(nil, base, `, "nativeSCLockedFromContracts": false`), 0o600))
	cfg, err = LoadConfig(pathNoNative)
	require.NoError(t, err)
	require.False(t, cfg.Options.NativeSCLockedFromContracts)

	// Explicit "appearance".
	pathAppearance := filepath.Join(t.TempDir(), "appearance.json")
	require.NoError(t, os.WriteFile(pathAppearance, fmt.Appendf(nil, base, `, "capMode": "appearance"`), 0o600))
	cfg, err = LoadConfig(pathAppearance)
	require.NoError(t, err)
	require.Equal(t, CapModeByAppearance, cfg.Options.CapMode)

	// Explicit "amount".
	pathAmount := filepath.Join(t.TempDir(), "amount.json")
	require.NoError(t, os.WriteFile(pathAmount, fmt.Appendf(nil, base, `, "capMode": "amount"`), 0o600))
	cfg, err = LoadConfig(pathAmount)
	require.NoError(t, err)
	require.Equal(t, CapModeByAmount, cfg.Options.CapMode)

	// Explicit "none".
	pathNone := filepath.Join(t.TempDir(), "none.json")
	require.NoError(t, os.WriteFile(pathNone, fmt.Appendf(nil, base, `, "capMode": "none"`), 0o600))
	cfg, err = LoadConfig(pathNone)
	require.NoError(t, err)
	require.Equal(t, CapModeNone, cfg.Options.CapMode)

	// Invalid value is rejected.
	pathBad := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(pathBad, fmt.Appendf(nil, base, `, "capMode": "biggest"`), 0o600))
	_, err = LoadConfig(pathBad)
	require.Error(t, err)
	require.Contains(t, err.Error(), "capMode")
}

func TestLoadConfig_GenesisPrefundETHWei(t *testing.T) {
	t.Parallel()

	base := optionsTestConfigBase

	// Unset → empty (treated as 0 by Step F).
	pathDefault := filepath.Join(t.TempDir(), "default.json")
	require.NoError(t, os.WriteFile(pathDefault, fmt.Appendf(nil, base, ""), 0o600))
	cfg, err := LoadConfig(pathDefault)
	require.NoError(t, err)
	require.Equal(t, "", cfg.Options.GenesisPrefundETHWei)

	// Valid large Wei value (100000 ETH).
	pathValid := filepath.Join(t.TempDir(), "valid.json")
	require.NoError(t, os.WriteFile(pathValid,
		fmt.Appendf(nil, base, `, "genesisPrefundETHWei": "100000000000000000000000"`), 0o600))
	cfg, err = LoadConfig(pathValid)
	require.NoError(t, err)
	require.Equal(t, "100000000000000000000000", cfg.Options.GenesisPrefundETHWei)

	// Non-numeric → rejected.
	pathBad := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(pathBad, fmt.Appendf(nil, base, `, "genesisPrefundETHWei": "10 ETH"`), 0o600))
	_, err = LoadConfig(pathBad)
	require.Error(t, err)
	require.Contains(t, err.Error(), "genesisPrefundETHWei")

	// Negative → rejected.
	pathNeg := filepath.Join(t.TempDir(), "neg.json")
	require.NoError(t, os.WriteFile(pathNeg, fmt.Appendf(nil, base, `, "genesisPrefundETHWei": "-1"`), 0o600))
	_, err = LoadConfig(pathNeg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "genesisPrefundETHWei")
}

func TestLoadConfig_L1EndBlock(t *testing.T) {
	t.Parallel()

	base := optionsTestConfigBase

	// Unset → 0 (Step E/I use the latest L1 block, the previous behaviour).
	pathDefault := filepath.Join(t.TempDir(), "default.json")
	require.NoError(t, os.WriteFile(pathDefault, fmt.Appendf(nil, base, ""), 0o600))
	cfg, err := LoadConfig(pathDefault)
	require.NoError(t, err)
	require.Equal(t, uint64(0), cfg.Options.L1EndBlock)

	// Concrete block number.
	pathNumber := filepath.Join(t.TempDir(), "number.json")
	require.NoError(t, os.WriteFile(pathNumber,
		fmt.Appendf(nil, base, `, "l1EndBlock": 1234`), 0o600))
	cfg, err = LoadConfig(pathNumber)
	require.NoError(t, err)
	require.Equal(t, uint64(1234), cfg.Options.L1EndBlock)

	// Below options.l1StartBlock → rejected.
	pathBelow := filepath.Join(t.TempDir(), "below.json")
	require.NoError(t, os.WriteFile(pathBelow,
		fmt.Appendf(nil, base, `, "l1StartBlock": 2000, "l1EndBlock": 1234`), 0o600))
	_, err = LoadConfig(pathBelow)
	require.Error(t, err)
	require.Contains(t, err.Error(), "below options.l1StartBlock")
}

func TestLoadConfig_MinimalValid(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "minimal.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100",
		"options": {
			"agglayerAdminURL": "https://admin.example.com"
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, "http://localhost:8545", cfg.L2RPCURL)
	require.Equal(t, common.HexToAddress("0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe"), cfg.L2BridgeAddress)
	require.Equal(t, common.HexToAddress("0x0000000000000000000000000000000000000001"), cfg.ExitAddress)
	require.Equal(t, *aggkittypes.NewBlockNumber(100), cfg.TargetBlock)
	require.Equal(t, uint32(1), cfg.L2NetworkID)
	require.Equal(t, cfg.L2BridgeAddress, cfg.L1BridgeAddress)
}

func TestLoadConfig_FullConfig(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "full.json")
	data := `{
		"l2RpcUrl": "http://l2:8545",
		"l1RpcUrl": "http://l1:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"l1BridgeAddress": "0x1111111111111111111111111111111111111111",
		"l2NetworkId": 5,
		"targetBlock": "LatestBlock",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"destinationNetwork": 0,
		"options": {
			"agglayerAdminURL": "https://admin.example.com",
			"blockRange": 10000,
			"concurrencyLimit": 200,
			"rpcBatchSize": 200,
			"rpcDelayMs": 10,
			"l1StartBlock": 1000
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, "http://l2:8545", cfg.L2RPCURL)
	require.Equal(t, "http://l1:8545", cfg.L1RPCURL)
	require.Equal(t, uint32(5), cfg.L2NetworkID)
	require.Equal(t, aggkittypes.LatestBlock, cfg.TargetBlock)
	require.Equal(t, common.HexToAddress("0x0000000000000000000000000000000000000001"), cfg.ExitAddress)
	require.Equal(t, common.HexToAddress("0x1111111111111111111111111111111111111111"), cfg.L1BridgeAddress)
	require.Equal(t, 10000, cfg.Options.BlockRange)
	require.Equal(t, 200, cfg.Options.ConcurrencyLimit)
	require.Equal(t, 200, cfg.Options.RPCBatchSize)
	require.Equal(t, 10, cfg.Options.RPCDelayMs)
	require.Equal(t, uint64(1000), cfg.Options.L1StartBlock)
}

func TestLoadConfig_FullConfigTOML(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "full.toml")
	data := `
l2RpcUrl = "http://l2:8545"
l1RpcUrl = "http://l1:8545"
l2BridgeAddress = "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe"
l1BridgeAddress = "0x1111111111111111111111111111111111111111"
l2NetworkId = 5
targetBlock = "LatestBlock"
exitAddress = "0x0000000000000000000000000000000000000001"
destinationNetwork = 0

[options]
agglayerAdminURL = "https://admin.example.com"
blockRange = 10000
concurrencyLimit = 200
rpcBatchSize = 200
rpcDelayMs = 10
l1StartBlock = 1000

[signerConfig]
Method = "local"
Path = "keystore.json"
Password = "pass"
`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, "http://l2:8545", cfg.L2RPCURL)
	require.Equal(t, "http://l1:8545", cfg.L1RPCURL)
	require.Equal(t, uint32(5), cfg.L2NetworkID)
	require.Equal(t, aggkittypes.LatestBlock, cfg.TargetBlock)
	require.Equal(t, common.HexToAddress("0x0000000000000000000000000000000000000001"), cfg.ExitAddress)
	require.Equal(t, common.HexToAddress("0x1111111111111111111111111111111111111111"), cfg.L1BridgeAddress)
	require.Equal(t, 10000, cfg.Options.BlockRange)
	require.Equal(t, 200, cfg.Options.ConcurrencyLimit)
	require.Equal(t, 200, cfg.Options.RPCBatchSize)
	require.Equal(t, 10, cfg.Options.RPCDelayMs)
	require.Equal(t, uint64(1000), cfg.Options.L1StartBlock)
	// signerConfig round-trips through TOML: Method is preserved and Path is resolved relative
	// to the config dir, mirroring the JSON behaviour.
	require.Equal(t, signertypes.SignMethod("local"), cfg.SignerConfig.Method)
	require.Equal(t, filepath.Join(filepath.Dir(path), "keystore.json"), cfg.SignerConfig.Config["path"])
	require.Equal(t, "pass", cfg.SignerConfig.Config["password"])
}

func TestLoadConfig_InvalidTOML(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "bad.toml")
	require.NoError(t, os.WriteFile(path, []byte("this is = not = valid = toml"), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "TOML")
}

func TestLoadConfig_DefaultOptions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "defaults.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100",
		"options": {
			"agglayerAdminURL": "https://admin.example.com"
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, 5000, cfg.Options.BlockRange)
	require.Equal(t, 20, cfg.Options.ConcurrencyLimit)
	require.Equal(t, 200, cfg.Options.RPCBatchSize)
	require.Equal(t, 0, cfg.Options.RPCDelayMs)
	require.Equal(t, uint64(0), cfg.Options.L1StartBlock)
	require.True(t, cfg.Options.UseAgglayerAdminToStepFCheck)
	// Step PENDING_CLAIMS lists assets only unless asked for the messages too.
	require.False(t, cfg.Options.PendingClaimMessages)
}

func TestLoadConfig_RelativeOutputDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "parameters.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100",
		"options": {
			"agglayerAdminURL": "https://admin.example.com",
			"outputDir": "./output"
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "output"), cfg.Options.OutputDir)
}

func TestLoadLBTWrappedTokens_EmptyPath(t *testing.T) {
	t.Parallel()
	tokens, err := LoadLBTWrappedTokens("")
	require.NoError(t, err)
	require.Nil(t, tokens)
}

func TestLoadLBTWrappedTokens_FileNotFound(t *testing.T) {
	t.Parallel()
	_, err := LoadLBTWrappedTokens("/nonexistent/file.json")
	require.Error(t, err)
}

func TestLoadLBTWrappedTokens_ValidFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "lbt.json")

	entries := []LBTEntry{
		{
			WrappedTokenAddress: common.HexToAddress("0xAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"),
			OriginNetwork:       0,
			OriginTokenAddress:  common.HexToAddress("0xBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"),
			Balance:             "1000000",
		},
		{
			WrappedTokenAddress: common.Address{},
			OriginNetwork:       0,
			OriginTokenAddress:  common.Address{},
			Balance:             "500000",
		},
		{
			WrappedTokenAddress: common.HexToAddress("0xCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"),
			OriginNetwork:       1,
			OriginTokenAddress:  common.HexToAddress("0xDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD"),
			Balance:             "2000000",
		},
	}

	data, err := json.Marshal(entries)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	tokens, err := LoadLBTWrappedTokens(path)
	require.NoError(t, err)
	require.Len(t, tokens, 2)
	require.Equal(t, common.HexToAddress("0xAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"), tokens[0].WrappedTokenAddress)
	require.Equal(t, common.HexToAddress("0xCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"), tokens[1].WrappedTokenAddress)
}

func TestLoadConfig_AgglayerAdminToken(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "cfg.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100",
		"options": {
			"agglayerAdminURL": "https://admin.example.com",
			"agglayerAdminToken": "test-jwt-token"
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, "https://admin.example.com", cfg.Options.AgglayerAdminURL)
	require.Equal(t, "test-jwt-token", cfg.Options.AgglayerAdminToken)
}

func TestParseSignerConfig_Valid(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	raw := json.RawMessage(`{"Method": "local", "Path": "keystore.json", "Password": "secret"}`)

	cfg, err := parseSignerConfig(raw, dir)
	require.NoError(t, err)
	require.Equal(t, "local", string(cfg.Method))
	require.Equal(t, filepath.Join(dir, "keystore.json"), cfg.Config["path"])
	require.Equal(t, "secret", cfg.Config["password"])
}

func TestParseSignerConfig_InvalidJSON(t *testing.T) {
	t.Parallel()
	_, err := parseSignerConfig(json.RawMessage(`{bad}`), "/tmp")
	require.Error(t, err)
}

func TestMergeOptions_BoolFlags(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "cfg.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100",
		"options": {
			"agglayerAdminURL": "https://admin.example.com",
			"ignoreGenesisBalance": true,
			"ignoreBalanceMismatch": true,
			"ignoreUnclaimed": true,
			"pendingClaimMessages": true
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.True(t, cfg.Options.IgnoreGenesisBalance)
	require.True(t, cfg.Options.IgnoreBalanceMismatch)
	require.True(t, cfg.Options.IgnoreUnclaimed)
	require.True(t, cfg.Options.PendingClaimMessages)
}

func TestMergeOptions_UseAgglayerAdminToStepFCheck(t *testing.T) {
	t.Parallel()

	const base = `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100"%s
	}`

	t.Run("defaults to true when absent (with agglayerAdminURL)", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "cfg.json")
		opts := `,
		"options": { "agglayerAdminURL": "https://admin.example.com" }`
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, base, opts), 0o600))

		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		require.True(t, cfg.Options.UseAgglayerAdminToStepFCheck)
	})

	t.Run("explicit false is honored and does not require agglayerAdminURL", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "cfg.json")
		opts := `,
		"options": { "useAgglayerAdminToStepFCheck": false }`
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, base, opts), 0o600))

		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		require.False(t, cfg.Options.UseAgglayerAdminToStepFCheck)
	})

	t.Run("explicit true is honored", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "cfg.json")
		opts := `,
		"options": { "useAgglayerAdminToStepFCheck": true, "agglayerAdminURL": "https://admin.example.com" }`
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, base, opts), 0o600))

		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		require.True(t, cfg.Options.UseAgglayerAdminToStepFCheck)
	})

	t.Run("errors when enabled by default without agglayerAdminURL", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "cfg.json")
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, base, ""), 0o600))

		_, err := LoadConfig(path)
		require.Error(t, err)
		require.Contains(t, err.Error(), "agglayerAdminURL")
		require.Contains(t, err.Error(), "useAgglayerAdminToStepFCheck")
	})

	t.Run("errors when explicitly enabled without agglayerAdminURL", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "cfg.json")
		opts := `,
		"options": { "useAgglayerAdminToStepFCheck": true }`
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, base, opts), 0o600))

		_, err := LoadConfig(path)
		require.Error(t, err)
		require.Contains(t, err.Error(), "agglayerAdminURL")
	})
}

func TestLoadConfig_AgglayerClient(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "cfg.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100",
		"options": {
			"agglayerAdminURL": "https://admin.example.com",
			"agglayerClient": {
				"GRPC": {
					"URL": "agglayer.example.com:50051",
					"UseTLS": true
				}
			}
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.Options.AgglayerClient.GRPC)
	require.Equal(t, "agglayer.example.com:50051", cfg.Options.AgglayerClient.GRPC.URL)
	require.True(t, cfg.Options.AgglayerClient.GRPC.UseTLS)
}

func TestMergeOptions_BridgeService(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "cfg.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "100",
		"options": {
			"agglayerAdminURL": "https://admin.example.com",
			"bridgeServiceURL": "http://bridge:8080",
			"bridgeServiceType": "zkevm"
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, "http://bridge:8080", cfg.Options.BridgeServiceURL)
	require.Equal(t, "zkevm", cfg.Options.BridgeServiceType)
}

func TestParseTargetBlock(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		input        string
		wantErr      bool
		wantBlock    string
		wantSpecific uint64
	}{
		{
			name:      "empty defaults to latest",
			input:     "",
			wantBlock: "LatestBlock",
		},
		{
			name:      "LatestBlock tag",
			input:     "LatestBlock",
			wantBlock: "LatestBlock",
		},
		{
			name:      "FinalizedBlock tag",
			input:     "FinalizedBlock",
			wantBlock: "FinalizedBlock",
		},
		{
			name:         "numeric block",
			input:        "12345",
			wantSpecific: 12345,
		},
		{
			name:    "typo FinalizedBock returns error",
			input:   "FinalizedBock",
			wantErr: true,
		},
		{
			name:    "hex garbage returns error",
			input:   "0xZZ",
			wantErr: true,
		},
		{
			name:    "random string returns error",
			input:   "notablock",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := parseTargetBlock(tc.input)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantBlock != "" {
				require.Equal(t, tc.wantBlock, result.Block.String())
			}
			if tc.wantSpecific != 0 {
				require.Equal(t, tc.wantSpecific, result.Specific)
			}
		})
	}
}

func TestLoadConfig_InvalidTargetBlock(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "cfg.json")
	data := `{
		"l2RpcUrl": "http://localhost:8545",
		"l2BridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
		"exitAddress": "0x0000000000000000000000000000000000000001",
		"targetBlock": "FinalizedBock",
		"options": {
			"agglayerAdminURL": "https://admin.example.com"
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	_, err := LoadConfig(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid targetBlock")
	require.Contains(t, err.Error(), "FinalizedBock")
}

func TestLoadLBTEntries_ValidFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "lbt.json")

	entries := []LBTEntry{
		{
			WrappedTokenAddress: common.HexToAddress("0xAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"),
			OriginNetwork:       0,
			OriginTokenAddress:  common.HexToAddress("0xBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"),
			Balance:             "1000000",
		},
	}

	data, err := json.Marshal(entries)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	result, err := LoadLBTEntries(path)
	require.NoError(t, err)
	require.Len(t, result, 1)
	require.Equal(t, "1000000", result[0].Balance)
}

// TestLoadConfig_IgnoreLERMismatch is a regression test for the raw→Options merge: the flag must
// survive LoadConfig (it was once silently dropped because rawOpts had no field for it).
func TestLoadConfig_IgnoreLERMismatch(t *testing.T) {
	t.Parallel()

	// Default: false.
	pathDefault := filepath.Join(t.TempDir(), "default.json")
	require.NoError(t, os.WriteFile(pathDefault, fmt.Appendf(nil, optionsTestConfigBase, ""), 0o600))
	cfg, err := LoadConfig(pathDefault)
	require.NoError(t, err)
	require.False(t, cfg.Options.IgnoreLERMismatch)

	// Explicit true (JSON).
	pathTrue := filepath.Join(t.TempDir(), "true.json")
	require.NoError(t, os.WriteFile(pathTrue,
		fmt.Appendf(nil, optionsTestConfigBase, `, "ignoreLERMismatch": true`), 0o600))
	cfg, err = LoadConfig(pathTrue)
	require.NoError(t, err)
	require.True(t, cfg.Options.IgnoreLERMismatch)

	// Explicit true (TOML).
	pathTOML := filepath.Join(t.TempDir(), "true.toml")
	require.NoError(t, os.WriteFile(pathTOML, []byte(`
l2RpcUrl = "http://localhost:8545"
l2BridgeAddress = "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe"
exitAddress = "0x0000000000000000000000000000000000000001"
targetBlock = "100"

[options]
useAgglayerAdminToStepFCheck = false
ignoreLERMismatch = true
`), 0o600))
	cfg, err = LoadConfig(pathTOML)
	require.NoError(t, err)
	require.True(t, cfg.Options.IgnoreLERMismatch)
}
