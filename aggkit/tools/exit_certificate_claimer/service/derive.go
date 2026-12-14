package claimer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/aggchainbase"
	"github.com/agglayer/aggkit/aggkit/agglayer"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/log"
	exitcertificate "github.com/agglayer/aggkit/aggkit/tools/exit_certificate"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/urfave/cli/v2"
)

// derivedBlockFinality is the L1 finality the derived L1 Info Tree sync runs at. It is fixed (not
// taken from the exit_certificate config, whose targetBlock is an L2 reference) because the L1 Info
// Tree must only follow finalized L1 state.
const derivedBlockFinality = "FinalizedBlock"

// Certificate files the exit_certificate tool writes to its output directory (see its README).
const (
	signedCertificateFile = "exit-certificate-signed.json"
	fullCertificateFile   = "exit-certificate-full.json"
)

// loadOrDeriveConfig selects the config source from the CLI flags: --exit-certificate-config
// derives the claimer config from an exit_certificate config file, otherwise --config loads a native
// claimer config. The two are mutually exclusive.
func loadOrDeriveConfig(ctx context.Context, c *cli.Context, logger *log.Logger) (*Config, error) {
	cfg, err := selectConfig(ctx, c, logger)
	if err != nil {
		return nil, err
	}
	// CLI overrides apply to both the native and derived config.
	if c.IsSet("address") {
		cfg.Address = c.String("address")
	}
	if c.IsSet("port") {
		cfg.Port = c.Int("port")
	}
	// --message-routes replaces the routes of the config file; it is the only way to set them on a
	// config derived from an exit_certificate one.
	if routesPath := c.String("message-routes"); routesPath != "" {
		routes, err := LoadMessageRoutesFile(routesPath)
		if err != nil {
			return nil, fmt.Errorf("--message-routes: %w", err)
		}
		cfg.MessageRoutes = routes
	}
	return cfg, nil
}

// selectConfig loads the native claimer config, or derives one from an exit_certificate config when
// --exit-certificate-config is given. The two config sources are mutually exclusive.
func selectConfig(ctx context.Context, c *cli.Context, logger *log.Logger) (*Config, error) {
	ecConfigPath := c.String("exit-certificate-config")
	if ecConfigPath == "" {
		if c.String("run-source") != "" {
			return nil, fmt.Errorf("--run-source needs --exit-certificate-config; with --config set runSource in the file")
		}
		if c.Bool("from-archive") {
			return nil, fmt.Errorf("--from-archive needs --exit-certificate-config (it serves its options.archiveURI); " +
				"with --config set runSource and runSourceHeight (or agglayerClient) in the file")
		}
		for _, flag := range runSourceFlags {
			if c.IsSet(flag) {
				return nil, fmt.Errorf("--%s needs --exit-certificate-config; with --config set it in the file", flag)
			}
		}
		cfg, err := LoadConfig(c.String("config"))
		if err != nil {
			return nil, err
		}
		if err := resolveRunSourceHeight(ctx, cfg, exitcertificate.SettledHeight, logger); err != nil {
			return nil, err
		}
		return cfg, nil
	}
	if c.IsSet("config") {
		return nil, fmt.Errorf("--config and --exit-certificate-config are mutually exclusive")
	}

	logger.Infof("deriving claimer config from exit_certificate config %q", ecConfigPath)
	ecCfg, err := exitcertificate.LoadConfig(ecConfigPath)
	if err != nil {
		return nil, fmt.Errorf("loading exit_certificate config %q: %w", ecConfigPath, err)
	}
	cfg, err := DeriveFromExitCertificate(ctx, ecCfg)
	if err != nil {
		return nil, err
	}
	if err := applyRunSourceFlags(ctx, c, cfg, ecCfg, exitcertificate.LastSettledHeight, logger); err != nil {
		return nil, err
	}
	return cfg, nil
}

// runSourceFlags are the flags that only make sense when the run data comes from an archive.
var runSourceFlags = []string{"run-source-height", "follow-interval-seconds", "follow-keep-old-runs"}

// settledHeightFunc returns the height of the last settled certificate of the exit_certificate config's network
// (ok false when it has none): exitcertificate.LastSettledHeight, tests pass a stub.
type settledHeightFunc func(ctx context.Context, cfg *exitcertificate.Config) (height uint64, ok bool, err error)

// applyRunSourceFlags applies --run-source / --from-archive and the flags that go with them (starting height,
// follow mode) to a config derived from an exit_certificate one.
//
// Without --run-source the archive is options.archiveURI of the exit_certificate config (the base --step upload
// archives the runs under): --from-archive asks for it, and so does any of runSourceFlags; with none of them it
// is still used when the output dir has no certificate to serve (localRunExists). Without
// --run-source-height the height served is the one of the last settled certificate, asked to the agglayer of the
// exit_certificate config, whenever the source is an archive base: options.archiveURI, or a --run-source that is
// not a run of the layout in follow mode (a run outside the layout cannot be followed). An explicit --run-source
// that is not a run of the layout, without follow mode, keeps being served as a run outside the layout.
func applyRunSourceFlags(
	ctx context.Context, c *cli.Context, cfg *Config, ecCfg *exitcertificate.Config,
	settledHeight settledHeightFunc, logger *log.Logger,
) error {
	runSource := c.String("run-source")
	fromArchive := c.Bool("from-archive")
	var isBase bool
	switch {
	case runSource != "" && fromArchive:
		return fmt.Errorf("--from-archive serves options.archiveURI: do not pass --run-source with it")
	case runSource != "":
		isBase = c.Int("follow-interval-seconds") > 0 && !isArchiveRun(runSource)
	default:
		implied := fromArchive
		for _, flag := range runSourceFlags {
			implied = implied || c.IsSet(flag)
		}
		if !implied {
			if ecCfg.Options.ArchiveURI == "" || localRunExists(cfg) {
				return nil
			}
			logger.Infof("the output dir has no run to serve (%s not found): serving from options.archiveURI %s",
				cfg.SignedCertificatePath, ecCfg.Options.ArchiveURI)
		} else if ecCfg.Options.ArchiveURI == "" {
			return fmt.Errorf("--from-archive, --run-source-height and follow mode without --run-source serve " +
				"options.archiveURI of the exit_certificate config, which is not set: set it, or pass --run-source")
		}
		runSource = ecCfg.Options.ArchiveURI
		isBase = true
	}
	switch {
	case c.IsSet("run-source-height"):
		height := c.Uint64("run-source-height")
		cfg.RunSourceHeight = &height
	case isBase:
		height, err := lastSettledHeight(ctx, ecCfg, settledHeight, runSource)
		if err != nil {
			return err
		}
		logger.Infof("runSource: the last settled certificate of network %d has height %d (agglayer), serving "+
			"it from %s", ecCfg.L2NetworkID, height, runSource)
		cfg.RunSourceHeight = &height
	}
	cfg.FollowIntervalSeconds = c.Int("follow-interval-seconds")
	if c.Bool("follow-keep-old-runs") {
		cleanup := false
		cfg.FollowCleanupOldRuns = &cleanup
	}
	return cfg.UseRunSource(runSource, ecCfg)
}

// agglayerSettledHeightFunc returns the height of the last settled certificate of networkID, asked to the agglayer
// of clientCfg (ok false when it has none): exitcertificate.SettledHeight, tests pass a stub.
type agglayerSettledHeightFunc func(
	ctx context.Context, clientCfg agglayer.ClientConfig, networkID uint32,
) (height uint64, ok bool, err error)

// resolveRunSourceHeight completes a native config whose runSource is the archive base without runSourceHeight
// and that has agglayerClient (Config.heightFromAgglayer): the run served first is the one of the network's last
// settled certificate. Any other config is left unchanged.
func resolveRunSourceHeight(
	ctx context.Context, cfg *Config, settledHeight agglayerSettledHeightFunc, logger *log.Logger,
) error {
	if !cfg.heightFromAgglayer() {
		return nil
	}
	height, ok, err := settledHeight(ctx, *cfg.AgglayerClient, cfg.NetworkID)
	if err != nil {
		return fmt.Errorf("serving the archive base %s without runSourceHeight: ask the agglayer (agglayerClient) "+
			"for the last settled certificate: %w", cfg.RunSource, err)
	}
	if !ok {
		return fmt.Errorf("serving the archive base %s without runSourceHeight: the agglayer has no settled "+
			"certificate for network %d, so there is no run to serve yet", cfg.RunSource, cfg.NetworkID)
	}
	logger.Infof("runSource: the last settled certificate of network %d has height %d (agglayer), serving it from %s",
		cfg.NetworkID, height, cfg.RunSource)
	cfg.RunSourceHeight = &height
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("runSource with the height from the agglayer: %w", err)
	}
	return nil
}

// localRunExists reports whether the exit_certificate output dir has the certificate a derived config serves.
// Without it (a claimer started in a clean dir) the claimer serves options.archiveURI instead, when set.
func localRunExists(cfg *Config) bool {
	_, err := os.Stat(cfg.SignedCertificatePath)
	return err == nil
}

// isArchiveRun reports whether uri names a run of the archive layout (<base>/<networkID>/<height, 10 digits>).
// An invalid URI is reported as not a run: UseRunSource refuses it with the parse error.
func isArchiveRun(uri string) bool {
	loc, err := runarchive.ParseURI(uri)
	if err != nil {
		return false
	}
	if _, _, _, isRun := loc.RunParts(); isRun {
		return true
	}
	return false
}

// lastSettledHeight asks the agglayer of the exit_certificate config for the height of the last settled
// certificate, the run served from the archive base when --run-source-height is not given.
func lastSettledHeight(
	ctx context.Context, ecCfg *exitcertificate.Config, settledHeight settledHeightFunc, base string,
) (uint64, error) {
	height, ok, err := settledHeight(ctx, ecCfg)
	if err != nil {
		return 0, fmt.Errorf("serving the archive base %s without --run-source-height: ask the agglayer "+
			"(options.agglayerClient) for the last settled certificate: %w", base, err)
	}
	if !ok {
		return 0, fmt.Errorf("serving the archive base %s without --run-source-height: the agglayer has no "+
			"settled certificate for network %d, so there is no run to serve yet", base, ecCfg.L2NetworkID)
	}
	return height, nil
}

// UseRunSource makes a derived config serve the run archived at runSource (a run, or the archive base when
// RunSourceHeight is set) instead of the files of the
// exit_certificate output directory: the run data is downloaded into the exit_certificate's archive cache
// (options.archiveCacheDir, by default "archive-cache" next to options.outputDir), while the L1 Info Tree
// DB stays in options.outputDir.
func (c *Config) UseRunSource(runSource string, ec *exitcertificate.Config) error {
	c.RunSource = runSource
	c.RunDataDir = exitcertificate.ArchiveCacheDir(ec.Options)
	c.SignedCertificatePath = ""
	c.LocalExitTreeDBPath = ""
	c.StepWaitResultPath = ""
	c.PendingBridgesPath = ""
	if err := c.validate(); err != nil {
		return fmt.Errorf("--run-source: %w", err)
	}
	return nil
}

// DeriveFromExitCertificate builds a claimer Config from the exit_certificate tool's Config so both
// tools can share a single source of truth. File paths point inside the exit_certificate output
// directory, the L1 sync parameters reuse the L1 RPC/contracts and tuning, and L1 sync is enabled
// so the claimer keeps the L1 Info Tree DB up to date on its own.
//
// The RollupManager address is not present in the exit_certificate config, so it is always resolved
// on-chain by calling RollupManager() on the aggchainbase contract at SovereignRollupAddr; this
// requires L1RpcUrl to be reachable.
func DeriveFromExitCertificate(ctx context.Context, ec *exitcertificate.Config) (*Config, error) {
	outputDir := ec.Options.OutputDir

	rollupManager, err := resolveRollupManager(ctx, ec)
	if err != nil {
		return nil, err
	}

	// A delta run (options.deltaMode) emits two certificates: the signed one holds only its new exits,
	// whereas the full one holds every exit issued so far with the latest new_local_exit_root — the
	// one the claimer needs to serve claims for old and new exits alike.
	certificateFile := certificateFileName(ec)

	cfg := &Config{
		Address:               defaultAddress,
		Port:                  defaultPort,
		ReadTimeoutSeconds:    defaultReadTimeoutSeconds,
		WriteTimeoutSeconds:   defaultWriteTimeoutSeconds,
		SignedCertificatePath: filepath.Join(outputDir, certificateFile),
		LocalExitTreeDBPath:   filepath.Join(outputDir, localExitTreeDBFile),
		L1InfoTreeDBPath:      filepath.Join(outputDir, exitcertificate.FileClaimerL1InfoTreeDB),
		StepWaitResultPath:    filepath.Join(outputDir, stepWaitResultFile),
		NetworkID:             ec.L2NetworkID,
		L1Sync: L1SyncConfig{
			Enabled:            true,
			RPCURL:             ec.L1RPCURL,
			GlobalExitRootAddr: ec.L1GlobalExitRootAddress.Hex(),
			RollupManagerAddr:  rollupManager,
			InitialBlock:       ec.Options.L1StartBlock,
			SyncBlockChunkSize: uint64(ec.Options.BlockRange),
			BlockFinality:      derivedBlockFinality,
		},
	}

	// The PENDING_CLAIMS step output is optional: serve it only when the operator ran that step.
	pendingPath := filepath.Join(outputDir, exitcertificate.FileStepPendingBridges)
	if _, err := os.Stat(pendingPath); err == nil {
		cfg.PendingBridgesPath = pendingPath
	}

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("derived config is invalid: %w", err)
	}
	return cfg, nil
}

// certificateFileName returns the certificate file (inside the exit_certificate output directory) the
// claimer must serve: the signed certificate of a regular run, the full one of a delta run.
func certificateFileName(ec *exitcertificate.Config) string {
	if ec.Options.DeltaMode {
		return fullCertificateFile
	}
	return signedCertificateFile
}

// resolveRollupManager dials L1 and reads RollupManager() from the aggchainbase contract at
// SovereignRollupAddr, returning its hex address.
func resolveRollupManager(ctx context.Context, ec *exitcertificate.Config) (string, error) {
	if ec.L1RPCURL == "" {
		return "", fmt.Errorf("cannot resolve RollupManager: l1RpcUrl is not set")
	}
	if (ec.SovereignRollupAddr == common.Address{}) {
		return "", fmt.Errorf("cannot resolve RollupManager: sovereignRollupAddr is not set")
	}

	l1Client, err := ethclient.DialContext(ctx, ec.L1RPCURL)
	if err != nil {
		return "", fmt.Errorf("dialing L1 RPC %q: %w", aggkitcommon.URLSchemeHost(ec.L1RPCURL), err)
	}
	defer l1Client.Close()

	caller, err := aggchainbase.NewAggchainbaseCaller(ec.SovereignRollupAddr, l1Client)
	if err != nil {
		return "", fmt.Errorf("creating aggchainbase caller (addr=%s): %w", ec.SovereignRollupAddr.Hex(), err)
	}

	rollupManager, err := caller.RollupManager(&bind.CallOpts{Context: ctx})
	if err != nil {
		return "", fmt.Errorf("querying RollupManager() on %s: %w", ec.SovereignRollupAddr.Hex(), err)
	}
	return rollupManager.Hex(), nil
}
