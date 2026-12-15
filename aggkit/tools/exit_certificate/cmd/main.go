package main

import (
	"fmt"
	"os"

	aggkit "github.com/agglayer/aggkit/aggkit"
	exit_certificate "github.com/agglayer/aggkit/aggkit/tools/exit_certificate"
	"github.com/urfave/cli/v2"
)

func main() {
	cli.VersionPrinter = func(*cli.Context) {
		aggkit.PrintVersion(os.Stdout)
	}

	app := cli.NewApp()
	app.Name = "exit-certificate"
	app.Usage = "Generate exit certificates for zkEVM chain migration"
	app.Version = aggkit.Version
	app.Description = `Builds an exit certificate by running a multi-step pipeline against an L2 chain.

Pipeline steps (run in order by default):

  0  Generate the Locked Balance Table (LBT) by scanning the L2 bridge contract
     for wrapped token mappings.

  A  Collect every value-holding address at the target block via a state-trie
     dump (debug_accountRange, for native-ETH holders and contracts) plus
     Transfer-event logs per wrapped token (for token holders).

  B  Scan EOA native-token balances and wrapped-token balances for every address
     found in step A.

  C  Scan smart-contract locked values using the LBT from step 0.

  D  Aggregate step B and C results into a draft exit certificate.

  E  Cross-check the draft certificate against L1 to filter out bridge exits that
     have already been claimed. Skipped when l1RpcUrl is not set in the config.

	F  Verify agglayer token balances against the certificate exits.

	G  Calculate NewLocalExitRoot from the certificate bridge exits.

	H  Fetch PreviousLocalExitRoot from the agglayer via interop_getNetworkInfo.
	   Requires agglayerRpcUrl in options.

	I  Assemble the final certificate by writing NewLocalExitRoot (from G) and
	   PreviousLocalExitRoot (from H) into exit-certificate-final.json.

  SIGN   Sign the final certificate with the configured keystore.

  SUBMIT Send the signed certificate to the agglayer via gRPC.
	   Requires agglayerClient.grpc.url in options. Not part of the default pipeline.

  WAIT   Poll the agglayer every 5 seconds until the submitted certificate is
         settled or enters an error state. Reads step-submit-result.json for
         the certificate hash. Requires agglayerClient.grpc.url in options.

  PENDING_CLAIMS
         Standalone step (--step pending_claims, not part of "all" or of any range).
         Lists the L2→L1 asset bridges emitted before the certificate that are
         still unclaimed on L1 (isClaimed on l1BridgeAddress) and writes
         step-pending-l2-bridges.json, which exit_certificate_claimer serves
         through /bridges and /claim-params. With --pending-claim-messages (or
         options.pendingClaimMessages=true) it also lists the unclaimed messages
         (claimMessage); off by default. Reads the local exit tree DB and
         step-g-new-local-exit-root.json (run step g first). Requires l1RpcUrl.

  UPLOAD Post-submission step (--step upload, not part of "all"; last of the order, so
         --step submit- runs submit, wait and upload in one go). Archives
         the output dir of a settled run under options.archiveURI (gs://<bucket>/<prefix>,
         a write-once GCS bucket) at <networkID>/<certificate height>, every file
         compressed with zstd, plus a manifest of checksums; never overwriting,
         re-running resumes a partial upload. A delta's options.previousRun
         can then be that URI: the run is downloaded and verified before use.
         options.archiveMetaFiles are copied into <outputDir>/metafiles/ right
         before uploading, so they are archived (compressed) with the run.

  RECOVERIES
         Delta mode only (options.deltaMode), standalone (--step recoveries). Turns one case
         verified by the zkevm-proof-of-ownership-kit (options.recoveriesPath: its
         recovery-verify.json, or the directory that holds it) into
         <outputDir>/recoveries/delta-exits.json and updates the balance state there.

Use --step to run a single step (e.g. --step a), a list (h,i,sign) or a range (a-c). An open
range starting at or before sign stops at sign (f- never submits); one starting at submit, wait
or upload runs to the end (submit- = submit, wait, upload). When running steps individually
the output files from previous steps must already exist in the output directory.

Use --dry-run to rehearse the steps that write remotely: upload reports what it would archive
(checks, existing objects, write permission) without writing anything, and submit stops with an
error right before sending the certificate.

Use --permissive to let a delta run (options.deltaMode) go on without the Step F agglayer balance
check when options.useAgglayerAdminToStepFCheck=false; without the flag that is an error.`
	app.Flags = []cli.Flag{
		&cli.StringFlag{
			Name:    "config",
			Aliases: []string{"c"},
			Usage:   "Path to the config file (JSON or TOML; format selected by .json/.toml extension)",
			Value:   "parameters.json",
		},
		&cli.StringFlag{
			Name: "step",
			Usage: "Run a specific step: 0, a, b, c, d, e, f, g, sign, submit, wait, pending_claims, upload, " +
				"recoveries (delta mode), or all; also lists (h,i,sign) and ranges (a-c, f- stops at sign, " +
				"submit- = submit,wait,upload)",
			Value: "all",
		},
		&cli.BoolFlag{
			Name:  "verbose",
			Usage: "Enable debug logging",
		},
		&cli.BoolFlag{
			Name: exit_certificate.FlagDryRun,
			Usage: "Make no remote write: step upload runs its checks, reads the archive and reports what it would " +
				"upload, without creating any object nor touching the output dir; step submit runs its checks and " +
				"then fails instead of sending the certificate (so wait does not run). Reads still happen",
		},
		&cli.BoolFlag{
			Name: exit_certificate.FlagPermissive,
			Usage: "Go ahead past a safety check that the config knowingly skips. For now it only affects delta " +
				"mode: with options.useAgglayerAdminToStepFCheck=false, Step F skips the agglayer balance check " +
				"(admin_getTokenBalance) instead of failing. It never disables a check that is enabled",
		},
		&cli.BoolFlag{
			Name: exit_certificate.FlagPendingClaimMessages,
			Usage: "Step pending_claims also lists the unclaimed L2→L1 messages (claimMessage), not only the " +
				"assets; overrides options.pendingClaimMessages (default false: assets only)",
		},
	}
	app.Action = exit_certificate.Run

	if err := app.Run(os.Args); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
