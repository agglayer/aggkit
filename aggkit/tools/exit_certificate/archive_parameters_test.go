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

	"github.com/agglayer/aggkit/aggkit/agglayer"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive/archivetest"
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
		"http://[2001:db8::1]/":        "http://[2001:db8::1]/",
		"wss://rpc.example.com:443/":   "wss://rpc.example.com:443/",
		"HTTPS://RPC.example.com:8443": "HTTPS://RPC.example.com:8443",
		"http://l2_rpc-1.internal:80":  "http://l2_rpc-1.internal:80",
		// Anything else in it (presumably an API key): dropped and replaced.
		"https://rpc.example.com/v2/TOKENSECRET":           "https://rpc.example.com/<redacted>",
		"https://rpc.example.com:8443/x?key=TOKENSECRET#f": "https://rpc.example.com:8443/<redacted>",
		"https://rpc.example.com?key=TOKENSECRET":          "https://rpc.example.com/<redacted>",
		"https://rpc.example.com/?key=TOKENSECRET":         "https://rpc.example.com/<redacted>",
		"https://rpc.example.com#TOKENSECRET":              "https://rpc.example.com/<redacted>",
		"https://rpc.example.com/#TOKENSECRET":             "https://rpc.example.com/<redacted>",
		"https://rpc.example.com?":                         "https://rpc.example.com/<redacted>",
		"https://rpc.example.com//":                        "https://rpc.example.com/<redacted>",
		"http://[::1]:8545/TOKENSECRET":                    "http://[::1]:8545/<redacted>",
		"wss://rpc.example.com/ws/TOKENSECRET":             "wss://rpc.example.com/<redacted>",
		// Userinfo is dropped whole: up to the last "@", whatever the password holds.
		"https://user:TOKENSECRET@rpc.example.com":            "https://rpc.example.com/<redacted>",
		"https://TOKENSECRET@rpc.example.com/":                "https://rpc.example.com/<redacted>",
		"https://user:TOKENSECRET@rpc.example.com/x":          "https://rpc.example.com/<redacted>",
		"https://key:123456@rpc.example.com/":                 "https://rpc.example.com/<redacted>", // numeric password
		"https://key:TOKEN@SECRET@rpc.example.com:8443":       "https://rpc.example.com:8443/<redacted>",
		"https://user:TOKENSECRET@[2001:db8::1]:8545/x":       "https://[2001:db8::1]:8545/<redacted>",
		"https://us%40er:TOKEN%2FSECRET@rpc.example.com:8443": "https://rpc.example.com:8443/<redacted>",
		// A "/", "?" or "#" before the last "@": a credential holding it, or an "@" in the path or query.
		// The host cannot be told apart from the credential with certainty: redacted whole.
		"https://key:123456/x@rpc.example.com/":         redactedValue, // numeric password read as a port
		"https://key:TOKEN/SECRET@rpc.example.com/":     redactedValue,
		"https://key:TOKEN?SECRET@rpc.example.com":      redactedValue,
		"https://key:TOKEN#SECRET@rpc.example.com:8443": redactedValue,
		"https://key:TOKEN#SEC@RET@[::1]:8545":          redactedValue,
		"https://rpc.example.com/v2/TOKEN@SECRET":       redactedValue,
		"https://rpc.example.com/x?key=TOKEN@SECRET":    redactedValue,
		// Not a clean host[:port] after the scheme: redacted whole.
		"https://key:123456/x":                    redactedValue, // "port" out of range: a numeric password
		"https://key:TOKENSECRET/x":               redactedValue, // "port" is not a number
		"https://rpc.example.com:0/x":             redactedValue,
		"https://rpc.example.com:8545:1/x":        redactedValue,
		"https://[::1/TOKENSECRET":                redactedValue,
		"https://[TOKENSECRET]:8545":              redactedValue,
		"https://[::1]TOKENSECRET":                redactedValue,
		"https://[::1%25TOKENSECRET]:8545":        redactedValue, // zone
		"https://TOKEN SECRET.example.com":        redactedValue,
		"https://TOKEN%2FSECRET.example.com":      redactedValue,
		"https://@":                               redactedValue,
		"https://":                                redactedValue,
		"https://:8545":                           redactedValue,
		"rpc.example.com/TOKENSECRET":             redactedValue, // no scheme
		"TOKENSECRET":                             redactedValue,
		"1https://rpc.example.com":                redactedValue,
		"file:///home/operator-HOMESECRET/socket": redactedValue,
		"mailto:TOKENSECRET@example.com":          redactedValue,
	} {
		got := redactURL(raw)
		require.Equal(t, want, got, raw)
		require.NotContains(t, got, "SECRET", raw)
		require.NotContains(t, got, "TOKEN", raw)
		require.NotContains(t, got, "123456", raw)
	}
}

func TestRedactGRPCTarget(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"":                                     "",
		"agglayer.example.com:443":             "agglayer.example.com:443",
		"agglayer.example.com":                 "agglayer.example.com",
		"localhost:50051":                      "localhost:50051",
		"[2001:db8::1]:443":                    "[2001:db8::1]:443",
		"agglayer.example.com:443/TOKENSECRET": "agglayer.example.com:443",
		"agglayer.example.com:443?token=TOKENSECRET":              "agglayer.example.com:443",
		"agglayer.example.com:443#TOKENSECRET":                    "agglayer.example.com:443",
		"user:TOKENSECRET@agglayer.example.com:443":               "agglayer.example.com:443",
		"user:123456@agglayer.example.com:443":                    "agglayer.example.com:443", // numeric password
		"user:TOKEN@SECRET@agglayer.example.com:443":              "agglayer.example.com:443",
		"user:TOKENSECRET@[2001:db8::1]:443/x":                    "[2001:db8::1]:443",
		"https://user:TOKENSECRET@agglayer.example.com:443/x?y=1": "agglayer.example.com:443",
		"https://agglayer.example.com:443":                        "agglayer.example.com:443",
		// A "/", "?" or "#" inside the userinfo: cutting there would keep the start of the credential.
		"user:TOKEN#SECRET@agglayer.example.com:443":         redactedValue,
		"user:TOKEN/SECRET@agglayer.example.com:443":         redactedValue,
		"user:TOKEN?SECRET@agglayer.example.com:443":         redactedValue,
		"user:123456/x@agglayer.example.com:443":             redactedValue,
		"user:TOKEN#SEC@RET@[2001:db8::1]:443":               redactedValue,
		"https://user:TOKEN#SECRET@agglayer.example.com:443": redactedValue,
		"agglayer.example.com:443/x@TOKENSECRET":             redactedValue,
		// Not a clean host[:port].
		"user:TOKENSECRET":                redactedValue, // a credential alone: the "port" is not a number
		"user:123456":                     redactedValue, // numeric password: not a port
		"dns:agglayer.example.com:443":    redactedValue,
		"dns:///agglayer.example.com:443": redactedValue, // no authority: not guessed
		"unix:/run/TOKENSECRET.sock":      redactedValue,
		"/TOKENSECRET":                    redactedValue,
		"<AGGLAYER_GRPC_URL>":             redactedValue,
		"[::1":                            redactedValue,
		"agglayer.example.com:":           redactedValue,
	} {
		got := redactGRPCTarget(raw)
		require.Equal(t, want, got, raw)
		require.NotContains(t, got, "SECRET", raw)
		require.NotContains(t, got, "TOKEN", raw)
		require.NotContains(t, got, "123456", raw)
	}
}

// TestArchivedParameterRulesCoverConfig is the guard of the allow-list: every field the parameters file can
// set must have an explicit rule in archivedParameterRules, in Config, in Options and in every struct below
// them that is archived as a table (the agglayer client and its nested structs, defined in other packages,
// lists of structs included). Every field it cannot set (json:"-") must be listed in runtimeOnlyParameters.
// A new field fails here until someone decides whether it may be archived in clear. Until then its text is
// redacted anyway (ruleRedact is the rule of a field without one): see TestUnknownParametersAreRedacted.
func TestArchivedParameterRulesCoverConfig(t *testing.T) {
	t.Parallel()
	covered := map[string]struct{}{}
	var check func(typ reflect.Type, prefix, goPrefix string)
	check = func(typ reflect.Type, prefix, goPrefix string) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, isParameter := parameterName(f)
			if !isParameter {
				if !f.IsExported() || goPrefix+f.Name == "SignerConfig" { // redactedSignerConfig: only Method in clear
					continue
				}
				require.Contains(t, runtimeOnlyParameters, goPrefix+f.Name,
					"%s%s is not read from the parameters file: list it in runtimeOnlyParameters", goPrefix, f.Name)
				continue
			}
			path := prefix + name
			require.Contains(t, archivedParameterRules, path, "config field %s%s (%q) has no rule in "+
				"archivedParameterRules: decide whether it is archived in clear (ruleClear), reduced (ruleURL, "+
				"ruleLocalPath...) or redacted (ruleRedact), and add it", goPrefix, f.Name, path)
			covered[path] = struct{}{}

			// A table, or a list of tables: every field below needs its rule too.
			ft := f.Type
			for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
				ft = ft.Elem()
			}
			isStruct := ft.Kind() == reflect.Struct
			if _, leaf := clearLeaf(reflect.New(ft).Elem()); leaf {
				isStruct = false
			}
			switch rule := archivedParameterRules[path]; {
			case rule == ruleTable:
				require.True(t, isStruct, "%s is a ruleTable but %s is not a struct", path, ft)
				check(ft, path+".", goPrefix+f.Name+".")
			case isStruct:
				// Only ruleRedact may sit on a struct without rules for its fields: it walks it redacting.
				require.Equal(t, ruleRedact, rule, "%s is a struct (%s): give it ruleTable and a rule per field, "+
					"a rule for one value would not look at what it contains", path, ft)
			}
		}
	}
	check(reflect.TypeFor[Config](), "", "")

	// The structs of other packages the walk must have reached.
	for _, path := range []string{
		"options.agglayerClient.GRPC.Retry.Excluded.ServiceName",
		"options.agglayerClient.ConfigurationCache.GetNetworkInfo",
		"options.agglayerClient.APIRateLimits.RateLimit.Interval",
	} {
		require.Contains(t, covered, path)
	}
	// No stale rule: each one names a field that exists (a renamed field would silently lose its rule and be
	// redacted).
	for path := range archivedParameterRules {
		require.Contains(t, covered, path, "archivedParameterRules has %q, which is not a config field", path)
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
	require.ElementsMatch(t, []string{"options.newMap", "options.newHuge"}, r.unwritable,
		"what cannot be written (a map, a number TOML cannot hold) is recorded: archiving the config fails")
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
	require.Len(t, r.unwritable, 2)

	// A setting of a nested struct without a rule: here the gRPC URL, with its rule taken away.
	cfg := writeTestParameters(t, t.TempDir(), "parameters.toml", "out")
	r = &parametersRedactor{cfg: cfg}
	nested := r.table(reflect.ValueOf(*cfg.Options.AgglayerClient.GRPC), "options.agglayerClient.unknown.")
	require.Equal(t, redactedValue, nested["URL"], "text without a rule is redacted")
	require.Equal(t, true, nested["UseTLS"], "what is not text is archived as it is")
	require.Equal(t, "42s", nested["RequestTimeout"])
	require.Contains(t, nested, "Retry")
	require.Empty(t, r.unwritable)
}

// TestFutureFieldsOfAllowedStructsAreRedacted: the structs of the agglayer client are archived field by
// field, each by its own rule, so a text field added to one of them later (also to the elements of a list)
// is redacted until it gets a rule, while the fields known today stay in clear.
func TestFutureFieldsOfAllowedStructsAreRedacted(t *testing.T) {
	t.Parallel()
	type futureMethod struct {
		ServiceName string
		MethodName  string
		AuthToken   string
	}
	type futureRateLimit struct {
		NumRequests int
		Interval    string
		Secret      string
	}
	type futureAPIRateLimit struct {
		MethodName string
		RateLimit  futureRateLimit
		APIKey     string
	}
	type futureCache struct {
		TTL            string
		Capacity       uint64
		GetNetworkInfo string
		APIKey         string
		Credentials    *futureMethod
	}
	type futureRetry struct {
		MaxAttempts int
		Excluded    []futureMethod
	}
	type futureGRPC struct {
		URL   string
		Retry *futureRetry
		Token string
	}
	type futureClient struct {
		GRPC               *futureGRPC
		Cached             bool
		ConfigurationCache *futureCache
		APIRateLimits      []futureAPIRateLimit
		Password           string
	}
	r := &parametersRedactor{cfg: &Config{}}
	got, ok := r.value(reflect.ValueOf(futureClient{
		GRPC: &futureGRPC{
			URL: "agglayer.example.com:443/FUTURESECRET", Token: "FUTURESECRET",
			Retry: &futureRetry{MaxAttempts: 3, Excluded: []futureMethod{
				{ServiceName: "svc", MethodName: "m", AuthToken: "FUTURESECRET"},
			}},
		},
		Cached: true,
		ConfigurationCache: &futureCache{
			TTL: "30s", Capacity: 4, GetNetworkInfo: "cached", APIKey: "FUTURESECRET",
			Credentials: &futureMethod{ServiceName: "FUTURESECRET"},
		},
		APIRateLimits: []futureAPIRateLimit{{
			MethodName: "SendCertificate", APIKey: "FUTURESECRET",
			RateLimit: futureRateLimit{NumRequests: 3, Interval: "1m", Secret: "FUTURESECRET"},
		}},
		Password: "FUTURESECRET",
	}), "options.agglayerClient")
	require.True(t, ok)
	require.Equal(t, map[string]any{
		"GRPC": map[string]any{
			"URL": "agglayer.example.com:443", "Token": redactedValue,
			"Retry": map[string]any{"MaxAttempts": int64(3), "Excluded": []any{
				map[string]any{"ServiceName": "svc", "MethodName": "m", "AuthToken": redactedValue},
			}},
		},
		"Cached": true,
		"ConfigurationCache": map[string]any{
			"TTL": "30s", "Capacity": int64(4), "GetNetworkInfo": "cached", "APIKey": redactedValue,
			"Credentials": map[string]any{"ServiceName": redactedValue, "MethodName": "", "AuthToken": ""},
		},
		"APIRateLimits": []any{map[string]any{
			"MethodName": "SendCertificate", "APIKey": redactedValue,
			"RateLimit": map[string]any{"NumRequests": int64(3), "Interval": "1m", "Secret": redactedValue},
		}},
		"Password": redactedValue,
	}, got)
	encoded, err := toml.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "FUTURESECRET")
}

// TestUnwritableParameterIsAnError: a parameter that is set and cannot be written to TOML is not left out of
// the archived file: archiving fails, naming it, before anything is written (the local copy included) or
// uploaded, in a dry run too. ConfigurationCache.Capacity is a uint64 and TOML integers stop at int64.
func TestUnwritableParameterIsAnError(t *testing.T) {
	t.Parallel()
	const path = "options.agglayerClient.ConfigurationCache.Capacity"
	for _, dryRun := range []bool{true, false} {
		cfg, _ := uploadParametersRun(t, "parameters.toml")
		cfg.Options.DryRun = dryRun
		cfg.Options.AgglayerClient.ConfigurationCache = &agglayer.CacheConfig{Capacity: math.MaxUint64}

		_, err := redactedParametersTOML(cfg)
		require.ErrorIs(t, err, errParameterNotWritable)
		require.ErrorContains(t, err, path)
		_, err = archiveParameters(cfg)
		require.ErrorIs(t, err, errParameterNotWritable)

		objs := &archivetest.Objects{}
		before := snapshotDir(t, cfg.Options.OutputDir)
		err = runUpload(context.Background(), cfg, archivetest.Opener(t, objs))
		require.ErrorIs(t, err, errParameterNotWritable)
		require.ErrorContains(t, err, path)
		require.Empty(t, objs.Creates)
		require.Empty(t, objs.Data)
		require.Equal(t, before, snapshotDir(t, cfg.Options.OutputDir))
		require.NoFileExists(t, filepath.Join(cfg.Options.OutputDir, runarchive.ParametersFile))

		// The largest value TOML can hold is archived.
		cfg.Options.AgglayerClient.ConfigurationCache.Capacity = math.MaxInt64
		data, err := redactedParametersTOML(cfg)
		require.NoError(t, err)
		require.Contains(t, string(data), "Capacity = 9223372036854775807")
	}
}

// TestArchivedParametersWithoutAgglayerClient: a config without options.agglayerClient has no gRPC client,
// and neither has the archived file read back (the table alone would make LoadConfig install the default
// client, localhost:50051). Archiving it again gives the same bytes.
func TestArchivedParametersWithoutAgglayerClient(t *testing.T) {
	t.Parallel()
	content := strings.ReplaceAll(testParametersTOML, "%OUTPUT_DIR%", "out")
	start := strings.Index(content, "[options.agglayerClient.GRPC]")
	end := strings.Index(content, "[signerConfig]")
	require.True(t, start > 0 && end > start)
	p := filepath.Join(t.TempDir(), "parameters.toml")
	require.NoError(t, os.WriteFile(p, []byte(content[:start]+content[end:]), 0o600))
	cfg, err := LoadConfig(p)
	require.NoError(t, err)
	require.Nil(t, cfg.Options.AgglayerClient.GRPC)

	archived, err := redactedParametersTOML(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(archived), "agglayerClient")

	back := filepath.Join(t.TempDir(), runarchive.ParametersFile)
	require.NoError(t, os.WriteFile(back, archived, 0o600))
	reloaded, err := LoadConfig(back)
	require.NoError(t, err)
	require.Nil(t, reloaded.Options.AgglayerClient.GRPC, "no client appears by reading the archived file")
	require.Equal(t, cfg.Options.AgglayerClient, reloaded.Options.AgglayerClient)
	again, err := redactedParametersTOML(reloaded)
	require.NoError(t, err)
	require.Equal(t, string(archived), string(again))
}

// TestRedactedParametersSameForRelativeAndAbsoluteConfigPath: the archived parameters do not depend on how
// --config was typed. With an absolute path in the file and a relative --config, local paths used to be
// reduced against the relative directory (filepath.Rel failed, the path was archived as its base name), so
// a retry with the other spelling was refused for good with ErrParametersConflict.
func TestRedactedParametersSameForRelativeAndAbsoluteConfigPath(t *testing.T) { //nolint:paralleltest // t.Chdir
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o700))
	absolute := writeTestParameters(t, sub, "parameters.toml", filepath.Join(sub, "runs", "r5"))
	want, err := redactedParametersTOML(absolute)
	require.NoError(t, err)
	options, ok := decodeTOML(t, want)[parameterOptions].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "runs/r5", options["outputDir"], "an absolute path inside the config dir stays relative to it")
	require.Equal(t, []any{"notes/run.md", "extra.txt"}, options["archiveMetaFiles"])

	for _, tc := range []struct{ cwd, config string }{
		{cwd: sub, config: "parameters.toml"},
		{cwd: dir, config: "./sub/parameters.toml"},
		{cwd: filepath.Join(sub, "runs"), config: "../parameters.toml"},
	} {
		require.NoError(t, os.MkdirAll(tc.cwd, 0o700))
		t.Chdir(tc.cwd)
		cfg, err := LoadConfig(tc.config)
		require.NoError(t, err)
		got, err := redactedParametersTOML(cfg)
		require.NoError(t, err)
		require.Equal(t, string(want), string(got), "--config %s from %s", tc.config, tc.cwd)
	}
}

// TestAgglayerClientSettingsInClear: the settings of the agglayer client other than its URL are not
// sensitive and are archived as they are (cache, rate limits, message size, retry exclusions), so the file
// reads back to the same client config.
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

	// Uploading again is a no-op with the local copy of the parameters present (it is not a file of the run):
	// the same files and the same parameters. --permissive is only in the manifest info, which is not compared.
	cfg.Options.Permissive = false
	for _, dryRun := range []bool{true, false} {
		cfg.Options.DryRun = dryRun
		require.NoError(t, runUpload(ctx, cfg, open))
		require.Len(t, objs.Creates, n)
	}

	// With other parameters the run is the same but what would be archived is not: refused, in a dry run too,
	// naming the sha256 of the archived parameters and of the ones of this attempt. Nothing is touched in the
	// archive; the local copy holds the parameters of this attempt, the ones that were refused.
	cfg.Options.ConcurrencyLimit++
	candidate, err := archiveParameters(cfg)
	require.NoError(t, err)
	candidateSum := sha256.Sum256(candidate.Data)
	for _, dryRun := range []bool{true, false} {
		cfg.Options.DryRun = dryRun
		err := runUpload(ctx, cfg, open)
		require.ErrorIs(t, err, runarchive.ErrParametersConflict)
		require.ErrorContains(t, err, m.Parameters.SHA256)
		require.ErrorContains(t, err, hex.EncodeToString(candidateSum[:]))
		require.Len(t, objs.Creates, n)
		after, _ := objs.Get(loc.ObjectName(runarchive.ParametersFile))
		require.Equal(t, string(stored), string(after))
		localCopy, err = os.ReadFile(filepath.Join(cfg.Options.OutputDir, runarchive.ParametersFile))
		require.NoError(t, err)
		require.Equal(t, string(candidate.Data), string(localCopy))
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return data
}

// TestUploadOverVersion1Run: a run archived before the parameters existed (version 1 manifest) cannot get
// them: the archive is write-once. Uploading it again fails with a clear error, in a dry run too, and
// touches nothing in the archive.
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
		err := runUpload(ctx, cfg, open)
		require.ErrorIs(t, err, runarchive.ErrRunWithoutParameters)
		require.ErrorContains(t, err, "already archived without parameters")
		require.Empty(t, objs.Creates)
		_, ok := objs.Get(loc.ObjectName(runarchive.ParametersFile))
		require.False(t, ok, "no parameters are added to a run archived without them")
		got, _ := objs.Get(manifestName)
		require.Equal(t, string(v1), string(got))
		require.NoFileExists(t, filepath.Join(cfg.Options.OutputDir, runarchive.ManifestFile),
			"the output dir is not marked as uploaded")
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

// TestUploadRefusesOtherParametersAfterPartialUpload: a retry after a partial upload, with a config that
// changed in between, finds the parameters object of the first attempt and is refused, in a dry run too: it
// is never overwritten, and the run is not completed with parameters that are not the ones of this attempt.
// The error names both sha256. With the parameters of the first attempt the upload completes.
func TestUploadRefusesOtherParametersAfterPartialUpload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, loc := uploadParametersRun(t, "parameters.toml")
	objs := &archivetest.Objects{}
	open := archivetest.Opener(t, objs)
	require.NoError(t, runUpload(ctx, cfg, open))
	dir := cfg.Options.OutputDir
	local := filepath.Join(dir, runarchive.ParametersFile)
	first, ok := objs.Get(loc.ObjectName(runarchive.ParametersFile))
	require.True(t, ok)
	firstSum := sha256.Sum256(first)

	// The upload "did not complete": no manifest in the archive nor in the output dir. Then the config changes.
	objs.Delete(loc.ObjectName(runarchive.ManifestFile))
	require.NoError(t, os.Remove(filepath.Join(dir, runarchive.ManifestFile)))
	objs.Creates = nil
	cfg.Options.ConcurrencyLimit += 5
	candidate, err := archiveParameters(cfg)
	require.NoError(t, err)
	require.NotEqual(t, string(first), string(candidate.Data))
	candidateSum := sha256.Sum256(candidate.Data)

	for _, dryRun := range []bool{true, false} {
		cfg.Options.DryRun = dryRun
		err := runUpload(ctx, cfg, open)
		require.ErrorIs(t, err, runarchive.ErrParametersConflict, "dry run %t", dryRun)
		require.ErrorContains(t, err, hex.EncodeToString(firstSum[:]), "the archived object")
		require.ErrorContains(t, err, hex.EncodeToString(candidateSum[:]), "this attempt")
		require.Empty(t, objs.Creates, "no manifest: the prefix stays incomplete")
		stored, _ := objs.Get(loc.ObjectName(runarchive.ParametersFile))
		require.Equal(t, string(first), string(stored), "never overwritten")
		require.NoFileExists(t, filepath.Join(dir, runarchive.ManifestFile))
		// The local copy holds the parameters of this attempt: what was refused.
		written, err := os.ReadFile(local)
		require.NoError(t, err)
		require.Equal(t, string(candidate.Data), string(written))
	}

	// Back to the config of the first attempt: the upload resumes and completes.
	cfg.Options.ConcurrencyLimit -= 5
	cfg.Options.DryRun = false
	require.NoError(t, runUpload(ctx, cfg, open))
	require.Equal(t, []string{loc.ObjectName(runarchive.ManifestFile)}, objs.Creates)
	var m runarchive.Manifest
	require.NoError(t, loadJSON(dir, runarchive.ManifestFile, &m))
	require.Equal(t, hex.EncodeToString(firstSum[:]), m.Parameters.SHA256)
	written, err := os.ReadFile(local)
	require.NoError(t, err)
	require.Equal(t, string(first), string(written), "the local copy is the archived object")
}

// TestLocalParametersNotWrittenThroughSymlinks: the local copy never follows a symlink, neither at its own
// name nor at the name of a temp file: a file outside the output dir is not truncated nor overwritten.
func TestLocalParametersNotWrittenThroughSymlinks(t *testing.T) {
	t.Parallel()
	for _, dryRun := range []bool{true, false} {
		cfg, _ := uploadParametersRun(t, "parameters.toml")
		cfg.Options.DryRun = dryRun
		dir := cfg.Options.OutputDir
		outside := filepath.Join(t.TempDir(), "victim.txt")
		require.NoError(t, os.WriteFile(outside, []byte("do not touch"), 0o600))
		local := filepath.Join(dir, runarchive.ParametersFile)
		require.NoError(t, os.Symlink(outside, local))
		require.NoError(t, os.Symlink(outside, local+".partial"))

		// The stray .partial symlink is not a file of the run to the real upload either, but CollectFiles
		// refuses symlinks: remove it once the local copy is written, as the point here is that write.
		params, err := archiveParameters(cfg)
		require.NoError(t, err)
		require.NoError(t, writeLocalParameters(dir, params.Data))

		victim, err := os.ReadFile(outside)
		require.NoError(t, err)
		require.Equal(t, "do not touch", string(victim), "dry run %t", dryRun)
		info, err := os.Lstat(local)
		require.NoError(t, err)
		require.True(t, info.Mode().IsRegular(), "the symlink was replaced by the file, not written through")
		written, err := os.ReadFile(local)
		require.NoError(t, err)
		require.Equal(t, string(params.Data), string(written))
		target, err := os.Readlink(local + ".partial")
		require.NoError(t, err)
		require.Equal(t, outside, target, "a file that was already there is left alone")
		entries, err := filepath.Glob(filepath.Join(dir, runarchive.ParametersFile+".*.partial"))
		require.NoError(t, err)
		require.Empty(t, entries, "no temp file left behind")

		// And through runUpload, which writes it first of all.
		require.NoError(t, os.Remove(local))
		require.NoError(t, os.Symlink(outside, local))
		require.NoError(t, os.Remove(local+".partial"))
		require.NoError(t, runUpload(context.Background(), cfg, archivetest.Opener(t, &archivetest.Objects{})))
		victim, err = os.ReadFile(outside)
		require.NoError(t, err)
		require.Equal(t, "do not touch", string(victim))
	}
}

// TestUploadRefusesOversizedParametersBeforeWriting: parameters the archive would refuse fail before
// anything is written, the local copy included, in a dry run too.
func TestUploadRefusesOversizedParametersBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, dryRun := range []bool{true, false} {
		cfg, _ := uploadParametersRun(t, "parameters.toml")
		cfg.Options.DryRun = dryRun
		cfg.Options.AgglayerClient.APIRateLimits = []agglayer.APIRateLimitConfig{
			{MethodName: strings.Repeat("m", 2<<20)},
		}
		objs := &archivetest.Objects{}
		before := snapshotDir(t, cfg.Options.OutputDir)
		err := runUpload(context.Background(), cfg, archivetest.Opener(t, objs))
		require.ErrorContains(t, err, "invalid parameters")
		require.Empty(t, objs.Creates)
		require.Equal(t, before, snapshotDir(t, cfg.Options.OutputDir))
		require.NoFileExists(t, filepath.Join(cfg.Options.OutputDir, runarchive.ParametersFile))
	}
}
