#!/usr/bin/env bash
# Generates, submits and verifies a DELTA exit certificate (options.deltaMode) chained on the previous
# run, whose exits come from a verified SC-locked-funds RECOVERY (`--step recoveries`).
# Usage: 52-generate_delta_certificate.sh [INDEX]   (default 1)
#
# 20-prepare_network.sh (DELTA_SCENARIO=1) locked ETH in two Vault contracts on L2 and the first
# certificate left it behind (skipSCLockedValue=true). Each delta releases one of them to its owner, with a
# REAL zkevm-proof-of-ownership-kit case (the kit repo, KIT_DIR), verified the way Polygon does it:
#   - INDEX 1 chains on the first run and recovers vault #1 (recoveriesPath is the directory that holds the
#     case's recovery-verify.json);
#   - INDEX 2 chains on delta 1 and recovers vault #2 (recoveriesPath names the file itself, under another name).
#
# The kit verifies a case on the LATEST STATE: a fork of the frozen L2 that loads the Anvil state left by every
# certificate so far, kept in the kit's archive (KIT_STATE_URI, a local directory with the layout of the
# tool's archive: <base>/<networkID>/<height %010d>/metadata/anvil-state.json.zst + archive-manifest.json):
#   0. INDEX 1 only: the initial state. recovery-tx/certificate-to-move.sh turns the first certificate into the
#      move.sh that replays its exits; run on a fork of the frozen L2 it leaves the bridge's exit tree as the
#      certificate does (it checks every deposit count and the final new_local_exit_root). Its state is dumped
#      and stored as the run of the first certificate's height.
# For each delta it:
#   1. builds the case with the kit: move.sh (the vault owner withdraws to the destination, which bridges it
#      to L1), recovery.json version 1 written by the kit from the BridgeEvents, signatures of both, and the
#      .tgz (prepare-submission.sh); then submission/verify.sh, what Polygon runs: it checks the package, re-runs
#      the case on the latest state and writes recovery-verify.json (each output's deposit_count + the case
#      hash) and the state after the case, which it stores (--upload) as the run of this delta's height,
#   2. writes a derived config (tmp/exit_certificate-kurtosis-delta-INDEX.json, output dir
#      output-kurtosis-delta-INDEX) whose recoveriesPath is that recovery-verify.json,
#   3. runs `--step recoveries` and checks the balance state it writes (step C / step F / ledger / delta
#      exits file), that it is deterministic, that it never touches the previous run, and that it refuses
#      cases that must not be applied (negative tests),
#   4. runs the tool (CHECK → F → G2 → H → I → SIGN), submits it and waits for L1 settlement,
#   5. verifies the chaining: height, prev/new local exit root, the delta certificate carries only the
#      new exit, at the deposit count the kit gave it, and exit-certificate-full.json carries every exit.
#
# With ARCHIVE_URI_BASE set (e.g. gs://let-archive/runs), the previous run is read from its archive
# (51-archive_run.sh uploaded it to <base>/<networkID>/<height>) instead of its local output dir: the tool
# downloads and verifies it (options.previousRun = gs://...).
#
# Needs the kit (it is not part of this repo): KIT_DIR (default: ../../zkevm-proof-of-ownership-kit, next to the
# repo), a checkout with submission/verify.sh and recovery-tx/certificate-to-move.sh (kit PRs #8 and #7), with
# docker, cast, jq, zstd, xxd, gzip and perl. The forks the kit starts read the L2 over RPC, which is frozen
# (30-stop_sequencer.sh) so its head is stable, as the kit requires. KIT_ANVIL_PORT (default 18546) is the port
# of those forks.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/helper.sh"

AGGKIT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
TMP_DIR="${AGGKIT_DIR}/tmp"
BASE_CONFIG="${EXIT_CERT_CONFIG:-${TMP_DIR}/exit_certificate-kurtosis.json}"
DELTA_STATE_FILE="${DELTA_STATE_FILE:-${TMP_DIR}/exit_certificate-e2e-delta.env}"
INDEX="${1:-1}"
BINARY="${AGGKIT_DIR}/target/exit_certificate"
NATIVE_TOKEN="0x0000000000000000000000000000000000000000"

command -v jq >/dev/null || { log_error "jq is required"; exit 1; }
command -v bc >/dev/null || { log_error "bc is required (amounts exceed 64 bits)"; exit 1; }
for f in "$BASE_CONFIG" "$DELTA_STATE_FILE"; do
    if [[ ! -f "$f" ]]; then
        log_error "required file not found: $f"
        log_error "Run the e2e with --delta (20-prepare_network.sh with DELTA_SCENARIO=1, 40-generate with SKIP_SC_LOCKED_VALUE=1)."
        exit 1
    fi
done
# shellcheck source=/dev/null
source "$DELTA_STATE_FILE"

KIT_DIR="${KIT_DIR:-$(cd "${AGGKIT_DIR}/../.." && pwd)/zkevm-proof-of-ownership-kit}"
KIT_ANVIL_PORT="${KIT_ANVIL_PORT:-18546}"
# The kit's archive of states (what verify.sh reads as STATE_URI). Local: the e2e never touches a real bucket.
KIT_STATE_URI="${KIT_STATE_URI:-${TMP_DIR}/kit-state-archive}"
for f in submission/prepare-submission.sh submission/verify.sh submission/helpers/generate.sh \
         ownership-proof/sign-message.sh recovery-tx/certificate-to-move.sh recovery-tx/run.sh setup/fork.sh; do
    if [[ ! -f "${KIT_DIR}/${f}" ]]; then
        log_error "zkevm-proof-of-ownership-kit not found: ${KIT_DIR}/${f} is missing"
        log_error "Set KIT_DIR to a checkout of the kit with submission/verify.sh and recovery-tx/certificate-to-move.sh."
        exit 1
    fi
done
for bin in docker cast curl zstd xxd gzip perl; do
    command -v "$bin" >/dev/null || { log_error "$bin is required by the kit"; exit 1; }
done

# --- previous run (the base run for delta 1, delta INDEX-1 otherwise) ---
if [[ "$INDEX" -eq 1 ]]; then
    PREV_CONFIG="$BASE_CONFIG"
else
    PREV_CONFIG="${TMP_DIR}/exit_certificate-kurtosis-delta-$((INDEX - 1)).json"
    [[ -f "$PREV_CONFIG" ]] || { log_error "previous delta config not found: $PREV_CONFIG"; exit 1; }
fi
# Both configs live in tmp/, so the previous run's outputDir (relative to its config) is valid as is.
PREV_OUTPUT_REL="$(jq -r '.options.outputDir' "$PREV_CONFIG")"
[[ "$PREV_OUTPUT_REL" == /* ]] && PREV_OUTPUT="$PREV_OUTPUT_REL" || PREV_OUTPUT="${TMP_DIR}/${PREV_OUTPUT_REL}"
PREV_CERT="${PREV_OUTPUT}/exit-certificate-full.json"
[[ -f "$PREV_CERT" ]] || PREV_CERT="${PREV_OUTPUT}/exit-certificate-signed.json"
[[ -f "$PREV_CERT" ]] || { log_error "previous run certificate not found in $PREV_OUTPUT"; exit 1; }
PREV_WAIT="${PREV_OUTPUT}/step-wait-result.json"
[[ -f "$PREV_WAIT" ]] || { log_error "previous run is not settled ($PREV_WAIT missing)"; exit 1; }
NETWORK_ID="$(jq -r '.network_id' "$PREV_CERT")"
PREV_HEIGHT="$(jq -r '.height' "$PREV_CERT")"
L2_RPC="$(jq -r '.l2RpcUrl' "$BASE_CONFIG")"
L2_BRIDGE="$(jq -r '.l2BridgeAddress' "$BASE_CONFIG")"
# The L2 RPC as the kit's forks (docker containers) reach it (helper.sh: kit_l2_rpc_url).
KIT_L2_RPC="$(kit_l2_rpc_url "$L2_RPC")"
trap kit_l2_relay_stop EXIT

# Where the recoveries step reads its starting balance state from (see recoveriesStateDir): the first
# run's own files for delta 1, the previous delta's recoveries/ subdirectory afterwards.
if [[ "$INDEX" -eq 1 ]]; then PREV_STATE="$PREV_OUTPUT"; else PREV_STATE="${PREV_OUTPUT}/recoveries"; fi

# --- this delta's recovery: one locked contract released to its owner ---
case "$INDEX" in
    1) LOCKED="$DELTA_SC_LOCKED_ADDRESS_1"; AMOUNT="$DELTA_SC_LOCKED_AMOUNT_1"; OWNER="$DELTA_OWNER_ADDRESS_1"
       OWNER_KEY="$DELTA_OWNER_KEY_1"
       RECOVERED_SO_FAR="$DELTA_SC_LOCKED_AMOUNT_1" ;;
    2) LOCKED="$DELTA_SC_LOCKED_ADDRESS_2"; AMOUNT="$DELTA_SC_LOCKED_AMOUNT_2"; OWNER="$DELTA_OWNER_ADDRESS_2"
       OWNER_KEY="$DELTA_OWNER_KEY_2"
       RECOVERED_SO_FAR="$(echo "$DELTA_SC_LOCKED_AMOUNT_1 + $DELTA_SC_LOCKED_AMOUNT_2" | bc)" ;;
    *) log_error "unsupported delta INDEX '$INDEX' (1 or 2)"; exit 1 ;;
esac
CASE_ID="kurtosis-delta-${INDEX}"
CASES_DIR="${TMP_DIR}/recoveries-cases"
DELTA_CONFIG="${TMP_DIR}/exit_certificate-kurtosis-delta-${INDEX}.json"
DELTA_OUTPUT_REL="./output-kurtosis-delta-${INDEX}"
DELTA_OUTPUT="${TMP_DIR}/output-kurtosis-delta-${INDEX}"
RECOVERIES_OUT="${DELTA_OUTPUT}/recoveries"
DELTA_EXITS_REL="${DELTA_OUTPUT_REL}/recoveries/delta-exits.json"
# INDEX 1 hands the case to the tool as the directory that holds recovery-verify.json, INDEX 2 as the file
# itself under another name: the two forms options.recoveriesPath takes.
if [[ "$INDEX" -eq 1 ]]; then
    CASE_REL="./recoveries-cases/${CASE_ID}"
    CASE_FILE="${CASES_DIR}/${CASE_ID}/recovery-verify.json"
else
    CASE_REL="./recoveries-cases/${CASE_ID}-verified.json"
    CASE_FILE="${CASES_DIR}/${CASE_ID}-verified.json"
fi

FAILURES=0
# check <description> <command...>: runs the command (a failing one must not abort under set -e) and
# reports ✅/❌. Use `test`, not `[[ ]]`, for the conditions.
check() {
    local desc="$1"
    shift
    if "$@"; then
        log_info "  ✅ $desc"
    else
        log_error "  ❌ $desc"
        FAILURES=$((FAILURES + 1))
    fi
}

# native_field <file> <field>: a field of the native-token entry of step-c / step-f-checks (strings only:
# amounts exceed jq's double precision, so they are never parsed as numbers).
native_field() {
    jq -r --arg z "$NATIVE_TOKEN" --arg f "$2" \
        '.[] | select(.originNetwork == 0 and (.originTokenAddress | ascii_downcase) == $z) | .[$f] // ""' "$1"
}

# frozen_l2_block: the head of the L2, which must not move (the kit forks at it).
frozen_l2_block() {
    local block
    block="$(cast block-number --rpc-url "$L2_RPC")"
    sleep 3
    if [[ "$(cast block-number --rpc-url "$L2_RPC")" != "$block" ]]; then
        log_error "the L2 is still producing blocks (30-stop_sequencer.sh not run?): the kit needs a stable head"
        exit 1
    fi
    echo "$block"
}

# kit_run_dir <height>: the run of that certificate height in the kit's archive.
kit_run_dir() { echo "${KIT_STATE_URI}/${NETWORK_ID}/$(printf '%010d' "$1")"; }

# kit_store_state <height> <state.json>: stores an Anvil state dump as the run of that height in the kit's
# archive, the way verify.sh --upload does (metadata/anvil-state.json.zst, then archive-manifest.json last).
kit_store_state() {
    local run state="$2" sha size
    run="$(kit_run_dir "$1")"
    [[ ! -e "$run" ]] || { log_error "the kit's archive already has a run at height $1 ($run): it is write-once"; exit 1; }
    mkdir -p "${run}/metadata"
    zstd -q -f "$state" -o "${run}/metadata/anvil-state.json.zst"
    sha="$(sha256sum "$state" | awk '{print $1}')"
    size="$(wc -c <"$state" | tr -d ' ')"
    jq -n --arg sha "$sha" --argjson size "$size" \
        --argjson osize "$(wc -c <"${run}/metadata/anvil-state.json.zst" | tr -d ' ')" \
        '{version: 1, compression: "zstd", info: {tool: "aggkit e2e 52-generate_delta_certificate.sh"},
          files: [{path: "metadata/anvil-state.json", size: $size, sha256: $sha,
                   object: "metadata/anvil-state.json.zst", objectSize: $osize, objectCrc32c: 0}]}' \
        > "${run}/archive-manifest.json"
}

# kit_initial_state: the state after the first certificate, stored as its run in the kit's archive. The kit's
# certificate-to-move.sh writes the move.sh that replays the certificate's exits in order; run on a fork of
# the frozen L2 (the state right before the certificate), it checks each exit's deposit count and that the
# bridge's getRoot() ends equal to the certificate's new_local_exit_root. Then the fork's state is dumped.
kit_initial_state() {
    local work fork_block fork_pid dump_hex
    work="$(mktemp -d)"
    fork_block="$(frozen_l2_block)"
    log_info "🧭 Initial kit state: replay the first certificate (height ${PREV_HEIGHT}) on a fork of the L2 at block ${fork_block}"
    BRIDGE_ADDRESS="$L2_BRIDGE" "${KIT_DIR}/recovery-tx/certificate-to-move.sh" \
        "${PREV_OUTPUT}/exit-certificate-signed.json" --metadata "${PREV_OUTPUT}/step-g-new-local-exit-root.json" \
        > "${work}/move-initial-certificate.sh"
    chmod +x "${work}/move-initial-certificate.sh"
    docker rm -f "zkevm-shadow-fork-${KIT_ANVIL_PORT}" >/dev/null 2>&1 || true
    L2_RPC_URL="$KIT_L2_RPC" ANVIL_PORT="$KIT_ANVIL_PORT" FORK_BLOCK="$fork_block" BLOCK_TIME=1 \
        FORK_LOG="${work}/fork.log" "${KIT_DIR}/setup/fork.sh" >/dev/null 2>&1 &
    fork_pid=$!
    for _ in $(seq 1 120); do
        cast block-number --rpc-url "http://127.0.0.1:${KIT_ANVIL_PORT}" >/dev/null 2>&1 && break
        kill -0 "$fork_pid" 2>/dev/null || { tail -n 20 "${work}/fork.log" >&2; log_error "the kit's fork did not start"; exit 1; }
        sleep 1
    done
    if ! RPC_URL="http://127.0.0.1:${KIT_ANVIL_PORT}" SANDBOX_TIMEOUT="${KIT_SANDBOX_TIMEOUT:-1800}" \
        run_quiet "${KIT_DIR}/recovery-tx/run.sh" "${work}/move-initial-certificate.sh"; then
        docker rm -f "zkevm-shadow-fork-${KIT_ANVIL_PORT}" >/dev/null 2>&1 || true
        log_error "replaying the first certificate on the fork failed"
        exit 1
    fi
    # anvil_dumpState returns the state as hex bytes, gzip-compressed (plain JSON on some versions).
    dump_hex="$(cast rpc anvil_dumpState --rpc-url "http://127.0.0.1:${KIT_ANVIL_PORT}" | jq -r .)"
    if [[ "${dump_hex:2:4}" == "1f8b" ]]; then
        printf '%s' "${dump_hex#0x}" | xxd -r -p | gzip -dc > "${work}/state.json"
    else
        printf '%s' "${dump_hex#0x}" | xxd -r -p > "${work}/state.json"
    fi
    docker rm -f "zkevm-shadow-fork-${KIT_ANVIL_PORT}" >/dev/null 2>&1 || true
    wait "$fork_pid" 2>/dev/null || true
    jq -e 'type == "object" and has("accounts")' "${work}/state.json" >/dev/null \
        || { log_error "anvil_dumpState did not return an Anvil state"; exit 1; }
    kit_store_state "$PREV_HEIGHT" "${work}/state.json"
    rm -rf "$work"
}

# build_kit_case <locked> <destination> <destination key> <amount>: a recovery of the kit, end to end. move.sh: the
# vault owner withdraws everything to the destination, which bridges it to L1 (bridgeAsset). The kit writes
# recovery.json (version 1) from the BridgeEvents on a first run without signatures; then the vault owner and
# the destination sign, prepare-submission.sh packs the .tgz, and verify.sh verifies it and applies it on the
# latest state of the kit's archive, storing the state after it as the next run (--upload). Sets KIT_RECOVERY
# (the case's recovery.json) and KIT_VERIFY (recovery-verify.json). The forks are test forks (--allow-test-fork,
# another bridge): the L2 is not zkEVM mainnet, so the packages are valid for this e2e only.
build_kit_case() {
    local locked="$1" dest="$2" dest_key="$3" amount="$4"
    local case_dir="${KIT_DIR}/cases/${CASE_ID}"
    local work fork_block nonce package rc
    work="$(mktemp -d)"
    fork_block="$(frozen_l2_block)"

    log_info "🧰 Kit case ${CASE_ID}: ${locked} → ${dest} (${amount} wei), L2 fork at block ${fork_block}"
    rm -rf "$case_dir"
    mkdir -p "$case_dir"
    cat > "${case_dir}/move.sh" <<MOVE
#!/bin/bash
# Kit case ${CASE_ID} of the exit_certificate delta e2e: the owner of the Vault releases its ETH to the
# destination, which bridges it to L1.
set -euo pipefail
RPC_URL="\${RPC_URL:-http://127.0.0.1:8545}"
cast rpc anvil_impersonateAccount "${DELTA_VAULT_OWNER_ADDRESS}" --rpc-url "\${RPC_URL}" >/dev/null
cast send --unlocked --from "${DELTA_VAULT_OWNER_ADDRESS}" "${locked}" "withdraw(address,uint256)" "${dest}" "${amount}" \\
    --json --rpc-url "\${RPC_URL}"
cast rpc anvil_impersonateAccount "${dest}" --rpc-url "\${RPC_URL}" >/dev/null
cast send --unlocked --from "${dest}" "${L2_BRIDGE}" \\
    "bridgeAsset(uint32,address,uint256,address,bool,bytes)" 0 "${dest}" "${amount}" "${NATIVE_TOKEN}" true 0x \\
    --value "${amount}" --json --rpc-url "\${RPC_URL}"
MOVE
    chmod +x "${case_dir}/move.sh"
    echo '[]' > "${case_dir}/signatures.json"

    local -a fork_env=(L2_RPC_URL="$KIT_L2_RPC" ANVIL_PORT="$KIT_ANVIL_PORT" FORK_BLOCK="$fork_block" BLOCK_TIME=1
        RPC_URL="http://127.0.0.1:${KIT_ANVIL_PORT}" FORK_LOG="${work}/fork.log" BRIDGE_ADDRESS="$L2_BRIDGE")
    # First run, without signatures: the kit runs move.sh on a fork and writes recovery.json from its
    # BridgeEvents, then stops because nobody signed yet.
    log_info "📝 generate.sh: run move.sh on the fork; the kit writes recovery.json from the BridgeEvents"
    if env "${fork_env[@]}" "${KIT_DIR}/submission/helpers/generate.sh" "$case_dir" \
        --out-dir "${work}/first" --allow-test-fork >"${work}/first.log" 2>&1 </dev/null; then
        log_error "generate.sh passed without any signature: the vault owner and the destination must sign"
        exit 1
    fi
    if [[ ! -f "${case_dir}/recovery.json" ]]; then
        log_error "the kit did not write ${case_dir}/recovery.json:"
        tail -n 30 "${work}/first.log" >&2
        exit 1
    fi

    # The signatures are bound to recovery.json and move.sh, so both are final here. Throwaway keystores.
    nonce="e2e-delta-${INDEX}-$(date -u +%Y%m%d%H%M%S)"
    cast wallet import owner --private-key "$DELTA_VAULT_OWNER_KEY" --unsafe-password pw --keystore-dir "${work}/ks" >/dev/null
    cast wallet import dest --private-key "$dest_key" --unsafe-password pw --keystore-dir "${work}/ks" >/dev/null
    ADDRESS="$DELTA_VAULT_OWNER_ADDRESS" NONCE="$nonce" run_quiet \
        "${KIT_DIR}/ownership-proof/sign-message.sh" "${case_dir}/signatures.json" --keystore "${work}/ks/owner" --password pw
    ADDRESS="$dest" NONCE="$nonce" run_quiet \
        "${KIT_DIR}/ownership-proof/sign-message.sh" "${case_dir}/signatures.json" --keystore "${work}/ks/dest" --password pw

    log_info "📦 prepare-submission.sh (fresh fork, runs move.sh again, packs the .tgz)"
    run_quiet env "${fork_env[@]}" "${KIT_DIR}/submission/prepare-submission.sh" "$case_dir" \
        --allow-test-fork --output-dir "${work}/out" </dev/null
    package="$(find "${work}/out" -maxdepth 1 -name "${CASE_ID}-*.tgz" | sort | tail -n 1)"
    [[ -f "$package" ]] || { log_error "prepare-submission.sh did not produce a .tgz in ${work}/out"; exit 1; }

    log_info "🛂 verify.sh (what Polygon runs: the package, then the case on the latest state; stores the new state)"
    rc=0
    env "${fork_env[@]}" STATE_URI="$KIT_STATE_URI" STATE_NETWORK_ID="$NETWORK_ID" \
        "${KIT_DIR}/submission/verify.sh" "$package" --out-dir "${work}/verified" --upload --allow-test-fork \
        >"${work}/verify.log" 2>&1 </dev/null || rc=$?
    if [[ "$rc" -ne 0 ]]; then
        tail -n 40 "${work}/verify.log" >&2
        log_error "verify.sh failed (exit $rc)"
        exit 1
    fi
    # Keep what the e2e checks outside the kit tree and the tmp work dir.
    mkdir -p "${TMP_DIR}/kit-packages"
    KIT_RECOVERY="${TMP_DIR}/kit-packages/${CASE_ID}-recovery.json"
    KIT_VERIFY="${TMP_DIR}/kit-packages/${CASE_ID}-recovery-verify.json"
    cp "${case_dir}/recovery.json" "$KIT_RECOVERY"
    cp "${work}/verified/recovery-verify.json" "$KIT_VERIFY"
    cp "$package" "${TMP_DIR}/kit-packages/"
    rm -rf "$work"
}

log_info "📝 Delta ${INDEX}: recover ${AMOUNT} wei locked in ${LOCKED} → owner ${OWNER}, chained on ${PREV_OUTPUT}"
if [[ "$INDEX" -eq 1 ]]; then
    rm -rf "$KIT_STATE_URI" "$CASES_DIR"
    kit_initial_state
fi
check "the kit's latest state is the one of the previous certificate (height ${PREV_HEIGHT})" \
    test "$(find "${KIT_STATE_URI}/${NETWORK_ID}" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' | sort | tail -n 1)" = \
         "$(printf '%010d' "$PREV_HEIGHT")"
build_kit_case "$LOCKED" "$OWNER" "$OWNER_KEY" "$AMOUNT"
mkdir -p "$(dirname "$CASE_FILE")"
cp "$KIT_VERIFY" "$CASE_FILE"
CASE_HASH="$(jq -r '.metadata.case_hash' "$KIT_VERIFY")"
CASE_DEPOSIT_COUNT="$(jq -r '.outputs[0].deposit_count' "$KIT_VERIFY")"

PREVIOUS_RUN="$PREV_OUTPUT_REL"
if [[ -n "${ARCHIVE_URI_BASE:-}" ]]; then
    PREVIOUS_RUN="${ARCHIVE_URI_BASE%/}/${NETWORK_ID}/$(printf '%010d' "$PREV_HEIGHT")"
    log_info "📥 previousRun from the archive: $PREVIOUS_RUN"
fi
jq --arg prev "$PREVIOUS_RUN" --arg exits "$DELTA_EXITS_REL" --arg out "$DELTA_OUTPUT_REL" --arg case "$CASE_REL" '
    .options.deltaMode = true
    | .options.previousRun = $prev
    | .options.deltaExitsFile = $exits
    | .options.recoveriesPath = $case
    | .options.outputDir = $out
' "$BASE_CONFIG" > "$DELTA_CONFIG"
rm -rf "$DELTA_OUTPUT"

if [[ ! -x "$BINARY" ]]; then
    log_info "🛠️ Build exit_tool"
    pushd "$AGGKIT_DIR" >/dev/null
    run_quiet make build-exit_certificate
    popd >/dev/null
fi

# --- 1. recoveries: verified case → delta exits file + updated balance state ---
log_info "🔎 Checking the kit's verification of the case"
check "recovery.json (version 1) has one Transfer of $AMOUNT wei to $OWNER on L1, paid by $LOCKED" \
    jq -e --arg a "$AMOUNT" --arg d "$OWNER" --arg l "$LOCKED" --arg z "$NATIVE_TOKEN" '
        .version == 1 and (.outputs | length == 1)
        and (.outputs[0] | .leaf_type == "Transfer" and .amount == $a and .destination_network == 0
             and (.destination_address | ascii_downcase) == ($d | ascii_downcase)
             and (.token_info.origin_token_address | ascii_downcase) == $z)
        and (.origin_SC_funds | length == 1) and ((.origin_SC_funds[0].address | ascii_downcase) == ($l | ascii_downcase))
        and .origin_SC_funds[0].tokens == [{token_info: {origin_network: 0, origin_token_address: $z}, amount: $a}]' \
        "$KIT_RECOVERY" >/dev/null
check "recovery-verify.json is recovery.json plus each output's deposit_count and metadata.case_hash" \
    test "$(jq -S 'del(.metadata) | .outputs |= map(del(.deposit_count))' "$KIT_VERIFY")" = "$(jq -S . "$KIT_RECOVERY")"
check "the case hash is 64 hex chars ($CASE_HASH) and the output has a deposit_count ($CASE_DEPOSIT_COUNT)" \
    bash -c '[[ "$1" =~ ^[0-9a-f]{64}$ && "$2" =~ ^[0-9]+$ ]]' _ "$CASE_HASH" "$CASE_DEPOSIT_COUNT"
check "verify.sh stored the state after the case as the run of this delta's height ($((PREV_HEIGHT + 1)))" \
    test -f "$(kit_run_dir "$((PREV_HEIGHT + 1))")/archive-manifest.json"

PREV_PENDING="$(native_field "${PREV_STATE}/step-c-sc-locked-values.json" pendingSCLockedBalance)"
PREV_CERT_AMOUNT="$(native_field "${PREV_STATE}/step-f-checks.json" certificateAmount)"
PREV_SKIPPED="$(native_field "${PREV_STATE}/step-f-checks.json" skippedSCLockedAmount)"
PREV_STATE_HASH="$(sha256sum "${PREV_STATE}/step-c-sc-locked-values.json" "${PREV_STATE}/step-f-checks.json")"
if [[ "$INDEX" -eq 1 ]]; then
    TOTAL_LOCKED="$(echo "$DELTA_SC_LOCKED_AMOUNT_1 + $DELTA_SC_LOCKED_AMOUNT_2" | bc)"
    check "the first certificate left behind at least both locked amounts (pending $PREV_PENDING >= $TOTAL_LOCKED)" \
        test "$(echo "$PREV_PENDING >= $TOTAL_LOCKED" | bc)" = 1
fi

log_info "🧾 Apply the recovery (--step recoveries)"
run_quiet "$BINARY" --config "$DELTA_CONFIG" --step recoveries

DELTA_EXITS="${RECOVERIES_OUT}/delta-exits.json"
for f in "$DELTA_EXITS" "${RECOVERIES_OUT}/step-c-sc-locked-values.json" "${RECOVERIES_OUT}/step-f-checks.json" \
         "${RECOVERIES_OUT}/step-0-lbt.json" "${RECOVERIES_OUT}/recoveries-applied.json" \
         "${RECOVERIES_OUT}/recoveries-sc-funds.json" "${RECOVERIES_OUT}/recoveries-report.md"; do
    [[ -f "$f" ]] || { log_error "recoveries output not found: $f"; exit 1; }
done

log_info "🔎 Checking the recoveries output of delta ${INDEX}"
check "delta-exits.json has exactly the new exit" \
    jq -e '.bridge_exits | length == 1' "$DELTA_EXITS" >/dev/null
check "the exit is $AMOUNT wei of the native token to the owner $OWNER on L1" \
    jq -e --arg a "$AMOUNT" --arg d "$OWNER" --arg z "$NATIVE_TOKEN" '
        .bridge_exits[0] | .amount == $a and (.dest_address | ascii_downcase) == ($d | ascii_downcase)
        and .dest_network == 0 and .token_info.origin_network == 0
        and (.token_info.origin_token_address | ascii_downcase) == $z' "$DELTA_EXITS" >/dev/null
check "step C: pendingSCLockedBalance went down by exactly $AMOUNT" \
    test "$(native_field "${RECOVERIES_OUT}/step-c-sc-locked-values.json" pendingSCLockedBalance)" = \
         "$(echo "$PREV_PENDING - $AMOUNT" | bc)"
check "step C: recoveredSCLockedBalance is the total recovered so far ($RECOVERED_SO_FAR)" \
    test "$(native_field "${RECOVERIES_OUT}/step-c-sc-locked-values.json" recoveredSCLockedBalance)" = "$RECOVERED_SO_FAR"
check "step F: certificateAmount went up by $AMOUNT" \
    test "$(native_field "${RECOVERIES_OUT}/step-f-checks.json" certificateAmount)" = "$(echo "$PREV_CERT_AMOUNT + $AMOUNT" | bc)"
check "step F: skippedSCLockedAmount went down by $AMOUNT" \
    test "$(native_field "${RECOVERIES_OUT}/step-f-checks.json" skippedSCLockedAmount)" = "$(echo "$PREV_SKIPPED - $AMOUNT" | bc)"
check "the ledger holds one entry per applied case ($INDEX), the last one this case at deposit count $CASE_DEPOSIT_COUNT" \
    jq -e --argjson n "$INDEX" --arg h "$CASE_HASH" --argjson dc "$CASE_DEPOSIT_COUNT" \
        'length == $n and .[-1].caseHash == $h and .[-1].depositCount == $dc and .[-1].version == 1' \
        "${RECOVERIES_OUT}/recoveries-applied.json" >/dev/null
check "recoveries-sc-funds.json: ${LOCKED} has given $AMOUNT" \
    jq -e --arg l "$LOCKED" --arg a "$AMOUNT" \
        'any(.[]; (.contract | ascii_downcase) == ($l | ascii_downcase) and .recovered == $a)' \
        "${RECOVERIES_OUT}/recoveries-sc-funds.json" >/dev/null
check "the previous run's balance files were not modified" \
    test "$PREV_STATE_HASH" = "$(sha256sum "${PREV_STATE}/step-c-sc-locked-values.json" "${PREV_STATE}/step-f-checks.json")"

# Deterministic: regenerating from the same previous state gives the same files. It goes to ANOTHER output dir:
# re-running into the same one is refused (it would overwrite the state), which is checked right after.
FIRST_HASH="$(sha256sum "$DELTA_EXITS" "${RECOVERIES_OUT}/step-c-sc-locked-values.json" "${RECOVERIES_OUT}/step-f-checks.json")"
RERUN_OUTPUT_REL="./output-kurtosis-delta-${INDEX}-rerun"
RERUN_CONFIG="${TMP_DIR}/exit_certificate-kurtosis-delta-${INDEX}-rerun.json"
rm -rf "${TMP_DIR}/output-kurtosis-delta-${INDEX}-rerun"
jq --arg out "$RERUN_OUTPUT_REL" '.options.outputDir = $out' "$DELTA_CONFIG" > "$RERUN_CONFIG"
run_quiet "$BINARY" --config "$RERUN_CONFIG" --step recoveries
RERUN_OUT="${TMP_DIR}/output-kurtosis-delta-${INDEX}-rerun/recoveries"
check "regenerating --step recoveries from the same state gives identical files" \
    test "$FIRST_HASH" = "$(sha256sum "${RERUN_OUT}/delta-exits.json" "${RERUN_OUT}/step-c-sc-locked-values.json" "${RERUN_OUT}/step-f-checks.json" | sed "s#${RERUN_OUT}#${RECOVERIES_OUT}#")"
RERUN_LOG="$(mktemp)"
if "$BINARY" --config "$DELTA_CONFIG" --step recoveries >"$RERUN_LOG" 2>&1; then
    RERUN_RC=0
else
    RERUN_RC=$?
fi
check "re-running --step recoveries into the same output dir is refused (it would overwrite the state)" \
    bash -c '[[ "$1" -ne 0 ]] && grep -q -- "already holds the recoveries" "$2"' _ "$RERUN_RC" "$RERUN_LOG"
check "... and the first output is left as it was" \
    test "$FIRST_HASH" = "$(sha256sum "$DELTA_EXITS" "${RECOVERIES_OUT}/step-c-sc-locked-values.json" "${RECOVERIES_OUT}/step-f-checks.json")"
rm -f "$RERUN_LOG"
rm -rf "${TMP_DIR}/output-kurtosis-delta-${INDEX}-rerun"

# recoveries_on <name> <recoveriesPath> <expected text>: runs --step recoveries on another case (another output
# dir, chained on the same previous run). With a text, it must fail with it and write nothing; with "", it must
# succeed (an already applied case: nothing to apply) and write nothing either.
recoveries_on() {
    local name="$1" case_path="$2" expect="$3" config log rc
    config="${TMP_DIR}/exit_certificate-kurtosis-delta-${INDEX}-${name}.json"
    rm -rf "${TMP_DIR}/output-kurtosis-delta-${INDEX}-${name}"
    jq --arg case "$case_path" --arg out "./output-kurtosis-delta-${INDEX}-${name}" \
        '.options.recoveriesPath = $case | .options.outputDir = $out' "$DELTA_CONFIG" > "$config"
    log="$(mktemp)"
    if "$BINARY" --config "$config" --step recoveries >"$log" 2>&1; then rc=0; else rc=$?; fi
    if [[ -n "$expect" ]]; then
        check "$name: the step fails ('$expect')" \
            bash -c '[[ "$1" -ne 0 ]] && grep -q -- "$2" "$3"' _ "$rc" "$expect" "$log"
    else
        check "$name: the step succeeds" test "$rc" -eq 0
    fi
    check "$name: ... and nothing is written" test ! -e "${TMP_DIR}/output-kurtosis-delta-${INDEX}-${name}/recoveries"
    rm -f "$log" "$config"
    rm -rf "${TMP_DIR}/output-kurtosis-delta-${INDEX}-${name}"
}

# Negative tests: cases that must NOT be applied make the step fail and write nothing.
NEG_DIR="${TMP_DIR}/recoveries-cases-negative-${INDEX}"
rm -rf "$NEG_DIR"
mkdir -p "$NEG_DIR"
if [[ "$INDEX" -eq 1 ]]; then
    # More than what is left pending (another case hash, origin_SC_funds consistent with it).
    TOO_MUCH="$(echo "$PREV_PENDING + 1" | bc)"
    jq --arg a "$TOO_MUCH" '.metadata.case_hash = ("ab" * 32) | .outputs[0].amount = $a
        | .origin_SC_funds[0].tokens[0].amount = $a' "$KIT_VERIFY" > "${NEG_DIR}/too-much.json"
    recoveries_on negative-too-much "./recoveries-cases-negative-${INDEX}/too-much.json" "exceeds pendingSCLockedBalance"
else
    # Case 1 again, as verified: already in the ledger (delta 1), so there is nothing to apply.
    recoveries_on case-1-again "./recoveries-cases/kurtosis-delta-1" ""
    # Case 1 packaged again (another case hash): the same recovery is refused.
    jq '.metadata.case_hash = ("cd" * 32)' "${TMP_DIR}/kit-packages/kurtosis-delta-1-recovery-verify.json" \
        > "${NEG_DIR}/case-1-repackaged.json"
    recoveries_on negative-repackaged "./recoveries-cases-negative-${INDEX}/case-1-repackaged.json" \
        "is already in the recoveries ledger under case hash"
    # This case as if verified on an older state: its deposit count is taken.
    jq '.outputs[0].deposit_count -= 1' "$KIT_VERIFY" > "${NEG_DIR}/stale.json"
    recoveries_on negative-stale "./recoveries-cases-negative-${INDEX}/stale.json" "but this exit gets deposit count"
fi
# A directory without recovery-verify.json (the case is one level down): not searched.
mkdir -p "${NEG_DIR}/nested/${CASE_ID}"
cp "$KIT_VERIFY" "${NEG_DIR}/nested/${CASE_ID}/recovery-verify.json"
recoveries_on negative-nested "./recoveries-cases-negative-${INDEX}/nested" "no recovery-verify.json in it"
rm -rf "$NEG_DIR"

if [[ "$FAILURES" -ne 0 ]]; then
    log_error "$FAILURES recoveries check(s) failed for delta ${INDEX} (output: $RECOVERIES_OUT)"
    exit 1
fi

# --- 2. the delta certificate from the delta exits file the recoveries step wrote ---
log_info "🌇 Generate the delta certificate"
run_quiet "$BINARY" --config "$DELTA_CONFIG"

log_info "📤 Submit the delta certificate and wait for L1 settlement"
run_quiet "$BINARY" --config "$DELTA_CONFIG" --step submit,wait

# --- 3. verification ---
SIGNED="${DELTA_OUTPUT}/exit-certificate-signed.json"
FULL="${DELTA_OUTPUT}/exit-certificate-full.json"
MANIFEST="${DELTA_OUTPUT}/delta-manifest.json"
WAIT="${DELTA_OUTPUT}/step-wait-result.json"
for f in "$SIGNED" "$FULL" "$MANIFEST" "$WAIT" "${DELTA_OUTPUT}/step-g-l2bridgesyncerlite.sqlite"; do
    [[ -f "$f" ]] || { log_error "delta output not found: $f"; exit 1; }
done

log_info "🔎 Checking delta ${INDEX} against the previous run"
PREV_LER="$(jq -r '.new_local_exit_root' "$PREV_CERT")"
PREV_EXITS="$(jq '.bridge_exits | length' "$PREV_CERT")"
DELTA_LER="$(jq -r '.new_local_exit_root' "$SIGNED")"

# agglayertypes.CertificateStatus is serialized as its number (Settled = 4) in step-wait-result.json.
check "the delta certificate settled" \
    jq -e '.finalStatus == 4 or .finalStatus == "Settled"' "$WAIT" >/dev/null
check "height is the previous height + 1 ($((PREV_HEIGHT + 1)))" \
    jq -e --argjson h "$((PREV_HEIGHT + 1))" '.height == $h' "$SIGNED" >/dev/null
check "prev_local_exit_root is the previous new_local_exit_root ($PREV_LER)" \
    jq -e --arg ler "$PREV_LER" '.prev_local_exit_root == $ler' "$SIGNED" >/dev/null
check "new_local_exit_root changed ($DELTA_LER)" test "$DELTA_LER" != "$PREV_LER"
check "the delta certificate carries only the new exit" \
    jq -e '.bridge_exits | length == 1' "$SIGNED" >/dev/null
check "the delta exit is the recovery: $AMOUNT wei to $OWNER" \
    jq -e --arg a "$AMOUNT" --arg d "$OWNER" \
        '.bridge_exits[0] | .amount == $a and (.dest_address | ascii_downcase) == ($d | ascii_downcase)' "$SIGNED" >/dev/null

check "the full certificate carries every exit (previous $PREV_EXITS + 1)" \
    jq -e --argjson n "$((PREV_EXITS + 1))" '.bridge_exits | length == $n' "$FULL" >/dev/null
check "the full certificate has the latest new_local_exit_root" \
    jq -e --arg ler "$DELTA_LER" '.new_local_exit_root == $ler' "$FULL" >/dev/null
check "the previous exits are untouched and keep their order (same leaf indexes)" \
    diff <(jq -S ".bridge_exits[0:${PREV_EXITS}]" "$FULL") <(jq -S '.bridge_exits' "$PREV_CERT")

check "delta-manifest.json links the roots before/after" \
    jq -e --arg b "$PREV_LER" --arg a "$DELTA_LER" '.rootBefore == $b and .rootAfter == $a' "$MANIFEST" >/dev/null
check "delta-manifest.json: the added leaves come after the previous ones" \
    jq -e --argjson n "$PREV_EXITS" '.firstDepositCount >= $n' "$MANIFEST" >/dev/null
check "the exit got the deposit count the kit verified it at ($CASE_DEPOSIT_COUNT)" \
    jq -e --argjson dc "$CASE_DEPOSIT_COUNT" '.firstDepositCount == $dc and .lastDepositCount == $dc' "$MANIFEST" >/dev/null
if [[ -n "${ARCHIVE_URI_BASE:-}" ]]; then
    check "delta-manifest.json records the archive of the previous run ($PREVIOUS_RUN)" \
        jq -e --arg u "$PREVIOUS_RUN" '.previousRunArchive == $u and (.previousRunArchiveManifestSha256 | length == 64)' \
            "$MANIFEST" >/dev/null
fi

if [[ "$FAILURES" -ne 0 ]]; then
    log_error "$FAILURES check(s) failed for delta ${INDEX} (output: $DELTA_OUTPUT)"
    exit 1
fi
log_info "✅ Delta ${INDEX} (recovery of ${LOCKED}) generated, settled and chained on the previous certificate"
