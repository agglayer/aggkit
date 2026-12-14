package exit_certificate

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	configtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	signertypes "github.com/agglayer/go_signer/signer/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/pelletier/go-toml/v2"
)

// redactedValue replaces, in the archived parameters, every value that must not reach the archive.
const redactedValue = "<redacted>"

// manifestInfoPermissive is the key, in the info of an archive manifest, recording that the upload ran with
// --permissive ("true"; absent otherwise). CLI-only flags are not part of the archived parameters.
const manifestInfoPermissive = "permissive"

// Keys of the parameters that are handled by name: signerConfig is not a tagged field of Config,
// allowDeltaExitsWithoutLedger is refused by LoadConfig outside the delta mode, and agglayerClient is left
// out when the config has no client.
const (
	parameterSignerConfig                 = "signerConfig"
	parameterSignerMethod                 = "Method"
	parameterOptions                      = "options"
	parameterAllowDeltaExitsWithoutLedger = "allowDeltaExitsWithoutLedger"
	parameterAgglayerClient               = "agglayerClient"
)

// parameterRule says how a config field is written in the archived parameters.
type parameterRule int

const (
	// ruleRedact is the rule of every field that has no rule (the zero value): the archive is write-once, so
	// a secret that reached it could never be deleted, and a field added to the config later must not get
	// there in clear by default. Secrets are text, so a string is replaced by redactedValue (an empty one
	// stays empty), also inside a list or a struct; a value that is not text (a boolean, a number, an
	// address, a duration) is archived as it is. A value that cannot be written at all (a map, say) is an
	// error: errParameterNotWritable.
	ruleRedact parameterRule = iota
	// ruleClear archives the value as it is. It is a rule for one value (or a list of them), never for a
	// struct: the fields of a struct each need their own rule (ruleTable).
	ruleClear
	// ruleURL keeps the scheme, host and port of a URL and drops userinfo, path, query and fragment (many
	// providers put the API key in the path): https://host/<redacted>. A URL with none of them is kept as
	// it is.
	ruleURL
	// ruleGRPCTarget keeps the host:port of a gRPC target.
	ruleGRPCTarget
	// ruleLocalPath reduces a local path (or a list of them) to its path relative to the directory of the
	// parameters file when it is inside it, and to its file name otherwise: paths are not secret, but an
	// absolute one exposes the operator's machine and user name.
	ruleLocalPath
	// rulePreviousRun is options.previousRun: an archive URI (gs://) is kept, a local directory is a
	// ruleLocalPath.
	rulePreviousRun
	// ruleTable descends into a struct, or into each struct of a list: each of its fields has its own rule,
	// by its dotted path (the elements of a list share the path of the list).
	ruleTable
)

// archivedParameterRules is the allow-list of the archived parameters: the rule of every config field, by
// its dotted path in the parameters file. A field that is not here is redacted (ruleRedact). Every field of
// Config and Options, and of every struct below them that is a ruleTable (the agglayer client and its nested
// structs, which live in other packages), must be listed here or in runtimeOnlyParameters:
// TestArchivedParameterRulesCoverConfig fails otherwise, so adding a field to any of them forces the decision.
var archivedParameterRules = map[string]parameterRule{
	// network and contracts
	"l2RpcUrl":                ruleURL,
	"l1RpcUrl":                ruleURL,
	"l2BridgeAddress":         ruleClear,
	"l1BridgeAddress":         ruleClear,
	"l2NetworkId":             ruleClear,
	"targetBlock":             ruleClear,
	"exitAddress":             ruleClear,
	"destinationNetwork":      ruleClear,
	"sovereignRollupAddr":     ruleClear,
	"l1GlobalExitRootAddress": ruleClear,
	"rollupManagerAddress":    ruleClear,
	parameterOptions:          ruleTable,

	// tuning
	"options.blockRange":       ruleClear,
	"options.concurrencyLimit": ruleClear,
	"options.rpcBatchSize":     ruleClear,
	"options.rpcDelayMs":       ruleClear,
	// run range
	"options.l1StartBlock": ruleClear,
	"options.l1EndBlock":   ruleClear,
	"options.l2StartBlock": ruleClear,
	// options that shape the certificate
	"options.skipSCLockedValue":                     ruleClear,
	"options.nativeSCLockedFromContracts":           ruleClear,
	"options.capMode":                               ruleClear,
	"options.genesisPrefundETHWei":                  ruleClear,
	"options.extraErc20Contracts":                   ruleClear,
	"options.ignoreGenesisBalance":                  ruleClear,
	"options.ignoreBalanceMismatch":                 ruleClear,
	"options.ignoreUnclaimed":                       ruleClear,
	"options.ignoreUnsupportedL2Events":             ruleClear,
	"options.ignoreLERMismatch":                     ruleClear,
	"options.pendingClaimMessages":                  ruleClear,
	"options.verifyNewLocalExitRootUsingShadowFork": ruleClear,
	"options.useAgglayerAdminToStepFCheck":          ruleClear,
	"options.deltaMode":                             ruleClear,
	"options.allowDeltaExitsWithoutLedger":          ruleClear,
	// services
	"options.agglayerAdminURL":   ruleURL,
	"options.agglayerAdminToken": ruleRedact, // agglayer admin JWT
	"options.bridgeServiceURL":   ruleURL,
	"options.bridgeServiceType":  ruleClear,
	// archive
	"options.archiveURI":       ruleClear,
	"options.previousRun":      rulePreviousRun,
	"options.archiveMetaFiles": ruleLocalPath,
	// local paths
	"options.outputDir":       ruleLocalPath,
	"options.archiveCacheDir": ruleLocalPath,
	"options.recoveriesPath":  ruleLocalPath,
	"options.deltaExitsFile":  ruleLocalPath,
	// agglayer client: where it connects, TLS, timeouts, retries, message size, response cache and rate
	// limits (none of them is sensitive). Every field is listed: one added to these structs later has no
	// rule, so it is redacted until it gets one.
	"options.agglayerClient":                                 ruleTable,
	"options.agglayerClient.GRPC":                            ruleTable,
	"options.agglayerClient.GRPC.URL":                        ruleGRPCTarget,
	"options.agglayerClient.GRPC.UseTLS":                     ruleClear,
	"options.agglayerClient.GRPC.MinConnectTimeout":          ruleClear,
	"options.agglayerClient.GRPC.RequestTimeout":             ruleClear,
	"options.agglayerClient.GRPC.Retry":                      ruleTable,
	"options.agglayerClient.GRPC.Retry.InitialBackoff":       ruleClear,
	"options.agglayerClient.GRPC.Retry.MaxBackoff":           ruleClear,
	"options.agglayerClient.GRPC.Retry.BackoffMultiplier":    ruleClear,
	"options.agglayerClient.GRPC.Retry.MaxAttempts":          ruleClear,
	"options.agglayerClient.GRPC.Retry.Excluded":             ruleTable, // list of gRPC methods
	"options.agglayerClient.GRPC.Retry.Excluded.ServiceName": ruleClear,
	"options.agglayerClient.GRPC.Retry.Excluded.MethodName":  ruleClear,
	"options.agglayerClient.GRPC.MaxDecodingMessageSize":     ruleClear,
	"options.agglayerClient.Cached":                          ruleClear,
	"options.agglayerClient.ConfigurationCache":              ruleTable,
	"options.agglayerClient.ConfigurationCache.TTL":          ruleClear,
	"options.agglayerClient.ConfigurationCache.Capacity":     ruleClear,
	// per-method policies of the response cache: cached, passthrough or forbidden
	"options.agglayerClient.ConfigurationCache.SendCertificate":                   ruleClear,
	"options.agglayerClient.ConfigurationCache.GetCertificateHeader":              ruleClear,
	"options.agglayerClient.ConfigurationCache.GetEpochConfiguration":             ruleClear,
	"options.agglayerClient.ConfigurationCache.GetLatestSettledCertificateHeader": ruleClear,
	"options.agglayerClient.ConfigurationCache.GetLatestPendingCertificateHeader": ruleClear,
	"options.agglayerClient.ConfigurationCache.GetNetworkInfo":                    ruleClear,
	"options.agglayerClient.APIRateLimits":                                        ruleTable, // list
	"options.agglayerClient.APIRateLimits.MethodName":                             ruleClear,
	"options.agglayerClient.APIRateLimits.RateLimit":                              ruleTable,
	"options.agglayerClient.APIRateLimits.RateLimit.NumRequests":                  ruleClear,
	"options.agglayerClient.APIRateLimits.RateLimit.Interval":                     ruleClear,
}

// runtimeOnlyParameters are the fields of Config and Options that are not parameters, by Go field path:
// they are set at run time or by a CLI flag, never read from the parameters file, and never archived as
// parameters. signerConfig is not one of them: it has its own rule (redactedSignerConfig).
var runtimeOnlyParameters = map[string]struct{}{
	"ConfigPath":                 {},
	"ConfigSHA256":               {},
	"Options.DryRun":             {},
	"Options.Permissive":         {}, // recorded in the manifest info (manifestInfoPermissive)
	"Options.PreviousRunArchive": {}, // archived as options.previousRun (rulePreviousRun)
	"Options.PreviousRunArchiveManifestSHA256": {},
}

// errParameterNotWritable is returned when a parameter that is set cannot be written to the archived TOML
// file (the error names its path): an integer above the int64 of TOML, or a value of a type the file has no
// form for. The parameters are not archived without it.
var errParameterNotWritable = errors.New("parameters that cannot be written to the archived TOML file")

// errParametersSourceUnknown is returned when the config was not loaded from a parameters file, so there is
// no source to record with the archived parameters.
var errParametersSourceUnknown = errors.New("the config was not loaded from a parameters file (LoadConfig): " +
	"its format and SHA-256 are unknown")

// archiveParameters builds what --step upload archives as the parameters of the run: the effective config
// (defaults applied), redacted and written as TOML whatever the format of the file it was loaded from, with
// the format and SHA-256 of that file (the bytes LoadConfig read).
func archiveParameters(cfg *Config) (*runarchive.Parameters, error) {
	if cfg.ConfigPath == "" || cfg.ConfigSHA256 == "" {
		return nil, errParametersSourceUnknown
	}
	data, err := redactedParametersTOML(cfg)
	if err != nil {
		return nil, err
	}
	params := &runarchive.Parameters{
		Data: data, SourceFormat: parametersSourceFormat(cfg.ConfigPath), SourceSHA256: cfg.ConfigSHA256,
	}
	// Checked here, not only by the upload: nothing is written, not even the local copy, for parameters the
	// archive would refuse (too large, say).
	if err := params.Validate(); err != nil {
		return nil, err
	}
	return params, nil
}

// parametersSourceFormat is the format LoadConfig reads the file at configPath as: TOML for a .toml
// extension, JSON for anything else (see readRawConfig).
func parametersSourceFormat(configPath string) string {
	if strings.EqualFold(filepath.Ext(configPath), ".toml") {
		return runarchive.ParametersSourceTOML
	}
	return runarchive.ParametersSourceJSON
}

// redactedParametersTOML writes the effective config as a TOML parameters file with the redaction of
// archivedParameterRules applied. LoadConfig reads the result back: the values in clear are the ones of
// cfg, and the redacted ones are placeholders. The output only depends on cfg, so a TOML and a JSON
// parameters file with the same content give the same bytes.
func redactedParametersTOML(cfg *Config) ([]byte, error) {
	r := &parametersRedactor{cfg: cfg}
	if cfg.ConfigPath != "" {
		// Absolute, as localPath makes the paths it reduces: the archived bytes must not depend on how --config
		// was typed (relative or absolute), or a retry of a partial upload would be ErrParametersConflict.
		r.configDir = absPath(filepath.Dir(cfg.ConfigPath))
	}
	params := r.table(reflect.ValueOf(*cfg), "")
	if signer := redactedSignerConfig(cfg.SignerConfig); signer != nil {
		params[parameterSignerConfig] = signer
	}
	if options, ok := params[parameterOptions].(map[string]any); ok {
		// LoadConfig refuses the option outside the delta mode, even set to false.
		if !cfg.Options.DeltaMode {
			delete(options, parameterAllowDeltaExitsWithoutLedger)
		}
		// A config without options.agglayerClient has no gRPC client (LoadConfig fills GRPC with its
		// defaults as soon as the table is there): the table is left out, so reading the archived file back
		// does not configure a client the run did not have.
		if cfg.Options.AgglayerClient.GRPC == nil {
			delete(options, parameterAgglayerClient)
		}
	}

	// Every value that is set is archived, as it is or as a placeholder: one that cannot be written is not
	// left out, the run is not archived with parameters that are not the ones it was made with.
	if len(r.unwritable) > 0 {
		sort.Strings(r.unwritable)
		return nil, fmt.Errorf("%w: %s", errParameterNotWritable, strings.Join(r.unwritable, ", "))
	}

	body, err := toml.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("encode the archived parameters as TOML: %w", err)
	}
	var out bytes.Buffer
	out.WriteString("# exit_certificate: parameters of this run, as the tool used them (defaults applied).\n")
	out.WriteString("# Redacted copy: secrets are \"" + redactedValue + "\", URLs keep scheme, host and port only, " +
		"and local paths\n# are relative to the parameters file or reduced to their file name. " +
		"The file the run was given is\n# identified by parameters.sourceSha256 in " + runarchive.ManifestFile + ".\n")
	out.WriteString("\n")
	out.Write(body)
	return out.Bytes(), nil
}

// parametersRedactor walks the config and builds the tree of archived parameters.
type parametersRedactor struct {
	cfg *Config
	// configDir is the directory of the parameters file ("" when unknown): local paths inside it are
	// archived relative to it.
	configDir string
	// unwritable are the paths of the fields that are set and cannot be written to the file, not even as a
	// placeholder: an integer above the int64 TOML has, a map. Any of them fails redactedParametersTOML.
	unwritable []string
}

// table returns the archived form of a struct: one key per exported field that the parameters file can
// set (its json name, or the field name for the structs without tags), each written by its rule.
func (r *parametersRedactor) table(v reflect.Value, prefix string) map[string]any {
	out := make(map[string]any, v.NumField())
	t := v.Type()
	for i := range t.NumField() {
		name, ok := parameterName(t.Field(i))
		if !ok {
			continue
		}
		if value, ok := r.value(v.Field(i), prefix+name); ok {
			out[name] = value
		}
	}
	return out
}

// parameterName is the key of a struct field in the parameters file; ok is false for the fields that are
// not read from it (unexported, or tagged json:"-").
func parameterName(f reflect.StructField) (string, bool) {
	if !f.IsExported() {
		return "", false
	}
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	switch name {
	case "-":
		return "", false
	case "":
		return f.Name, true
	}
	return name, true
}

// value returns the archived form of the field at path, by its rule; ok is false when it is left out.
func (r *parametersRedactor) value(v reflect.Value, path string) (any, bool) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil, false
		}
		v = v.Elem()
	}
	switch rule := archivedParameterRules[path]; {
	case rule == ruleTable && v.Kind() == reflect.Struct:
		table := r.table(v, path+".")
		return table, len(table) > 0
	case rule == ruleClear:
		if plain, ok := clearParameter(v); ok {
			return plain, true
		}
	case rule == ruleURL && v.Kind() == reflect.String:
		return redactURL(v.String()), true
	case rule == ruleGRPCTarget && v.Kind() == reflect.String:
		return redactGRPCTarget(v.String()), true
	case rule == rulePreviousRun && v.Kind() == reflect.String:
		return r.previousRun(v.String()), true
	case rule == ruleLocalPath:
		if paths, ok := r.localPaths(v); ok {
			return paths, true
		}
	}
	// No rule, or a rule that does not fit the type of the field: redacted.
	return r.redacted(v, path)
}

// redacted is ruleRedact: text is replaced by redactedValue, values that are not text are archived as they
// are, and structs and lists are walked so the same holds for what they contain (a field of a struct that
// has a rule of its own follows it).
func (r *parametersRedactor) redacted(v reflect.Value, path string) (any, bool) {
	if plain, ok := clearLeaf(v); ok {
		return plain, true
	}
	switch v.Kind() {
	case reflect.String:
		if v.Len() == 0 {
			return "", true
		}
		return redactedValue, true
	case reflect.Slice:
		list := make([]any, 0, v.Len())
		for i := range v.Len() {
			if item, ok := r.value(v.Index(i), path); ok {
				list = append(list, item)
			}
		}
		return list, true
	case reflect.Struct:
		table := r.table(v, path+".")
		return table, len(table) > 0
	case reflect.Map, reflect.Interface, reflect.Array, reflect.Chan, reflect.Func:
		// Not a value that can be written and trusted to hold no text: left out, below.
	default: // booleans and numbers
		if plain, ok := clearParameter(v); ok {
			return plain, true
		}
	}
	if !v.IsZero() {
		r.unwritable = append(r.unwritable, path)
	}
	return nil, false
}

// clearLeaf converts the config types that are written as one value and are not free text: an address, a
// block reference, a duration.
func clearLeaf(v reflect.Value) (any, bool) {
	switch x := v.Interface().(type) {
	case common.Address:
		return x.Hex(), true
	case aggkittypes.BlockNumberFinality:
		return x.String(), true
	case configtypes.Duration:
		return x.String(), true
	}
	return nil, false
}

// clearParameter converts a value archived in clear into what the TOML encoder writes and LoadConfig reads
// back; ok is false for a type it does not know. A struct is one of them (but for the types clearLeaf
// writes as one value): its fields are never copied without looking at their rules.
func clearParameter(v reflect.Value) (any, bool) {
	if plain, ok := clearLeaf(v); ok {
		return plain, true
	}
	switch v.Kind() {
	case reflect.String:
		return v.String(), true
	case reflect.Bool:
		return v.Bool(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if v.Uint() > math.MaxInt64 { // TOML integers are signed 64-bit
			return nil, false
		}
		return int64(v.Uint()), true
	case reflect.Float32, reflect.Float64:
		return v.Float(), true
	case reflect.Slice:
		list := make([]any, 0, v.Len())
		for i := range v.Len() {
			item, ok := clearParameter(v.Index(i))
			if !ok {
				return nil, false
			}
			list = append(list, item)
		}
		return list, true
	}
	return nil, false
}

// localPaths applies ruleLocalPath to a path or a list of paths.
func (r *parametersRedactor) localPaths(v reflect.Value) (any, bool) {
	switch {
	case v.Kind() == reflect.String:
		return r.localPath(v.String()), true
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String:
		list := make([]any, 0, v.Len())
		for i := range v.Len() {
			list = append(list, r.localPath(v.Index(i).String()))
		}
		return list, true
	}
	return nil, false
}

// localPath reduces a local path to its path relative to the directory of the parameters file when it is
// inside it, and to its file name otherwise.
func (r *parametersRedactor) localPath(p string) string {
	if p == "" {
		return ""
	}
	if r.configDir != "" {
		rel, err := filepath.Rel(r.configDir, absPath(p))
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.Base(p)
}

// absPath returns p made absolute against the working directory, the one LoadConfig resolved the relative
// paths against; p as it is when that fails.
func absPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// previousRun archives options.previousRun: the archive URI of the run when it has one (also when the run
// was downloaded and the option now points at its local copy), else the local directory as a local path.
func (r *parametersRedactor) previousRun(previousRun string) string {
	if r.cfg.Options.PreviousRunArchive != "" {
		return r.cfg.Options.PreviousRunArchive
	}
	if runarchive.IsURI(previousRun) {
		return previousRun
	}
	return r.localPath(previousRun)
}

// redactURL keeps the scheme, host and port of a URL. A URL that has nothing else (no userinfo, no path
// beyond "/", no query, no fragment) is archived as it is; when it has any of them, presumably an API key,
// they are all dropped and replaced: <scheme>://<host>/<redacted>. A value that is not a URL with a scheme
// and a clean host[:port] is redacted whole (see cleanAuthority: it fails closed, the archive is write-once).
func redactURL(raw string) string {
	if raw == "" {
		return ""
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || !isURLScheme(scheme) {
		return redactedValue
	}
	authority, bare, ok := cleanAuthority(rest)
	if !ok {
		return redactedValue
	}
	if bare {
		return raw
	}
	return scheme + "://" + authority + "/" + redactedValue
}

// redactGRPCTarget keeps the host:port of a gRPC target, given as host:port or as a URL. Anything else of
// it (scheme, userinfo, path, query) is dropped; a target that does not hold a clean host[:port] is redacted
// whole (see cleanAuthority).
func redactGRPCTarget(raw string) string {
	if raw == "" {
		return ""
	}
	rest := raw
	if scheme, after, ok := strings.Cut(raw, "://"); ok {
		if !isURLScheme(scheme) {
			return redactedValue
		}
		rest = after
	}
	authority, _, ok := cleanAuthority(rest)
	if !ok {
		return redactedValue
	}
	return authority
}

// isURLScheme reports whether s is a URL scheme: a letter followed by letters, digits, "+", "-" or ".".
func isURLScheme(s string) bool {
	for i, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return s != ""
}

// cleanAuthority takes what follows the scheme of a URL (or a bare host:port target) and returns its
// host[:port], without userinfo. bare is true when the value was nothing but that host[:port], optionally
// followed by "/". ok is false when no host[:port] can be told apart from a credential with certainty, and
// the caller then redacts the whole value:
//
//   - userinfo is whatever precedes the LAST "@" of the value, so a password holding "@" is dropped whole.
//     It is looked for in the whole value, not only before the first "/", "?" or "#": a password may hold
//     those too (user:s3cr#et@host), and cutting at them first would keep the start of the credential as
//     the "host". When one of them does come before the last "@", the value is either such a credential or
//     an "@" inside a path or query, and no reading of it is safe: it is refused;
//   - what is left up to the first "/", "?" or "#" must be a host (letters, digits, ".", "-", "_"; or an IP
//     literal in brackets) with an optional numeric port of 1 to 65535. Anything else is refused: it would
//     be archived as it is, and it is not known to be a host.
func cleanAuthority(rest string) (authority string, bare bool, ok bool) {
	hasUserinfo := false
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		if strings.ContainsAny(rest[:at], "/?#") {
			return "", false, false
		}
		rest, hasUserinfo = rest[at+1:], true
	}
	authority, tail := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority, tail = rest[:i], rest[i:]
	}
	if !isHostPort(authority) {
		return "", false, false
	}
	return authority, !hasUserinfo && (tail == "" || tail == "/"), true
}

// isHostPort reports whether s is a host name, an IPv4 address or a bracketed IPv6 address, optionally
// followed by ":" and a decimal port of 1 to 65535, and nothing else.
func isHostPort(s string) bool {
	host, port, hasPort := s, "", false
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return false
		}
		addr, err := netip.ParseAddr(s[1:end])
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return false
		}
		switch after := s[end+1:]; {
		case after == "":
			return true
		case strings.HasPrefix(after, ":"):
			return isPort(after[1:])
		default:
			return false
		}
	}
	if i := strings.LastIndex(s, ":"); i >= 0 {
		host, port, hasPort = s[:i], s[i+1:], true
	}
	if hasPort && !isPort(port) {
		return false
	}
	if host == "" {
		return false
	}
	for _, c := range host {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// isPort reports whether s is a decimal port number from 1 to 65535.
func isPort(s string) bool {
	const maxPortDigits, maxPort = 5, 65535
	if s == "" || len(s) > maxPortDigits {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	port, err := strconv.Atoi(s)
	return err == nil && port >= 1 && port <= maxPort
}

// redactedSignerConfig archives the signer config: its Method in clear and every other key redacted,
// whatever its value (keystore path and password, key name or id of a remote signer...). It returns nil
// when the config has no signer.
func redactedSignerConfig(signer signertypes.SignerConfig) map[string]any {
	if signer.Method == "" && len(signer.Config) == 0 {
		return nil
	}
	out := map[string]any{}
	for key := range signer.Config {
		out[key] = redactedValue
	}
	out[parameterSignerMethod] = string(signer.Method)
	return out
}
