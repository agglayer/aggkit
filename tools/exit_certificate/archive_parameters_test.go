package exit_certificate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/ethereum/go-ethereum/common"
	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/require"
)

// secretMarker is part of every value of testParametersTOML that must not reach the archive: tokens in
// URLs (userinfo, path, query, fragment), the admin token, the signer's keystore and password, and the
// operator's home directory. None of them is real.
const secretMarker = "SECRET"

// testParametersTOML is a parameters file with a value in every field that is redacted. outputDir is
// filled in by the test (%OUTPUT_DIR%).
const testParametersTOML = `
l2RpcUrl = "https://rpc-user:pw-L2USERSECRET@l2-rpc.example.com:8545/v2/L2PATHSECRET?apikey=L2QUERYSECRET#L2FRAGSECRET"
l1RpcUrl = "https://l1-rpc.example.com/L1PATHSECRET"
l2BridgeAddress = "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe"
l1BridgeAddress = "0x00000000000000000000000000000000000000b1"
l2NetworkId = 7
targetBlock = "FinalizedBlock/-5"
exitAddress = "0x00000000000000000000000000000000000000e1"
destinationNetwork = 0
sovereignRollupAddr = "0x00000000000000000000000000000000000000c1"
l1GlobalExitRootAddress = "0x00000000000000000000000000000000000000d1"

[options]
outputDir = "%OUTPUT_DIR%"
blockRange = 1234
rpcDelayMs = 7
l1StartBlock = 100
l1EndBlock = 200
capMode = "amount"
ignoreUnclaimed = true
skipSCLockedValue = false
extraErc20Contracts = ["0x00000000000000000000000000000000000000f1"]
agglayerAdminURL = "https://agglayer-admin.example.com/admin/ADMINPATHSECRET"
agglayerAdminToken = "jwt-ADMINTOKENSECRET"
bridgeServiceURL = "http://bridge.example.com:8080/api?token=BRIDGEQUERYSECRET"
bridgeServiceType = "zkevm"
archiveURI = "gs://example-bucket/runs"
archiveCacheDir = "/home/operator-HOMESECRET/cache"
archiveMetaFiles = ["notes/run.md", "/home/operator-HOMESECRET/extra.txt"]

[options.agglayerClient.GRPC]
URL = "grpc-user:GRPCUSERSECRET@agglayer.example.com:443/GRPCPATHSECRET"
UseTLS = true
RequestTimeout = "42s"

[signerConfig]
Method = "local"
Path = "/home/operator-HOMESECRET/keystore.json"
Password = "KEYSTOREPASSWORDSECRET"
`

// writeTestParameters writes testParametersTOML into dir, as TOML (name ending in .toml) or as the JSON
// file with the same content, and loads it.
func writeTestParameters(t *testing.T, dir, name, outputDir string) *Config {
	t.Helper()
	content := []byte(strings.ReplaceAll(testParametersTOML, "%OUTPUT_DIR%", outputDir))
	if !strings.HasSuffix(name, ".toml") {
		var err error
		content, err = tomlToJSON(content)
		require.NoError(t, err)
	}
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, content, 0o600))
	cfg, err := LoadConfig(p)
	require.NoError(t, err)
	return cfg
}

func decodeTOML(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, toml.Unmarshal(data, &out))
	return out
}

// TestRedactedParameters: every secret is redacted, URLs keep scheme and host, local paths lose what is
// outside the parameters file's directory, and the allow-listed values are archived as they are.
func TestRedactedParameters(t *testing.T) {
	t.Parallel()
	cfg := writeTestParameters(t, t.TempDir(), "parameters.toml", "out")
	data, err := redactedParametersTOML(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(data), secretMarker)
	require.NotContains(t, string(data), "operator-")
	require.NotContains(t, string(data), filepath.Dir(cfg.ConfigPath), "no absolute path of the operator's machine")

	params := decodeTOML(t, data)
	options, ok := params["options"].(map[string]any)
	require.True(t, ok)

	// URLs: scheme, host and port; userinfo, path, query and fragment dropped.
	require.Equal(t, "https://l2-rpc.example.com:8545/<redacted>", params["l2RpcUrl"])
	require.Equal(t, "https://l1-rpc.example.com/<redacted>", params["l1RpcUrl"])
	require.Equal(t, "https://agglayer-admin.example.com/<redacted>", options["agglayerAdminURL"])
	require.Equal(t, "http://bridge.example.com:8080/<redacted>", options["bridgeServiceURL"])
	grpc, ok := options["agglayerClient"].(map[string]any)["GRPC"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "agglayer.example.com:443", grpc["URL"])
	require.Equal(t, true, grpc["UseTLS"])
	require.Equal(t, "42s", grpc["RequestTimeout"])
	require.Contains(t, grpc, "Retry", "the default retry settings are part of the effective parameters")
	require.Contains(t, grpc, "MaxDecodingMessageSize")
	require.NotContains(t, string(data), "not archived", "nothing of the default config is left out")

	// Fully redacted: the admin token and everything of the signer but its method.
	require.Equal(t, redactedValue, options["agglayerAdminToken"])
	require.Equal(t, map[string]any{"Method": "local", "path": redactedValue, "password": redactedValue},
		params["signerConfig"])

	// Local paths: relative to the parameters file's directory when inside it, else the file name.
	require.Equal(t, "out", options["outputDir"])
	require.Equal(t, "cache", options["archiveCacheDir"])
	require.Equal(t, []any{"notes/run.md", "extra.txt"}, options["archiveMetaFiles"])

	// In clear, with the defaults applied.
	require.Equal(t, "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe", params["l2BridgeAddress"])
	require.Equal(t, int64(7), params["l2NetworkId"])
	require.Equal(t, "FinalizedBlock/-5", params["targetBlock"])
	require.Equal(t, int64(1234), options["blockRange"])
	require.Equal(t, int64(defaultConcurrencyLimit), options["concurrencyLimit"], "a default")
	require.Equal(t, true, options["nativeSCLockedFromContracts"], "a default")
	require.Equal(t, "amount", options["capMode"])
	require.Equal(t, true, options["ignoreUnclaimed"])
	require.Equal(t, int64(200), options["l1EndBlock"])
	require.Equal(t, []any{"0x00000000000000000000000000000000000000f1"}, options["extraErc20Contracts"])
	require.Equal(t, "gs://example-bucket/runs", options["archiveURI"])
	require.Equal(t, "zkevm", options["bridgeServiceType"])
	require.NotContains(t, options, "allowDeltaExitsWithoutLedger", "LoadConfig refuses it outside the delta mode")
	// CLI-only and run-time fields are not parameters.
	for _, key := range []string{"DryRun", "Permissive", "PreviousRunArchive", "ConfigPath", "ConfigSHA256"} {
		require.NotContains(t, string(data), key)
	}
}

// TestRedactedParametersDelta: the delta options. A gs:// previousRun is the archive itself and stays; a
// local one is a local path, unless the run was downloaded from an archive (then the archive is recorded).
func TestRedactedParametersDelta(t *testing.T) {
	t.Parallel()
	cfg := writeTestParameters(t, t.TempDir(), "parameters.toml", "out")
	cfg.Options.DeltaMode = true
	cfg.Options.DeltaExitsFile = "/home/operator-HOMESECRET/delta/exits.json"
	cfg.Options.RecoveriesPath = filepath.Join(filepath.Dir(cfg.ConfigPath), "cases", "recovery-verify.json")
	options := func() map[string]any {
		data, err := redactedParametersTOML(cfg)
		require.NoError(t, err)
		require.NotContains(t, string(data), secretMarker)
		opts, ok := decodeTOML(t, data)["options"].(map[string]any)
		require.True(t, ok)
		return opts
	}

	cfg.Options.PreviousRun = "gs://example-bucket/runs/7/0000000003"
	opts := options()
	require.Equal(t, "gs://example-bucket/runs/7/0000000003", opts["previousRun"])
	require.Equal(t, "exits.json", opts["deltaExitsFile"])
	require.Equal(t, "cases/recovery-verify.json", opts["recoveriesPath"])
	require.Equal(t, false, opts["allowDeltaExitsWithoutLedger"])

	cfg.Options.PreviousRun = "/home/operator-HOMESECRET/runs/previous"
	require.Equal(t, "previous", options()["previousRun"])

	// resolvePreviousRun pointed the option at the downloaded copy: the archive it came from is archived.
	cfg.Options.PreviousRun = "/home/operator-HOMESECRET/archive-cache/example-bucket/runs/7/0000000003"
	cfg.Options.PreviousRunArchive = "gs://example-bucket/runs/7/0000000003"
	require.Equal(t, "gs://example-bucket/runs/7/0000000003", options()["previousRun"])
}

func TestRedactURL(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"": "",
		// Nothing but scheme, host and port: archived as it is.
		"https://rpc.example.com":      "https://rpc.example.com",
		"https://rpc.example.com/":     "https://rpc.example.com/",
		"http://127.0.0.1:8545":        "http://127.0.0.1:8545",
		"http://[::1]:8545":            "http://[::1]:8545",
		"wss://rpc.example.com:443/":   "wss://rpc.example.com:443/",
		"HTTPS://RPC.example.com:8443": "HTTPS://RPC.example.com:8443",
		// Anything else in it (presumably an API key): dropped and replaced.
		"https://rpc.example.com/v2/TOKENSECRET":           "https://rpc.example.com/<redacted>",
		"https://rpc.example.com:8443/x?key=TOKENSECRET#f": "https://rpc.example.com:8443/<redacted>",
		"https://rpc.example.com?key=TOKENSECRET":          "https://rpc.example.com/<redacted>",
		"https://rpc.example.com/?key=TOKENSECRET":         "https://rpc.example.com/<redacted>",
		"https://rpc.example.com#TOKENSECRET":              "https://rpc.example.com/<redacted>",
		"https://rpc.example.com/#TOKENSECRET":             "https://rpc.example.com/<redacted>",
		"https://rpc.example.com?":                         "https://rpc.example.com/<redacted>",
		"https://user:TOKENSECRET@rpc.example.com":         "https://rpc.example.com/<redacted>",
		"https://TOKENSECRET@rpc.example.com/":             "https://rpc.example.com/<redacted>",
		"https://user:TOKENSECRET@rpc.example.com/x":       "https://rpc.example.com/<redacted>",
		"http://[::1]:8545/TOKENSECRET":                    "http://[::1]:8545/<redacted>",
		"wss://rpc.example.com/ws/TOKENSECRET":             "wss://rpc.example.com/<redacted>",
		"https://rpc.example.com//":                        "https://rpc.example.com/<redacted>",
		// Not a URL with a scheme and a host: redacted whole.
		"rpc.example.com/TOKENSECRET": redactedValue,
		"TOKENSECRET":                 redactedValue,
		"https://":                    redactedValue,
		"https://rpc.example.com/%zz/TOKENSECRET": redactedValue, // does not parse
		"file:///home/operator-HOMESECRET/socket": redactedValue,
		"mailto:TOKENSECRET@example.com":          redactedValue,
	} {
		got := redactURL(raw)
		require.Equal(t, want, got, raw)
		require.NotContains(t, got, secretMarker, raw)
	}
}

func TestRedactGRPCTarget(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"":                                     "",
		"agglayer.example.com:443":             "agglayer.example.com:443",
		"localhost:50051":                      "localhost:50051",
		"agglayer.example.com:443/TOKENSECRET": "agglayer.example.com:443",
		"agglayer.example.com:443?token=TOKENSECRET":              "agglayer.example.com:443",
		"user:TOKENSECRET@agglayer.example.com:443":               "agglayer.example.com:443",
		"https://user:TOKENSECRET@agglayer.example.com:443/x?y=1": "agglayer.example.com:443",
		"dns:///agglayer.example.com:443":                         redactedValue, // no authority: not guessed
		"/TOKENSECRET":                                            redactedValue,
	} {
		got := redactGRPCTarget(raw)
		require.Equal(t, want, got, raw)
		require.NotContains(t, got, secretMarker, raw)
	}
}

// TestArchivedParameterRulesCoverConfig is the guard of the allow-list: every field of Config and Options
// that the parameters file can set must have an explicit rule in archivedParameterRules, and every field
// it cannot set (json:"-") must be listed in runtimeOnlyParameters. A new config field fails here until
// someone decides whether it may be archived in clear. Until then it is redacted anyway (ruleRedact is the
// rule of a field without one): see TestUnknownParametersAreRedacted.
func TestArchivedParameterRulesCoverConfig(t *testing.T) {
	t.Parallel()
	check := func(typ reflect.Type, prefix, goPrefix string) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, isParameter := parameterName(f)
			if !isParameter {
				if goPrefix+f.Name == "SignerConfig" { // redactedSignerConfig: only Method in clear
					continue
				}
				require.Contains(t, runtimeOnlyParameters, goPrefix+f.Name,
					"%s%s is not read from the parameters file: list it in runtimeOnlyParameters", goPrefix, f.Name)
				continue
			}
			require.Contains(t, archivedParameterRules, prefix+name, "config field %s%s (%q) has no rule in "+
				"archivedParameterRules: decide whether it is archived in clear (ruleClear), reduced (ruleURL, "+
				"ruleLocalPath...) or redacted (ruleRedact), and add it", goPrefix, f.Name, prefix+name)
		}
	}
	check(reflect.TypeFor[Config](), "", "")
	check(reflect.TypeFor[Options](), "options.", "Options.")

	// No stale rule: each one names a field that exists (a renamed field would silently lose its rule and be
	// redacted), and its parent is a table.
	for path := range archivedParameterRules {
		typ := reflect.TypeFor[Config]()
		parent := ""
		for _, key := range strings.Split(path, ".") {
			if parent != "" {
				require.Equal(t, ruleTable, archivedParameterRules[parent], "%s: %s is not a table", path, parent)
			}
			for typ.Kind() == reflect.Pointer {
				typ = typ.Elem()
			}
			require.Equal(t, reflect.Struct, typ.Kind(), "%s: %s is not a struct", path, parent)
			found := false
			for i := range typ.NumField() {
				if name, ok := parameterName(typ.Field(i)); ok && name == key {
					typ, found = typ.Field(i).Type, true
					break
				}
			}
			require.True(t, found, "archivedParameterRules has %q, which is not a config field", path)
			parent = strings.TrimPrefix(parent+"."+key, ".")
		}
	}
	for path := range runtimeOnlyParameters {
		typ := reflect.TypeFor[Config]()
		for _, name := range strings.Split(path, ".") {
			f, ok := typ.FieldByName(name)
			require.True(t, ok, "runtimeOnlyParameters has %q, which is not a config field", path)
			typ = f.Type
		}
	}
}

// TestUnknownParametersAreRedacted: a field without a rule (one added to the config later, or a setting of
// a nested struct that is not in the allow-list) never reaches the archive in clear.
func TestUnknownParametersAreRedacted(t *testing.T) {
	t.Parallel()
	type futureNested struct {
		Secret  string
		Enabled bool
		Limit   uint64
	}
	type futureOptions struct {
		BlockRange  int               `json:"blockRange"` // has a rule: in clear
		NewToken    string            `json:"newToken"`
		NewUnset    string            `json:"newUnset"`
		NewFlag     bool              `json:"newFlag"`
		NewCount    int               `json:"newCount"`
		NewRatio    float64           `json:"newRatio"`
		NewAddress  common.Address    `json:"newAddress"`
		NewList     []string          `json:"newList"`
		NewNumbers  []int             `json:"newNumbers"`
		NewNested   futureNested      `json:"newNested"`
		NewPointer  *futureNested     `json:"newPointer"`
		NewStructs  []futureNested    `json:"newStructs"`
		NewMap      map[string]string `json:"newMap"`
		NewHuge     uint64            `json:"newHuge"`
		NewNoTag    string
		NewInternal string `json:"-"`
	}
	r := &parametersRedactor{cfg: &Config{}}
	got := r.table(reflect.ValueOf(futureOptions{
		BlockRange: 5, NewToken: "FUTURESECRET", NewFlag: true, NewCount: 7, NewRatio: 1.5,
		NewAddress: common.HexToAddress("0x00000000000000000000000000000000000000a1"),
		NewList:    []string{"FUTURESECRET", ""}, NewNumbers: []int{1, 2},
		NewNested:  futureNested{Secret: "FUTURESECRET", Enabled: true, Limit: 9},
		NewStructs: []futureNested{{Secret: "FUTURESECRET", Limit: 3}},
		NewMap:     map[string]string{"FUTURESECRET": "FUTURESECRET"}, NewHuge: math.MaxUint64,
		NewNoTag: "FUTURESECRET", NewInternal: "FUTURESECRET",
	}), "options.")
	// Text is redacted wherever it is; what is not text is archived as it is.
	require.Equal(t, map[string]any{
		"blockRange": int64(5), "newToken": redactedValue, "newUnset": "", "NewNoTag": redactedValue,
		"newFlag": true, "newCount": int64(7), "newRatio": 1.5,
		"newAddress": "0x00000000000000000000000000000000000000A1",
		"newList":    []any{redactedValue, ""}, "newNumbers": []any{int64(1), int64(2)},
		"newNested":  map[string]any{"Secret": redactedValue, "Enabled": true, "Limit": int64(9)},
		"newStructs": []any{map[string]any{"Secret": redactedValue, "Enabled": false, "Limit": int64(3)}},
	}, got)
	require.ElementsMatch(t, []string{"options.newMap", "options.newHuge"}, r.omitted,
		"only what cannot be written (a map, a number TOML cannot hold) is left out, and named")
	encoded, err := toml.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "FUTURESECRET")

	// A rule that does not fit the type of its field does not archive text in clear either.
	type wrongTypes struct {
		L2RPCURL    []string          `json:"l2RpcUrl"`    // ruleURL: applied to each
		TargetBlock map[string]string `json:"targetBlock"` // ruleClear
		Options     map[string]string `json:"options"`     // ruleTable
	}
	r = &parametersRedactor{cfg: &Config{}}
	got = r.table(reflect.ValueOf(wrongTypes{
		L2RPCURL: []string{"https://rpc.example.com/FUTURESECRET"}, TargetBlock: map[string]string{"a": "FUTURESECRET"},
		Options: map[string]string{"a": "FUTURESECRET"},
	}), "")
	require.Equal(t, map[string]any{"l2RpcUrl": []any{"https://rpc.example.com/" + redactedValue}}, got)
	require.Len(t, r.omitted, 2)

	// A setting of a nested struct without a rule: here the gRPC URL, with its rule taken away.
	cfg := writeTestParameters(t, t.TempDir(), "parameters.toml", "out")
	r = &parametersRedactor{cfg: cfg}
	nested := r.table(reflect.ValueOf(*cfg.Options.AgglayerClient.GRPC), "options.agglayerClient.unknown.")
	require.Equal(t, redactedValue, nested["URL"], "text without a rule is redacted")
	require.Equal(t, true, nested["UseTLS"], "what is not text is archived as it is")
	require.Equal(t, "42s", nested["RequestTimeout"])
	require.Contains(t, nested, "Retry")
	require.Empty(t, r.omitted)
}

// TestAgglayerClientSettingsInClear: the settings of the agglayer client other than its URL are not
// sensitive and are archived as they are (cache, rate limits, message size, retry exclusions), so the file
// has no "not archived" note for them and reads back to the same client config.
func TestAgglayerClientSettingsInClear(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	extra := `
[options.agglayerClient]
Cached = true
[options.agglayerClient.ConfigurationCache]
TTL = "30s"
Capacity = 16
GetNetworkInfo = "cached"
SendCertificate = "forbidden"
[[options.agglayerClient.APIRateLimits]]
MethodName = "SendCertificate"
[options.agglayerClient.APIRateLimits.RateLimit]
NumRequests = 3
Interval = "1m"
[options.agglayerClient.GRPC.Retry]
MaxAttempts = 4
InitialBackoff = "2s"
MaxBackoff = "20s"
BackoffMultiplier = 1.5
[[options.agglayerClient.GRPC.Retry.Excluded]]
ServiceName = "agglayer.node.v1.NodeStateService"
MethodName = "GetNetworkInfo"
`
	content := strings.ReplaceAll(testParametersTOML, "%OUTPUT_DIR%", "out")
	content = strings.Replace(content, "\n[signerConfig]", extra+"\n[signerConfig]", 1)
	require.Contains(t, content, "Excluded")
	p := filepath.Join(dir, "parameters.toml")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	cfg, err := LoadConfig(p)
	require.NoError(t, err)
	require.True(t, cfg.Options.AgglayerClient.Cached)
	require.Len(t, cfg.Options.AgglayerClient.APIRateLimits, 1)
	require.Len(t, cfg.Options.AgglayerClient.GRPC.Retry.Excluded, 1)

	data, err := redactedParametersTOML(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(data), "not archived")
	require.NotContains(t, string(data), secretMarker)
	client, ok := decodeTOML(t, data)["options"].(map[string]any)["agglayerClient"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, client["Cached"])
	cache, ok := client["ConfigurationCache"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "30s", cache["TTL"])
	require.Equal(t, int64(16), cache["Capacity"])
	require.Equal(t, "cached", cache["GetNetworkInfo"])
	require.Equal(t, "forbidden", cache["SendCertificate"])
	require.Equal(t, []any{map[string]any{
		"MethodName": "SendCertificate", "RateLimit": map[string]any{"NumRequests": int64(3), "Interval": "1m0s"},
	}}, client["APIRateLimits"])
	grpc, ok := client["GRPC"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, int64(cfg.Options.AgglayerClient.GRPC.MaxDecodingMessageSize), grpc["MaxDecodingMessageSize"])
	require.Equal(t, "agglayer.example.com:443", grpc["URL"], "the URL is still reduced to host:port")
	retry, ok := grpc["Retry"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{map[string]any{
		"ServiceName": "agglayer.node.v1.NodeStateService", "MethodName": "GetNetworkInfo",
	}}, retry["Excluded"])

	// It reads back to the same client config, the URL aside.
	back := filepath.Join(t.TempDir(), runarchive.ParametersFile)
	require.NoError(t, os.WriteFile(back, data, 0o600))
	reloaded, err := LoadConfig(back)
	require.NoError(t, err)
	want := cfg.Options.AgglayerClient
	grpcCfg := *want.GRPC
	grpcCfg.URL = "agglayer.example.com:443"
	want.GRPC = &grpcCfg
	require.Equal(t, want, reloaded.Options.AgglayerClient)
}

// TestArchiveParametersSameForTOMLAndJSON: the archived TOML only depends on the content of the parameters,
// not on the format of the file; the format and the hash of the file read are recorded apart.
func TestArchiveParametersSameForTOMLAndJSON(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fromTOML, err := archiveParameters(writeTestParameters(t, dir, "parameters.toml", "out"))
	require.NoError(t, err)
	fromJSON, err := archiveParameters(writeTestParameters(t, dir, "parameters.json", "out"))
	require.NoError(t, err)
	noExt, err := archiveParameters(writeTestParameters(t, dir, "parameters", "out"))
	require.NoError(t, err)

	require.Equal(t, string(fromTOML.Data), string(fromJSON.Data))
	require.Equal(t, runarchive.ParametersSourceTOML, fromTOML.SourceFormat)
	require.Equal(t, runarchive.ParametersSourceJSON, fromJSON.SourceFormat)
	require.Equal(t, runarchive.ParametersSourceJSON, noExt.SourceFormat, "LoadConfig reads anything but .toml as JSON")
	for name, p := range map[string]*runarchive.Parameters{"parameters.toml": fromTOML, "parameters.json": fromJSON} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		sum := sha256.Sum256(raw)
		require.Equal(t, hex.EncodeToString(sum[:]), p.SourceSHA256, "the hash of %s as it was read", name)
	}
	require.NotEqual(t, fromTOML.SourceSHA256, fromJSON.SourceSHA256)

	// A config that LoadConfig did not read has no source to record.
	_, err = archiveParameters(&Config{})
	require.ErrorIs(t, err, errParametersSourceUnknown)
}

// TestArchivedParametersParseBack: the archived TOML is a parameters file LoadConfig reads, and it gives
// the same effective parameters (archiving it again gives the same bytes), the redacted values aside.
func TestArchivedParametersParseBack(t *testing.T) {
	t.Parallel()
	for name, deltaMode := range map[string]bool{"full": false, "delta": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := writeTestParameters(t, t.TempDir(), "parameters.json", "out")
			if deltaMode {
				cfg.Options.DeltaMode = true
				cfg.Options.PreviousRun = "gs://example-bucket/runs/7/0000000003"
				cfg.Options.DeltaExitsFile = filepath.Join(filepath.Dir(cfg.ConfigPath), "exits.json")
				cfg.Options.AllowDeltaExitsWithoutLedger = true
				cfg.ExitAddress = [20]byte{}
			}
			archived, err := redactedParametersTOML(cfg)
			require.NoError(t, err)

			p := filepath.Join(t.TempDir(), runarchive.ParametersFile)
			require.NoError(t, os.WriteFile(p, archived, 0o600))
			back, err := LoadConfig(p)
			require.NoError(t, err)

			again, err := redactedParametersTOML(back)
			require.NoError(t, err)
			require.Equal(t, string(archived), string(again))

			// Spot checks on the typed config: values in clear survive, redacted ones are placeholders.
			require.Equal(t, cfg.L2BridgeAddress, back.L2BridgeAddress)
			require.Equal(t, cfg.TargetBlock, back.TargetBlock)
			require.Equal(t, cfg.L2NetworkID, back.L2NetworkID)
			require.Equal(t, cfg.Options.ExtraERC20Contracts, back.Options.ExtraERC20Contracts)
			require.Equal(t, cfg.Options.CapMode, back.Options.CapMode)
			require.Equal(t, cfg.Options.L1EndBlock, back.Options.L1EndBlock)
			require.Equal(t, cfg.Options.DeltaMode, back.Options.DeltaMode)
			require.Equal(t, cfg.Options.AllowDeltaExitsWithoutLedger, back.Options.AllowDeltaExitsWithoutLedger)
			require.Equal(t, cfg.Options.AgglayerClient.GRPC.RequestTimeout, back.Options.AgglayerClient.GRPC.RequestTimeout)
			retry, backRetry := *cfg.Options.AgglayerClient.GRPC.Retry, *back.Options.AgglayerClient.GRPC.Retry
			require.Empty(t, backRetry.Excluded)
			backRetry.Excluded = retry.Excluded // an unset list is written as an empty one
			require.Equal(t, retry, backRetry)
			require.Equal(t, "agglayer.example.com:443", back.Options.AgglayerClient.GRPC.URL)
			require.Equal(t, cfg.SignerConfig.Method, back.SignerConfig.Method)
			require.Equal(t, redactedValue, back.Options.AgglayerAdminToken)
			require.Equal(t, "https://l1-rpc.example.com/"+redactedValue, back.L1RPCURL)
			require.Equal(t, filepath.Join(filepath.Dir(p), "out"), back.Options.OutputDir)
		})
	}
}

// uploadParametersRun writes a settled run and the parameters file of its upload, with secrets in it.
func uploadParametersRun(t *testing.T, name string) (*Config, runarchive.Location) {
	t.Helper()
	dir, _ := writePreviousRun(t, fileSignedCertificate, 3, nil)
	cfg := writeTestParameters(t, t.TempDir(), name, dir)
	cfg.Options.ArchiveURI = testArchiveURI
	cfg.Options.ArchiveCacheDir = t.TempDir()
	cfg.Options.ArchiveMetaFiles = nil
	loc, err := runarchive.ParseURI(testRunURI)
	require.NoError(t, err)
	return cfg, loc
}

// TestUploadArchivesParameters: --step upload stores the redacted parameters as an uncompressed object,
// right before the manifest, and the version 2 manifest describes them in its own entry.
func TestUploadArchivesParameters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, loc := uploadParametersRun(t, "parameters.json")
	cfg.Options.Permissive = true
	objs := &archivetest.Objects{}
	open := archivetest.Opener(t, objs)
	require.NoError(t, runUpload(ctx, cfg, open))

	// Order: the files, then the parameters, then the manifest (still last).
	n := len(objs.Creates)
	require.Equal(t, loc.ObjectName(runarchive.ManifestFile), objs.Creates[n-1])
	require.Equal(t, loc.ObjectName(runarchive.ParametersFile), objs.Creates[n-2])
	for _, name := range objs.Creates[:n-2] {
		require.True(t, strings.HasSuffix(name, ".zst"), name)
	}

	// The object is the TOML itself, not compressed, and holds no secret.
	want, err := archiveParameters(cfg)
	require.NoError(t, err)
	stored, ok := objs.Get(loc.ObjectName(runarchive.ParametersFile))
	require.True(t, ok)
	require.Equal(t, string(want.Data), string(stored))
	require.True(t, strings.HasPrefix(string(stored), "# exit_certificate"))
	require.NotContains(t, string(stored), secretMarker)
	require.NotEmpty(t, decodeTOML(t, stored))
	_, compressed := objs.Get(loc.ObjectName(runarchive.ParametersFile + ".zst"))
	require.False(t, compressed)
	for name, data := range objs.Data {
		require.NotContains(t, string(data), secretMarker, name)
	}

	// The manifest: version 2, the parameters in their own entry (not one of the files), data version as before.
	raw, ok := objs.Get(loc.ObjectName(runarchive.ManifestFile))
	require.True(t, ok)
	var m runarchive.Manifest
	require.NoError(t, json.Unmarshal(raw, &m))
	require.Equal(t, 2, m.Version)
	require.Equal(t, ArchiveDataVersion, m.DataVersion)
	sum := sha256.Sum256(stored)
	require.Equal(t, &runarchive.ParametersEntry{
		Path: runarchive.ParametersFile, Size: int64(len(stored)), SHA256: hex.EncodeToString(sum[:]),
		CRC32C: archivetest.CRC32C(stored), SourceFormat: "json", SourceSHA256: cfg.ConfigSHA256,
	}, m.Parameters)
	_, isFile := m.File(runarchive.ParametersFile)
	require.False(t, isFile, "the local copy in the output dir is not uploaded as a file of the run")
	for _, f := range m.Files {
		require.NotContains(t, f.Path, runarchive.ParametersFile)
	}
	localCopy, err := os.ReadFile(filepath.Join(cfg.Options.OutputDir, runarchive.ParametersFile))
	require.NoError(t, err)
	require.Equal(t, string(stored), string(localCopy), "the local copy is the archived object, byte for byte")
	require.Equal(t, "true", m.Info[manifestInfoPermissive], "--permissive is recorded in the info")
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	require.JSONEq(t, `{"path":"exit-certificate-parameters.toml","size":`+string(mustJSON(t, len(stored)))+
		`,"sha256":"`+m.Parameters.SHA256+`","crc32c":`+string(mustJSON(t, m.Parameters.CRC32C))+
		`,"sourceFormat":"json","sourceSha256":"`+cfg.ConfigSHA256+`"}`, string(fields["parameters"]))

	// Read back and verified on request; the local copy of the manifest has the entry too.
	store, _, err := open(ctx, loc.Bucket)
	require.NoError(t, err)
	archived, err := runarchive.ReadManifest(ctx, store, loc)
	require.NoError(t, err)
	got, err := runarchive.ReadParameters(ctx, store, loc, archived)
	require.NoError(t, err)
	require.Equal(t, string(stored), string(got))
	var local runarchive.Manifest
	require.NoError(t, loadJSON(cfg.Options.OutputDir, runarchive.ManifestFile, &local))
	require.Equal(t, m.Parameters, local.Parameters)

	// Uploading again is a no-op with the local copy of the parameters present (it is not a file of the run),
	// and also with other parameters (they are not part of the run's identity): the archive keeps what it
	// has, and the local copy is rewritten from the config.
	require.NoError(t, runUpload(ctx, cfg, open))
	require.Len(t, objs.Creates, n)
	cfg.Options.ConcurrencyLimit++
	cfg.Options.Permissive = false
	require.NoError(t, runUpload(ctx, cfg, open))
	require.Len(t, objs.Creates, n)
	after, _ := objs.Get(loc.ObjectName(runarchive.ParametersFile))
	require.Equal(t, string(stored), string(after))
	localCopy, err = os.ReadFile(filepath.Join(cfg.Options.OutputDir, runarchive.ParametersFile))
	require.NoError(t, err)
	require.NotEqual(t, string(stored), string(localCopy))
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return data
}

// TestUploadOverVersion1Run: a run archived before the parameters existed (version 1 manifest) is left as
// it is. Uploading it again uploads nothing, not even the parameters: the archive is write-once.
func TestUploadOverVersion1Run(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, loc := uploadParametersRun(t, "parameters.toml")
	objs := &archivetest.Objects{}
	open := archivetest.Opener(t, objs)
	require.NoError(t, runUpload(ctx, cfg, open))

	// Turn the archived run into what the previous version of the tool wrote.
	manifestName := loc.ObjectName(runarchive.ManifestFile)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(objs.Delete(manifestName), &m))
	delete(m, "parameters")
	m["version"] = json.RawMessage("1")
	v1, err := json.Marshal(m)
	require.NoError(t, err)
	objs.Data[manifestName] = v1
	objs.Delete(loc.ObjectName(runarchive.ParametersFile))
	require.NoError(t, os.Remove(filepath.Join(cfg.Options.OutputDir, runarchive.ManifestFile)))
	objs.Creates = nil

	for _, dryRun := range []bool{true, false} {
		cfg.Options.DryRun = dryRun
		require.NoError(t, runUpload(ctx, cfg, open))
		require.Empty(t, objs.Creates)
		_, ok := objs.Get(loc.ObjectName(runarchive.ParametersFile))
		require.False(t, ok, "no parameters are added to a run archived without them")
		got, _ := objs.Get(manifestName)
		require.Equal(t, string(v1), string(got))
	}
	// The delta mode still reads it as a previous run.
	deltaCfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
		PreviousRun: testRunURI, ArchiveCacheDir: t.TempDir(),
	}}
	require.NoError(t, resolvePreviousRun(ctx, deltaCfg, open, nil))
	require.NotEmpty(t, deltaCfg.Options.PreviousRunArchiveManifestSHA256)
}

// TestDryRunUploadShowsRedactedParameters: the dry run prints the parameters the real upload would archive,
// redacted, plans their object and writes nothing.
func TestDryRunUploadShowsRedactedParameters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, loc := uploadParametersRun(t, "parameters.toml")
	params, err := archiveParameters(cfg)
	require.NoError(t, err)

	report := dryRunParametersReport(loc, params)
	require.Contains(t, report, "DRY RUN")
	require.Contains(t, report, loc.ObjectName(runarchive.ParametersFile))
	require.Contains(t, report, "from the toml file with sha256 "+cfg.ConfigSHA256)
	require.Contains(t, report, string(params.Data), "the whole redacted TOML is shown")
	require.Contains(t, report, `l2RpcUrl = 'https://l2-rpc.example.com:8545/<redacted>'`)
	require.NotContains(t, report, secretMarker)

	// The dry run leaves the redacted parameters in the output dir, to be read before the real upload, and
	// nothing else: no object, no manifest copy.
	cfg.Options.DryRun = true
	objs := &archivetest.Objects{}
	dir := cfg.Options.OutputDir
	local := filepath.Join(dir, runarchive.ParametersFile)
	require.NoFileExists(t, local)
	before := snapshotDir(t, dir)
	require.NoError(t, runUpload(ctx, cfg, archivetest.Opener(t, objs)))
	require.Empty(t, objs.Creates)
	require.Empty(t, objs.Data)
	require.Equal(t, before, snapshotDir(t, dir))
	require.NoFileExists(t, filepath.Join(dir, runarchive.ManifestFile))
	written, err := os.ReadFile(local)
	require.NoError(t, err)
	require.Equal(t, string(params.Data), string(written))
	require.NotContains(t, string(written), secretMarker)
	require.NoFileExists(t, local+".partial")

	// A stale copy is replaced (it is derived from the config), and the real upload that follows archives
	// those very bytes, without taking the local copy for a file of the run.
	require.NoError(t, os.WriteFile(local, []byte("stale"), 0o600))
	cfg.Options.DryRun = false
	require.NoError(t, runUpload(ctx, cfg, archivetest.Opener(t, objs)))
	written, err = os.ReadFile(local)
	require.NoError(t, err)
	stored, ok := objs.Get(loc.ObjectName(runarchive.ParametersFile))
	require.True(t, ok)
	require.Equal(t, string(stored), string(written))
	_, asRunFile := objs.Get(loc.ObjectName(runarchive.ParametersFile + ".zst"))
	require.False(t, asRunFile)
}
