# exit_certificate tool — spec for AI assistants

## Purpose

Standalone CLI tool that generates an agglayer `Certificate` for an L2 chain exiting the Agglayer
ecosystem. It scans L2 state from genesis to a target block, computes all balances, and produces
a certificate containing `BridgeExit` entries that transfer every balance (ETH + wrapped tokens)
to the destination network.

## Package layout

```text
tools/exit_certificate/
├── cmd/main.go          — CLI entry point (urfave/cli/v2)
├── run.go               — pipeline orchestration (Run, runAll, runSingleStep)
├── config.go            — Config, Options, LoadConfig, LBT file parsing
├── types.go             — all domain types (StepXResult, LBTEntry, EOABalance, …)
├── rpc.go               — raw JSON-RPC helpers (singleRPC, concurrentBatchRPC, …)
├── worker.go            — generic worker pool (runWorkerPool)
├── hex.go               — hex/uint64 conversion utilities
├── step_0.go            — LBT generation
├── step_a.go            — address collection via debug_accountRange state dump + Transfer logs
├── step_b.go            — EOA classification + balance fetching
├── step_c.go            — SC-locked value computation
├── step_d.go            — build agglayer Certificate
├── step_e.go            — unclaimed L1→L2 deposits
├── step_f.go            — agglayer token balance verification
├── step_g1.go           — resolve shadow-fork block (real-L2 bridgesync pre-sync)
├── step_g2.go           — NewLocalExitRoot computation (Step G2)
├── step_h.go            — fetch PreviousLocalExitRoot from agglayer
├── step_i.go            — assemble final certificate (LER, prev LER, L1InfoTreeLeafCount)
├── step_check.go        — prerequisite checks (Anvil, L1 RPC, network type, threshold, gas token)
├── delta.go             — delta mode (options.deltaMode): previous-run loading, delta CHECK/F/G2/H, full certificate + manifest
├── recoveries.go        — --step recoveries (delta): load the case (recovery-verify.json), apply it to the balance state, delta exits
├── recoveries_v1.go     — recovery-verify.json parsing (kit verify.sh: version-1 outputs[] + origin_SC_funds + case_hash)
├── recoveries_guards.go — anti-drain guards: per-contract budget at the L2 snapshot, deposit_count anti-replay
├── archive.go           — --step upload (archive the output dir in GCS) and gs:// previousRun download
├── archive_dryrun.go    — --dry-run --step upload: plan the upload, write nothing (archive nor output dir)
├── archive_parameters.go — the run's parameters as archived by --step upload: effective config, redacted (allow-list), as TOML
├── metafiles.go         — options.archiveMetaFiles: --step upload copies extra files into <outputDir>/metafiles/
├── runarchive/          — write-once object-store archive of a run dir (ObjectStore, GCS impl, manifest, Upload/Download)
├── step_sign.go         — ECDSA certificate signing
├── step_submit.go       — send certificate to agglayer via gRPC
├── step_wait.go         — poll agglayer until certificate is settled or in error
└── parameters.json.example
```

## Pipeline

Full pipeline order (`runAll`): **CHECK → 0 → A → B → C → D → E → F → G → H → I → SIGN**

Post-submission steps (explicit only, not part of `runAll`): **SUBMIT → WAIT → UPLOAD**

`--step` takes a step, a list (`h,i,sign`) or a range (`parseStepList`/`expandStepRange` over
`orderedSteps`, which ends `sign, submit, wait, upload`; `pending_claims` is not in it). An open range `X-`
that starts at or before `sign` ends at `lastAutoStep` (`sign`), so `f-` never submits by surprise; one
that starts at a post-submission step runs to the end: `submit-` = submit, wait, upload. Explicit ends can
name them (`0-wait`, `sign-upload`, `submit-upload`).

`runStepList` (shared with delta mode) runs the parsed list and stops at the first failure. When the failed
step is `upload` (everything before it already happened: the certificate is submitted and settled), it logs
the remaining steps and the command line to resume from it: `resumeStepArg` cuts the original `--step` value
at the failed step, keeping what follows (`submit-` → `upload-`, `submit,wait,upload` → `upload`,
`submit-upload,x` → `upload,x`), and `withStepArg` puts it in `os.Args`.

Each step reads its inputs from disk (output dir) and writes its outputs to disk. The
`runAll` path passes data in memory directly; `runSingleStep` always loads from disk.

### Delta mode (`options.deltaMode`)

`Run` dispatches to `runDeltaSteps` (delta.go) instead of `runAll` when `options.deltaMode=true`. It builds a certificate with **only the new exits** of `options.deltaExitsFile`, chained on the settled previous run (`options.previousRun`, loaded by `loadPreviousRun`: `exit-certificate-full.json` if present, else `exit-certificate-signed.json`; plus `step-wait-result.json` — must be `Settled` — and `step-g-l2bridgesyncerlite.sqlite`). Pipeline: **CHECK → F → G2 → H → I → SIGN** (`runDelta`); SUBMIT/WAIT/UPLOAD are explicit as always. Single steps available: `recoveries`, `sign`, `submit`, `wait`, `upload`; the last four also as lists and ranges (`submit-`, `sign-upload`; `deltaStepList` validates them). Steps 0/A/B/C/D/E are skipped. The delta output dir must differ from `previousRun`.

- **Delta exits file** (`DeltaExitsFile`, `LoadDeltaExits`): `{"bridge_exits": [...]}` with the certificate's `BridgeExit` JSON. token_info required, `dest_network` ≠ L2 network; Transfer: amount > 0; Message (bridgeMessage, e.g. from `--step recoveries`; `validateDeltaMessageExit`): amount ≥ 0 (the ETH it carries), non-empty metadata used as-is and never generated (`deltaRawMetadata`), `token_info` = the sender (`origin_network` = L2 network, non-zero address). Step F: `groupBridgeExitsByToken` leaves value-less messages out and charges a message's amount to L1 ETH (`amountTokenKey`, mirrors the agglayer's `amount_token_info`). `metadata` is the **raw** leaf metadata (plain hex, no `0x`, even length — `validateDeltaRawMetadata` checks the raw text because `BridgeExit.UnmarshalJSON` turns a malformed value into empty bytes silently); when empty it is generated from the L2 bridge (`generateMetadata`, via `deltaRawMetadata`).
- **CHECK (delta)** — `runStepCheck(…, prev)`: Anvil not required; check 9 (AET-11) becomes `checkDeltaUnsettledExits` → `verifyChainsOnPreviousRun`: the agglayer `settled_ler` must equal the previous certificate's `new_local_exit_root` and the next height must be previous + 1 (mismatch wraps `errUnsettledBridgeExits`; pending certificates fail via `fetchSettledNetworkState`). `ignoreLERMismatch` is rejected by `LoadConfig` with `deltaMode` (`validateDeltaOptions`): the delta chains on `previousRun` by construction, so Step H (`runStepHDelta`) never downgrades the check either.
- **F (delta)** — `RunStepFDelta` / `compareDeltaBalances`: per token `sum(new exits) ≤ admin_getTokenBalance` (no LBT equality). An excess **always fails**: no capping in delta mode (`ignoreBalanceMismatch`/`capMode` do not apply — the exits are what `--step recoveries` recorded in its ledger/state, trimming them would desynchronise both). **Skipping the check** needs both `useAgglayerAdminToStepFCheck=false` and `--permissive` (`FlagPermissive` → `options.Permissive`, runtime only, `json:"-"`; `deltaStepFCheckSkipped`): `skipDeltaStepF` makes no `admin_getTokenBalance` call (`agglayerAdminURL` not needed), logs a `WARNING: AGGLAYER BALANCE CHECK SKIPPED` banner (info level: a warning carries a stack trace) and returns the per-token exit sums with `AgglayerBalanceCheckSkipped=true` on the `StepFResult` and on every `TokenBalanceCheck` (`AgglayerAmount` empty, `Match` false; `step-f-token-balances.json` / `step-f-agglayer-lbt.json` not written, and `runDeltaStepF` deletes the ones of an earlier attempt — `removeStaleStepFAgglayerFiles`). With the option `false` and no `--permissive` it is `errDeltaStepFCheckRequired`, raised by `checkDeltaStepFAllowed`: in `Run` (`checkDeltaRunAllowed`, before `ensureOutputDir`, so the output dir is not created; whole pipeline only), in `runDeltaSteps` (before `resolvePreviousRun`), in `runDelta` (first thing, before its `MkdirAll`) and in `RunStepFDelta`. `--permissive` with the check enabled changes nothing (`Run` logs that it has no effect), and it does not touch the non-delta pipeline.
- **G2 (delta)** — `RunStepG2Delta`: copies the previous lite DB to `step-g-l2bridgesyncerlite.sqlite`, checks its root equals the previous `new_local_exit_root`, then `BridgeSyncerLite.AppendBridges` appends the leaves built by `liteLeavesFromExits` (the same encoding path as `buildLiteTreeFromCertificate`) with deposit counts continuing from `NextDepositCount` and a synthetic block `NextBlockNum` (the tree's last root is block ordered, so new leaves must sort after the old ones). `rejectDuplicateLeaves` refuses two **new** leaves with the same hash (no reason to exist; ambiguous for the recoveries ledger). A new leaf whose hash equals a leaf of the copied DB (previous exits and older L2 bridges, via `GetBridges`) is accepted and only logged (`warnLeavesAlreadyInTree`): it gets its own deposit count, and the claimer must match exits to leaves by position, not by hash. No shadow-fork. It still needs the L2 RPC (`fetchL2GasTokenInfo`, and `generateMetadata` for exits without `metadata`).
- **H (delta)** — `RunStepHDelta`: `PreviousLocalExitRoot` = previous `new_local_exit_root`, `Height` = previous + 1, cross-checked with the agglayer.
- **Outputs:** `exit-certificate-signed.json` (delta exits only — what is submitted), `exit-certificate-full.json` (`buildFullCertificate`: all exits, previous first, latest root — input of the next delta and of the claimer), `delta-manifest.json` (`DeltaManifest`; `agglayerBalanceCheckSkipped: true`, omitempty, when Step F skipped the agglayer check), the lite DB with all leaves and `step-wait-result.json` after WAIT.

### Archive (`--step upload`, gs:// `previousRun`) — `archive.go`, `runarchive/`

Runs are archived in a write-once GCS bucket (`polygonlabs-zkevm-prod-let-archive` mainnet, `polygonlabs-zkevm-bali-let-archive` Bali), one prefix per run: `<options.archiveURI>/<networkID>/<height %010d>` (`runarchive.Location.Run`), from the certificate the run settled — one height is one run (write-once). Every file is stored zstd-compressed as `<path>.zst`; only the manifest (JSON) and the run's parameters (`exit-certificate-parameters.toml`, redacted TOML) are stored as they are.

- **`runarchive` package** (shared with the claimer): `ObjectStore` (`Attrs`/`NewReader`/`Create`/`CanCreateObjects`, `Create` never overwrites → `ErrObjectExists`; `CanCreateObjects` only asks for the permission, used by `PlanUpload`), `GCSStore` (ADC; `If(DoesNotExist)` precondition, CRC32C sent and checked, custom metadata, no `Content-Encoding` so GCS never transcodes; honours `STORAGE_EMULATOR_HOST`), `Manifest` (`archive-manifest.json`, `compression: zstd`: per file the original path/size/SHA-256 and the object name/size/CRC32C + free-form `Info`, uploaded **last** — a prefix without it is incomplete → `ErrIncompleteRun`), `CollectFiles` (always drops `-wal`/`-shm`/`-journal`, `.partial` and the manifest; symlinks are an error), `Upload` (compresses each file to a temp file in `tmpDir` — the CRC32C must be known before the upload — and stores the original SHA-256 as object metadata `source-sha256`; `compressToTemp` tees the source into a SHA-256 + byte count and `uploadFile` fails before `Create` with `ErrFileChanged` if they differ from the manifest entry (file changed after `hashFile`); an object already there with the same `source-sha256` is reused → resumable even if recompressing gives other bytes; another → `ErrObjectConflict`; existing manifest: same original files → no-op `AlreadyComplete`, else `ErrRunExists`; if the manifest `Create` hits `ErrObjectExists` but it cannot be read back, an error — never a nil result), `Download` (+`Select`; decompresses on the fly, verifies object size/CRC32C and file size/SHA-256 → `ErrChecksumMismatch`; the decompressed stream is read through `io.LimitReader(dec, entry.Size+1)` (and the trailing compressed bytes through `ObjectSize+1`), so a bad object never writes more than the manifest size; writes to `.partial` then renames; before reusing or replacing a file removes its stale `-wal`/`-shm`/`-journal` (`removeStaleSideFiles`), unless another process has the DB open (fcntl `F_GETLK` on the `-shm` DMS byte and the main file's lock bytes, `sqlitelock_unix.go`; no detection on non-unix) → `ErrFileInUse`; the target dir must hold only this run: a different local manifest copy or a file not in the manifest → `ErrCacheDirMismatch`), `CacheDir(base, loc)` = `<base>/<bucket>/<prefix>`. The `ObjectStore` mock is generated by mockery (`runarchive/mocks`); `runarchive/archivetest.NewStore` backs it with a map for tests.
- **`--step upload`** (`runUpload`, last step of `orderedSteps` — `--step submit-` runs submit, wait, upload — also allowed in delta mode): needs `options.archiveURI` (the base), a `Settled` `step-wait-result.json` and the certificate (`exit-certificate-signed.json`, or `exit-certificate-full.json` in delta mode). The run prefix comes from the certificate header (`readCertificateHeader`: streams only `network_id`/`height`/`prev_local_exit_root`/`new_local_exit_root`, which come first; `runCertificateHeader` checks `l2NetworkId` and the Step H height). `checkUploadSettled` ties the run to Step WAIT's result, offline (no agglayer): `CertificateID()` of `exit-certificate-signed.json` (the submitted certificate, both modes; read whole once) must equal `step-wait-result.json`'s `certificateHash` (and `step-submit-result.json`'s when present), and in delta mode `exit-certificate-full.json`'s header must have the signed certificate's network, height and `new_local_exit_root`. WAIT is the step that checks the settlement (agglayer `Settled` + the L1 `VerifyBatchesTrustedAggregator` event); UPLOAD only checks it archives that certificate, so one rebuilt after the settlement (h/i/sign re-run) never takes the write-once prefix. Compressed files are staged in a per-upload subdirectory of `<ArchiveCacheDir>/.upload-tmp` (removed on return; entries older than 24 h, left by a killed upload, are removed at start — `prepareUploadTmpDir`). Skips the claimer's `FileClaimerL1InfoTreeDB`/`FileClaimerMultidownloadDB` and `archiveCacheDir` when inside `outputDir` (`uploadSkip`); checkpoints (`PRAGMA wal_checkpoint(TRUNCATE)`) every `.sqlite` with a non-empty WAL first (`checkpointSQLiteFiles`, fails if busy). Manifest `Info`: tool/toolVersion/mode/l2NetworkId/certificateHash/height/prevLocalExitRoot/newLocalExitRoot/createdAt (+ `previousRunArchive` from `delta-manifest.json`, + `permissive: "true"` with `--permissive`). Writes a local copy `archive-manifest.json` in `outputDir` (excluded from collection, so a re-run is a no-op); `pending_claims` warns when it exists.
- **Meta files** (`options.archiveMetaFiles`, `metafiles.go`): only `runUpload` uses them: right before `CollectFiles` it calls `copyMetaFiles`, which copies each listed file **as is** to `<outputDir>/metafiles/<basename>` (written to `.partial`, then renamed) and removes the entries of `metafiles/` no longer listed; `Upload` then compresses them once like any other file (object `metafiles/<basename>.zst`; an already compressed input is compressed again, no special case). Not copied (warning) when `outputDir` already has `archive-manifest.json` (write-once archive, the re-run stays a no-op). `validateArchiveMetaFiles` (`LoadConfig`) rejects empty entries and duplicate basenames; missing files / non-regular files fail at copy time. Neither the delta nor the claimer downloads `metafiles/`.
- **Dry run** (`--dry-run`, `FlagDryRun` → `options.DryRun`, runtime only, `json:"-"`; `archive_dryrun.go`, `runarchive/plan.go`): no remote write, reads still happen; `Run` logs a `DRY RUN: no remote writes` banner. `runUpload` runs every pre-upload check and then `dryRunUpload` instead of writing: `dryRunUploadFiles` lists what `copyMetaFiles` + `CollectFiles` would give without copying, in that order: `planMetaFiles` (`metafiles.go`, mirrors `copyMetaFiles`/`copyMetaFile` step by step and returns their errors for what can be seen without writing: `metafiles` not a directory, source missing / not regular, destination or its `.partial` a directory — keep both in step) and then `CollectFiles` with the `metafiles` directory skipped and replaced by one `metafiles/<basename>` per `options.archiveMetaFiles`, each mapped to its source path (untouched when the dir already has `archive-manifest.json` or no meta file is configured). `checkpointedCopies` then handles every `.sqlite` with a non-empty WAL: main file + WAL copied to a new dir under `os.TempDir()`, `checkpointSQLite` on the copy, the copy added to `sources` (so the hash is the one the real upload archives after its checkpoint); if that fails, or the temp dir is inside the output dir, `ErrDryRunInconclusive`, and `runarchive.PlanUpload(ctx, store, loc, dir, files, sources, dataVersion, info)` hashes them (`buildManifest`, shared with `Upload`), runs `checkExistingRun` (`AlreadyComplete`, or `ErrRunExists`), `matchExisting` on **every** file (`UploadPlan.ToUpload`/`Reused`/`Conflicts`; returns the first `ErrObjectConflict`, also when a later `Attrs` fails) and then `ObjectStore.CanCreateObjects` (GCS: `testIamPermissions` for `storage.objects.create`): `false` → `ErrNoCreatePermission`, an error (the store cannot tell) → only a warning (`UploadPlan.CreatePermissionErr`). It never calls `Create`. `logUploadPlan` logs target, info and files (the would-be manifest at debug level; no manifest file is written); `missingRunFiles` warns when `step-pending-l2-bridges.json` or a file of `previousRunRequiredFiles` (what `selectPreviousRunFiles` requires) is not in the run. The output dir stays byte-for-byte unchanged but for `exit-certificate-parameters.toml` (the redacted parameters, written to be inspected; not a run file): no `archive-manifest.json`, no `metafiles/` copy, no `checkpointSQLiteFiles` on the run (see `checkpointedCopies`), no `prepareUploadTmpDir`, no compression, and no `MkdirAll` of a missing output dir (`ensureOutputDir`/`dryRunWritesNoOutput` in `Run`, and `runSingleStep`, skip it for a dry run of upload/submit). `runStepSubmit` does its checks (pending certificate, latest L1 block) and returns `ErrDryRun` (`dry-run: certificate <CertificateID> not sent to the agglayer`) instead of `SendCertificate`, so `runStepList` stops there (`submit,wait` never waits) and no `step-submit-result.json` is written. These are the only two remote writes of the tool; any new one must honour `options.DryRun`.
- **Parameters** (`archive_parameters.go`, `runarchive/parameters.go`; manifest version 2): `runUpload` builds `archiveParameters(cfg)` right after the pre-upload checks (before any write, also for a dry run) validates it (`Parameters.Validate`: size limit, source — so nothing is written for parameters the archive would refuse), writes it to `<outputDir>/exit-certificate-parameters.toml` (`writeLocalParameters`: `os.CreateTemp` in the output dir + rename, so no symlink is followed nor truncated; rewritten on every run; **the one file a dry run writes**) (the copy is always the parameters of this attempt: the archived object after a successful upload, the refused ones after a failure) and passes it to `runarchive.Upload`/`PlanUpload` as their last, required argument (`nil` → `ErrParametersRequired`: a run is never archived without its parameters, and `parseManifest` refuses a version 2 manifest without the entry). The local copy is not a run file: `runarchive.IsTransientFile`/`CollectFiles` leave `ParametersFile` out (top level only) and `validateRelPath` refuses it as a file path, so it is never uploaded as `.zst` and a re-upload stays a no-op with it present. `redactedParametersTOML` walks `Config` by reflection (`parametersRedactor.table`/`value`; key = json tag, or the field name for the untagged agglayer client structs) and writes each field by its rule in `archivedParameterRules` (dotted path → `ruleClear`, `ruleURL` = `scheme://host[:port]/<redacted>` when the URL has userinfo, path, query or fragment, unchanged when it has none, `ruleGRPCTarget` = `host:port` (both through `cleanAuthority`, which **fails closed**: userinfo is everything before the last `@`; a `/`, `?` or `#` before that `@`, or an authority that is not a host name / bracketed IPv6 with an optional port 1–65535, redacts the whole value — never cut at the path before stripping userinfo), `ruleLocalPath` = relative to the config dir when inside it, else the base name (both made absolute first, `absPath`, so the bytes do not depend on whether `--config` was typed relative or absolute), `rulePreviousRun` = `PreviousRunArchive` or a `gs://` URI in clear, else a local path, `ruleTable` = descend into a struct or into each struct of a list, whose fields each have their own rule: the agglayer client's `ConfigurationCache`, `APIRateLimits[]`, `GRPC.Retry.Excluded[]` are listed field by field, and `ruleClear` never copies a struct). `options.agglayerClient` is left out when `GRPC == nil` (no client: the table alone would make `LoadConfig` install the default one). **A field without a rule is `ruleRedact`** (`parametersRedactor.redacted`, deny-by-default for text: a string becomes `<redacted>`, empty stays empty, also inside lists and nested structs, which are walked; a value that is not text — bool, number, `common.Address`, `Duration`, `BlockNumberFinality` — is archived as it is; what cannot be written, a map or a uint64 above int64, is `errParameterNotWritable`, naming the path: `redactedParametersTOML` fails, so nothing is written nor uploaded), and so is a rule that does not fit the field's type. `signerConfig` is handled apart (`redactedSignerConfig`: `Method` in clear, every other key `<redacted>`); `allowDeltaExitsWithoutLedger` is dropped outside the delta mode (LoadConfig refuses it there). `TestArchivedParameterRulesCoverConfig` fails when a field of `Config`/`Options`, or of any struct archived as a `ruleTable` below them (recursively, lists included), has no explicit rule (or, for `json:"-"`, is not in `runtimeOnlyParameters`) and when a rule names no field: **a new config field needs a rule**. The output only depends on the effective config (same bytes for a TOML and a JSON input) and `LoadConfig` reads it back (`TestArchivedParametersParseBack`). Source: `SourceFormat` from the extension of `cfg.ConfigPath` (`parametersSourceFormat`, same rule as `readRawConfig`), `SourceSHA256` = `cfg.ConfigSHA256`; a config not loaded by `LoadConfig` is `errParametersSourceUnknown`. `--permissive` goes to the manifest info (`manifestInfoPermissive`). In `runarchive`: `Parameters{Data, SourceFormat, SourceSHA256}` (tests that do not care use `archivetest.Parameters()`) → object `ParametersFile` created uncompressed after the files and before the manifest, with metadata `source-format`/`source-sha256` (GCS content type `text/plain`), described by `Manifest.Parameters` (`ParametersEntry{Path, Size, SHA256, CRC32C, SourceFormat, SourceSHA256}`, validated by `parseManifest`, only allowed from version 2). An object already there (partial upload) is never overwritten: it is read back and reused when it holds the same content (`ParametersReused`, `ParametersEntry.sameContent` = size + SHA-256; the manifest then records the source stored in its metadata), and other content is **`ErrParametersConflict`** (both SHA-256 in the error; the prefix can only be completed with the parameters of the first attempt); one without valid source metadata is `ErrObjectConflict`. `checkExistingRun(…, want)` on a complete run: other files → `ErrRunExists`; same files and no parameters (version 1) → **`ErrRunWithoutParameters`**; same files and other parameters → **`ErrParametersConflict`**; same files and same parameters → `AlreadyComplete` (the only no-op). `PlanUpload` returns the same errors, so the dry run reports what the real upload would refuse. `UploadResult.Parameters`/`UploadPlan.Parameters` report the `ParametersAction` (`ParametersNone` only when `AlreadyComplete`). `ReadParameters(ctx, store, loc, manifest)` returns the verified bytes (size, SHA-256, CRC32C; `ErrNoParameters`, `ErrChecksumMismatch`); `Download` never fetches the object. The dry run logs the whole redacted TOML (`dryRunParametersReport`), leaves it in the output dir and plans the object.
- **Versions**: `Manifest.Version` (`ManifestVersion` = 2, the manifest format; readers accept `MinManifestVersion` = 1 to `ManifestVersion`, a v1 manifest has no `Parameters`) and `Manifest.DataVersion` (format of the run files as readers see them; a manifest without it parses as `DataVersionLegacy` = 1). `runUpload` writes `ArchiveDataVersion` (archive.go) through `runarchive.Upload(..., dataVersion, info, tmpDir)`; bump it — and each reader's `runarchive.VersionRange` (`supportedArchiveDataVersions` here, `SupportedDataVersions` in the claimer) — when a change to the certificate JSON, lite DB schema, wait result, pending bridges or `recoveries/` state would break an older reader. `parseManifest` returns `ErrUnsupportedVersion` for a manifest version outside that range (checked before the strict decode, so unknown fields of a newer format do not turn into a parse error); `CheckDataVersion(m, range)` returns it for the data version. Readers check it inside their `Select` callback, which `Download` runs **before** creating the cache dir, so a rejected run leaves nothing on disk. `ReadManifest` reads only the manifest (one request; `ErrIncompleteRun` when missing) and `Location.RunParts` is the inverse of `Location.Run` (a run prefix ends with `/<networkID>/<10 digits>`; anything else is a base).
- **Archive base as `previousRun`** (`latestSettledRun`): when the URI is not a run prefix (`RunParts`), `resolvePreviousRun` asks the agglayer (`agglayerClientOpener`, `fetchSettledNetworkState` — same pending-certificate guard as Step H) for the settled height `H` and reads `<base>/<l2NetworkId>/<H>`; no bucket listing. `LastSettledHeight` (exported, no pending-certificate guard) is what the claimer asks when it serves an archive base without a height: a derived claimer config through it, a native one (its own `agglayerClient`) through `SettledHeight(ctx, clientCfg, networkID)`, the same lookup for a client config and a network given on their own (`MergeAgglayerClient`, exported, applies the gRPC defaults first). Errors: no settled certificate, run not archived (`ErrIncompleteRun`, never falls back to an older run), manifest `newLocalExitRoot` ≠ agglayer `settled_ler` (`settledRun.checkManifest`), unsupported version. `options.PreviousRunArchive` is the chosen run, so `delta-manifest.json` records it.
- **gs:// `previousRun`** (`resolvePreviousRun`, called by `runDeltaSteps` for `all` and `recoveries` only): downloads `selectPreviousRunFiles` (full else signed certificate, wait result, lite DB — required; `delta-manifest.json`, `step-0-lbt`/`step-0-l2_target_block`/`step-c`/`step-f-checks`, `recoveries/**` when archived) into `runarchive.CacheDir(ArchiveCacheDir(opts), loc)` and rewrites `options.previousRun` to it; `options.PreviousRunArchive`/`PreviousRunArchiveManifestSHA256` (runtime only) end up in `DeltaManifest`. `ArchiveCacheDir` defaults to `archive-cache` next to `outputDir` (exported: the claimer's `--run-source` uses it). Both functions take an `archiveOpener` (`runarchive.Open` in production) so tests inject the mock.

### Recoveries step (`--step recoveries`, delta mode only)

Standalone step of `runDeltaSteps` (`recoveries.go`, `runRecoveries`): turns **one** case verified by the zkevm-proof-of-ownership-kit into `delta-exits.json` and updates the balance state. **Input** (`loadRecoveryCase`): `options.recoveriesPath` is a file, read whatever its name, or a directory of which only `<dir>/recovery-verify.json` (`fileRecoveryVerify`) is read — no recursion, no other file; no `.tgz`, no `recovery.json`, no legacy format (`locked_contract`/`funds[]`, removed). **Format** (`recoveries_v1.go`, `parseRecoveryFileV1` → `recoveryV1`): the `recovery-verify.json` the kit's `submission/verify.sh` (kit PR #8) writes after re-running the case on the latest archived state — the case's version-1 `recovery.json` (`{"version":1,"outputs":[...],"origin_SC_funds":[...]}`, one output per `BridgeEvent` of `move.sh` with `leaf_type` Transfer/Message, `token_info`, `destination_network`, `destination_address`, `amount`, `metadata` 0x-hex, mirroring the kit's `validate-recovery.sh`) plus `deposit_count` (uint32, required) in each output and `"metadata": {"case_hash": <64 lowercase hex>}` (`RecoveryVerifyMetadata`, required: the ledger key, the hash the signatures cover). `origin_SC_funds`: contracts that paid, each once, tokens once per contract, positive amounts; per token the sum == the outputs' sum, a Transfer counting its token_info, a Message ETH, amount-0 outputs skipped. `recoveryV1.RecoveryHash` (`recoveryContentHash`) = sha256 of the file without `metadata` and without the outputs' `deposit_count`, re-encoded as canonical JSON: the same recovery verified on another state or packaged with another `move.sh` keeps it. Transfer: amount > 0, to network 0, origin in the LBT and not the L2 network; Message: non-empty metadata, sender non-zero on the L2 network, destination network ≠ L2, may carry ETH (charged to ETH, `recoveryETH`). **Anti-drain guards** (`recoveries_guards.go`, only when the case is not already in the ledger — `newRecoveriesEnv` then needs `l2RpcUrl`, the state's `step-0-l2_target_block.json` and the previous run's lite DB, read from a temp copy): `checkSCBudgets` — per (contract, token) of origin_SC_funds, balance at the L2 snapshot block (`eth_getBalance` / `balanceOf` on the LBT's L2 token, `l2BalanceAt`) ≥ already recovered (`recoveries-sc-funds.json`, `RecoveredSCFunds`, carried delta to delta) + this case; `checkRecoveryDepositCounts` — each output's deposit_count == previous tree size + its position (anti-replay: a case verified on an older state carries taken deposit counts); the ledger entry records it (`depositCount`) and `RunStepG2Delta` re-checks with `verifyRecoveryDepositCounts` (ledger next to `deltaExitsFile`, else `<outputDir>/recoveries`; entries not in the previous run's ledger) that the leaf at that deposit count is that exit, that the number of appended leaves equals this delta's ledger entries (an exit added to `delta-exits.json` afterwards is refused), and that `AppendBridges` assigned exactly first..first+n-1. It refuses a `deltaExitsFile` inside `previousRun` (`isUnderDir`, against `prev.Dir` and the local `options.previousRun`: the previous delta's file, whose entries would all be "old") and fails without a ledger unless `options.allowDeltaExitsWithoutLedger` (hand-written delta exits; `check_recoveries_scale.sh` live mode sets it). **Ledger** (`RecoveryLedgerEntry`, one per (case, output)): `caseHash` = metadata.case_hash, `recoveryHash`, `version`, `leafType`, `destinationNetwork`, `metadata`, `depositCount`. Ledgers written by earlier versions (legacy entries: no version/leafType, a `lockedContract`) are read and written back unchanged and their case hashes are still skipped. `buildRecoveryExits`: one exit per output, field by field and in output order (the kit's BridgeEvents, which the deposit counts follow) — never merged nor reordered. Legitimacy of the case is a manual prerequisite; the step only checks the funds can be taken from our state. `applyRecoveries` (takes a slice, applied in order; `runRecoveries` passes the one case) is all-or-nothing: skips a case already in the ledger (same case hash), refuses the same recovery under another case hash (`RecoveryHash`), requires per token `sum ≤ pendingSCLockedBalance` (and ≤ Step F's `skippedSCLockedAmount`), and refuses two outputs that would be the same leaf (`rejectDuplicateRecoveryExits`; an empty Transfer metadata matches any, as the delta mode derives it) — the delta mode's `rejectDuplicateLeaves` would refuse them after the ledger recorded them. Everything that can fail runs before the state changes. It then moves the amount from pending to `recoveredSCLockedBalance` (Step C) and from `skippedSCLockedAmount` to `certificateAmount`/`lbtAmount` (Step F). State in: `<previousRun>/recoveries/` (else the files of a first, non-delta run; a delta without it is refused — `recoveriesStateDir`). State out: `<outputDir>/recoveries/` (subdirectory because the delta pipeline writes `step-f-checks.json` in `outputDir`): updated `step-c`/`step-f-checks`, `step-0-lbt` and `step-0-l2_target_block` copies, `recoveries-sc-funds.json`, `recoveries-applied.json` ledger, `delta-exits.json`, `recoveries-report.md`. Never modifies `previousRun`. A case already in the ledger writes nothing. `runRecoveries` refuses to run into an `outputDir` that already has `recoveries/<ledger|delta-exits>` (the state is read from `previousRun`, so a re-run would overwrite it).

### Step CHECK — Verify prerequisites

Runs automatically as the first step of the full pipeline, and can also be triggered individually with `--step check`.

All checks run regardless of individual failures. A combined error lists every failed check.

1. **Anvil installed** — `anvil` must be in `$PATH` only when `options.verifyNewLocalExitRootUsingShadowFork=true` (the mode where Step G2 uses it); a missing binary then fails with a clear error pointing to [getfoundry.sh](https://getfoundry.sh). With the option set to `false` its absence is only logged (not counted as a failure); `anvilInstalled` in the result records the real status either way.
2. **L1 RPC reachable** — dials `l1RpcUrl` and calls `eth_blockNumber`. Fails if not set or unreachable.
3. **`l1BridgeAddress` is the L1 bridge** — calls `networkID()` on `l1BridgeAddress` over the L1 RPC and requires 0 (the L1/mainnet network). Catches a typo, a non-bridge contract, or the `l2BridgeAddress` default pointing at an address that is not the L1 bridge — Step E trusts this address to detect unclaimed L1→L2 deposits and `eth_getLogs` silently returns nothing on a wrong one. The outcome is recorded in the result as `l1BridgeAddressStatus` (`ok` / `invalid (networkID()=N)` / `error` / `unchecked`); if check 2 failed it is `unchecked` and counted as a failure.
4. **L2 network ID matches bridge** — calls `NetworkID()` on the L2 bridge contract and verifies it matches `l2NetworkId` in config.
5. **`sovereignRollupAddr` is set** — required; fails if zero address.
6. **Network type is PP** — queries `AGGCHAINTYPE()` on the `aggchainbase` contract at `sovereignRollupAddr` on L1. Fails if FEP. Only runs if checks 2 and 5 passed.
7. **Threshold is 1 + bridge addresses match** — queries `Threshold()` and `GetAggchainSignerInfos()`. Fails if threshold > 1. Also verifies `aggchainbase.bridgeAddress()` (the L1 bridge the consensus contract references) matches `l1BridgeAddress`, and cross-checks `l1BridgeAddress` against the canonical `rollupManager.bridgeAddress()` — the mismatch error carries the correct address to put in the config (recorded in the result as `rollupManagerBridgeAddress`). Only runs if checks 2 and 5 passed.
8. **No custom gas token** — calls `gasTokenAddress()`/`gasTokenNetwork()` on the L2 bridge. Fails if a non-zero gas token is set (not supported).
9. **No unsettled L2 bridge exits (AET-11)** — requires `agglayerClient.grpc.url` (the same requirement Step H enforces later, so this only moves the failure earlier). `checkUnsettledBridgeExits` applies the same pending-certificate guard and settled-LER derivation as Step H (shared helper `fetchSettledNetworkState` in `step_h.go`), picks the target block via `checkTargetBlock` (the block Step 0 already resolved — `step-0-l2_target_block.json` — when present, otherwise `cfg.TargetBlock` resolved on the spot), reads the L2 bridge's `getRoot()` at that block and compares it against the agglayer's `settled_ler` (`verifyNoUnsettledBridgeExits`, mismatch wraps `errUnsettledBridgeExits`). A mismatch means the target block contains L2→L1 bridge exits no settled certificate covers (permissionless exits made before the sequencer halt) — failing here avoids paying the expensive scan (Steps A/B) and replay (Step G) phases before Step H's late abort. Step 0 re-runs the same verification on its own resolved block (`assertNoUnsettledBridgeExits`, hard abort), so a stale step-0 file or a keyword re-resolution here cannot weaken the guarantee. The outcome is recorded as `unsettledExitsStatus` (plus the compared roots `settledLER` / `l2BridgeLER`). With `options.ignoreLERMismatch=true` the failure is logged as a warning and not counted (the result still records the real outcome). In single-step mode Step CHECK does not run automatically; Step 0's guard and Step H's cross-check remain the safety nets.

- **Output:** `step-check-result.json` (`StepCheckResult`)

### Step 0 — Generate LBT

- **Trigger:** always runs as part of the full pipeline.
- **Does:** first resolves `targetBlock` (finality keyword, optional offset, or concrete number) to a `uint64` via an RPC call when needed; right after the resolution — before the LBT scan — re-runs the AET-11 unsettled-bridge-exits verification on the resolved block (`assertNoUnsettledBridgeExits`, hard abort on mismatch — a warning instead with `options.ignoreLERMismatch=true`; skipped with a warning when `agglayerClient.grpc.url` is unset, which Step CHECK reports as a failure); then scans L2 bridge `NewWrappedToken` events, fetches `totalSupply` per token at the resolved block, computes unlocked native balance.
- **Output:** `step-0-l2_target_block.json` (resolved block number as `uint64`), `step-0-lbt.json` (`[]LBTEntry`)

### Step A — Collect addresses

Discovers every value-holding address at `targetBlock` from two merged sources instead of replaying
transaction history:

1. **State dump** — paginated `debug_accountRange` at `targetBlock` (every ETH holder and contract,
   `O(#accounts)`). The geth vs erigon/cdk-erigon dialect is auto-detected on the first page. Fails
   loudly on truncation (page cap hit with a non-empty cursor) or a 0-account dump.
2. **`Transfer` event logs** — `eth_getLogs` per wrapped token (from the Step 0 LBT) **and per
   extra ERC-20 contract** (`options.extraErc20Contracts`, deduplicated against the wrapped tokens)
   over `[0, targetBlock]`, collecting the indexed `from`/`to` — the only source that surfaces
   token-only EOAs (no nonce/balance/code). Always starts at block 0, not `l2StartBlock`. The
   extras are scanned here (not in Step B3) because B3 only probes `balanceOf` against Step A's
   address set: a passive holder of an extra token would otherwise never be discovered and their
   collateral share would flow to `exitAddress`.

The zero address is **always included**, regardless of what the sources return: tokens transferred
to `0x000…000` stay in `totalSupply` (a plain transfer is not a burn) and it can hold native ETH
(including genesis allocs — the OP-stack genesis gives it 1 wei), so dropping it would leave the
certificate unbalanced against the LBT. It is added unconditionally because the state dump can miss
it (no preimage for the zero key) and the Transfer-log scan only surfaces it when a mint/burn
happened — discovery must not depend on unrelated token activity, or the Step B genesis-preload
detection (and the declared `genesisPrefundETHWei`) would change between runs.

Both sources always run and merge — they cover complementary blind spots (the dump cannot see
token-only EOAs, not in the account trie; the logs cannot see accounts that never touched a wrapped
token: native-ETH holders, contracts). There is no fallback: an unusable dump fails Step A.

- **Output:** `step-a-addresses.json` (`[]common.Address`)

### Step B — EOA balance checking + ERC-20 detection

Three sub-steps: B1, B2, B3. Running `--step b` executes all three.

#### Step B1 — EOA classification and balance fetching

1. `eth_getCode` → classify each address as EOA or contract
2. `eth_getBalance` for all EOAs at `targetBlock`
3. `balanceOf(address)` per wrapped token × per EOA (token list from LBT)

- **Output:** `step-b-eoa-balances.json` (`[]EOABalance`), `step-b-accumulated.json` (`[]AccumulatedBalance`), `step-b-contract-addresses.json` (`[]common.Address`)

#### Step B2 — ERC-20 detection in contracts

Probes each contract address with `totalSupply()` / `balanceOf(address(0))` to confirm the ERC-20 interface. For each detected ERC-20, calls `balanceOf(contractAddr)` on every tracked wrapped token and `eth_getBalance` to find which tracked tokens it holds.

- Holds ≥ 1 tracked token → `DetectedERC20` (relevant)
- Holds none → `DiscardedERC20` (irrelevant)

- **Output:** `step-b2-detected-erc20s.json` (`[]DetectedERC20`), `step-b2-discarded-erc20s.json` (`[]DiscardedERC20`)

#### Step B3 — Extra ERC-20 holder decomposition

Iterates over `options.extraErc20Contracts`. For each address:

- If Step B2 already populated `Holders` for it, copies those holders and marks `AlreadyFromB2=true` — no RPC call.
- Otherwise, calls `fetchTokenBalances` (one RPC batch of `balanceOf` for every EOA from Step A).

Holder coverage relies on Step A having scanned the extra contracts' `Transfer` logs: B3 itself
never discovers addresses, it only probes the Step A set.

Skipped automatically when `options.extraErc20Contracts` is empty.

- **Output:** `step-b3-erc20-holders.json` (`[]ERC20HolderBreakdown`)

### Step C — SC-locked value

- **Formula:** `SC_locked = LBT_totalSupply − accumulated_EOA_balances` per token (clamped to 0 when negative).
- **Native override:** with `options.nativeSCLockedFromContracts=true` (the default), the native
  token's SC-locked value is instead measured directly — `applyNativeContractLocked` (run.go) sums
  `eth_getBalance` of every Step B contract at `targetBlock` (L2 bridge excluded, its balance is the
  un-released reserve) into `StepBResult.NativeContractLocked`, and `computeSCLocked` uses that
  instead of `LBT − EOA`, which underflows on premint chains (clamps to 0 and drops contract-held
  ETH). Wrapped tokens keep the formula; set the option to `false` to use it for the native token
  too. In this mode `--step c` needs the L2 RPC, the Step 0 target block and
  `step-b-contract-addresses.json`.
- **Output:** `step-c-sc-locked-values.json` (`[]SCLockedValue`)

### Step D — Build certificate

Creates the `*agglayertypes.Certificate` with `BridgeExit` entries:

- One per (EOA, token) pair with non-zero balance → destination is the EOA address on `destinationNetwork`.
- One per token with SC-locked value > 0 → destination is `exitAddress` on `destinationNetwork`.
  **Omitted entirely with `options.skipSCLockedValue=true`**: those funds are intentionally left
  behind (Step C still runs and its output records them; Step F discounts them from the
  LBT/agglayer balances). Holder-bridge exits (Step C `HolderBridges`) are unaffected.

- **Output:** `step-d-exit-certificate.json`

### Step E — Unclaimed L1→L2 deposits

- **Requires:** `l1RpcUrl` (skipped otherwise).
- Scans L1 `BridgeEvent` events targeting L2 network, checks each deposit against `isClaimed` on L2 bridge.
- **L1 cutoff:** the scan ends at `options.l1EndBlock` when configured (deposits made on L1 after that block are ignored — AET-03 mitigation; the bridge service cross-check filters them out too), otherwise at the current latest L1 block.
- Splits unclaimed deposits by leaf type: **assets** (`leaf_type=0`) are added to the certificate as `bridge_exits` + `imported_bridge_exits` (with `claim_data: null`); **messages** (`leaf_type=1`) are excluded from the certificate and saved separately.
- **Bridge service cross-check:** when `options.bridgeServiceURL` is set, compares the detected unclaimed asset set against the bridge service's pending-bridges and errors on any discrepancy. Controlled by `options.bridgeServiceType` (`"aggkit"` → `GET /bridge/v1/bridges`; `"zkevm"` → `GET /pending-bridges`).
- **Output:** `step-e-unclaimed-bridges.json` (`[]L1Deposit`), `step-e-unclaimed-messages.json` (`[]L1Deposit`, always written), `step-e-exit-certificate.json`

### Step F — Agglayer balance verification

- **Mode:** `options.useAgglayerAdminToStepFCheck` (default `true`) selects the comparison source:
  - **`true` (agglayer mode):** calls `admin_getTokenBalance` on the agglayer admin RPC and performs a **three-way comparison** per token: `LBT (Step 0) == agglayer == certificate sum`. Requires `agglayerAdminURL` (errors without it). When LBT is unavailable, falls back to two-way (certificate vs agglayer).
  - **`false` (offline mode, `runStepFOfflineLBT`):** **no agglayer query** — performs a two-way **LBT (Step 0) vs certificate sum** comparison per token. No `agglayerAdminURL` needed. When no LBT data is available there is nothing to compare and the step is skipped with a benign all-match result. `AgglayerAmount` is empty in the checks and `step-f-token-balances.json` is not written.
- **Agglayer LBT dump:** whenever `agglayerAdminURL` is set, Step F queries `admin_getTokenBalance` once at the very start and writes the full raw response (the agglayer's local balance tree for `l2NetworkId`) to `step-f-agglayer-lbt.json`, regardless of the comparison mode. In agglayer mode this same response is reused for the comparison (no second RPC). This means offline mode (`useAgglayerAdminToStepFCheck=false`) still issues this single query when `agglayerAdminURL` happens to be configured — the file is written but not used for the offline LBT-vs-certificate comparison.
- Each token is logged with ✅ or ❌. The shared `finalizeStepFResult` applies the `ignoreBalanceMismatch` policy in both modes.
- **On mismatch:** aborts the pipeline with an error by default.
- **`ignoreBalanceMismatch=true`:** suppresses the error and produces `step-f-capped-certificate.json`, where each mismatched token's bridge exits are trimmed so their sum equals the token budget `min(agglayer, lbt)`. Requires a trimming `capMode` (`"amount"` or `"appearance"`); with the default `"none"` Step F fails instead of trimming. The pipeline (and `runSingleG`) automatically uses this capped certificate for subsequent steps.
- `capCertificateExits` is the internal helper that applies the caps. It is a **greedy per-token allocator**: it walks each token's exits, deducting each amount from the budget, capping the boundary exit to the leftover and dropping any exit once the budget is exhausted. `options.capMode` selects the allocation order — `"none"` (default) forbids capping entirely: the helper returns `errCapForbidden` if any exit would have to be trimmed/dropped, failing Step F; `"amount"` serves the smallest-amount exits first, so the largest holders are the first to be capped/dropped once the budget runs out; `"appearance"` serves exits in the order they appear. In both trimming modes the surviving exits are emitted in their original order.
- **Genesis pre-fund capping:** the pre-funded native amount (`genesisPrefundETHWei`) has no agglayer collateral and can never be bridged out. Even when every check matches (thanks to the discount), `finalizeStepFResult` still produces the capped certificate, trimming the native exits to `min(agglayer, lbt)` — no `ignoreBalanceMismatch` required, but a trimming `capMode` is (the default `"none"` fails instead).
- **Skipped SC-locked discount:** with `options.skipSCLockedValue=true` the certificate omits the SC-locked exits (Step D), so Step F discounts each token's `PendingSCLockedBalance` (Step C) from the **LBT and agglayer amounts** via `discountSkippedSCLocked` before comparing — the check remains strict equality and the cap budget (`RemainingBalance`) excludes the left-behind funds. The applied discount is recorded per token as `skippedSCLockedAmount` in `step-f-checks.json` (the persisted LBT/agglayer amounts are the adjusted ones). In single-step mode `--step f` then requires `step-c-sc-locked-values.json` (run Step C first).
- **Output:** `step-f-token-balances.json`, `step-f-checks.json` (`[]TokenBalanceCheck`), `step-f-agglayer-lbt.json` *(only when `agglayerAdminURL` is set)*, `step-f-capped-certificate.json` *(when `ignoreBalanceMismatch=true` and mismatches exist, or when `genesisPrefundETHWei` trims the native exits)*

### Step G — Compute NewLocalExitRoot (shadow-fork)

Two sub-steps: G1, G2. Running `--step g` executes both; `g1`/`g2` run them individually, and `g`
expands to `g1,g2` in ranges (e.g. `f-g` → `f,g1,g2`).

#### Step G1 — Sync the L2 bridge history and resolve the shadow-fork block

**Persists** every L2 bridge from genesis up to `targetBlock` using the **lite bridge syncer**
(`tools/exit_certificate/bridgesyncerlite`), reading `BridgeEvent` logs from the **real L2**
(`l2RpcUrl`) in parallel into the DB at `output/step-g1-l2bridgesyncerlite.sqlite`. It does **not**
build the exit tree here — that is deferred to Step G2, which assembles the whole tree once from the
full set (genesis→fork plus replayed). The shadow-fork block is exactly the resolved `targetBlock`
(the lite syncer fetches that range), so Anvil forks there aligned to the contract's state at that
block. Running the full-history scan against the *fast* real L2 is the point of the G1/G2 split: G2
never re-scans the chain.

The lite syncer aborts if the chain emitted any event that would invalidate a BridgeEvent-only
reconstruction (`SetSovereignTokenAddress`, `MigrateLegacyToken`,
`RemoveLegacySovereignTokenAddress`, `BackwardLET`, `ForwardLET`) — unless
`options.ignoreUnsupportedL2Events=true`, which downgrades the abort to a warning and skips the event
(the resulting LER may then be incorrect). `NewWrappedToken` is ignored (it is neither indexed nor
processed).

- **Output:** `step-g1-shadow-fork-block.json` (`StepG1Result`: `shadowForkBlock`) and the lite DB
  `output/step-g1-l2bridgesyncerlite.sqlite`.

#### Step G2 — Compute NewLocalExitRoot

> **Input priority (single-step mode):** loads the shadow-fork block from `step-g1-shadow-fork-block.json` (run G1 first); uses `step-f-capped-certificate.json` if it exists (logged with ⚠️), otherwise falls back to `step-e-exit-certificate.json`. In `runAll` the in-memory certificate already reflects any capping done by Step F.

Step G2 has two modes, selected by `options.verifyNewLocalExitRootUsingShadowFork` (default `true`,
i.e. the shadow-fork mode below).

##### Off-chain lite exit tree (no Anvil) — `options.verifyNewLocalExitRootUsingShadowFork=false`

`runStepG2LiteOnly` → `buildLiteTreeFromCertificate` (`step_g_events.go`): **copies** the lite DB
Step G1 populated (`output/step-g1-l2bridgesyncerlite.sqlite` → `output/step-g-l2bridgesyncerlite.sqlite`,
so G1's DB stays intact), converts the certificate's `bridge_exits` into lite leaves **in their
given order** — continuing the deposit counts after the genesis→fork bridges — and **builds the
whole exit tree once**. The tree root is the `NewLocalExitRoot`. No reorder, no Anvil.

Each leaf is encoded as the bridge contract would: a native exit (nil/zero token info, or the gas
token) takes the gas token as origin; an ERC-20 exit takes its `TokenInfo` origin. **Metadata is
taken verbatim from each `BridgeExit`** (empty unless a prior step populated it). This is the one
value not verified against the chain in this mode — if an exit needs non-empty metadata (e.g. an
L2-native token bridged out, where the contract encodes name/symbol/decimals), the off-chain LER
would diverge from the real one. Use the shadow-fork mode to verify.

##### Anvil shadow-fork (default — `options.verifyNewLocalExitRootUsingShadowFork=true`)

`runStepG2ShadowFork` drives the **actual** bridge contract on a fork, eliminating any leaf-encoding
divergence risk, and verifies the off-chain reconstruction against it.

1. **Fork L2 at the Step G1 block** — spin up an Anvil instance (`anvil --fork-url <l2RpcUrl>
   --fork-block-number <g1ShadowForkBlock> --block-time <anvilBlockTimeSeconds> --disable-block-gas-limit
   --auto-impersonate --no-rate-limit`). Anvil is a required external dependency for this mode.
   **Interval mining** (`--block-time`) is used instead of auto-mine: with auto-mine each `bridgeAsset`
   would produce its own block, so a mainnet replay (hundreds of thousands of exits) accumulates that
   many blocks and Anvil degrades until receipt polling times out. Anvil instead mines a block every
   interval, batching all pending txs into it; `--disable-block-gas-limit` lets one block hold every
   pending tx. `--auto-impersonate` drops the per-tx `anvil_impersonateAccount` calls (balance is set
   once per sender). `--no-rate-limit` disables Anvil's internal ~330 CUPS throttle to the fork
   backend, which otherwise caps cold-state fetches to a few exits/s regardless of concurrency.

   > **Fork backend is the bottleneck.** Replaying against a *remote* `l2RpcUrl` means every cold
   > storage slot is a network round-trip; throughput is bound by the upstream RPC's latency and rate
   > limits. Transient fork errors are retried (`isTransientForkError`,
   > `--retries`/`--fork-retry-backoff`). For a large replay, fork against a **local archive node**.
2. **Fund the senders** — Anvil runs with `--auto-impersonate`, so any account can send txs; each
   sender's ETH balance is set once with `anvil_setBalance` to `largeETHBalance` (2^255 — **not**
   `MaxUint256`: Anvil credits priority fees to the fork's zero-address beneficiary with a wrapping add,
   and the zero address is itself a replay sender when it holds a native exit, e.g. its genesis 1 wei;
   at `MaxUint256` it wrapped to a few wei and its `bridgeAsset` never mined). For ERC-20 exits, the
   sender's token balance is patched to `MaxUint256` via storage and a single `approve(bridge, MaxUint256)` is sent
   per (sender, token).
3. **Replay bridge exits via a send/collect pipeline** — for each `BridgeExit`, send `bridgeAsset`
   (`forceUpdateGlobalExitRoot=false`, empty `permitData`). `replayBridgeExits` does **not** wait for
   each tx's receipt before sending the next; sender workers (one per sender group,
   `concurrency = options.concurrencyLimit`) fire all of a sender's txs onto a bounded channel
   (`replayInFlightWindow`) while collector workers pull them and fetch receipts in parallel.
   **Exits are grouped by sender (`DestinationAddress`)**: same-sender txs are sent sequentially so
   Anvil assigns nonces in order (approve before bridge). As each receipt is collected its
   `BridgeEvent` is parsed into a `bridgesyncerlite.BridgeLeaf` — the on-chain `depositCount`, leaf
   content, metadata and block position — and stored at the exit's original index
   (`replayBridgeExits` returns `[]BridgeLeaf`).
4. **Read `getRoot()`** on the forked contract after every exit is replayed — an on-chain
   verification anchor. It is **not** the certificate's `NewLocalExitRoot`: the parallel replay
   executes the txs (and therefore assigns deposit counts) in a non-deterministic order, so
   `getRoot()`'s leaf order is a replay artifact that must not leak into the certificate.
5. **Verify the leaf encoding against `getRoot()`** — `depositOrderedExits` (`step_g_order.go`)
   produces a **copy** of the exits (and their generated metadata) sorted by the captured
   `DepositCount`; a lite tree built from that copy (on top of the genesis→fork bridges) **must**
   reproduce the contract's `getRoot()`. The genesis→fork tree alone is also checked against the
   contract's LER at the fork block (`initialLER`). A mismatch of either anchor aborts Step G2
   (hard error even with `options.ignoreUnsupportedL2Events=true` — that option only affects the
   Step G1 lite syncer). The replay's per-exit on-chain metadata is also cross-checked against the
   generated metadata (`compareMetadata`), exit by exit.
6. **Compute `NewLocalExitRoot` in certificate order** — the certificate's exits keep their
   incoming order (deterministic since Steps D/E/F are), and the lite tree built from them in that
   order — the order agglayer rebuilds the LER from — is the `NewLocalExitRoot`. Same on-chain
   state → same certificate, run after run; both G2 modes converge to the same result.

   The replay is **fail-fast on hard errors**: the first `approve`/`bridgeAsset` send failure or
   on-chain revert cancels the shared context, aborts with the real error (not `context.Canceled`),
   kills Anvil via `defer cleanup()`, and persists the offending exit to `step-g-failed-exit.json`
   (`FailedBridgeExit`).

   A **receipt timeout** (`receiptPollTimeout`, 300s — the block did not mine in time, typically a
   slow remote fork backend) is **not** fatal: the exit is deferred and retried after the
   send/collect phase drains (`retryDeferredExit`). The retry first **re-funds the sender** (so a tx
   stuck in the pool for lack of funds can mine) and then loops **unbounded** until the exit
   mines: each iteration **re-polls the current tx** (Anvil has usually mined its block by then) and,
   only if the receipt is still absent — i.e. the tx never landed — **re-sends** the `bridgeAsset`
   and polls the new hash next. Re-polling before each re-send is what keeps the tree correct: a tx
   that did mine is never sent twice (which would double-count the exit's leaf). The retry exits only
   on success, a **revert**, or **context cancellation** — those (and a re-send send failure) are
   terminal and abort as above. A slow fork backend is never abandoned.

**Empty bridge exits:** if the certificate has no `bridge_exits`, both modes skip straight to the
canonical `bridgesynctypes.EmptyLER` (no Anvil, no tree).

**Step G certificate output:** the orchestrator saves the certificate as
`step-g-reordered-certificate.json` — written in both G2 modes (the file name is historical: the
exits keep their deterministic incoming order; G2 only sets each exit's `Metadata` hash). In
`runAll` the in-memory certificate flows to Step I; in single-step mode Step I **always** reads
`step-g-reordered-certificate.json` (no fallback to the capped/Step-E certificates) so the final
certificate matches the computed LER.

- **Output (G1):** `step-g1-shadow-fork-block.json` (`StepG1Result`) and the lite syncer DB `output/step-g1-l2bridgesyncerlite.sqlite`.
- **Output (G2):** `step-g-new-local-exit-root.json` (`StepGResult`), `step-g-reordered-certificate.json`, `step-g-l2bridgesyncerlite.sqlite` (working copy of the G1 lite DB with the certificate's/replayed bridges + built tree); in shadow-fork mode also `step-g-failed-exit.json` *(only on replay failure)*

### Step H — Fetch PreviousLocalExitRoot

- **Requires:** `options.agglayerClient.GRPC.URL` — uses `agglayer.NewAgglayerClient` (gRPC), same as step SUBMIT.
- Calls `interop_getNetworkInfo` with `l2NetworkId` on the agglayer JSON-RPC and reads `settled_ler`.
- If no certificate has been settled yet (`settled_ler` is null), `PreviousLocalExitRoot` is zero.
- Cross-checks Step G's `InitialLocalExitRoot` against `settled_ler` and aborts on mismatch (unsettled
  pre-halt bridge exits, or a certificate settled mid-generation); the error points to picking a target
  block whose bridge LER matches the settled LER (wait for settlement or move the target block back when
  the bridge is ahead; move it forward when the settled LER is ahead) — re-running with the same
  target block fails identically. Step CHECK (check 9) and the Step 0 guard catch this early in
  `runAll`. With `options.ignoreLERMismatch=true` the mismatch is a warning instead of an abort
  (the pending-certificate guard is unaffected).
- **Output:** `step-h-previous-local-exit-root.json` (`StepHResult`)

### Step I — Assemble final certificate

- Reads the base certificate. In single-step mode it **always** loads
  `step-g-reordered-certificate.json` (run Step G first — there is no fallback to the capped/Step-E
  certificates); in `runAll` the in-memory reordered certificate flows directly from Step G. Also
  reads `step-g-new-local-exit-root.json` and `step-h-previous-local-exit-root.json` (optional).
- Sets `Certificate.NewLocalExitRoot` from G and `Certificate.PrevLocalExitRoot` from H.
- **Fetches `L1InfoTreeLeafCount`** — scans L1 backwards from `options.l1EndBlock`
  (when configured; otherwise from the latest L1 block) for the most
  recent `UpdateL1InfoTreeV2` event emitted by `l1GlobalExitRootAddress` and sets
  `Certificate.L1InfoTreeLeafCount`. Requires `l1RpcUrl` and `l1GlobalExitRootAddress` in config.
- **Output:** `exit-certificate-final.json` (updated with both roots and leaf count)

### Step SIGN — Sign certificate

- **Requires:** `signerConfig.Method` (skipped in `all` mode when not set; error in single-step mode).
- Uses the same `signertypes.SignerConfig` as aggsender's `AggsenderPrivateKey`. JSON format: `{"Method": "local", "Path": "keystore.json", "Password": "pass"}` (flat, mirrors the TOML inline table).
- Fetches `eth_chainId`, loads keystore via `go_signer`, hashes the certificate with `validator.HashCertificateToSign`, signs, and wraps in `AggchainDataMultisig`.
- **Output:** `exit-certificate-signed.json`

### Step SUBMIT — Send certificate to agglayer

- **Not part of `runAll`** — must be triggered explicitly with `--step submit`.
- **Requires:** `options.agglayerClient.GRPC.URL` — the agglayer gRPC endpoint; and `l1RpcUrl`.
- Loads `exit-certificate-signed.json`, creates an agglayer gRPC client, captures the **latest L1 block right before submission**, and calls `SendCertificate`.
- With `--dry-run` it stops right before `SendCertificate` and returns `ErrDryRun` (an error, so `wait` never runs); nothing is written.
- **Output:** `step-submit-result.json` (`StepSubmitResult` with `certificateHash` and `l1LatestBlockBeforeSubmittingCertificate`)

### Step WAIT — Wait for certificate settlement

- **Not part of `runAll`** — must be triggered explicitly with `--step wait`.
- **Requires:** `options.agglayerClient.GRPC.URL` and `l1RpcUrl`.
- Reads `step-submit-result.json` (the whole `StepSubmitResult`, including `l1LatestBlockBeforeSubmittingCertificate`).
- Polls `GetCertificateHeader` by hash every 5 seconds until the submitted certificate is `Settled` (success) or `InError` (returns an error). Logs the settlement tx hash on success.
- **L1 settlement confirmation:** after the certificate settles, scans the RollupManager contract on L1 from `l1LatestBlockBeforeSubmittingCertificate` to the **finalized** block for the `VerifyBatchesTrustedAggregator` event matching the rollupID (`l2NetworkId`) and the certificate's `NewLocalExitRoot`. The RollupManager address is `rollupManagerAddress` if set, otherwise resolved on-chain from `sovereignRollupAddr.rollupManager()`. It re-resolves the finalized block and re-scans every 5 seconds until found (the settlement tx may not be finalized yet) or the context is cancelled, recording the L1 block and tx hash. **Errors** when `l1RpcUrl` is unset or when neither `rollupManagerAddress` nor `sovereignRollupAddr` is available to resolve the RollupManager.
- **L1 info tree updates:** in that same L1 block, reads the `l1GlobalExitRootAddress` contract's `UpdateL1InfoTree` and `UpdateL1InfoTreeV2` events (the global-exit-root update accompanying the settlement) and records the **last** occurrence of each (`updateL1InfoTree`, `updateL1InfoTreeV2`). Requires `l1GlobalExitRootAddress`; errors if either event is missing from the block.
- **Output:** `step-wait-result.json` (`StepWaitResult`)

### Step PENDING_CLAIMS — Unclaimed pre-certificate L2→L1 bridges

- **Standalone, explicit only:** not in `runAll` and not in `orderedSteps` (so it cannot be part of a range); run it with `--step pending_claims`. It needs the Step G2 output.
- **Requires:** `l1RpcUrl` (+ `l1BridgeAddress`, which defaults to `l2BridgeAddress`), `step-g-new-local-exit-root.json` and `step-g-l2bridgesyncerlite.sqlite`.
- `RunStepPending` (`step_pending.go`) reads every leaf of the lite DB and drops the last `StepGResult.BridgeExitCount` ones (the certificate's own exits, appended after the genesis→target bridges). `selectPendingCandidates` keeps `leaf_type=0` (assets) with `destination_network=0` and, only with `options.pendingClaimMessages` (default false; CLI `--pending-claim-messages` overrides it via `applyCLIOverrides`, `FlagPendingClaimMessages`), `leaf_type=1` (messages) too — off by default so the output matches the first mainnet run (assets only); the mode is logged. A message is claimed with `claimMessage` and the claimer serves it through its API v2 only (`claimAsset` and `claimMessage` share the claimed bitmap, so `isClaimed` is the same check). `checkClaimedOnL1` calls `isClaimed(depositCount, l2NetworkId)` on `l1BridgeAddress` (batched, reusing `encodeIsClaimed`/`parseClaimedResults`); `filterPendingBridges` keeps the unclaimed.
- **Output:** `step-pending-l2-bridges.json` (`[]PendingBridge`, exported because `exit_certificate_claimer` reads it; the file name is the exported `FileStepPendingBridges`). Not available in delta mode, so a delta run never has it: the claimer's follow mode then keeps the previous run's list (`carryPendingBridges` → `carryPending`, `/health` `run.pending_bridges_from_height`), and a claimer started on such a run walks back the archive (manifests only) to the last run with the file and applies `carryPending` once against the run served (`inheritPendingBridges`, `pending_inherit.go`): every run serves the full certificate, so its first deposit count is the same at every height and it serves what follow mode would without downloading the runs in between. The archive format is unchanged.

## Key types (`types.go`)

| Type | Description |
| --- | --- |
| `LBTEntry` | LBT row: wrapped token address, origin network/token, total supply |
| `WrappedToken` | Like `LBTEntry` but without the balance field |
| `EOABalance` | Per-address: ETH balance + slice of `EOATokenBalance` |
| `AccumulatedBalance` | Sum across all EOAs for a single token |
| `SCLockedValue` | LBT total − EOA accumulated, per token |
| `L1Deposit` | Parsed `BridgeEvent` log from L1 |
| `TokenBalanceCheck` | Step F three-way comparison: `LBTAmount` (Step 0), `CertificateAmount` (sum of exits), `AgglayerAmount`. `LBTAmount` is empty when LBT data was unavailable (two-way fallback). |
| `StepG1Result` | `ShadowForkBlock` (the L2 block Step G2 forks at; the resolved targetBlock up to which G1 lite-synced the bridge history) |
| `StepGResult` | `NewLocalExitRoot` hash + bridge exit count + `BridgeExitMetadata` (per-exit raw leaf metadata, aligned with the certificate's exits) |
| `StepHResult` | `PreviousLocalExitRoot` + next certificate height from agglayer |
| `StepSubmitResult` | `certificateHash` returned by the agglayer after submission + `l1LatestBlockBeforeSubmittingCertificate` (latest L1 block captured just before the submit) |
| `StepWaitResult` | `certificateHash`, `finalStatus`, optional `settlementTxHash`, `elapsedSeconds`, the L1 `VerifyBatchesTrustedAggregator` settlement (`verifyBatchesL1Block` + `verifyBatchesTxHash`), and the last `updateL1InfoTree` / `updateL1InfoTreeV2` GER events in that block |
| `L1InfoTreeUpdate` | `UpdateL1InfoTree` event: `mainnetExitRoot`, `rollupExitRoot`, `txHash` |
| `L1InfoTreeV2Update` | `UpdateL1InfoTreeV2` event: `currentL1InfoRoot`, `leafCount`, `blockhash`, `minTimestamp`, `txHash` |

## Config fields (`config.go`)

**File format:** `LoadConfig` accepts both **JSON** and **TOML**, selected by file extension — a
`.toml` path is parsed as TOML, anything else (`.json` or no extension) as JSON. TOML is normalized
to JSON internally (`tomlToJSON`: decode to a map, re-encode as JSON) so both formats share one
parsing/validation path, including `signerConfig` and `agglayerClient`. Field names are identical in
both formats (camelCase keys, e.g. `l2RpcUrl`; `signerConfig` uses PascalCase `Method`/`Path`/`Password`).

Required: `l2RpcUrl`, `l2BridgeAddress`, `exitAddress` (unless `options.skipSCLockedValue=true` or `options.deltaMode=true`),
`targetBlock`.

`exitAddress` is validated by `LoadConfig`: it must be present **and** must not be the zero address
(`0x00…00`) — both cases return an error. SC-locked value is bridged to this address on
`destinationNetwork`, so it must be an address whose private key the operator controls (the funds can
only be recovered by signing from it). With `options.skipSCLockedValue=true` the SC-locked funds are
left behind and `exitAddress` is unused: the presence and zero-address checks are skipped (a
non-empty value must still be valid hex).

`targetBlock` accepts: a finality keyword (`LatestBlock`, `FinalizedBlock`, `SafeBlock`, `PendingBlock`), an optional negative offset appended with `/` (e.g. `LatestBlock/-10`), a decimal block number (`"21000000"`), or a hex block number (`"0x1406f40"`). An empty string defaults to `LatestBlock`. The keyword is resolved to a concrete `uint64` at the start of Step 0 and written to `step-0-l2_target_block.json`; all subsequent steps (A, B, G) read that fixed number. The old lowercase aliases (`latest`, `finalized`, `safe`, `pending`) are **not** accepted — use the PascalCase keywords.

`options.l1EndBlock` (optional, `uint64`) is the L1 cutoff block for the L1 reads. When set (> 0), Step E scans L1 for unclaimed deposits only up to this block (filtering the bridge service cross-check to match) and Step I starts its backward `UpdateL1InfoTreeV2` scan from it, so post-snapshot L1 deposits cannot block the pipeline (AET-03). Pick a block at or after the moment the sequencer was stopped. `0` (the default) means no cutoff: the latest L1 block is used (previous behaviour). A value below `options.l1StartBlock` is rejected by `LoadConfig`; a value beyond the current L1 head is rejected at run time by `resolveL1EndBlock` (shared by Steps E and I) — it is almost surely a misconfiguration (e.g. an L2 block number), and some L1 clients reject `eth_getLogs` ranges past the head with a cryptic "invalid block range params" error.

Notable optional fields:

- `sovereignRollupAddr` — address of the `aggchainbase` contract on L1. Required by Step CHECK (checks 4–6). Without it Step CHECK fails.
- `l1GlobalExitRootAddress` — address of `PolygonZkEVMGlobalExitRootV2` on L1. Required by Step I to fetch `L1InfoTreeLeafCount`. Without it Step I fails.
- `rollupManagerAddress` — **optional** address of the `PolygonRollupManager` (AgglayerManager) contract on L1. Used by Step WAIT to confirm the certificate's L1 settlement via the `VerifyBatchesTrustedAggregator` event. When unset it is resolved on-chain from `sovereignRollupAddr.rollupManager()` (PolygonConsensusBase). Step WAIT errors if neither `rollupManagerAddress` nor `sovereignRollupAddr` is set.
- `options.capMode` — `"none"` (default), `"amount"` or `"appearance"`. Selects how Step F allocates each token's cap budget when it needs to trim exits. `"none"` forbids capping: Step F fails (`errCapForbidden`) if any exit would have to be trimmed — including the genesis pre-fund trim, so `genesisPrefundETHWei` requires a trimming mode. `"amount"` serves the smallest-amount exits first, so the largest holders are the first to be capped/dropped; `"appearance"` serves exits in the order they appear. Surviving exits are emitted in their original order in both trimming modes.
- `options.genesisPrefundETHWei` — optional native-token amount (Wei, decimal string) pre-funded at genesis. Those funds sit in accounts — and therefore in the certificate's bridge exits — without a matching agglayer deposit, so Step F subtracts the value from the native-token certificate sum via `discountGenesisPrefund` before comparing against the agglayer balance and the LBT (which only count genuinely bridged funds), logging the certificate total, the pre-fund and the difference. The cap budget stays `min(agglayer, lbt)`, and the Step 0 LBT and Step C SC-locked totals are untouched. The pre-fund has no agglayer collateral, so even on allMatch Step F emits `step-f-capped-certificate.json` trimming the native exits to that budget. Validated by `LoadConfig` (non-negative base-10 integer). Empty = 0. When set, Step B verifies the declared value against the detected genesis ETH preload total (`checkDeclaredGenesisPrefund`); a mismatch is fatal even with `ignoreGenesisBalance=true`.
- `options.skipSCLockedValue` — `false` (default). When `true`, Step D omits the per-token SC-locked exits (`PendingSCLockedBalance` → `exitAddress`) from the certificate: those funds are intentionally left behind on the L2, and `exitAddress` is no longer required. Step C still runs — `step-c-sc-locked-values.json` records what is left behind — and Step F discounts the omitted amounts from the LBT/agglayer balances via `discountSkippedSCLocked` (the check stays strict equality; each token's `skippedSCLockedAmount` is recorded in `step-f-checks.json`, and the cap budget excludes the omitted funds). Holder-bridge exits are unaffected. In single-step mode, `--step f` then requires `step-c-sc-locked-values.json`.
- `options.bridgeServiceURL` — base URL of the bridge service REST API. When set, Step E cross-checks unclaimed deposits against the bridge service and errors on discrepancies.
- `options.bridgeServiceType` — `"aggkit"` (default) or `"zkevm"`. Selects the API flavour used for the cross-check.
- `options.useAgglayerAdminToStepFCheck` — `true` (default). When `true`, Step F runs the agglayer admin balance check (`admin_getTokenBalance`, three-way comparison; requires `agglayerAdminURL`). When `false`, Step F skips the agglayer query and instead compares the LBT (Step 0) totals against the certificate bridge-exit sums offline (no `agglayerAdminURL` needed; skipped only if no LBT data exists). Set to `false` when no agglayer admin endpoint is available. In delta mode `false` is an error unless `--permissive` is given (then the delta Step F check is skipped, see "F (delta)").
- `options.ignoreUnsupportedL2Events` — `false` (default). When `true`, the Step G lite syncer logs a warning and continues instead of aborting when it encounters an event that would invalidate a BridgeEvent-only reconstruction (`SetSovereignTokenAddress`, `MigrateLegacyToken`, `RemoveLegacySovereignTokenAddress`, `BackwardLET`, `ForwardLET`). The computed `NewLocalExitRoot` may then be incorrect — enable only to inspect such a chain knowingly.
- `options.ignoreLERMismatch` — `false` (default). When `true`, the AET-11 unsettled-bridge-exits verification (Step CHECK check 9 via `reportUnsettledExitsFailure`, the Step 0 guard and Step H's LER cross-check via `suppressUnsettledExitsError`) is downgraded from an abort to a warning; the Step CHECK result still records the real outcome. The certificate then chains from a `PrevLocalExitRoot` that does not cover every emitted bridge exit, so the agglayer will most likely reject it — enable only to inspect such a snapshot knowingly. Step H's pending-certificate guard is unaffected. Rejected with `deltaMode`.
- `options.pendingClaimMessages` — `false` (default). When `true`, Step PENDING_CLAIMS also lists the unclaimed pre-certificate L2→L1 messages (`leaf_type=1`, `claimMessage`). The `--pending-claim-messages` CLI flag overrides it.
- `options.deltaMode` / `options.previousRun` / `options.deltaExitsFile` — see [Delta mode](#delta-mode-optionsdeltamode). `previousRun` and `deltaExitsFile` are required with `deltaMode` and rejected without it; relative paths resolve from the config file directory.
- `options.recoveriesPath` — only with `deltaMode`; input of the [recoveries step](#recoveries-step---step-recoveries-delta-mode-only).
- `options.archiveURI` — archive base `gs://<bucket>/<prefix>` for `--step upload` (the run goes to `<base>/<networkID>/<height>`) (validated by `LoadConfig` with `runarchive.ParseURI`). `options.archiveCacheDir` — base dir of downloaded archives (relative to the config dir). `options.previousRun` may be a `gs://` URI too (kept verbatim, not resolved as a path). `options.archiveMetaFiles` — extra files `--step upload` copies into `<outputDir>/metafiles/` and archives with the run (relative to the config dir, unique basenames).
- `options.verifyNewLocalExitRootUsingShadowFork` — `true` (default). When `true`, Step G2 spins up the Anvil shadow-fork, replays every exit against the real bridge contract, recovers the on-chain metadata, and verifies the off-chain leaf encoding against the contract's `getRoot()` via a deposit-count-ordered copy of the exits (requires Anvil). When `false`, Step G2 skips Anvil and trusts the off-chain leaf encoding/metadata. In both modes the certificate keeps its deterministic exit order and the `NewLocalExitRoot` is the lite exit tree root in that order (G1's genesis→fork bridges + the certificate's exits).

Defaults applied by `LoadConfig`:

- `l1BridgeAddress` defaults to `l2BridgeAddress`. The value (default or explicit) is verified on-chain by Step CHECK (`networkID()==0`, `aggchainbase.bridgeAddress()`, `rollupManager.bridgeAddress()`) — a wrong address would otherwise silently hide unclaimed L1→L2 deposits.
- `l2NetworkId` defaults to `1`
- `options.blockRange` = 5000, `concurrencyLimit` = 20, `rpcBatchSize` = 200
- `options.ignoreGenesisBalance` = `false` — when `false` (default), Step B aborts if any address has a non-zero ETH balance at block 0 (genesis preload guard). Set `true` to downgrade it to a warning, only for Kurtosis/test environments.
- `options.ignoreBalanceMismatch` = `false` — when `true`, Step F does not abort on token balance mismatches and instead produces a capped certificate (needs `capMode` `"amount"` or `"appearance"`; the default `"none"` forbids trimming and fails).
- `options.useAgglayerAdminToStepFCheck` = `true` — when `false`, Step F skips the agglayer admin query and compares LBT (Step 0) vs certificate sums offline instead.
- Relative paths in `options.outputDir` and `signerConfig.Path` resolve from the directory containing the config file.

`signerConfig` uses `signertypes.SignerConfig` (same type as aggsender's `AggsenderPrivateKey`). The JSON format is flat — `Method`, `Path`, `Password` are top-level keys (matching the TOML inline table style). Parsed by `parseSignerConfig` which splits `Method` out and puts the rest into `Config map[string]any`.

## RPC layer (`rpc.go`, `worker.go`)

- All RPC is plain JSON-RPC over HTTP — no go-ethereum client.
- `concurrentBatchRPC` sends calls in `rpcBatchSize`-sized batches, dispatches batches with a semaphore of size `concurrencyLimit`.
- `runWorkerPool` is a generic fan-out + fan-in over a slice of inputs with a configurable worker count.
- Retry logic uses `defaultRetries` (3) for `singleRPC`.
- `rpcDelayMs` inserts a sleep between batches for rate-limiting.

## Invariants and gotchas

- **Output dir:** All intermediate files land in `options.outputDir` (default `./output` relative to the config file). The dir is created automatically.
- **`parameters.json` and `output/` are git-ignored** — never commit them.
- **File chain:** Step D → `step-d-exit-certificate.json`; Step E → `step-e-exit-certificate.json` (adds unclaimed deposits); Step G2 → `step-g-reordered-certificate.json` (same exit order, metadata hashes set — the name is historical); Step I reads `step-g-reordered-certificate.json` → `exit-certificate-final.json` (sets `NewLocalExitRoot` from G and `PrevLocalExitRoot` from H). Always submit `exit-certificate-final.json` (or the signed variant).
- **LBT resolution:** `resolveOrGenerateLBT` always runs Step 0 and saves `step-0-lbt.json`.
- **Step F reads from `step-d-exit-certificate.json`** for the balance check (not the final certificate), so the comparison reflects pure L2 exits before Step E additions. When capping is triggered, the caps are also applied to the final (Step E) certificate's `BridgeExits` in `runAll`, and saved as `step-f-capped-certificate.json`.
- **File chain with capping:** when `ignoreBalanceMismatch=true` produces a capped cert, the effective chain becomes: Step D → Step E → **Step F (capped)** → Step G → … Always check whether `step-f-capped-certificate.json` exists when investigating balance issues.
- **`--verbose` flag:** the logger defaults to `info` level; pass `--verbose` to enable `debug` output.
- **`--dry-run` flag:** no remote write (`upload` plans without creating objects nor touching the output dir, `submit` fails with `ErrDryRun` before sending). See "Dry run" in the Archive section.
- **`--permissive` flag:** explicit opt-in to go past a safety check the config knowingly skips; never disables an enabled check. For now only the delta Step F (`useAgglayerAdminToStepFCheck=false` → skipped instead of an error). See "F (delta)".
- **SC-locked value can be negative** when genesis state was pre-loaded or the LBT is stale — the genesis-balance guard (`ignoreGenesisBalance=false`, the default) catches this early.
- **Step A needs an archive node exposing `debug_accountRange`.** The state dump at `targetBlock`
  is mandatory (no fallback): without it Step A fails, since native-ETH holders and contracts would
  be silently omitted.
- **Step G2 requires Anvil only in shadow-fork mode** (`options.verifyNewLocalExitRootUsingShadowFork=true`; `anvil` binary in `$PATH`, from the Foundry toolchain). The default off-chain mode needs no Anvil.
- **FEP chains are not supported.** Only Pessimistic Proof certificates are generated.
- **`SetClaim` and `UpdatedUnsetGlobalIndexHashChain` events are not handled** — value from those flows may be missing.

## Testing

Run from the `aggkit/` folder:

```bash
go test ./tools/exit_certificate/...
```

Or a single test:

```bash
go test -v -run TestName ./tools/exit_certificate/
```

Test files: `*_test.go` beside each step file. Use `require` (not `assert`). No mocks for the RPC layer — tests that hit network are integration tests in `integration_test.go` and require a live node.

## Build

From the `aggkit/` folder, using the top-level Makefile (binary is written to `target/exit_certificate`):

```bash
make build-exit_certificate
```

Or directly with `go`:

```bash
cd tools/exit_certificate
go build -o exit-certificate ./cmd
```

## Coding rules

- **Contract binding**: Use the library "github.com/0xPolygon/cdk-contracts-tooling/contracts/". Here you can find all the contract, for instance, for bridge you can use: "github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayerbridgel2"
