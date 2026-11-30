# exit_certificate end-to-end tests

Scripts run in order by [run_e2e_test.sh](run_e2e_test.sh) against a Kurtosis CDK network (CI:
[.github/workflows/test-e2e-exit_cenrtificate_tool.yml](../../.github/workflows/test-e2e-exit_cenrtificate_tool.yml)).

| Script | What it does |
| ------ | ------------ |
| `10-run_network.sh` | Start / stop the Kurtosis enclave. |
| `20-prepare_network.sh` | Bridges, ERC-20 scenario, a settled certificate. With `DELTA_SCENARIO=1` it also locks ETH in a smart contract on L2. |
| `30-stop_sequencer.sh` | Freeze the L2 (block producers only; the RPC keeps serving). |
| `40-generate_exit_certificate.sh` | Run the exit tool (CHECK → … → SIGN). With `SKIP_SC_LOCKED_VALUE=1` the config sets `skipSCLockedValue`. |
| `42-check_deterministic_certificate.sh`, `43-check_skip_sclocked.sh`, `45-check_exit_certificate.sh` | Determinism, `skipSCLockedValue` and ERC-20 checks. |
| `50-submit_exit_certificate.sh` | Submit the certificate and wait for L1 settlement. |
| `52-generate_delta_certificate.sh [N]` | Delta mode: build and verify recovery N with the kit (`verify.sh` on the latest state), apply it (`--step recoveries`), then generate, submit and verify delta certificate N, chained on the previous run. |
| `60-claim_exit_certificate_funds.sh` | Start the claimer and claim every exit on L1. |

## Scenarios

```bash
./test/e2e-exit_certificate/run_e2e_test.sh           # regular exit certificate
./test/e2e-exit_certificate/run_e2e_test.sh --delta   # delta mode
```

`--delta` (CI job *Exit-certificate tool E2E (delta mode)*): a chain of two deltas, each one the **recovery of
one SC-locked contract**, applied with the `recoveries` step. Each recovery is a **real
[zkevm-proof-of-ownership-kit](https://github.com/agglayer/zkevm-proof-of-ownership-kit) case**, verified the way
Polygon does it: the kit simulates the withdrawal on a shadow-fork of the (frozen) L2, the owner and the destination
sign the ownership proof, and the kit's `submission/verify.sh` re-runs the case on the **latest state** (the L2 after
every certificate so far) and writes the `recovery-verify.json` the tool reads. It needs a checkout of the kit with
`submission/verify.sh` and `recovery-tx/certificate-to-move.sh` (`KIT_DIR`, default `../zkevm-proof-of-ownership-kit`
next to this repo; the CI job checks it out) plus docker, `cast`, `jq`, `zstd`, `xxd`, `gzip` and `perl`.

The kit's states live in a local archive (`tmp/kit-state-archive/`, `KIT_STATE_URI`) with the layout of the tool's
archive: one run per certificate height, holding `metadata/anvil-state.json.zst` and `archive-manifest.json`.

1. `20` deploys **two** `contracts/Vault.sol` on L2 (owner-only `withdraw`, owner = the deployer, the Kurtosis faucet
   key) and bridges ~3 ETH to the first and ~2 ETH to the second. Two EOAs with a known (public test) key are the
   "rightful owners" (the `destination` of each recovery): the kit requires the destination to sign.
2. `40` generates the first certificate with `skipSCLockedValue`, so both amounts stay on the L2 (and their
   collateral in the agglayer). `42`/`43` are skipped: they assume the regular certificate.
3. `50` settles the first certificate.
4. `52 1` — **delta 1**:
   - **initial state**: the kit's `recovery-tx/certificate-to-move.sh` turns the first certificate into a `move.sh`
     that replays its exits; run on a fork of the frozen L2, it checks every deposit count and that the bridge's
     root ends equal to the certificate's `new_local_exit_root`. The fork's state is dumped and stored as the run of
     the first certificate's height.
   - **case 1**: a `move.sh` where the vault owner withdraws to the destination, which bridges it to L1; the kit
     writes `recovery.json` (version 1) from the `BridgeEvent`s; both sign; `prepare-submission.sh` packs it and
     `verify.sh --upload` applies it on the latest state (`--allow-test-fork`, since it is not zkEVM mainnet),
     writing `recovery-verify.json` and storing the state after the case as the run of delta 1's height.
   - `--step recoveries` with `recoveriesPath` = the directory that holds `recovery-verify.json`. It checks, against
     the first run's files: `delta-exits.json` has the single exit (amount, owner, native token); `step-c`
     `pendingSCLockedBalance` went down and `recoveredSCLockedBalance` went up by exactly that amount; `step-f-checks`
     moved it from `skippedSCLockedAmount` to `certificateAmount`; the ledger has the case (its case hash and deposit
     count) and `recoveries-sc-funds.json` the vault; the previous run's files are unchanged; re-running gives
     identical files; and negative cases (more than what is pending; a directory whose case is one level down) make
     the step fail without writing anything. Then it runs the pipeline, submits and waits, and checks height,
     `prev_local_exit_root`, only the new exit in the delta certificate at the deposit count the kit verified,
     every exit in `exit-certificate-full.json`, manifest.
5. `52 2` — **delta 2**: case 2 is verified on delta 1's state (the run `verify.sh` stored) and handed to the tool as
   the file itself under another name, chained on delta 1's `recoveries/` state; the balances continue from delta 1's
   (cumulative `recoveredSCLockedBalance`). Case 1 again is skipped (already in the ledger, nothing written); case 1
   packaged again under another case hash, and case 2 as if verified on an older state (its deposit count taken), are
   refused. Same certificate checks, chained on delta 1.
6. `60` runs the claimer with the **last delta's** config (its `exit-certificate-full.json`) and claims on L1
   every exit — the first certificate's (EOAs) and both deltas' (owners) — against the latest root. Finally each
   owner must hold exactly its recovered amount on L1.

Files per delta (`tmp/`): `recoveries-cases/` (the `recovery-verify.json` of each case), `kit-packages/` (the
kit's package, `recovery.json` and `recovery-verify.json` of each case), `kit-state-archive/`,
`output-kurtosis-delta-N/recoveries/` (the state of the recoveries
step: `delta-exits.json`, updated `step-c`/`step-f-checks`, ledger, report) and the usual delta outputs in
`output-kurtosis-delta-N/`.

Not covered: claiming some first-certificate exits *before* the delta settles and the rest after (the
index stays the same, so it should not matter for `claimAsset`, but it is not exercised here).

## Regenerating `contracts/Vault.bin`

`contracts/Vault.bin` is the creation bytecode of `contracts/Vault.sol` (solc 0.8.24, `evm_version = "shanghai"`),
committed so the e2e does not need to download a compiler:

```bash
mkdir -p /tmp/vault/src && cp test/e2e-exit_certificate/contracts/Vault.sol /tmp/vault/src/
printf '[profile.default]\nsolc_version = "0.8.24"\nevm_version = "shanghai"\n' > /tmp/vault/foundry.toml
(cd /tmp/vault && forge build --root .)
jq -r '.bytecode.object' /tmp/vault/out/Vault.sol/Vault.json | sed 's/^0x//' | tr -d '\n' > test/e2e-exit_certificate/contracts/Vault.bin
```
