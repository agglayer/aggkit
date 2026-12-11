package exit_certificate

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	aggkit "github.com/agglayer/aggkit"
	"github.com/agglayer/aggkit/agglayer"
	agglayertypes "github.com/agglayer/aggkit/agglayer/types"
	"github.com/agglayer/aggkit/db"
	"github.com/agglayer/aggkit/log"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/ethereum/go-ethereum/common"
)

// stepUpload is the explicit-only post-submission step that archives the output directory in
// options.archiveURI. It is the last step of orderedSteps, so `submit-` runs submit, wait, upload.
const stepUpload = "upload"

// uploadTmpDirName is the directory, inside the archive cache, holding each compressed file while it is
// uploaded. Every upload works in its own subdirectory (removed when it returns), so concurrent uploads
// sharing a cache dir never touch each other's files.
const uploadTmpDirName = ".upload-tmp"

// staleUploadTmpAge is how old an entry of uploadTmpDirName must be to count as the leftover of an upload
// that was killed (SIGKILL, crash) before it could clean up; runUpload removes those at start. It is far
// longer than any upload, so the files of an upload still running in another process are left alone.
const staleUploadTmpAge = 24 * time.Hour

// manifestInfoNewLocalExitRoot is the key, in the info of an archive manifest, of the certificate's
// new_local_exit_root.
const manifestInfoNewLocalExitRoot = "newLocalExitRoot"

// defaultArchiveCacheDirName is the default options.archiveCacheDir, created next to options.outputDir.
const defaultArchiveCacheDirName = "archive-cache"

// Files the exit_certificate_claimer keeps in the output directory: its own L1 Info Tree databases. They are
// not part of the run and are never archived (exported so the claimer uses the same names).
const (
	FileClaimerL1InfoTreeDB    = "L1InfoTreeSync.sqlite"
	FileClaimerMultidownloadDB = "l1infotree_multidownloader.sqlite"
)

// archiveOpener opens the bucket of an archive location (runarchive.Open; tests pass a mock-backed one).
type archiveOpener func(ctx context.Context, bucket string) (runarchive.ObjectStore, func() error, error)

// ArchiveCacheDir returns the effective options.archiveCacheDir: the configured one, or "archive-cache"
// next to the output directory. The claimer derives its run data dir from it too.
func ArchiveCacheDir(opts Options) string {
	if opts.ArchiveCacheDir != "" {
		return opts.ArchiveCacheDir
	}
	return filepath.Join(filepath.Dir(filepath.Clean(opts.OutputDir)), defaultArchiveCacheDirName)
}

// ArchiveDataVersion is the data version this tool records in the manifest of every run it archives: the
// version of the format of the run files their readers depend on (certificate JSON, lite syncer DB schema,
// step-wait-result.json, step-pending-l2-bridges.json and the recoveries/ state). Bump it, and the range
// each reader supports, whenever a change to one of them would break an older reader.
const ArchiveDataVersion = 1

// supportedArchiveDataVersions is the range of data versions a delta (and --step recoveries) can chain on.
var supportedArchiveDataVersions = runarchive.VersionRange{Min: 1, Max: ArchiveDataVersion}

// agglayerClientOpener creates the agglayer client of a config (newAgglayerClient; tests pass a mock).
type agglayerClientOpener func(cfg *Config) (agglayer.AgglayerClientInterface, error)

// newAgglayerClient creates the gRPC agglayer client of options.agglayerClient.
func newAgglayerClient(cfg *Config) (agglayer.AgglayerClientInterface, error) {
	agglayerClientCfg := cfg.Options.AgglayerClient
	if agglayerClientCfg.GRPC == nil || agglayerClientCfg.GRPC.URL == "" {
		return nil, errors.New("agglayerClient.grpc.url is required")
	}
	client, err := agglayer.NewAgglayerClient(agglayerClientCfg, log.GetDefaultLogger())
	if err != nil {
		return nil, fmt.Errorf("create agglayer client: %w", err)
	}
	return client, nil
}

// resolvePreviousRun downloads options.previousRun when it is an archive URI and points the option at the
// local copy, so the rest of the delta pipeline only deals with a directory. Only the files a delta reads
// are downloaded (see selectPreviousRunFiles); each one is verified against the archive manifest.
//
// The URI is either a run (its prefix ends with /<networkID>/<height, 10 digits>, see
// runarchive.Location.RunParts) or the archive base runs are stored under. With the base, the run is the
// one of the network's last settled certificate, whose height is asked to the agglayer
// (latestSettledRun). A run with an unsupported manifest or data version is refused
// (runarchive.ErrUnsupportedVersion): a delta cannot chain on a run it does not understand, nor on an
// older one.
func resolvePreviousRun(ctx context.Context, cfg *Config, open archiveOpener, openAgglayer agglayerClientOpener) error {
	uri := cfg.Options.PreviousRun
	if !runarchive.IsURI(uri) {
		return nil
	}
	loc, err := runarchive.ParseURI(uri)
	if err != nil {
		return fmt.Errorf("options.previousRun: %w", err)
	}
	var settled *settledRun
	if _, _, _, isRun := loc.RunParts(); !isRun {
		if settled, err = latestSettledRun(ctx, cfg, loc, openAgglayer); err != nil {
			return err
		}
		loc = settled.Location
	}
	store, closeStore, err := open(ctx, loc.Bucket)
	if err != nil {
		return fmt.Errorf("open the archive of options.previousRun: %w", err)
	}
	defer func() {
		if err := closeStore(); err != nil {
			log.Warnf("close archive store: %v", err)
		}
	}()

	dir := runarchive.CacheDir(ArchiveCacheDir(cfg.Options), loc)
	log.Infof("Previous run: downloading %s into %s", loc, dir)
	res, err := runarchive.Download(ctx, store, loc, dir, func(m *runarchive.Manifest) ([]string, error) {
		if err := runarchive.CheckDataVersion(m, supportedArchiveDataVersions); err != nil {
			return nil, err
		}
		if err := settled.checkManifest(m); err != nil {
			return nil, err
		}
		return selectPreviousRunFiles(m)
	})
	switch {
	case errors.Is(err, runarchive.ErrIncompleteRun) && settled != nil:
		return fmt.Errorf("options.previousRun %s is an archive base and the last settled certificate of network "+
			"%d has height %d, but its run is not archived (run --step upload on that run's output dir, or point "+
			"options.previousRun at its local directory): %w", uri, cfg.L2NetworkID, settled.Height, err)
	case errors.Is(err, runarchive.ErrUnsupportedVersion):
		return fmt.Errorf("options.previousRun %s was archived by a newer exit_certificate (a delta cannot chain "+
			"on a run it cannot read, nor on an older one): %w", loc, err)
	case err != nil:
		return fmt.Errorf("download options.previousRun: %w", err)
	}
	cfg.Options.PreviousRun = dir
	cfg.Options.PreviousRunArchive = loc.String()
	cfg.Options.PreviousRunArchiveManifestSHA256 = res.ManifestSHA256
	return nil
}

// settledRun is the archived run of the network's last settled certificate, as located from the agglayer.
type settledRun struct {
	runarchive.Location
	// Height and LER are the height and local exit root of the last settled certificate.
	Height uint64
	LER    common.Hash
}

// latestSettledRun locates, under the archive base, the run of the network's last settled certificate:
// <base>/<networkID>/<height>, the height being the agglayer's settled height. No listing of the bucket is
// needed. It fails while the network has a certificate that is not settled yet (the same guard as Step H).
func latestSettledRun(
	ctx context.Context, cfg *Config, base runarchive.Location, openAgglayer agglayerClientOpener,
) (*settledRun, error) {
	client, err := openAgglayer(cfg)
	if err != nil {
		return nil, fmt.Errorf("options.previousRun %s is an archive base (it does not end with "+
			"/<networkID>/<10-digit height>), so the agglayer is asked for the last settled height: %w", base, err)
	}
	settledLER, nextHeight, err := fetchSettledNetworkState(ctx, cfg, client)
	if err != nil {
		return nil, fmt.Errorf("options.previousRun %s is an archive base: find the last settled certificate: %w",
			base, err)
	}
	if nextHeight == 0 {
		return nil, fmt.Errorf("options.previousRun %s is an archive base, but the agglayer has no settled "+
			"certificate for network %d: there is no previous run to chain on", base, cfg.L2NetworkID)
	}
	height := nextHeight - 1
	loc := base.Run(cfg.L2NetworkID, height)
	log.Infof("Previous run: the last settled certificate of network %d has height %d, using %s",
		cfg.L2NetworkID, height, loc)
	return &settledRun{Location: loc, Height: height, LER: settledLER}, nil
}

// LastSettledHeight asks the agglayer of options.agglayerClient for the height of the last settled certificate
// of l2NetworkId; ok is false when the network has none. Unlike the steps that build on the settled state, it
// does not refuse a network with a pending certificate: a reader (the claimer) serves the settled run anyway.
func LastSettledHeight(ctx context.Context, cfg *Config) (height uint64, ok bool, err error) {
	return lastSettledHeight(ctx, cfg, newAgglayerClient)
}

// lastSettledHeight is LastSettledHeight with the function that opens the agglayer client (tests pass a mock).
func lastSettledHeight(
	ctx context.Context, cfg *Config, openAgglayer agglayerClientOpener,
) (height uint64, ok bool, err error) {
	client, err := openAgglayer(cfg)
	if err != nil {
		return 0, false, err
	}
	info, err := client.GetNetworkInfo(ctx, cfg.L2NetworkID)
	if err != nil {
		return 0, false, fmt.Errorf("get network info (network %d): %w", cfg.L2NetworkID, err)
	}
	if info.SettledHeight == nil {
		return 0, false, nil
	}
	return *info.SettledHeight, true, nil
}

// checkManifest compares what the manifest of the located run says about its certificate (when it does)
// with the agglayer's settled state, before anything is downloaded. Step CHECK and Step H check it again
// against the certificate itself (verifyChainsOnPreviousRun).
func (s *settledRun) checkManifest(m *runarchive.Manifest) error {
	if s == nil {
		return nil
	}
	if ler := m.Info[manifestInfoNewLocalExitRoot]; ler != "" && common.HexToHash(ler) != s.LER {
		return fmt.Errorf("the run archived at %s has new_local_exit_root %s but the agglayer settled LER of the "+
			"certificate at height %d is %s: it is not the run of the settled certificate", s.Location, ler,
			s.Height, s.LER.Hex())
	}
	return nil
}

// selectPreviousRunFiles picks the files of an archived run that a delta (and --step recoveries) reads:
// the certificate loadPreviousRun uses, the settlement record, the exit-tree DB, and the balance state
// recoveriesStateDir looks for.
func selectPreviousRunFiles(m *runarchive.Manifest) ([]string, error) {
	required := previousRunRequiredFiles(m)
	for _, f := range required {
		if _, ok := m.File(f); !ok {
			return nil, fmt.Errorf("the archived run has no %s: it cannot be the previous run of a delta", f)
		}
	}
	files := required
	optional := []string{fileDeltaManifest, fileStep0LBT, fileStep0TargetBlock, fileStepCSCLockedValues, fileStepFChecks}
	for _, f := range optional {
		if _, ok := m.File(f); ok {
			files = append(files, f)
		}
	}
	for _, f := range m.Files {
		if strings.HasPrefix(f.Path, dirRecoveries+"/") {
			files = append(files, f.Path)
		}
	}
	return files, nil
}

// previousRunRequiredFiles lists the files a run must have to be the previous run of a delta: its
// certificate (the full one of a delta run, else the signed one), the settlement record and the exit-tree DB.
func previousRunRequiredFiles(m *runarchive.Manifest) []string {
	cert := fileFullCertificate
	if _, ok := m.File(cert); !ok {
		cert = fileSignedCertificate
	}
	return []string{cert, fileStepWaitResult, fileStepGLiteDB}
}

// runUpload is the `--step upload` entry point: it archives options.outputDir under
// <options.archiveURI>/<networkID>/<height>, the run of the certificate's height (zero-padded, see
// runarchive.Location.Run), every file compressed with zstd, plus the parameters of the run (archiveParameters:
// the effective config, redacted, as an uncompressed TOML object with its own entry in the manifest).
// Only a settled run is archived (it is what a later delta or the claimer needs), and the claimer's own L1
// Info Tree databases are left out. Run every other step on this output dir (pending_claims included)
// before: the archive is write-once and the prefix is fixed by the certificate height, so files added
// afterwards are never archived.
//
// With options.DryRun (--dry-run) it runs the same checks and then dryRunUpload: nothing is written to the
// archive, and nothing to the output dir but the redacted parameters (writeLocalParameters), there to be read.
func runUpload(ctx context.Context, cfg *Config, open archiveOpener) error {
	log.Info("═══════════════════════════════════════════")
	log.Info(" STEP UPLOAD — Archive the settled run")
	log.Info("═══════════════════════════════════════════")

	if cfg.Options.ArchiveURI == "" {
		return fmt.Errorf("step %s requires options.archiveURI (gs://<bucket>/<base prefix>)", stepUpload)
	}
	base, err := runarchive.ParseURI(cfg.Options.ArchiveURI)
	if err != nil {
		return fmt.Errorf("options.archiveURI: %w", err)
	}
	dir := cfg.Options.OutputDir

	var wait StepWaitResult
	if err := loadJSON(dir, fileStepWaitResult, &wait); err != nil {
		return fmt.Errorf("step %s archives a settled run only (run --step submit,wait first): %w", stepUpload, err)
	}
	if !wait.FinalStatus.IsSettled() {
		return fmt.Errorf("step %s archives a settled run only: certificate %s is %s",
			stepUpload, wait.CertificateHash.Hex(), wait.FinalStatus)
	}
	mode := "full"
	certFile := fileSignedCertificate
	if cfg.Options.DeltaMode {
		mode, certFile = "delta", fileFullCertificate
	}
	if !fileExists(filepath.Join(dir, certFile)) {
		return fmt.Errorf("%s not found in %s: nothing to archive", certFile, dir)
	}
	header, err := runCertificateHeader(cfg, dir, certFile)
	if err != nil {
		return err
	}
	if err := checkUploadSettled(dir, &wait, certFile, header); err != nil {
		return err
	}
	loc := base.Run(header.NetworkID, header.Height)
	// Built before anything is written: a config that cannot be archived fails here.
	params, err := archiveParameters(cfg)
	if err != nil {
		return fmt.Errorf("step %s: build the parameters to archive: %w", stepUpload, err)
	}
	// The local copy is what the operator reads before (dry run) and after the upload. It is rewritten on
	// every run and it is never one of the run's files. It starts as the parameters of this run and ends as
	// what the archive holds (syncLocalParameters), which is the same unless the archive keeps other ones.
	if err := writeLocalParameters(dir, params.Data); err != nil {
		return err
	}
	if cfg.Options.DryRun {
		return dryRunUpload(ctx, cfg, open, loc, mode, &wait, header, params)
	}

	// The meta files join the run here, right before it is archived. Once uploaded (local manifest copy
	// present) they are not copied again: the archive is write-once and holds the copies it was made with.
	if fileExists(filepath.Join(dir, runarchive.ManifestFile)) {
		if len(cfg.Options.ArchiveMetaFiles) > 0 {
			log.Warnf("⚠️  %s was already archived: options.archiveMetaFiles are not copied again", dir)
		}
	} else if err := copyMetaFiles(cfg.Options); err != nil {
		return err
	}

	files, err := runarchive.CollectFiles(dir, uploadSkip(cfg))
	if err != nil {
		return err
	}
	if err := checkpointSQLiteFiles(ctx, dir, files); err != nil {
		return err
	}

	info, err := uploadManifestInfo(cfg, mode, &wait, header)
	if err != nil {
		return err
	}

	store, closeStore, err := open(ctx, loc.Bucket)
	if err != nil {
		return fmt.Errorf("open the archive of options.archiveURI: %w", err)
	}
	defer func() {
		if err := closeStore(); err != nil {
			log.Warnf("close archive store: %v", err)
		}
	}()
	tmpDir, cleanupTmp, err := prepareUploadTmpDir(filepath.Join(ArchiveCacheDir(cfg.Options), uploadTmpDirName))
	if err != nil {
		return err
	}
	defer cleanupTmp()
	log.Infof("Archiving %s (%d files, certificate height %d) into %s", dir, len(files), header.Height, loc)
	res, err := runarchive.Upload(ctx, store, loc, dir, files, ArchiveDataVersion, info, tmpDir, params)
	if err != nil {
		return fmt.Errorf("step %s: %w", stepUpload, err)
	}
	// The local copies are of what was archived: the parameters first (the archive may have kept other
	// ones), then the manifest that describes them.
	if _, _, err := syncLocalParameters(ctx, store, loc, dir, res.Manifest, params); err != nil {
		return fmt.Errorf("step %s: %w", stepUpload, err)
	}
	logArchivedParameters(loc, res)
	// Local copy of what was archived (never archived itself): it marks the output dir as uploaded.
	if err := saveJSON(dir, runarchive.ManifestFile, res.Manifest); err != nil {
		return err
	}
	log.Infof("Archived run: %s (manifest sha256 %s). Use it as options.previousRun of the next delta.",
		loc, res.ManifestSHA256)
	log.Info("STEP UPLOAD complete")
	return nil
}

// writeLocalParameters writes data, the redacted parameters --step upload archives, to
// <outputDir>/exit-certificate-parameters.toml (runarchive.ParametersFile), replacing an earlier copy. It is
// the one file a dry run writes, so the operator can read what would be archived. Like the local copy of the
// manifest it is not a file of the run: runarchive.CollectFiles leaves it out, so it is never uploaded as
// <path>.zst and its presence does not change a re-upload.
//
// The content goes to a new temp file of the same directory (os.CreateTemp: a fresh name opened with O_EXCL,
// so nothing that is already there, a symlink least of all, is followed or truncated), which then takes the
// place of the destination: a symlink left at that name is replaced, not written through.
func writeLocalParameters(dir string, data []byte) error {
	p := filepath.Join(dir, runarchive.ParametersFile)
	tmp, err := os.CreateTemp(dir, runarchive.ParametersFile+".*.partial")
	if err != nil {
		return fmt.Errorf("write %s: %w", p, err)
	}
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", p, err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return fail(err)
	}
	log.Infof("Parameters: redacted copy written to %s", p)
	return nil
}

// syncLocalParameters makes the local copy of the parameters hold what the archive holds for the run whose
// manifest is m (written by the upload, already there, or the one a dry run found), so the copy is always
// the archived object, byte for byte, and matches the parameters entry of the manifest:
//
//   - the archive has (or would get) the parameters of this run, params: the copy runUpload wrote is it;
//   - the archive keeps other parameters (a run already complete, or the object of an earlier partial upload,
//     runarchive.ParametersKept): they are read back, verified against the manifest, and replace the copy;
//   - the archived run has none (a version 1 manifest): the copy is removed, there is nothing it would describe.
//
// It returns the bytes the archive holds (nil when none) and whether they are the ones of params.
func syncLocalParameters(
	ctx context.Context, store runarchive.ObjectStore, loc runarchive.Location, dir string, m *runarchive.Manifest,
	params *runarchive.Parameters,
) (archived []byte, same bool, err error) {
	local := filepath.Join(dir, runarchive.ParametersFile)
	entry := m.Parameters
	if entry == nil {
		if err := os.Remove(local); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, false, fmt.Errorf("remove %s: %w", local, err)
		}
		return nil, false, nil
	}
	sum := sha256.Sum256(params.Data)
	if entry.Size == int64(len(params.Data)) && entry.SHA256 == hex.EncodeToString(sum[:]) {
		return params.Data, true, nil
	}
	archived, err = runarchive.ReadParameters(ctx, store, loc, m)
	if err != nil {
		return nil, false, fmt.Errorf("read the parameters archived at %s: %w", loc, err)
	}
	if err := writeLocalParameters(dir, archived); err != nil {
		return nil, false, err
	}
	return archived, false, nil
}

// logArchivedParameters reports what the upload did with the parameters of the run. A run that was already
// archived keeps what it has: the parameters it was archived with, or none (a version 1 manifest).
func logArchivedParameters(loc runarchive.Location, res *runarchive.UploadResult) {
	entry := res.Manifest.Parameters
	switch {
	case entry == nil:
		log.Infof("Parameters: %s was archived without them (manifest version %d); the archive is write-once, "+
			"so they are not added, and there is no local copy", loc, res.Manifest.Version)
	case res.AlreadyComplete:
		log.Infof("Parameters: %s already has %s (sha256 %s, from a %s file with sha256 %s); not uploaded again. "+
			"The local copy is that object", loc, entry.Path, entry.SHA256, entry.SourceFormat, entry.SourceSHA256)
	default:
		log.Infof("Parameters: %s (redacted, %d bytes, sha256 %s; from a %s file with sha256 %s): %s",
			loc.ObjectName(entry.Path), entry.Size, entry.SHA256, entry.SourceFormat, entry.SourceSHA256,
			res.Parameters)
	}
}

// uploadManifestInfo builds the info of the archive manifest of the run in options.outputDir.
func uploadManifestInfo(
	cfg *Config, mode string, wait *StepWaitResult, header *certificateHeader,
) (map[string]string, error) {
	info := map[string]string{
		"tool":                       "exit_certificate",
		"toolVersion":                aggkit.Version,
		"mode":                       mode,
		"l2NetworkId":                strconv.FormatUint(uint64(cfg.L2NetworkID), decimalBase),
		"certificateHash":            wait.CertificateHash.Hex(),
		"height":                     strconv.FormatUint(header.Height, decimalBase),
		"prevLocalExitRoot":          header.PrevLocalExitRoot.Hex(),
		manifestInfoNewLocalExitRoot: header.NewLocalExitRoot.Hex(),
		"createdAt":                  time.Now().UTC().Format(time.RFC3339),
	}
	// CLI-only flags are not in the archived parameters. --dry-run never uploads, so only --permissive is
	// recorded.
	if cfg.Options.Permissive {
		info[manifestInfoPermissive] = "true"
	}
	if cfg.Options.DeltaMode {
		var manifest DeltaManifest
		if err := loadOptionalJSON(cfg.Options.OutputDir, fileDeltaManifest, &manifest); err != nil {
			return nil, err
		}
		if manifest.PreviousRunArchive != "" {
			info["previousRunArchive"] = manifest.PreviousRunArchive
		}
	}
	return info, nil
}

// checkUploadSettled ties the run about to be archived to the certificate step WAIT saw settle, offline. Step
// WAIT is the one that checks the settlement (agglayer Settled + the L1 VerifyBatchesTrustedAggregator event of
// the certificate's new_local_exit_root) and records the certificate hash in step-wait-result.json; here the
// submitted certificate (exit-certificate-signed.json, in both modes) must hash to that same certificate ID
// (Certificate.CertificateID, the agglayer's id), and so must step-submit-result.json when present. In delta
// mode the archived exit-certificate-full.json must be the same run: same network, height and
// new_local_exit_root as the signed certificate. It catches a certificate file rebuilt after the settlement
// (h/i/sign re-run in a settled dir), which would otherwise take the write-once prefix of a height it was never
// settled at, and it needs no agglayer: the certificate file is read whole once.
func checkUploadSettled(dir string, wait *StepWaitResult, certFile string, header *certificateHeader) error {
	var signed agglayertypes.Certificate
	if err := loadJSON(dir, fileSignedCertificate, &signed); err != nil {
		return fmt.Errorf("step %s: read the submitted certificate: %w", stepUpload, err)
	}
	if id := signed.CertificateID(); id != wait.CertificateHash {
		return fmt.Errorf("step %s: %s has certificate ID %s, but %s settled certificate %s: was it rebuilt after "+
			"the settlement? Archive the certificate that was submitted and settled", stepUpload,
			fileSignedCertificate, id.Hex(), fileStepWaitResult, wait.CertificateHash.Hex())
	}
	if fileExists(filepath.Join(dir, fileStepSubmitResult)) {
		var submit StepSubmitResult
		if err := loadJSON(dir, fileStepSubmitResult, &submit); err != nil {
			return fmt.Errorf("step %s: %w", stepUpload, err)
		}
		if submit.CertificateHash != wait.CertificateHash {
			return fmt.Errorf("step %s: %s submitted certificate %s but %s settled %s", stepUpload,
				fileStepSubmitResult, submit.CertificateHash.Hex(), fileStepWaitResult, wait.CertificateHash.Hex())
		}
	}
	if certFile != fileSignedCertificate && (header.NetworkID != signed.NetworkID ||
		header.Height != signed.Height || header.NewLocalExitRoot != signed.NewLocalExitRoot) {
		return fmt.Errorf("step %s: %s (network %d, height %d, new_local_exit_root %s) is not the run of the settled "+
			"%s (network %d, height %d, new_local_exit_root %s)", stepUpload, certFile, header.NetworkID,
			header.Height, header.NewLocalExitRoot.Hex(), fileSignedCertificate, signed.NetworkID, signed.Height,
			signed.NewLocalExitRoot.Hex())
	}
	return nil
}

// certificateHeader is the head of a certificate JSON file: the fields that identify the run.
type certificateHeader struct {
	NetworkID         uint32      `json:"network_id"`
	Height            uint64      `json:"height"`
	PrevLocalExitRoot common.Hash `json:"prev_local_exit_root"`
	NewLocalExitRoot  common.Hash `json:"new_local_exit_root"`
}

// runCertificateHeader reads the header of the run's certificate and checks it against the config's network
// and, when present, the height Step H computed (step-h-previous-local-exit-root.json).
func runCertificateHeader(cfg *Config, dir, certFile string) (*certificateHeader, error) {
	header, err := readCertificateHeader(filepath.Join(dir, certFile))
	if err != nil {
		return nil, err
	}
	if header.NetworkID != cfg.L2NetworkID {
		return nil, fmt.Errorf("%s is for network %d, the config's l2NetworkId is %d",
			certFile, header.NetworkID, cfg.L2NetworkID)
	}
	if header.NewLocalExitRoot == (common.Hash{}) {
		return nil, fmt.Errorf("%s has no new_local_exit_root", certFile)
	}
	var h StepHResult
	if err := loadOptionalJSON(dir, fileStepHPreviousLocalExitRoot, &h); err != nil {
		return nil, err
	}
	if fileExists(filepath.Join(dir, fileStepHPreviousLocalExitRoot)) && h.Height != header.Height {
		return nil, fmt.Errorf("%s has height %d but %s says %d", certFile, header.Height,
			fileStepHPreviousLocalExitRoot, h.Height)
	}
	return header, nil
}

// readCertificateHeader decodes the top-level header fields of a certificate JSON file without loading its
// bridge exits: they come first in the file, so reading stops as soon as all of them are found (a mainnet
// certificate is hundreds of MB).
// It trusts the writer's field order (the tool always writes the header first): any field before the header
// is decoded into a json.RawMessage, i.e. buffered whole.
func readCertificateHeader(path string) (*certificateHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	dec := json.NewDecoder(bufio.NewReader(f))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("%s: not a JSON object", path)
	}
	var header certificateHeader
	targets := map[string]any{
		"network_id": &header.NetworkID, "height": &header.Height,
		"prev_local_exit_root": &header.PrevLocalExitRoot, "new_local_exit_root": &header.NewLocalExitRoot,
	}
	for len(targets) > 0 && dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		key, _ := tok.(string)
		target, ok := targets[key]
		if !ok {
			target = &json.RawMessage{}
		}
		if err := dec.Decode(target); err != nil {
			return nil, fmt.Errorf("read %s field %q: %w", path, key, err)
		}
		delete(targets, key)
	}
	if len(targets) > 0 {
		return nil, fmt.Errorf("%s: certificate header incomplete (missing %d fields)", path, len(targets))
	}
	return &header, nil
}

// uploadSkip leaves out of the archive the claimer's L1 Info Tree databases and, when it lives inside the
// output dir, the cache of downloaded runs.
func uploadSkip(cfg *Config) func(rel string, isDir bool) bool {
	cacheRel := ""
	if rel, err := filepath.Rel(cfg.Options.OutputDir, ArchiveCacheDir(cfg.Options)); err == nil &&
		rel != "." && !strings.HasPrefix(rel, "..") {
		cacheRel = filepath.ToSlash(rel)
	}
	return func(rel string, isDir bool) bool {
		if isDir {
			return cacheRel != "" && rel == cacheRel
		}
		return rel == FileClaimerL1InfoTreeDB || rel == FileClaimerMultidownloadDB
	}
}

// checkpointSQLiteFiles moves the WAL of every SQLite database of the run into its main file: the side
// files are not archived, so a database with pending WAL frames would be archived incomplete. It fails if a
// WAL cannot be fully checkpointed (another process still writing it).
func checkpointSQLiteFiles(ctx context.Context, dir string, files []string) error {
	for _, rel := range files {
		if !strings.HasSuffix(rel, ".sqlite") {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if info, err := os.Stat(p + "-wal"); err != nil || info.Size() == 0 {
			continue
		}
		if err := checkpointSQLite(ctx, p); err != nil {
			return fmt.Errorf("checkpoint %s before archiving it (is a process still using it?): %w", p, err)
		}
	}
	return nil
}

func checkpointSQLite(ctx context.Context, path string) error {
	database, err := db.NewSQLiteDB(path)
	if err != nil {
		return err
	}
	defer database.Close()
	var busy, logFrames, checkpointed int
	row := database.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	if err := row.Scan(&busy, &logFrames, &checkpointed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("wal_checkpoint returned no row")
		}
		return err
	}
	if busy != 0 {
		return fmt.Errorf("database is busy (%d of %d WAL frames checkpointed)", checkpointed, logFrames)
	}
	return nil
}

// prepareUploadTmpDir creates base if needed, removes the entries in it older than staleUploadTmpAge (left
// by an upload that was killed before cleaning up: compressed copies of the largest files, GBs on mainnet,
// that no later run would ever look at) and returns a fresh per-upload subdirectory plus the function that
// removes it.
func prepareUploadTmpDir(base string) (string, func(), error) {
	if err := os.MkdirAll(base, dirPermissions); err != nil {
		return "", nil, fmt.Errorf("create %s: %w", base, err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return "", nil, fmt.Errorf("read %s: %w", base, err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < staleUploadTmpAge {
			continue
		}
		p := filepath.Join(base, e.Name())
		log.Warnf("archive: removing stale upload leftover %s", p)
		if err := os.RemoveAll(p); err != nil {
			log.Warnf("archive: remove %s: %v", p, err)
		}
	}
	dir, err := os.MkdirTemp(base, "upload-*")
	if err != nil {
		return "", nil, fmt.Errorf("create upload temp dir in %s: %w", base, err)
	}
	return dir, func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Warnf("archive: remove %s: %v", dir, err)
		}
	}, nil
}
