package config

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // not used for security: config fingerprint for the health endpoint
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/agglayer/aggkit/aggkit/bridgeservicefinder"
	"github.com/agglayer/aggkit/aggkit/bridgetracker"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/prometheus"
	"github.com/agglayer/aggkit/aggkit/proxy"
	"github.com/mitchellh/mapstructure"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/viper"
	"github.com/urfave/cli/v2"
)

const (
	// FlagCfg is the flag for the configuration file(s)
	FlagCfg = "cfg"
	// FlagComponents is the flag for the list of components to run
	FlagComponents = "components"
	// EnvVarPrefix is the prefix for the environment variables that override config values
	EnvVarPrefix = "CDK_PROXY"
	// ConfigType is the format of the configuration files
	ConfigType = "toml"
)

const (
	// PROXY name to identify the bridge-service proxy component
	PROXY = "proxy"
	// TRACKER name to identify the bridge tracker component
	TRACKER = "tracker"
)

// Config holds the full configuration of the proxy component
type Config struct {
	// Log configures the logger
	Log log.Config `mapstructure:"Log"`

	// L1RPC is the L1 JSON-RPC endpoint used to enumerate the rollup manager's networks and to
	// poll the on-chain events the bridge service finder watches
	L1RPC ethermanconfig.RPCClientConfig `mapstructure:"L1RPC"`

	// L2RPC configures the JSON-RPC clients dialed for every L2 network (mode, retry policy,
	// HashFromJSON, batching). Its URL is ignored: each network's URL is resolved by the
	// BridgeServiceFinder
	L2RPC ethermanconfig.RPCClientConfig `mapstructure:"L2RPC"`

	// BridgeServiceFinder configures the networkID -> bridge service URL / JSON-RPC resolver shared
	// by the proxy and tracker components
	BridgeServiceFinder bridgeservicefinder.Config `mapstructure:"BridgeServiceFinder"`

	// Proxy configures the bridge-service proxy component (only its file-borne fields; the
	// logger is wired by the binary, see cmd)
	Proxy proxy.Config `mapstructure:"Proxy"`

	// REST configures the shared HTTP server where every component of this binary registers
	// its routes (tracker REST/WS endpoints, proxy routes)
	REST aggkitcommon.RESTConfig `mapstructure:"REST"`

	// Prometheus configures the metrics server (enabled by default, like aggkit's)
	Prometheus prometheus.Config `mapstructure:"Prometheus"`

	// Tracker configures the bridge tracker component (only its file-borne fields; the
	// programmatic ones are wired by the binary, see cmd)
	Tracker bridgetracker.Config `mapstructure:"Tracker"`
}

// ValidateComponents validates that all provided components are known/supported by the proxy binary.
func ValidateComponents(components []string) error {
	validComponents := map[string]struct{}{
		PROXY:   {},
		TRACKER: {},
	}

	// build a sorted list of valid component names for error messages
	keys := make([]string, 0, len(validComponents))
	for k := range validComponents {
		keys = append(keys, k)
	}
	sort.Strings(keys) // ensures deterministic ordering
	validList := strings.Join(keys, ", ")

	for _, component := range components {
		if _, ok := validComponents[component]; !ok {
			return fmt.Errorf("unknown component: %s. Valid components are: %s", component, validList)
		}
	}

	return nil
}

// Load loads the configuration merging the default values with the
// config file(s) passed through the cli context (flag --cfg)
func Load(ctx *cli.Context) (*Config, error) {
	return LoadFiles(ctx.StringSlice(FlagCfg))
}

// SHA1 returns the sha1sum (hex) of the effective configuration cfg was decoded into: config
// file(s), defaults, and any CDK_PROXY_* environment overrides. It identifies the effective
// configuration of an instance (exposed by the tracker health endpoint), so instances behind a
// proxy can be checked to run the same configuration; hashing only the input files would miss
// environment overrides and let differently-behaving instances report the same fingerprint.
func SHA1(cfg *Config) (string, error) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("error marshalling config for fingerprint: %w", err)
	}
	sum := sha1.Sum(data) //nolint:gosec // not used for security: config fingerprint for the health endpoint
	return hex.EncodeToString(sum[:]), nil
}

// LoadFiles loads the configuration merging the default values with the given config files
func LoadFiles(configFiles []string) (*Config, error) {
	v := viper.New()
	v.SetConfigType(ConfigType)
	// "-" is mapped as well so that a key holding an HTTP header name (BridgeServiceFinder.BridgeHeaders)
	// has an environment variable name a shell can set: ..._BRIDGEHEADERS_1_X_API_KEY
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.SetEnvPrefix(EnvVarPrefix)
	v.AutomaticEnv()

	if err := v.ReadConfig(bytes.NewBufferString(DefaultValues)); err != nil {
		return nil, fmt.Errorf("error reading default config: %w", err)
	}
	for _, file := range configFiles {
		content, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("error reading config file %s: %w", file, err)
		}
		if err := checkBridgeHeadersCollisions(content); err != nil {
			return nil, fmt.Errorf("error in config file %s: %w", file, err)
		}
		if err := v.MergeConfig(bytes.NewBuffer(content)); err != nil {
			return nil, fmt.Errorf("error merging config file %s: %w", file, err)
		}
	}

	cfg := &Config{}
	decodeHooks := []viper.DecoderConfigOption{
		// this allows arrays to be decoded from env var separated by ",", example: MY_VAR="value1,value2,value3"
		viper.DecodeHook(mapstructure.ComposeDecodeHookFunc(
			mapstructure.TextUnmarshallerHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		)),
	}
	if err := v.Unmarshal(cfg, decodeHooks...); err != nil {
		return nil, fmt.Errorf("error unmarshalling config: %w", err)
	}
	return cfg, nil
}

// checkBridgeHeadersCollisions rejects a config file that sets the same HTTP header of the same
// network more than once under [BridgeServiceFinder.BridgeHeaders], spelled with a different case
// (e.g. X-API-Key and x-api-key, or under two spellings of a table name). Header names are
// case-insensitive, and so are the keys of the config: viper lower-cases them all when it reads the
// file, which silently merges such entries and keeps one of the values at random. The check has to
// read the file itself, before viper does. It only looks within one file: a later file (or an
// environment variable) overriding a header of an earlier one is the intended way to provide it.
// The error names the header, never a value. A file that is not valid TOML is left for viper to
// report
func checkBridgeHeadersCollisions(content []byte) error {
	var root map[string]any
	if err := toml.Unmarshal(content, &root); err != nil {
		return nil //nolint:nilerr // viper reports the syntax error of the file
	}

	type header struct{ network, name string }
	spellings := make(map[header][]string)
	for _, finder := range tablesNamed(root, "BridgeServiceFinder") {
		for _, bridgeHeaders := range tablesNamed(finder, "BridgeHeaders") {
			for network, rawHeaders := range bridgeHeaders {
				headers, ok := rawHeaders.(map[string]any)
				if !ok {
					continue
				}
				for name := range headers {
					key := header{network: network, name: http.CanonicalHeaderKey(name)}
					spellings[key] = append(spellings[key], name)
				}
			}
		}
	}

	collisions := make([]string, 0)
	for key, names := range spellings {
		if len(names) > 1 {
			sort.Strings(names)
			collisions = append(collisions, fmt.Sprintf(
				"BridgeServiceFinder.BridgeHeaders of network %s sets HTTP header %q %d times (as %s): "+
					"header names are case-insensitive", key.network, key.name, len(names), strings.Join(names, ", ")))
		}
	}
	if len(collisions) == 0 {
		return nil
	}
	sort.Strings(collisions)
	return fmt.Errorf("%s", strings.Join(collisions, "; "))
}

// tablesNamed returns the sub-tables of table whose key is name in any case: viper treats them
// all as the same table
func tablesNamed(table map[string]any, name string) []map[string]any {
	var tables []map[string]any
	for key, value := range table {
		if sub, ok := value.(map[string]any); ok && strings.EqualFold(key, name) {
			tables = append(tables, sub)
		}
	}
	return tables
}
