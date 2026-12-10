package exit_certificate

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	agglayertypes "github.com/agglayer/aggkit/agglayer/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

const jsonSkippedField = "agglayerBalanceCheckSkipped"

// forbiddenAdminRPC is an agglayer admin endpoint that must never be reached: any request fails the test.
func forbiddenAdminRPC(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request to the agglayer admin RPC: %s %s", r.Method, r.URL)
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// countingAdminRPC answers admin_getTokenBalance with the given balance of deltaToken and counts the calls.
func countingAdminRPC(t *testing.T, amount string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	srv := newRPCStub(t, func(method string, _ []any) (json.RawMessage, *jsonRPCError) {
		require.Equal(t, "admin_getTokenBalance", method)
		calls.Add(1)
		return json.RawMessage(`{"balances":[{"originNetwork":0,"originTokenAddress":"` + deltaToken.Hex() +
			`","amount":"` + amount + `"}]}`), nil
	})
	return srv, calls
}

func permissiveTestCertificate() *agglayertypes.Certificate {
	other := common.HexToAddress("0x00000000000000000000000000000000000000a2")
	return &agglayertypes.Certificate{NetworkID: deltaTestNetworkID, BridgeExits: []*agglayertypes.BridgeExit{
		deltaExit(30, deltaToken, nil), deltaExit(50, deltaToken, nil), deltaExit(10, other, nil),
	}}
}

// --permissive sets options.Permissive; without it (or with --permissive=false) nothing is skipped. It is
// independent of --dry-run: both can be given.
func TestApplyCLIOverridesPermissive(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name           string
		args           []string
		wantPermissive bool
		wantDryRun     bool
	}{
		{"flag absent", nil, false, false},
		{"flag given", []string{"--" + FlagPermissive}, true, false},
		{"flag=false", []string{"--" + FlagPermissive + "=false"}, false, false},
		{"with --dry-run", []string{"--" + FlagPermissive, "--" + FlagDryRun}, true, true},
		{"only --dry-run", []string{"--" + FlagDryRun}, false, true},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.Bool(FlagDryRun, false, "")
		fs.Bool(FlagPermissive, false, "")
		fs.Bool(FlagPendingClaimMessages, false, "")
		require.NoError(t, fs.Parse(tc.args))
		cfg := &Config{}
		applyCLIOverrides(cli.NewContext(nil, fs, nil), cfg)
		require.Equal(t, tc.wantPermissive, cfg.Options.Permissive, tc.name)
		require.Equal(t, tc.wantDryRun, cfg.Options.DryRun, tc.name)
	}
}

// options.Permissive only comes from the CLI: a config file cannot set it and it is never serialised.
func TestPermissiveIsNotAConfigOption(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "cfg.json")
	content := `{"l2RpcUrl":"http://x","l2BridgeAddress":"0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",` +
		`"targetBlock":"100","options":{"useAgglayerAdminToStepFCheck":false,"deltaMode":true,` +
		`"previousRun":"prev","deltaExitsFile":"exits.json","permissive":true,"Permissive":true}}`
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	cfg, err := LoadConfig(p)
	require.NoError(t, err) // unknown keys are ignored
	require.False(t, cfg.Options.Permissive)

	raw, err := json.Marshal(Options{Permissive: true})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "ermissive")
}

// The three cases of the delta Step F, plus --permissive with the check enabled (a no-op).
func TestRunStepFDeltaPermissive(t *testing.T) {
	t.Parallel()

	t.Run("check disabled, no --permissive: error naming the way out, nothing queried", func(t *testing.T) {
		t.Parallel()
		srv := forbiddenAdminRPC(t)
		dir := t.TempDir()
		cfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{AgglayerAdminURL: srv.URL, OutputDir: dir}}

		res, err := RunStepFDelta(context.Background(), cfg, permissiveTestCertificate())
		require.ErrorIs(t, err, errDeltaStepFCheckRequired)
		require.EqualError(t, err, "step F (delta) requires the agglayer admin balance check: set "+
			"options.useAgglayerAdminToStepFCheck=true and agglayerAdminURL, or pass --permissive to skip it")
		require.Nil(t, res)

		_, err = runDeltaStepF(context.Background(), cfg, dir, permissiveTestCertificate())
		require.ErrorIs(t, err, errDeltaStepFCheckRequired)
		require.ErrorContains(t, err, "step F: ")
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Empty(t, entries, "nothing is written when Step F refuses to run")
	})

	t.Run("check disabled, --permissive: skipped without any admin RPC call", func(t *testing.T) {
		t.Parallel()
		// Once with an admin URL that must not be hit, once with none: it is not required.
		for _, adminURL := range []string{forbiddenAdminRPC(t).URL, ""} {
			dir := t.TempDir()
			cfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
				Permissive: true, AgglayerAdminURL: adminURL, OutputDir: dir,
			}}
			cert := permissiveTestCertificate()
			exitsBefore := append([]*agglayertypes.BridgeExit(nil), cert.BridgeExits...)

			res, err := runDeltaStepF(context.Background(), cfg, dir, cert)
			require.NoError(t, err)
			require.True(t, res.AgglayerBalanceCheckSkipped)
			require.False(t, res.AllMatch, "nothing was compared")
			require.Nil(t, res.TokenBalances)
			require.Nil(t, res.CappedCertificate)
			require.Equal(t, exitsBefore, cert.BridgeExits, "the exits are left untouched")

			// The per-token sums of the exits are still reported, every one flagged as not checked.
			other := common.HexToAddress("0x00000000000000000000000000000000000000a2")
			require.Equal(t, []TokenBalanceCheck{
				{OriginTokenAddress: deltaToken.Hex(), CertificateAmount: "80", AgglayerBalanceCheckSkipped: true},
				{OriginTokenAddress: other.Hex(), CertificateAmount: "10", AgglayerBalanceCheckSkipped: true},
			}, res.Checks)

			// step-f-checks.json records the skip; the agglayer files are not written.
			var onDisk []TokenBalanceCheck
			require.NoError(t, loadJSON(dir, fileStepFChecks, &onDisk))
			require.Equal(t, res.Checks, onDisk)
			raw, err := os.ReadFile(filepath.Join(dir, fileStepFChecks))
			require.NoError(t, err)
			require.Contains(t, string(raw), `"`+jsonSkippedField+`": true`)
			require.False(t, fileExists(filepath.Join(dir, fileStepFTokenBalances)))
			require.False(t, fileExists(filepath.Join(dir, fileStepFAgglayerLBT)))

			resJSON, err := json.Marshal(res)
			require.NoError(t, err)
			require.Contains(t, string(resJSON), `"`+jsonSkippedField+`":true`)
		}
	})

	t.Run("check enabled: the admin check runs and the outputs do not mention the skip", func(t *testing.T) {
		t.Parallel()
		// --permissive never downgrades an enabled check: same calls, same result, same files with or without.
		var files [2]map[string]string
		for i, permissive := range []bool{false, true} {
			srv, calls := countingAdminRPC(t, "80")
			dir := t.TempDir()
			cfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
				UseAgglayerAdminToStepFCheck: true, Permissive: permissive, AgglayerAdminURL: srv.URL, OutputDir: dir,
			}}
			cert := permissiveTestCertificate()
			cert.BridgeExits = cert.BridgeExits[:2] // 80 of deltaToken, exactly the agglayer balance

			res, err := runDeltaStepF(context.Background(), cfg, dir, cert)
			require.NoError(t, err)
			require.Equal(t, int32(1), calls.Load(), "admin_getTokenBalance is queried")
			require.True(t, res.AllMatch)
			require.False(t, res.AgglayerBalanceCheckSkipped)
			require.Len(t, res.Checks, 1)
			require.True(t, res.Checks[0].Match)
			require.Equal(t, "80", res.Checks[0].AgglayerAmount)
			require.False(t, res.Checks[0].AgglayerBalanceCheckSkipped)

			files[i] = map[string]string{}
			for _, name := range []string{fileStepFChecks, fileStepFTokenBalances, fileStepFAgglayerLBT} {
				raw, err := os.ReadFile(filepath.Join(dir, name))
				require.NoError(t, err, name)
				require.NotContains(t, string(raw), jsonSkippedField, name)
				files[i][name] = string(raw)
			}
			resJSON, err := json.Marshal(res)
			require.NoError(t, err)
			require.NotContains(t, string(resJSON), jsonSkippedField)
		}
		require.Equal(t, files[0], files[1], "--permissive changes no output while the check is enabled")
	})

	t.Run("check enabled, --permissive: an excess still fails and a missing admin URL too", func(t *testing.T) {
		t.Parallel()
		srv, calls := countingAdminRPC(t, "79")
		cfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
			UseAgglayerAdminToStepFCheck: true, Permissive: true, AgglayerAdminURL: srv.URL, OutputDir: t.TempDir(),
		}}
		res, err := RunStepFDelta(context.Background(), cfg, permissiveTestCertificate())
		require.ErrorContains(t, err, "delta exits exceed the agglayer remaining balance")
		require.Equal(t, int32(1), calls.Load())
		require.False(t, res.AgglayerBalanceCheckSkipped)

		cfg.Options.AgglayerAdminURL = ""
		_, err = RunStepFDelta(context.Background(), cfg, permissiveTestCertificate())
		require.ErrorContains(t, err, "step F requires agglayerAdminURL")
	})
}

// With the check disabled and no --permissive the delta pipeline stops before any work: the previous run is
// not even read (it does not exist here) and the output dir stays empty.
func TestRunDeltaFailsEarlyWithoutPermissive(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(cfg *Config) error{
		"runDelta":             func(cfg *Config) error { return runDelta(context.Background(), cfg) },
		"runDeltaSteps all":    func(cfg *Config) error { return runDeltaSteps(context.Background(), cfg, "all") },
		"runDeltaSteps (\"\")": func(cfg *Config) error { return runDeltaSteps(context.Background(), cfg, "") },
	} {
		dir := t.TempDir()
		cfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
			DeltaMode: true, OutputDir: dir, AgglayerAdminURL: forbiddenAdminRPC(t).URL,
			PreviousRun:    filepath.Join(t.TempDir(), "missing-previous-run"),
			DeltaExitsFile: filepath.Join(t.TempDir(), "missing-exits.json"),
		}}
		err := run(cfg)
		require.ErrorIs(t, err, errDeltaStepFCheckRequired, name)
		entries, readErr := os.ReadDir(dir)
		require.NoError(t, readErr, name)
		require.Empty(t, entries, name)

		// With --permissive (or with the check enabled) the guard lets the run through: it now fails on
		// the previous run, the first thing the pipeline reads.
		cfg.Options.Permissive = true
		err = run(cfg)
		require.Error(t, err, name)
		require.NotErrorIs(t, err, errDeltaStepFCheckRequired, name)
		cfg.Options.Permissive = false
		cfg.Options.UseAgglayerAdminToStepFCheck = true
		err = run(cfg)
		require.Error(t, err, name)
		require.NotErrorIs(t, err, errDeltaStepFCheckRequired, name)
	}

	// The other delta steps (sign, submit, wait, upload, recoveries) do not run Step F: no guard.
	err := runDeltaSteps(context.Background(), &Config{Options: Options{DeltaMode: true, OutputDir: t.TempDir(),
		PreviousRun: t.TempDir()}}, stepRecoveries)
	require.Error(t, err)
	require.NotErrorIs(t, err, errDeltaStepFCheckRequired)
}

func TestDeltaStepFCheckSkipped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		check, permissive bool
		wantSkipped       bool
		wantAllowed       bool
	}{
		{check: true, permissive: false, wantSkipped: false, wantAllowed: true},
		{check: true, permissive: true, wantSkipped: false, wantAllowed: true},
		{check: false, permissive: false, wantSkipped: false, wantAllowed: false},
		{check: false, permissive: true, wantSkipped: true, wantAllowed: true},
	} {
		cfg := &Config{Options: Options{UseAgglayerAdminToStepFCheck: tc.check, Permissive: tc.permissive}}
		require.Equal(t, tc.wantSkipped, deltaStepFCheckSkipped(cfg), tc)
		if tc.wantAllowed {
			require.NoError(t, checkDeltaStepFAllowed(cfg), tc)
		} else {
			require.ErrorIs(t, checkDeltaStepFAllowed(cfg), errDeltaStepFCheckRequired, tc)
		}
	}
}

// delta-manifest.json carries agglayerBalanceCheckSkipped only when Step F skipped the check.
func TestDeltaManifestAgglayerBalanceCheckSkipped(t *testing.T) {
	t.Parallel()
	prev := &previousRun{
		Certificate: &agglayertypes.Certificate{Height: 3, NewLocalExitRoot: common.HexToHash("0x1"),
			BridgeExits: []*agglayertypes.BridgeExit{deltaExit(1, deltaToken, nil)}},
		WaitResult: &StepWaitResult{CertificateHash: common.HexToHash("0x99")},
	}
	delta := &agglayertypes.Certificate{
		NetworkID: deltaTestNetworkID, Height: 4, NewLocalExitRoot: common.HexToHash("0x2"),
		BridgeExits: []*agglayertypes.BridgeExit{deltaExit(2, deltaToken, nil)},
	}
	cfg := &Config{Options: Options{PreviousRun: "prev"}}
	gResult := &StepGResult{FirstDepositCount: 10}

	manifestJSON := func(fResult *StepFResult) (*DeltaManifest, string) {
		dir := t.TempDir()
		_, manifest := buildFullCertificate(cfg, prev, delta, gResult, fResult)
		require.NoError(t, saveJSON(dir, fileDeltaManifest, manifest))
		raw, err := os.ReadFile(filepath.Join(dir, fileDeltaManifest))
		require.NoError(t, err)
		return manifest, string(raw)
	}

	checked, checkedJSON := manifestJSON(&StepFResult{AllMatch: true})
	require.False(t, checked.AgglayerBalanceCheckSkipped)
	require.NotContains(t, checkedJSON, jsonSkippedField)

	skipped, skippedJSON := manifestJSON(&StepFResult{AgglayerBalanceCheckSkipped: true})
	require.True(t, skipped.AgglayerBalanceCheckSkipped)
	require.Contains(t, skippedJSON, `"`+jsonSkippedField+`": true`)

	// Apart from that field the two manifests are the same.
	skipped.AgglayerBalanceCheckSkipped = false
	require.Equal(t, checked, skipped)

	// A manifest written before the field existed still loads.
	var old DeltaManifest
	require.NoError(t, json.Unmarshal([]byte(checkedJSON), &old))
	require.False(t, old.AgglayerBalanceCheckSkipped)
}
