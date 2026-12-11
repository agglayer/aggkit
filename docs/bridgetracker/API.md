# API
The API is going to be an API REST: 
GET /tracker/v1/network/{network_id}/tx/{tx_hash}
GET /tracker/v1/activity/from/{from_address}
GET /tracker/v1/activity/txn_sender/{txn_sender}
GET /tracker/v1/bridge-address
GET /tracker/v1/bridge-address/{network_id}
GET /tracker/v1/health

In addition to the REST endpoint, a WebSocket endpoint is provided to receive bridge status updates as they happen (see [WebSocket](#websocket)).

Request (BridgeRequest):

| param | location | type | mandatory | desc |
| ------|----------|------|-----------|------|
| network_id | path | uint32 | yes | network where the bridge transaction was sent (0 -> Mainnet) |
| tx_hash | path | Hash | yes | hash of the transaction that created the bridge (bridgeAsset or bridgeMessage) |
| log_index | query | uint32 | no | index of the `BridgeEvent` log to track (the bridge's `bridge_status.log_index`, i.e. bridge-service `block_pos`). Only needed when the tx emitted several `BridgeEvent`s (see [Transactions with several bridges](#transactions-with-several-bridges)) |
| flush_cache | query | bool | no | developer mode only (`[Tracker] DeveloperMode = true`): `true` discards whatever the tracker already has for this tx (and `log_index`) first. A debugging aid: with developer mode off (the default) it is ignored and the request is served normally |

## Behavior

Calling this endpoint **adds the bridge to the list of supervised bridges** (if it was not already being tracked). It always returns:

- `200 OK` — the body is a [TrackingData](#trackingdata). `tracking_status` is `registered` and `bridge_status`/`step_index`/`all_steps` are `null` until the tracker resolves the bridge; from then on `tracking_status` mirrors the bridge's lifecycle (`running`/`error`/`finished`) and those fields carry the full picture (see [BridgeStatus](#bridgestatus)). If the tracker instead gives up trying to resolve the bridge at all — the transaction **does not exist on the network or is not a bridge transaction** (no `BridgeEvent`) — `tracking_status` becomes `error`, `bridge_status`/`step_index`/`all_steps` stay `null` forever, and `error` carries why (see [ErrorStep](#errorstep)). That determination is asynchronous, so a tx may answer with `tracking_status: registered` on the first few polls and `error` only once the tracking engine gives up. When polling, the client keeps calling the endpoint until `tracking_status` moves off `registered`. Over the [WebSocket](#websocket) no polling is needed: every `status` message carries the same `TrackingData`, and the client just watches it evolve.
  - **First-registration head start**: the very first time a tx is registered, the tracker wakes its resolution engine immediately instead of waiting for the next poll round, and this request waits up to `RegisterResolveTimeout` (default `3s`, configurable, `0` disables the wait) for that attempt to land. So the very first response has a real chance of already carrying real progress instead of the bare `registered` state — though it may still come back `registered` if resolution takes longer than the timeout. A lookup of an already-registered tx never waits, regardless of this setting.
- `400 Bad Request` — invalid parameters (`network_id` not a uint32, `tx_hash` not a valid hash, `log_index` present but not a uint32): the body is an [ErrorData](#errordata). Nothing is registered.

### Transactions with several bridges

One transaction can create several bridges, e.g. a router or multicall performing two bridge calls: its receipt carries one canonical `BridgeEvent` log per bridge, each with its own `deposit_count`. The tracker tracks **one bridge at a time**, identified by the log index of its `BridgeEvent`:

- With `log_index`, the request tracks exactly that bridge. If the tx has no canonical `BridgeEvent` at that index, the tracker gives up on it (`tracking_status: error`, `error.error_type` permanent) and `error.description` lists the log indexes that do hold one.
- Without `log_index`, a tx with a single `BridgeEvent` is tracked exactly as before. A tx with several fails the same way, permanently, with a description listing the candidate log indexes, instead of reporting the first bridge's status for all of them. Repeat the request with one of them as `log_index`.

Each `log_index` (and the request without it) is a separate entry in the supervised list, with its own snapshot. The [Activity](#activity) endpoint's `includeTracking` always tracks each bridge by its own log index, so two bridges of the same tx get two independent `tracking` objects.

## Response types

Implemented in `aggkit/bridgetracker/types/` (`status.go`, `tracking.go`, `health.go`, `websocket.go`), except `TrackingData` itself, which lives in `aggkit/bridgetracker/api/tracking_data.go` — it's the only place that constructs it.

Most enum fields are serialized as a **bare string** (`tracking_status`, `bridge_type`,
`event.leaf_type`, `step_name`, `status`), with the exact value set given per field below. Only
two fields follow a different, numeric convention: `error_type` (in [ErrorStep](#errorstep)) and
`status` (in [CertificateData](#certificatedata)) are serialized as their numeric value **plus** a
companion `<field>_string` field carrying the string representation — that companion is a regular
struct field, auto-populated from the numeric value when the structure is marshaled to JSON.
There is no general rule: check the field's type in the tables below.

Optional fields that use Go's `omitempty` tag (e.g. `start_date`, `end_date`, `result`, `error` on
a step, or `settlement_tx_hash`/`error` on `CertificateData`) are **omitted from the JSON
altogether** when not applicable, not serialized as `null`. `TrackingData.bridge_status`/
`step_index`/`all_steps`/`error` are the exception: those are always present in the response,
explicitly `null` while not applicable, precisely so clients can poll on their presence.

All JSON field names use `snake_case` (they are listed below exactly as they appear on the wire).

## TrackingData

Body of every REST response (always `200 OK`) and of every WebSocket `status` message: the bridge is registered in the supervised list, and `bridge_status`/`step_index`/`all_steps` carry its resolved status once the tracker has it — or `error` carries why the tracker gave up trying to resolve it at all.

| field | type | desc |
| ------|------|------|
| tracking_status | string | bare string, one of `"registered"` (added to the supervised list, `bridge_status`/`step_index`/`all_steps`/`error` still `null`), `"running"` (resolved, alive), `"error"` (either a step reached an error on an otherwise-resolved bridge, or the tracker gave up resolving the bridge at all — see `error`), `"finished"` (resolved, reached `Claimed` and the claim's block is final: `claim_status` is `"claimed_finalized"`). A bridge claimed with a claim that is not final yet is still `"running"`: a reorg can move it back |
| claim_status | string | bare string, one of `"pending"`, `"readyToClaim"`, `"claimed"`, `"claimed_finalized"`, `"error"` — a simplified claim-readiness summary, computed the same moment as the rest of the response: `"error"` whenever `tracking_status` is `"error"` (this takes priority over everything else); otherwise `"readyToClaim"` if the current step (per `step_index`) is `WaitingClaim`, `"claimed"` if it is `Claimed` (whether that step is `done` or still `inProgress`: `Claimed` only becomes the current step once the destination bridge contract's `isClaimed()` reports the claim, and it stays `inProgress` until the destination's bridge service lists the claim record, so the tracker reports `"claimed"` at the same moment as the activity endpoint); `"pending"` for every other step, including while `tracking_status` is still `"registered"`. `"claimed_finalized"` is `"claimed"` once the claim's block can no longer be reorged out: it is **the only final state**, whereas `"claimed"` can still go back to `"readyToClaim"` or `"pending"` (see [claim_status states](#claim_status-states)). For most clients this is all that's needed to know whether the bridge can be claimed — `tracking_status`/`all_steps` remain for anything that needs the full detail |
| network_id | uint32 | network of the request |
| tx_hash | Hash | transaction hash of the request |
| log_index | uint32 | the `log_index` of the request (in activity results, the bridge's own log index); omitted for a request without `log_index` |
| bridge_status | *BridgeStatus | `null` while tracking_status is `registered`, and forever `null` if the tracker gives up resolving the bridge (`error` is set instead); see [BridgeStatus](#bridgestatus) |
| step_index | *int | `null` under the same conditions as `bridge_status`; from then on, the index into `all_steps` of the step that explains `tracking_status`: the step in progress when `running` (or, if none is in progress, the first step still `pending`), the step in error when `error`, or the last step (`Claimed`) once every step is done (`finished`, or `running` while the claim is not final yet) |
| all_steps | BridgeStepPath [] | `null` under the same conditions as `bridge_status`; from then on, all expected steps of the bridge's route — GER/LER, certificate and claim data are reported per step in each entry's `result` (see [StepResult](#stepresult)) |
| error | *ErrorStep | `null` unless the tracker gave up trying to resolve the bridge at all (e.g. the tx does not exist on the network or is not a bridge transaction); see [ErrorStep](#errorstep). Unrelated to per-step errors, which live in `all_steps[i].error` instead |

### claim_status states

`claim_status` is the same on the tracker (`TrackingData.claim_status`) and on each Activity item (`ActivityItem.claim_status`). Everything but `claimed_finalized` is tentative: a reorg of the chain where the data lives can still move the bridge back.

```mermaid
stateDiagram-v2
    [*] --> pending: bridge sent on origin network

    pending --> readyToClaim: GER and L1 info tree leaf available
    readyToClaim --> claimed: claim tx included on destination
    pending --> claimed: claim tx seen on destination before the GER or leaf is indexed
    claimed --> claimed_finalized: claim block finalized
    claimed_finalized --> [*]

    readyToClaim --> pending: reorg removes GER or leaf
    claimed --> readyToClaim: reorg removes claim tx
    claimed --> pending: reorg removes GER or leaf and claim tx

    pending --> error: isClaimed call fails
    readyToClaim --> error: isClaimed call fails
    claimed --> error: isClaimed call fails
    error --> pending: check works again
    error --> readyToClaim: check works again
    error --> claimed: check works again

    note right of claimed_finalized: Final state, not subject to reorgs
```

- `claimed_finalized` never changes again. A client can stop polling a bridge once it reads it.
- `claimed` is **not** final. A client that stops at `claimed` can be wrong after a reorg: the bridge can go back to `readyToClaim` (the claim tx was removed) or to `pending` (the GER or the L1 info tree leaf was removed as well).
- `error` is not final either: it clears as soon as the failing check works again.
- `claimed` comes from the destination bridge contract's `isClaimed()` on both endpoints, which share the result (see [Shared claim state](../bridgetracker.md#shared-claim-state-tracker-and-activity)): the activity endpoint asks it on every background refresh, the tracker reuses an answer up to `ClaimStateTTL` old, and each side re-evaluates the bridge right away when the other sees the claim appear or disappear. On the tracker a bridge can go from `pending` straight to `claimed` (the steps it could not verify yet are `skipped`), and it is `claimed` while its `Claimed` step is still `inProgress` because the destination's bridge service has not indexed the claim record.
- Clients that decode `claim_status` into a closed set of values must accept `claimed_finalized` (added in `api_revision` 7).

On the tracker, until the claim is final every tick re-checks what a reorg can undo (the origin bridge block, the claim, and at `readyToClaim` the GER injection and the L1 info leaf) and moves the bridge back when one is gone; a WebSocket subscriber receives those backward moves like any other change. A transient failure of those checks (an RPC error, or a bridge service answering `503` while it resolves a reorg) never moves the bridge back. Which calls are made and when: see [Reorgs](../bridgetracker.md#reorgs-re-evaluation-and-backward-transitions).

> **Availability.** `claimed_finalized`, `finalized`, `block_finalized` and `revision` are part of the contract since `api_revision` 7, and all of them are populated. `api_revision` 8 adds the `ETag` / `If-None-Match` support of the activity endpoint (see [Conditional requests](#conditional-requests-etag-and-304)); nothing else changes. `api_revision` 9 adds the `GET /activity/txn_sender/{txn_sender}` endpoint and the optional top-level `txn_sender` field of [ActivityResponse](#activityresponse) (see [Activity](#activity)); `GET /activity/from/{from_address}` is unchanged.
> - Activity endpoint: an item becomes `claimed_finalized` / `finalized` once the bridge's block (origin network) and the claim's block (destination network) are both final, and `revision` is kept up to date (agglayer/aggkit#1968, #1969).
> - Tracker endpoints ([TrackingData](#trackingdata)): `claim_status` becomes `claimed_finalized` once the claim's block is final, and `bridge_status.block_finalized` follows the origin bridge block (agglayer/aggkit#1970).

Example (unresolved, just registered):

```json
{
  "tracking_status": "registered",
  "claim_status": "pending",
  "network_id": 1,
  "tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000001",
  "bridge_status": null,
  "step_index": null,
  "all_steps": null,
  "error": null
}
```

Example (resolved, one step in progress — trimmed to two `all_steps` entries for brevity; a real
response carries every step of the bridge's route):

```json
{
  "tracking_status": "running",
  "claim_status": "pending",
  "network_id": 1,
  "tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000001",
  "bridge_status": {
    "bridge_type": "L2->L1",
    "block_number": 1000,
    "log_index": 2,
    "block_timestamp": 1700000000,
    "block_finalized": false,
    "event": {
      "leaf_type": "Asset",
      "origin_network": 1,
      "origin_address": "0x0000000000000000000000000000000000000020",
      "destination_network": 0,
      "destination_address": "0x0000000000000000000000000000000000000030",
      "amount": "100",
      "deposit_count": 7
    }
  },
  "step_index": 1,
  "all_steps": [
    {
      "step_index": 0,
      "step_name": "WaitingLERUpdate",
      "status": "done",
      "start_date": "2026-08-10T10:00:00Z",
      "end_date": "2026-08-10T10:00:05Z",
      "result": {
        "network_id": 1,
        "ler": "0x000000000000000000000000000000000000000000000000000000000000000b",
        "block_number": 998
      }
    },
    {
      "step_index": 1,
      "step_name": "PendingInclusion",
      "status": "inProgress",
      "start_date": "2026-08-10T10:00:05Z"
    }
  ],
  "error": null
}
```

## BridgeStatus

`BridgeStatus` is not flat: the facts taken directly off the on-chain `BridgeEvent` log
(leaf type, origin/destination, amount, deposit count) nest under an `event` object
([BridgeEventData](#bridgeeventdata)); `bridge_status` itself only carries the direction and the
block-level context (block number/index/timestamp) around that event.

| field | type | desc |
| ------|------|------|
| bridge_type | string | bare string, one of `"L1->L2"`, `"L2->L1"`, `"L2->L2"` |
| block_number | uint64 | block, on the origin network, where the `BridgeEvent` (`bridgeAsset`/`bridgeMessage`) was emitted |
| log_index | uint32 | position of the `BridgeEvent` log within `block_number` |
| block_timestamp | uint64 | timestamp of the block, on the origin network, where the `BridgeEvent` was emitted |
| block_finalized | bool | `true` once `block_number` is final on the origin network, i.e. it can no longer be removed by a reorg; `false` while it is not final yet (or not known). **Always present** (never omitted), so a client keeps polling until it turns `true`. Set once the tracker proves the bridge tx final in `block_number` (receipt in that block, at or below the configured finalized block), or once the claim is final, which implies it; it never goes back to `false`. While it is `false`, the tracker re-checks on every tick that the origin block is still canonical |
| event | BridgeEventData | facts unpacked directly from the on-chain `BridgeEvent` log, see [BridgeEventData](#bridgeeventdata) |

### BridgeEventData

| field | type | desc |
| ------|------|------|
| leaf_type | string | bare string, one of `"Asset"` (`bridgeAsset`), `"Message"` (`bridgeMessage`) |
| origin_network | uint32 | network where the bridged asset originates from |
| origin_address | Address | address of the asset on the origin network |
| destination_network | uint32 | network the bridge exits to (0 -> Mainnet) |
| destination_address | Address | address that receives the asset on the destination network |
| amount | string | amount of the asset being bridged, as a **decimal string** (not a JSON number) — avoids precision loss on wei-scale amounts in clients that decode numbers as `float64` (e.g. JavaScript) |
| deposit_count | uint32 | index of the bridge leaf in the origin exit tree |

Example (`TrackingData.bridge_status` once resolved):

```json
{
  "bridge_type": "L2->L1",
  "block_number": 1000,
  "log_index": 2,
  "block_timestamp": 1700000000,
  "block_finalized": false,
  "event": {
    "leaf_type": "Asset",
    "origin_network": 1,
    "origin_address": "0x0000000000000000000000000000000000000020",
    "destination_network": 0,
    "destination_address": "0x0000000000000000000000000000000000000030",
    "amount": "100",
    "deposit_count": 7
  }
}
```

## BridgeStepPath
| field | type | desc |
| ------|------|------|
| step_index | int | this step's position within the parent `TrackingData.all_steps` list |
| step_name | string | bare string, one of `"WaitingGERUpdate"`, `"WaitingLERUpdate"`, `"PendingInclusion"`, `"CertificatePending"`, `"WaitL1SettledGER"`, `"WaitingL1InfoLeafAvailable"`, `"WaitingGERInjection"`, `"WaitingClaim"`, `"Claimed"` |
| status | string | bare string, one of `"pending"`, `"inProgress"`, `"done"`, `"error"`, `"skipped"`. `"skipped"`: a step before `Claimed` the tracker had not verified when it saw the bridge claimed on-chain (see [Bridges already claimed](../bridgetracker.md#bridges-already-claimed-skipped-steps)). While the claim is not final, `WaitingGERInjection` and `WaitingL1InfoLeafAvailable` are filled in later (`"skipped"` → `"done"`, with their real `result` and dates) as the destination's bridge service reports them; the certificate/settlement steps of routes leaving an L2 stay `"skipped"`. `WaitingClaim` is `"done"` as soon as the claim is seen. A `"skipped"` step never becomes the current one: `step_index` stays at `Claimed` |
| start_date | *time.Time | **omitted** (no key) while `nil`, not serialized as `null`. Prefers a deterministic on-chain fact where one exists (the step's own block, or — for the first step of the route — the origin deposit's own block); otherwise chained from the previous step's own `end_date`, so a route reads as one continuous timeline *within* a single step's own chain of causality. Not necessarily present: `null` for a step that was skipped without ever starting (see `status`) |
| end_date | *time.Time | **omitted** (no key) while `nil`, not serialized as `null`. Prefers a deterministic on-chain fact where the step's own resolver can produce one (see [StepResult](#stepresult) per step); falls back to the instant the tracker checked and found it complete otherwise — `error` (type `"warning"`) explains which case applies when it isn't deterministic. **Not guaranteed monotonic across steps**: `WaitingGERInjection`'s `start_date` is an L1 block's timestamp while its own `end_date` is an L2 block's — two different chains' clocks — and `Claimed`'s dates come from its own claim tx, which can predate `WaitingClaim`'s `end_date` (always the check time) for a bridge registered after it was already claimed. Only the route's own two endpoints (the very first `start_date`, the very last `end_date`) are guaranteed correctly ordered; do not assume `end_date >= start_date` for a given step, or that one step's dates fall entirely after the previous step's |
| expected_duration | *Duration | reserved for a future per-step protocol duration estimate; serializes as a human-readable string (e.g. `"5m0s"`) when set, **omitted** otherwise — no resolver currently populates it, so it never appears on the wire today; do not rely on it |
| result | *StepResult | data produced by the step once it completes; its shape depends on `step_name` (see [StepResult](#stepresult)). **Omitted** (no key) until the step produces it, and for steps without a result |
| error | *ErrorStep | error details when `status` is `"error"` (a real failure), or — with `error_type` `"warning"` — an explanation for a step whose `status` is `"done"` but that could not fully resolve some optional data of its own (see [ErrorStep](#errorstep)). **Omitted** (no key) for every other status |

Example (an in-progress step, and a completed one with a result):

```json
{
  "step_index": 0,
  "step_name": "WaitingGERUpdate",
  "status": "inProgress",
  "start_date": "2026-08-10T10:00:00Z"
}
```

```json
{
  "step_index": 2,
  "step_name": "PendingInclusion",
  "status": "done",
  "start_date": "2026-08-10T10:00:05Z",
  "end_date": "2026-08-10T10:02:00Z",
  "result": {
    "certificate_id": "0x000000000000000000000000000000000000000000000000000000000000000f",
    "new_ler": "0x0000000000000000000000000000000000000000000000000000000000000010"
  }
}
```

## StepResult

Carried in the `result` field of a [BridgeStepPath](#bridgesteppath). Its shape depends on the step that produced it:

| step | result fields | desc |
| --- | --- | --- |
| WaitingGERUpdate | `l1_info_tree_index` (uint32), `ger` (Hash), `mer` (Hash), `rer` (Hash), `block_number` (uint64), `block_timestamp` (uint64), `log_index` (uint) | GER resulting from the update on L1, the L1 info tree leaf index it landed at, and the block where it was updated |
| WaitingLERUpdate | `network_id` (uint32), `ler` (Hash), `block_number` (uint64) | LER resulting from the update on the origin L2 and the block where it was updated |
| PendingInclusion | `certificate_id` (Hash), `new_ler` (Hash), `previous_ler` (*Hash) | the certificate that first includes the bridge and the LER transition it produced; `previous_ler` is nil for a network's first certificate |
| CertificatePending | [CertificateData](#certificatedata) | the certificate's current data; set as soon as a certificate exists, updated as its status changes (Pending, Proven, Candidate, InError), and reflects the final settled data — including `block_number`/`block_timestamp` — once `status` is `done` |
| WaitL1SettledGER | `tx_hash` (Hash), `settlement_block_number` (uint64), `settlement_block_timestamp` (uint64), `settlement_log_index` (uint), `ger` (Hash), `ger_block_number` (uint64), `ger_block_timestamp` (uint64), `ger_log_index` (uint), `l1_info_tree_index` (*uint32), `has_verify_batches_trusted_aggregator` (bool), `has_update_l1_info_tree` (bool), `has_update_l1_info_tree_v2` (bool) | evidence, read off the certificate's settlement tx receipt once it reaches L1 finality, that the settlement propagated to the L1 Global Exit Root; `ger` is computed from `UpdateL1InfoTree`'s mainnet/rollup exit roots, and `ger_block_number`/`ger_block_timestamp`/`ger_log_index` locate the event it was computed from — normally the same block as the settlement, but the closest earlier one on L1 when the settlement tx's own receipt didn't move the GER itself. `l1_info_tree_index` is the leaf `ger` landed at — populated straight from `UpdateL1InfoTreeV2`'s `LeafCount` when that (optional) event fires, otherwise resolved with one extra GER->leaf lookup before the step can complete; it is never `null` once the step is `done`. The two `has_*` booleans besides `has_update_l1_info_tree_v2` are required for the step to complete, that third one is informational only |
| WaitingL1InfoLeafAvailable | `l1_info_tree_index` (uint32) | Always right before `WaitingClaim`, on every route (see [#1823](https://github.com/agglayer/aggkit/issues/1823)): the L1 info tree leaf index covering the bridge's origin deposit, as resolved by `GET /bridge/v1/l1-info-tree-index` on the bridge-service instance that will build the claim proof for it — the origin network's own instance, or the destination's when the origin is mainnet (which has no bridge-service deployment of its own) |
| WaitingGERInjection | [InjectedGERResult](#injectedgerresult) | GER covering the bridge: the L1 Info Tree leaf it resolves to, and — once known — the actual L2 block/timestamp it was injected at |
| Claimed | `claim_tx` (Hash), `block_number` (uint64), `block_timestamp` (uint64) | claim transaction on the destination network, its block and that block's timestamp |
| any other step | — | no result: always `nil` |

## ErrorStep

The same structure carries three different kinds of information, depending on where it appears and its `error_type`:

- in the `error` field of a [BridgeStepPath](#bridgesteppath), when that step's `status` is `"error"` — a step of an otherwise-resolved bridge failed (`error_type` 0, 1 or 2);
- in the `error` field of a [BridgeStepPath](#bridgesteppath) whose `status` is `"done"`, with `error_type` 3 (`"warning"`) — the step completed normally, but its resolver could not fully resolve some optional deterministic data of its own (today, only `WaitingGERInjection`'s L2 injection block/timestamp — see [StepResult](#stepresult)). This is informational only, never a reason the step failed, and `retry_count` is meaningless here (always `0`);
- in the `error` field of [TrackingData](#trackingdata) — the tracker gave up trying to resolve the bridge at all (e.g. `bridgeAsset`/`bridgeMessage` tx not found, or the tx exists but emitted no `BridgeEvent`). In that case `retry_count` counts the not-found polls before giving up.

| field | type | desc |
| ------|------|------|
| error_type | ErrorType (int) | 0->transient, 1->permanent, 2->exhausted (retries have been given up on), 3->warning (informational only — the step is `"done"`, not `"error"`; see above) |
| error_type_string | string | string representation of error_type (e.g. "transient", "warning") |
| retry_count | int | number of retries attempted so far; always `0` for a warning |
| description | string [] | human-readable description(s) of the error — or, for `error_type` `"warning"`, of what could not be fully resolved — one entry per occurrence. Any URL, `host:port` or bare IP address is redacted (replaced with `<redacted-url>` / `<redacted-host>`); the rest of the message is kept |

## GERData

**Not part of any tracker response.** `GERData` (`bridgetracker/types/status.go`) is the domain
layer's internal currency to decide GER coverage (`GERSource.OriginGER`/`InjectedGER`); it is
never embedded in `TrackingData`, `BridgeStatus` or `BridgeStepPath`. It has JSON tags and its own
`MarshalJSON` (documented here for completeness in case it is ever exposed or logged), but no
tracker endpoint or WebSocket message currently serializes it.

| field | type | desc |
| ------|------|------|
| network_id | uint32 | Network (0->Mainnet)
| ger  | *Hash |  Global Exit Root
| mer | *Hash | Mainnet Exit Root
| rer | *Hash | Rollup Exit Root
| ler | *Hash | Local Exit Root
| ler_type | LERType (int) | 0->NA, 1->Mainnet , 2-> Local
| ler_type_string | string | string representation of ler_type (e.g. "Mainnet")

## InjectedGERResult

The result of `WaitingGERInjection` once it completes: the GER covering the bridge, split into
where it comes from on each side. `l1_info_tree_leaf`'s `block_number`/`block_timestamp` are
always the **L1** `UpdateL1InfoTree`/`UpdateL1InfoTreeV2` event that produced the leaf — never the
block it was actually injected at on the destination network. `l2_injected_ger` carries that
separately, and is the fix for a bug where the L1 block was returned in its place (making the
result useless for calculating L2-side injection timing).

`l2_injected_ger` is resolved two ways, in order:

1. Straight from the destination's bridge-service instance (`injected_l2_block_num`/
   `injected_l2_block_timestamp` on `GET /bridge/v1/injected-l1-info-leaf`, see
   [REFERENCE_API.md](REFERENCE_API.md)) — the common case.
2. If that instance predates those fields, and the destination network's
   `GlobalExitRootManagerL2` contract address is configured (`Tracker.L2GlobalExitRootAddress`,
   `bridgetracker/config.go`), the tracker falls back to scanning that network's own
   `UpdateHashChainValue` logs backwards from latest until it finds the one that injected this
   GER (`GERSource.findL2InjectionBlockBackwards`, `bridgetracker/sources/ger.go`).

`l2_injected_ger` is **omitted** (no key), not `null`, when neither resolves it — the bridge-service
doesn't report it and either no `L2GlobalExitRootAddress` entry is configured for the network or the
backward scan itself failed or found nothing (logged as a warning, never fails the step).

| field | type | desc |
| ------|------|------|
| l1_info_tree_leaf.ger | Hash | Global Exit Root covering the bridge |
| l1_info_tree_leaf.block_number | uint64 | L1 block of the event that produced the leaf |
| l1_info_tree_leaf.block_timestamp | uint64 | that L1 block's timestamp |
| l2_injected_ger | *object | **omitted** (no key) while neither resolution path above produces a value |
| l2_injected_ger.block_number | uint64 | L2 block where the GER was actually injected on the destination network |
| l2_injected_ger.block_timestamp | *uint64 | that L2 block's timestamp; **omitted** (no key) — separately from `l2_injected_ger` itself — if it could not yet be resolved (e.g. the bridge-service's own RPC backfill, see [REFERENCE_API.md](REFERENCE_API.md), hasn't succeeded yet), resolving on a later request |

Example (fully resolved):

```json
{
  "l1_info_tree_leaf": {
    "ger": "0x330d1f1546dc784aa465fdf83fb9d88e0a3778064d74e182c1dfb803ef155c1",
    "block_number": 11606405,
    "block_timestamp": 1788188124
  },
  "l2_injected_ger": {
    "block_number": 11606512,
    "block_timestamp": 1788188250
  }
}
```

Example (destination bridge-service instance not yet upgraded, or `l2_injected_ger.block_timestamp`
still resolving):

```json
{
  "l1_info_tree_leaf": {
    "ger": "0x330d1f1546dc784aa465fdf83fb9d88e0a3778064d74e182c1dfb803ef155c1",
    "block_number": 11606405,
    "block_timestamp": 1788188124
  }
}
```

## CertificateData

This is one of the two response fields that **does** follow the numeric+`_string` convention
(the other is [ErrorStep.error_type](#errorstep)) — everything else in the tracker response is a
bare string, see the note at the top of [Response types](#response-types).

| field | type | desc |
| ------|------|------|
| certificate_id | Hash |
| status | CertificateStatus (int) | Mapped from proto in [agglayer_grpc_client.go:559](aggkit/agglayer/grpc/agglayer_grpc_client.go#L559): 0->`Pending`, 1->`Proven`, 2->`Candidate`, 3->`InError`, 4->`Settled`
| status_string | string | string representation of status (e.g. "Settled")
| error | string | Only set if the proto carries `Error.Message` (relevant for `InError` certs); **omitted** (no key) otherwise |
| settlement_tx_hash | *Hash | Set once the certificate has a settlement tx (normally only from `Settled` onward); **omitted** (no key), not `null`, before that |
| block_number | *uint64 | The L1 block `settlement_tx_hash` was mined in; **omitted** (no key), not `null`, until it is visible there — which can lag a tick behind `status` turning `Settled` |
| block_timestamp | *uint64 | `block_number`'s timestamp; same omit/lag rules as `block_number` |

Example (settled certificate, as it appears in `all_steps[i].result` for `CertificatePending`):

```json
{
  "certificate_id": "0x0000000000000000000000000000000000000000000000000000000000000001",
  "status": 4,
  "status_string": "Settled",
  "settlement_tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000002",
  "block_number": 400,
  "block_timestamp": 1700000400
}
```

## ErrorData

Error structure **shared by the REST `400` response and the WebSocket `error` message**, both reserved for invalid request parameters (bad `network_id`/`tx_hash`) — before any bridge is registered, so there is no [TrackingData](#trackingdata) to carry it yet. Once a bridge is registered, every outcome — including the tracker giving up on it — is reported through `TrackingData` instead (see `error` there).

| field | type | desc |
| ------|------|------|
| code | int | HTTP-like error code: always 400 (invalid params) |
| message | string | human-readable description |

## Health

GET /tracker/v1/health

Health-check endpoint: no parameters, no side effects (it does **not** register anything in the supervised list). Useful as liveness/readiness probe and to check which build is running on each instance behind the proxy.

Always returns `200 OK` with a `HealthResponse` body:

### HealthResponse

| field | type | desc |
| ------|------|------|
| status | string | always `"ok"` |
| api_revision | int | the tracker's wire API contract version — bumped by one whenever a change could break an existing client (a field added/removed/renamed, an enum's value set changed, a new step inserted into a bridge's expected path, and the like), so a client can tell which contract shape the responding instance speaks. Purely informational: the tracker never rejects or alters behavior based on it |
| instance_id | string | UUID generated at startup; changes on every execution. Two responses with different `instance_id` come from different instances (or the same instance after a restart) |
| start_date | string (RFC3339, UTC) | when the instance started; fixed for as long as `instance_id` is. It is the reference point `pending_networks` is relative to — every entry there was, by definition, discovered after it. Uptime is not served as its own field: derive it as `now - start_date`, which keeps the response byte-identical between calls |
| config_sha1 | string | sha1sum (hex) of the configuration the instance was started with; allows checking that all instances run the same configuration. The binary accepts several `--cfg` files, so the hash is computed over the **concatenation of the config files in the order they were passed** |
| version | VersionInfo | build/version information of the running instance |
| pending_networks | PendingNetwork [] | networks the bridge service finder discovered after startup but did not activate because `[BridgeServiceFinder] AutoRegisterNewNetworks` is `false`, sorted by ascending `network_id`. **Omitted** (no key) when nothing is pending — in particular whenever `AutoRegisterNewNetworks` is left at its default (`true`) |

### PendingNetwork

Read-only observation record; the finder never serves a pending network's URL. Activation requires
restarting the process (the startup enumeration is the explicit operator step) or adding the
network to `BridgeServiceFinder.BridgeURLs` / `BridgeServiceFinder.RPCURLs`. See [Bridge Tracker
component](../bridgetracker.md#bridgeservicefinder-configuration).

| field | type | desc |
| ------|------|------|
| network_id | uint32 | the network (rollup) id that was not activated |
| rollup_address | string | hex address (`0x...`) of the rollup contract that triggered the event |
| block_number | uint64 | block of the first event that would have activated the network; `0` when the triggering event's block is not available (the on-chain-refresh reason) |
| first_seen | string (RFC3339, UTC) | when that first event was processed |
| reason | string | which activation path was blocked |

### VersionInfo

Populated from `aggkit.GetVersion()` ([version.go](aggkit/version.go), `FullVersion` struct — `Version`, `GitRev`, `GitBranch` and `BuildDate` are injected at build time).

| field | type | desc |
| ------|------|------|
| version | string | semantic version (e.g. `v0.1.0`) |
| git_rev | string | git revision the binary was built from |
| git_branch | string | git branch the binary was built from |
| build_date | string | build timestamp |
| go_version | string | Go runtime version (e.g. `go1.24.0`) |
| os | string | target OS (e.g. `linux`) |
| arch | string | target architecture (e.g. `amd64`) |

Example:

```json
{
  "status": "ok",
  "api_revision": 9,
  "instance_id": "3f1c9a2e-8b4d-4f6a-9c0e-5d7b2a1e4c8f",
  "start_date": "2026-09-22T10:30:00Z",
  "config_sha1": "2ef7bde608ce5404e97d5f042f95f89f1c232871",
  "version": {
    "version": "v0.1.0",
    "git_rev": "a1b2c3d",
    "git_branch": "main",
    "build_date": "Fri, 17 Jun 1988 01:58:00 +0200",
    "go_version": "go1.24.0",
    "os": "linux",
    "arch": "amd64"
  }
}
```

## Activity

GET /tracker/v1/activity/from/{from_address}

GET /tracker/v1/activity/txn_sender/{txn_sender}

Answers "what bridges has this address sent, and what is their claim state" across **every
bridge service the tracker currently knows about** (via the bridge service finder), instead of
one network/tx at a time like the main endpoint. The two endpoints differ only in which address
of each bridge they match:

- `/activity/from/{from_address}` matches the bridge's `from_address`: the address that called the
  bridge contract (`bridgeAsset`/`bridgeMessage`). For a bridge sent through an intermediate
  contract, that is the contract.
- `/activity/txn_sender/{txn_sender}` (since `api_revision` 9) matches the bridge's `txn_sender`:
  the EOA that signed the bridge transaction (`tx.from`), whatever contract it called. Use it for
  bridges made through an intermediate contract, e.g. a vault bridge deposit, where the user calls
  a token contract that calls `bridgeAsset`: `from_address` is the token contract, `txn_sender` is
  the user. Caveat: a bridge sent through a relayer or a smart-account bundler (meta-transactions,
  account abstraction) is signed by the relayer, so it is listed under the relayer's address, not
  the user's.

A bridge the user sent directly to the bridge contract has the same `from_address` and
`txn_sender`, so it appears on both endpoints. Everything else is identical: same query
parameters, pagination, `revision`/`ETag`/`304`, `warnings`, `503` + `Retry-After` and errors, and
the same [ActivityResponse](#activityresponse), which carries the requested address in
`from_address` or in `txn_sender` (never both). Results are cached per endpoint and address: the
same address requested on both endpoints is two independent lookups that share nothing — cached
bridges, `revision`, readiness (the first request of each answers `503` until its own first
refresh), `warnings`, `includeTracking`, idle eviction and `flush_cache` (see
[Caching and eviction](#caching-and-eviction) below).

The `txn_sender` endpoint needs the networks' bridge services to support the `txn_sender` filter
of `GET /bridge/v1/bridges`. A bridge service that predates it ignores the parameter and lists
every bridge of its network: the tracker detects that (a listed bridge with another `txn_sender`)
and reports the network in `warnings` instead of serving those bridges.

Request:

| param | location | type | mandatory | desc |
| ------|----------|------|-----------|------|
| from_address | path | Address | yes (`/activity/from/`) | address that sent the bridges to look up: the bridges whose `from_address` it is |
| txn_sender | path | Address | yes (`/activity/txn_sender/`) | address that signed the bridge transactions to look up: the bridges whose `txn_sender` (`tx.from`) it is |
| includeTracking | query | bool | no | `true` additionally registers every still-unclaimed bridge in the result with the bridge tracker (same effect as calling the main endpoint for it) and includes its current [TrackingData](#trackingdata) snapshot. Default `false` |
| filterBridges | query | string | no | one of `"all"` (default), `"claimed"`, `"pending"`, `"readyToClaim"`, `"error"` — restricts the result to bridges with only that `claim_status`; `"claimed"` matches both `claim_status` `"claimed"` and `"claimed_finalized"` |
| flush_cache | query | bool | no | developer mode only (`[Tracker] DeveloperMode = true`): `true` discards whatever is cached for the requested address on this endpoint (the same address on the other endpoint is not touched), so the next background refresh rechecks everything from scratch (the request itself is then answered like a first registration). A debugging aid: with developer mode off (the default) it is ignored and the request is served normally from the cache |
| page_number | query | uint32 | no | 1-based page number. Default `1` — same parameter name and numbering as the bridge service's own paginated endpoints |
| page_size | query | uint32 | no | page size. Default `20`, max `200` |
| If-None-Match | header | string | no | the `ETag` of a previous response, i.e. the [`revision`](#revision) between double quotes. While the revision is still that one the answer is `304 Not Modified` with no body — see [Conditional requests](#conditional-requests-etag-and-304). Since `api_revision` 8 |

### Behavior

- `200 OK` — the body is an [ActivityResponse](#activityresponse). The response carries the `ETag` header (the body's `revision` between double quotes) and `Cache-Control: no-store`.
- `304 Not Modified` — only for a request with `If-None-Match`, when the address's `revision` is the one it holds: no body, same `ETag` and `Cache-Control` headers. See [Conditional requests](#conditional-requests-etag-and-304).
- `400 Bad Request` — invalid `from_address` / `txn_sender` (message `invalid from_address parameter` / `invalid txn_sender parameter`), an unrecognized `filterBridges` value, or an invalid `page_number`/`page_size` (zero, non-numeric, or `page_size` over `200`): the body is an [ErrorData](#errordata).
- `500 Internal Server Error` — scanning the configured bridge services failed: the body is an [ErrorData](#errordata).
- `503 Service Unavailable` — the address is not ready yet on this endpoint (its first background refresh has not completed: retry after the `Retry-After` header, in seconds), or the activity registry is at capacity: the body is an [ErrorData](#errordata).
- **These endpoints are opt-in**: they only exist if the binary is configured with both an activity bridge scanner and claim checker (`Config.ActivityScanner`/`ActivityClaims`); otherwise neither route is registered at all (plain `404`).
- `filterBridges` only filters what is cached: the background refresh fetches everything (claim records included) whatever filter is requested.
- A network whose bridge service could not be scanned **never fails the request**: it is skipped and reported in `warnings` instead, so `bridges` is still whatever every other network reported (possibly incomplete for the networks listed in `warnings`). This includes a bridge service answering `503` while it resolves a reorg: the bridges already cached for that network are kept exactly as they were (never read as gone) and the next refresh tries again.
- When the RPC-based fallback (`Tracker.ActivitySourceRPC`) is enabled, it never calls `debug_traceTransaction` — so it works against any standard JSON-RPC endpoint — only `eth_getTransactionByHash`. On `/activity/from/` it therefore cannot resolve the `from_address` of an Asset bridge routed through an intermediate contract (i.e. the transaction was not sent directly to the bridge contract); such a bridge is silently skipped by the fallback and only appears once the network's own bridge-service indexer (which does trace) has caught up with it. On `/activity/txn_sender/` it matches `tx.from`, which needs no trace, so such a bridge is found: it is served with `"source": "rpc"` and no `bridge.from_address` until the bridge service reports it, which then replaces it as the same bridge (no `revision` change).

### Pagination

Pagination works exactly like the bridge service's paginated endpoints: `page_number` (1-based) and `page_size`, with the total number of matching bridges reported in `count`. There is no `next_page`/`has_more`/`total_pages` field:

- total pages: `ceil(count / page_size)`
- a page is the last one if `page_number * page_size >= count` (or `bridges` has fewer than `page_size` items)
- a `page_number` past the last page answers `200 OK` with an empty `bridges` and the real `count`

`bridge.global_index` is **not** unique per bridge: under the legacy pre-Etrog encoding, an L1 bridge to network 1 has the bare deposit count as its global index, the same value as a bridge emitted on network 1 with that deposit count. Both are listed, each with its own `bridge_network_id`.

Bridges are sorted most recent first (`creation_timestamp` descending). A bridge whose block timestamp the bridge service has not populated yet is stamped with the time it was first cached, so it appears at the top until then. Bridges sharing the same `creation_timestamp` are ordered by `bridge.global_index` descending (compared numerically), and bridges sharing both by `bridge_network_id` and then `bridge.deposit_count`, descending, so their relative order is the same on every request.

**Pages are not a consistent snapshot.** Every request reads the cache as it is at that moment, and the background refresh can add new bridges between two requests of the same traversal. Because newest bridges come first, a new bridge shifts every older one down, so a client paging through the whole result can see:

- **duplicates**: a bridge already received at the end of page N reappears at the start of page N+1
- **missed new bridges**: a bridge created after page 1 was read lands on page 1, which the client no longer fetches, so it is not seen until the traversal is repeated. The hint is that `revision` (and, for an addition, `count`) changed between responses — see [Revision](#revision)

Clients that need the complete list must deduplicate by `bridge_network_id` plus `bridge.deposit_count` (unique per bridge: the leaf the bridge occupies in the exit tree of the network that emitted it) and, if `revision` (or `count`) changes during the traversal, fetch the first page again to pick up the new bridges — see [Revision](#revision) for the full client flow.

### Revision

`count` only changes when a bridge is added or removed, and says nothing about an entry that changes state or is corrected after a reorg, so it cannot tell a client that the pages it already loaded went stale. `last_updated_timestamp` cannot either: it advances on every refresh, even when nothing changed. Every response therefore carries `revision`, a per-address (and per-endpoint: the same address has independent revisions on `/activity/from/` and `/activity/txn_sender/`) **opaque string** that answers exactly that question. It is a hash of the address's activity, not a counter.

#### Rules

- `revision` **changes** whenever any of the address's bridges is added, removed, changes `claim_status` or is corrected after a reorg — wherever the entry sits in the sorted result, not just on page 1.
- What counts as a reorg correction follows from what is hashed (see the table below):
  - a **bridge** re-included in another block or in another transaction changes `revision` (`bridge.block_num` and `bridge.tx_hash` are hashed), and so does a bridge corrected in the same block and transaction: another log position (`bridge.block_pos`) or other contents (`bridge.amount`, `bridge.destination_network`, `bridge.destination_address`, `bridge.bridge_hash`);
  - a **claim** changes `revision` only when its transaction changes (only `claim.tx_hash` is hashed). The same claim transaction re-included in another block does **not** change it.
- `revision` **does not change** when an entry only goes from not final to final (`finalized` from `false` to `true`, which includes `claim_status` going from `"claimed"` to `"claimed_finalized"`), nor on a refresh that changes nothing. So it stays stable while nothing relevant happens, and finality alone never forces a client to reload.
- It covers all of the address's bridges. It is the same whatever `filterBridges`, `page_number` and `page_size` the request used: a single value per address at a given moment.
- It is **always present** (never omitted). It is a string such as `"v2:"` followed by 64 lowercase hex characters; the prefix is the version of the hashing scheme, so two instances that hash different fields never agree by accident. Treat it as opaque and **compare the whole string for equality only**: it has no order, so do not parse it or check whether it grew.
- It is a pure function of the address's bridges, with nothing stored: the value is the same after a restart, after the server rebuilds the address's cache (idle eviction, `flush_cache=true` in developer mode) and on every instance that holds the same data. An address with no bridges has the value `"v2:"` followed by 64 zeros.

What goes into the hash, per bridge of the address:

| hashed | not hashed |
| ------|------|
| `bridge_network_id` and `bridge.deposit_count` (the bridge's identity), and `bridge.global_index` | the finality flag (`finalized`, `bridge.block_finalized`, `claim_status` being `"claimed"` or `"claimed_finalized"`: both count as `"claimed"`) |
| `bridge.tx_hash`, `bridge.block_num` and `bridge.block_pos` | `creation_timestamp` and `last_updated_timestamp` (the latter advances on every refresh) |
| `bridge.amount`, `bridge.destination_network`, `bridge.destination_address` and `bridge.bridge_hash` | `bridge.block_timestamp` (the bridge service may fill it in later for the same bridge) |
| `claim_status` (`"pending"`, `"readyToClaim"`, `"claimed"` or `"error"`) | `warnings`, `errors` and any other transient error |
| `claim.tx_hash` (empty while there is no `claim` yet, so the claim record being indexed changes it) | the tracker's current step in `tracking` (step progress has its own [WebSocket](#websocket) channel) |
| | every other field of `bridge` and `claim` (metadata, the claim's block, ...) and `source` |

Two consequences follow from it being a hash of the content:

- **Lagging instances.** Two instances behind a load balancer may answer different `revision`s for the same address while one has refreshed and the other has not yet. A client that lands on another instance can therefore see `revision` change (and change back later). That is harmless: reloading is always correct, you just get that instance's view. Equal `revision`s mean equal content in the hashed fields, not that both instances have caught up on everything else.
- **Back to a previous state.** If the activity goes back to a previous content (e.g. a bridge disappears in a reorg and comes back in the same block and transaction, or a claim is removed and re-included with the same transaction hash), `revision` goes back to the earlier value too. A client that missed the intermediate state and holds the earlier value correctly sees "unchanged": the hashed content is identical. `revision` says "the content is the same as when you loaded it", not "nothing happened in between".

#### Client flow

1. Load the pages you need (`page_number` 1..N) and keep the `revision` of the first response.
2. To watch for changes, poll with a cheap request — `page_size=1` (any `page_number`; page 1 is enough) — and compare the `revision` it returns with the one you hold.
3. If it differs, reload the pages you had loaded and keep the new `revision`.
4. After the last page of a traversal, check the `revision` again (the last response already carries it): if it changed during the traversal, restart from page 1, since a bridge added or changed meanwhile may have shifted entries between pages.
5. `revision` does not announce an entry becoming final (`finalized` `false` to `true`, `"claimed"` to `"claimed_finalized"`): those fields are as of the moment each page was loaded, so reload a page to see whether its items became final.

> An address with no bridges has the empty-activity `revision`: `"v2:"` followed by 64 zeros.

#### Conditional requests (ETag and 304)

Since `api_revision` 8 the poll of step 2 can skip the body. Every `200` carries the `revision` of its body as the `ETag` header, between double quotes (a strong entity tag, [RFC 9110](https://www.rfc-editor.org/rfc/rfc9110#section-8.8.3)):

```
ETag: "v2:b47e19d3b428b7cf144fc3bcc4b57513e438d9bb5327b7bb6a1aacfab08995a7"
Cache-Control: no-store
```

A request that sends that value back in `If-None-Match` is answered `304 Not Modified`, with the same headers and **no body**, as long as the address's `revision` is still that one; otherwise it gets the normal `200` with the new `ETag`.

- The `ETag` is the `revision`, so it is the same for every `filterBridges`, `page_number` and `page_size` of an address: the `ETag` taken from any response can be sent with any other request for the same address on the same endpoint.
- `If-None-Match` accepts a list of entity tags and `*` (always `304`), and a weak tag (`W/"..."`) matches like a strong one, as RFC 9110 defines for this header. The value must be quoted: the bare `revision` does not match.
- It only replaces a `200`. `400`, `500` and `503` (with `Retry-After`) are answered as without the header, and carry no `ETag`. The rest of the request is processed as usual: `flush_cache=true` still flushes (in developer mode), and `includeTracking=true` still marks the address.
- **A `304` means that nothing the `revision` covers changed, not that the body would be identical.** `finalized`, `claim_status` going from `"claimed"` to `"claimed_finalized"`, `last_updated_timestamp`, `tracking` and `warnings` can differ from the response the client holds (see [Rules](#rules)). A client that needs them reloads the page without `If-None-Match`.
- `Cache-Control: no-store` is there for that reason: an HTTP cache (a browser's, mainly) must not store the `200` and revalidate it on its own, because it would then hand its stored body to a client that never asked for a conditional request. Conditional requests are an explicit choice of the client, which sends `If-None-Match` itself.
- **Browser clients on another origin** (see `[REST.CORS]` in `docs/common_config.md`):
  - `If-None-Match` is not a CORS-safelisted request header, so the browser sends a preflight and the proxy must allow the header in `[REST.CORS].AllowedHeaders`. The proxy's default is `AllowedHeaders = ["*"]`, which allows it, so nothing has to be added once CORS is enabled with the defaults (CORS itself is disabled by default). A deployment that sets an explicit list instead (e.g. `["Content-Type", "Authorization"]`) must add `"If-None-Match"` to it, or the preflight fails and the browser never sends the request.
  - The `ETag` response header is **not** exposed to cross-origin scripts (the CORS configuration has no exposed-headers setting, and `ETag` is not CORS-safelisted). Such a client does not read the header: it builds the tag from the `revision` of the body it holds (`'"' + revision + '"'`).

Client flow with conditional requests: keep the `revision` of the pages loaded (step 1), poll with `page_size=1` and `If-None-Match: "<revision>"` (step 2); a `304` is "unchanged", and a `200` carries the new `revision`, so continue at step 3. A client that does not send `If-None-Match` never receives a `304`.

### ActivityResponse

| field | type | desc |
| ------|------|------|
| from_address | Address | the address requested on `/activity/from/{from_address}`, **always present** there; **omitted** (no key) on `/activity/txn_sender/{txn_sender}` |
| txn_sender | Address | the address requested on `/activity/txn_sender/{txn_sender}`, **always present** there; **omitted** (no key) on `/activity/from/{from_address}` (since `api_revision` 9) |
| bridges | ActivityItem [] | this page of the bridges found for the requested address (each bridge still carries its own `bridge.from_address` and `bridge.txn_sender`), across every configured bridge service, matching `filterBridges` — sorted most recent first and sliced per `page_number`/`page_size` |
| count | int | how many bridges matched `filterBridges` in total, across every page — not just `len(bridges)` |
| revision | string | opaque hash of the address's activity (e.g. `"v2:"` followed by 64 hex characters), **always present**: changes on an addition, removal, `claim_status` change or reorg correction of any bridge of the address, and does **not** change when an entry only goes from not final to final. Identical for every page and every `filterBridges` of the same address, and the same after a restart and on every instance with the same data. Compare it for equality only; see [Revision](#revision) for the rules, what is hashed and the client flow |
| warnings | ActivityWarningItem [] | every network whose bridge service could not be scanned this call; **omitted** (no key) when every configured network was scanned successfully |

### ActivityWarningItem

| field | type | desc |
| ------|------|------|
| network_id | uint32 | the network whose bridge service could not be scanned |
| message | string | the error encountered while scanning `network_id`. Any URL, `host:port` or bare IP address is redacted (replaced with `<redacted-url>` / `<redacted-host>`); the rest of the message is kept |

### ActivityItem

`bridge` and `claim` are the bridge service's own response shapes, reported **exactly as-is**
(see [BridgeResponse](#bridgeresponse) / [ClaimResponse](#claimresponse) below) — this endpoint
is a cache over that data, not a reinterpretation of it. `bridge_network_id`/`claim_network_id`
sit alongside them (not nested inside) so the caller knows which bridge service produced each one.

| field | type | desc |
| ------|------|------|
| bridge | BridgeResponse | raw bridge event, exactly as returned by the bridge service that reported it |
| bridge_network_id | uint32 | the network whose bridge service returned `bridge` — i.e. the network the bridge-creating tx was actually sent to. **Not** the same as `bridge.origin_network`, which is the origin network of the bridged *asset* and can differ when re-bridging an asset that itself originated on a third network |
| claim_status | string | bare string, one of `"pending"`, `"readyToClaim"`, `"claimed"`, `"claimed_finalized"`, `"error"` — the same vocabulary and field name as `claim_status` on [TrackingData](#trackingdata), with the same state diagram (see [claim_status states](#claim_status-states)): `"claimed_finalized"` is the only final state, `"claimed"` can still go back to `"readyToClaim"` or `"pending"`. `"claimed"`/`"error"` are derived straight from the destination bridge contract's `isClaimed()` call the last time it was checked — `"error"` if the check itself failed (e.g. no bridge contract address configured for the destination network), callers must **not** read it as `"pending"`. While unclaimed, `"readyToClaim"` vs `"pending"` is copied from the tracker's own snapshot when `tracking` is present, or resolved directly against `l1-info-tree-index`/`injected-l1-info-leaf` otherwise |
| finalized | bool | `true` when this item can no longer be changed by a reorg: its bridge is final and, if it is claimed, its claim is final too (so a `claim_status` of `"claimed_finalized"` implies `true`). **Always present** (never omitted). Going from `false` to `true` does not change the response's [`revision`](#revision). An unclaimed item whose bridge is final is `true` as well; it goes back to `false` if the bridge gets claimed, until that claim is final. A bridge only found through the RPC fallback (`source` `"rpc"`) is never final until its bridge service reports it. Not to be confused with `bridge.block_finalized`, which is the bridge service's own flag for the bridge's block alone |
| claim_network_id | uint32 | network whose bridge service reported `claim` (the bridge's destination network); **omitted** (no key) until `claim` is present |
| claim | ClaimResponse | raw claim record, exactly as returned by the destination network's bridge service, once `claim_status` is `"claimed"` or `"claimed_finalized"` and the indexer has recorded it; **omitted** (no key) until then |
| creation_timestamp | uint64 | unix seconds; when this bridge was created: its origin deposit block timestamp, or, only if the bridge service had not populated that timestamp yet, when this endpoint first cached it — it only changes again if a reorg moves the bridge to another block or transaction. It is the sort key of `bridges` |
| last_updated_timestamp | uint64 | unix seconds; when this item's claim/tracking state was last (re)checked, whether or not anything about it actually changed. Stops advancing once the item is settled (`claim_status` `"claimed_finalized"`), since it is never rechecked again from that point on |
| tracking | TrackingData | the bridge tracker's current status for this bridge (see [TrackingData](#trackingdata)); **omitted** (no key) unless the request set `includeTracking=true` and the bridge is still unclaimed |
| errors | map[string]string | message of whatever check failed the last time this item was refreshed, keyed by which check it was — `"claim"` when the `isClaimed()` check itself failed, `"readiness"` when resolving `"readyToClaim"` vs `"pending"` itself failed (`claim_status` then conservatively stays `"pending"`). **Omitted** (no key) while nothing has failed. Any URL, `host:port` or bare IP address in a value is redacted (replaced with `<redacted-url>` / `<redacted-host>`); the rest of the message is kept |

### BridgeResponse

Exactly as returned by the origin network's own bridge service (`GET /bridge/v1/bridges`); not reinterpreted.

| field | type | desc |
| ------|------|------|
| block_num | uint64 | block number where the bridge event was recorded |
| block_pos | uint64 | position of the bridge event within the block |
| from_address | Address | address that initiated the transaction on the bridge contract; may be absent |
| tx_hash | Hash | hash of the transaction that included the bridge event |
| global_index | string | global index of the bridge event (mainnet flag + rollup id + deposit count), serialized as a decimal string |
| block_timestamp | uint64 | timestamp of the block containing the bridge event |
| leaf_type | uint8 | 0 -> asset, 1 -> message |
| origin_network | uint32 | network where the bridge transaction originated |
| origin_address | Address | address of the token/sender on the origin network |
| destination_network | uint32 | network the bridge transaction is destined to |
| destination_address | Address | address of the receiver on the destination network |
| amount | string | amount being bridged, as a decimal string |
| metadata | string | optional metadata attached to the bridge event |
| deposit_count | uint32 | deposit index in the origin exit tree |
| bridge_hash | Hash | unique hash identifying the bridge event |
| txn_sender | Address | address that sent the transaction |
| to_address | Address | recipient contract of the transaction (may differ from the bridge contract) |

### ClaimResponse

Exactly as returned by the destination network's own bridge service (`GET /bridge/v1/claims`); not reinterpreted.

| field | type | desc |
| ------|------|------|
| block_num | uint64 | block number where the claim was processed |
| block_timestamp | uint64 | timestamp of the block containing the claim |
| tx_hash | Hash | transaction hash of the claim |
| global_index | string | global index of the claim, as a decimal string |
| origin_address | Address | address initiating the claim on the origin network |
| origin_network | uint32 | origin network id |
| destination_address | Address | address receiving the claim on the destination network |
| destination_network | uint32 | destination network id |
| amount | string | amount claimed, as a decimal string |
| from_address | Address | address the claim originated from |
| mainnet_exit_root | Hash | mainnet exit root associated with the claim |
| rollup_exit_root | Hash | rollup exit root associated with the claim |
| global_exit_root | Hash | global exit root associated with the claim |
| proof_local_exit_root | Proof | local exit root proof; **omitted** (no key) unless the bridge service was asked to include proofs |
| proof_rollup_exit_root | Proof | rollup exit root proof; **omitted** (no key) unless the bridge service was asked to include proofs |
| metadata | string | metadata associated with the claim |
| is_message | bool | `true` for a message claim (leaf type 1), `false` for an asset claim |

Example (one claimed bridge whose claim is final, one still-pending bridge with `?includeTracking=true`):

```json
{
  "from_address": "0x1111111111111111111111111111111111111111",
  "count": 2,
  "revision": "v2:b47e19d3b428b7cf144fc3bcc4b57513e438d9bb5327b7bb6a1aacfab08995a7",
  "bridges": [
    {
      "bridge": {
        "block_num": 1000,
        "block_pos": 0,
        "tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000001",
        "global_index": "4294967296",
        "block_timestamp": 1700000000,
        "leaf_type": 0,
        "origin_network": 1,
        "origin_address": "0x0000000000000000000000000000000000000020",
        "destination_network": 2,
        "destination_address": "0x0000000000000000000000000000000000000030",
        "amount": "100",
        "metadata": "0x",
        "deposit_count": 7,
        "bridge_hash": "0x0000000000000000000000000000000000000000000000000000000000000abc",
        "txn_sender": "0x1111111111111111111111111111111111111111",
        "to_address": "0x0000000000000000000000000000000000000030"
      },
      "bridge_network_id": 1,
      "claim_status": "claimed_finalized",
      "finalized": true,
      "claim_network_id": 2,
      "claim": {
        "block_num": 1050,
        "block_timestamp": 1700003600,
        "tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000002",
        "global_index": "4294967296",
        "origin_address": "0x0000000000000000000000000000000000000020",
        "origin_network": 1,
        "destination_address": "0x0000000000000000000000000000000000000030",
        "destination_network": 2,
        "amount": "100",
        "from_address": "0x1111111111111111111111111111111111111111",
        "mainnet_exit_root": "0x0000000000000000000000000000000000000000000000000000000000000010",
        "rollup_exit_root": "0x0000000000000000000000000000000000000000000000000000000000000011",
        "global_exit_root": "0x0000000000000000000000000000000000000000000000000000000000000012",
        "metadata": "0x",
        "is_message": false
      },
      "creation_timestamp": 1700000100,
      "last_updated_timestamp": 1700003700
    },
    {
      "bridge": {
        "block_num": 1200,
        "block_pos": 1,
        "tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000003",
        "global_index": "4294967297",
        "block_timestamp": 1700010000,
        "leaf_type": 0,
        "origin_network": 1,
        "origin_address": "0x0000000000000000000000000000000000000020",
        "destination_network": 2,
        "destination_address": "0x0000000000000000000000000000000000000030",
        "amount": "50",
        "metadata": "0x",
        "deposit_count": 8,
        "bridge_hash": "0x0000000000000000000000000000000000000000000000000000000000000def",
        "txn_sender": "0x1111111111111111111111111111111111111111",
        "to_address": "0x0000000000000000000000000000000000000030"
      },
      "bridge_network_id": 1,
      "claim_status": "pending",
      "finalized": false,
      "creation_timestamp": 1700010100,
      "last_updated_timestamp": 1700010100,
      "tracking": {
        "tracking_status": "running",
        "claim_status": "pending",
        "network_id": 1,
        "tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000003",
        "bridge_status": null,
        "step_index": null,
        "all_steps": null,
        "error": null
      }
    }
  ]
}
```

### Caching and eviction

- **Opt-in and always-on caching**: the endpoints only exist when configured (see [Behavior](#behavior-1) above); when they do, results for a given address are cached across calls, separately for each endpoint (in memory, or in SQLite when `Tracker.DBPath` is set). A bridge is **settled** — never re-verified again — once it is claimed, its claim record is fetched, and both the bridge's block (origin network) and the claim's block (destination network) are final: it is then served with `claim_status` `"claimed_finalized"` and `finalized` `true`. Every other bridge (new, still unclaimed, claimed but not final yet, claimed but not indexed yet, or errored) is rechecked on every refresh, `isClaimed()` included, so a claim removed by a reorg sends it back to `"readyToClaim"` or `"pending"`.
- **Reorgs**: each network's bridge-service listing is ordered by deposit count, newest first, and finality is monotonic, so only its non-final head can still change. Every refresh re-reads that head, down to the first bridge already cached **and final** (deeper pages are never read again): a cached bridge that is listed at another block or transaction is corrected in place (no duplicate), and one that is no longer listed although the scan went past its position is removed. A long scan re-reads page 1 at the end, and is run again if the listing changed while it was paged (its count, or what page 1 holds); if it changes again during that second pass, the network's cached entries are kept as they are, a warning is added and the next refresh retries. A bridge found only through the RPC fallback is never final; it is removed once the RPC window no longer has it, or once the bridge service has indexed a later deposit of the same sender (the same `from_address` or `txn_sender`, after the endpoint) without it. These corrections and removals change `revision`.
- **Idle eviction**: an address nobody has asked about on an endpoint in `Tracker.ActivityIdleTimeout` (default 30 minutes, same idea as the main endpoint's `IdleTimeout`) is forgotten entirely on the next request for it — everything cached for it (bridges, claim state) is freed, and it starts fresh exactly as if it were being queried for the first time. Each endpoint ages its own lookup of an address: polling `/activity/from/{a}` does not keep `/activity/txn_sender/{a}` alive. The registry's capacity counts lookups, so one address on both endpoints takes two slots.
- **`includeTracking=true` registers, it does not wait**: unlike the main tracker endpoint, this does not wait for the tracking engine's first resolution attempt — it registers the bridge (if not already registered) and reports whatever `TrackingData` snapshot is available right away, which may still be the bare `"registered"` state.

## Bridge Address

GET /tracker/v1/bridge-address

GET /tracker/v1/bridge-address/{network_id}

Reports the bridge contract address of one network, or of **every network the tracker currently
knows about** (via the bridge service finder), without needing a fixed config list. With no
`network_id` the body is a [BridgeAddressResponse](#bridgeaddressresponse); with `network_id` the
body is a single [BridgeAddressItem](#bridgeaddressitem).

Request:

| param | location | type | mandatory | desc |
| ------|----------|------|-----------|------|
| network_id | path | uint32 | no | network to look up; omit to get every network |

### Behavior

- `200 OK` — the body is a [BridgeAddressResponse](#bridgeaddressresponse) (no `network_id`) or a [BridgeAddressItem](#bridgeaddressitem) (`network_id` given).
- `400 Bad Request` — `network_id` is not a uint32: the body is an [ErrorData](#errordata).
- `500 Internal Server Error` — resolving the bridge contract address failed (e.g. the on-chain rollup manager lookup failed): the body is an [ErrorData](#errordata).
- **This endpoint is opt-in**: it only exists if the binary is configured with a bridge address resolver (`Config.BridgeAddressResolver`); otherwise both routes are not registered at all (plain `404`).

### BridgeAddressResponse

| field | type | desc |
| ------|------|------|
| bridges | BridgeAddressItem [] | the bridge contract address of every network the tracker currently knows about |

### BridgeAddressItem

| field | type | desc |
| ------|------|------|
| network_id | uint32 | the network `bridge_address` belongs to |
| bridge_address | Address | the bridge contract address on `network_id` |

Example, `GET /bridge-address`:

```json
{
  "bridges": [
    { "network_id": 0, "bridge_address": "0x1111111111111111111111111111111111111111" },
    { "network_id": 1, "bridge_address": "0x2222222222222222222222222222222222222222" }
  ]
}
```

Example, `GET /bridge-address/1`:

```json
{
  "network_id": 1,
  "bridge_address": "0x2222222222222222222222222222222222222222"
}
```

## WebSocket

Endpoint to subscribe to a bridge and receive its status updates as they happen, instead of polling the REST endpoint.

GET /tracker/v1/network/{network_id}/tx/{tx_hash}/ws

Same path parameters as the REST endpoint (`network_id`, `tx_hash`), and the same optional `log_index` and `flush_cache` query parameters (`flush_cache` only in developer mode). The request is upgraded to a WebSocket connection (`Upgrade: websocket`).

### Server messages

All messages are JSON text frames with an envelope:

| field | type | desc |
| ------|------|------|
| type | string | `status` or `error` |
| data | object | `TrackingData` for `status`, `ErrorData` for `error` |

- Connecting adds the bridge to the list of supervised bridges, same as the REST endpoint.
- On connect, the server immediately sends a `status` message with the current [TrackingData](#trackingdata) — `bridge_status`/`step_index`/`all_steps` are `null` if the tracker has no information yet, or populated if it does.
- After that, a new `status` message is pushed every time something changes: `tracking_status` moves, `bridge_status`/`step_index`/`all_steps` go from `null` to populated, `step_index` moves, a step status/date in `all_steps` changes, or the certificate status changes. Each message carries the full `TrackingData`, not a delta.
- When the bridge reaches a terminal state — `Claimed` with a final claim (`tracking_status == "finished"`, `claim_status == "claimed_finalized"`), or the tracker giving up trying to resolve it at all (`tracking_status == "error"` with `bridge_status: null` and `error` set) — the server sends the final `status` message and closes the connection with code `1000` (normal closure). A step-level error on an otherwise-resolved bridge (`tracking_status == "error"` with `bridge_status` populated) is **not** terminal: the connection stays open and the engine keeps polling in case it clears. A claim that is not final yet (`claim_status == "claimed"`) is not terminal either: the connection stays open, and if a reorg removes the claim (or the GER injection / leaf) the bridge goes back to `readyToClaim` / `pending` in a new `status` message.

### Errors

An `error` message ([ErrorData](#errordata)) is sent, followed by the closure of the connection with code `1008` (policy violation), only when the request parameters themselves are invalid (`code=400`) — mirrors the REST `400`. This happens before any bridge is registered, so there is no [TrackingData](#trackingdata) yet. Once a bridge is registered, giving up on it (tx not found / not a bridge transaction) is reported as a normal `status` message instead (see [Server messages](#server-messages) above), not as an `error` message.

### Keepalive

The server sends WebSocket `ping` frames periodically; the client must answer with `pong` (handled automatically by most WebSocket libraries). Connections that miss pongs are closed by the server.

### Cross-origin access

Browsers don't apply CORS to the WebSocket `Upgrade` request (no preflight, no `Access-Control-*`
headers), so the REST server's `[REST.CORS]` config (see `docs/common_config.md`) can't restrict this
endpoint the same way it restricts REST responses. Instead, the handshake itself is rejected (`403`)
for a disallowed origin, based on the same `[REST.CORS].AllowedOrigins` list. With CORS disabled (the
default), any origin can connect, same as before `[REST.CORS]` existed.



## Notes

- **The server is stateful**: calling the REST endpoint (or connecting via WebSocket) registers the tx in the list of supervised bridges, and that list lives in the instance that served the request. This has consequences when deploying behind a proxy / load balancer with more than one instance:
  - A poll may register the tx on instance A and the next poll may land on instance B, which does not know it — the client would get `bridge_status: null` again even though the bridge was already resolved elsewhere, showing an erratic behavior (`bridge_status` flickering between `null` and populated, or statuses that go "backwards" if the instances are not equally synced).
  - A WebSocket connection is tied to the instance that accepted it; on reconnect, the client may land on a different instance and be registered again from scratch.
  - Mitigations to consider: a single instance, sticky sessions (affinity by `tx_hash`) on the proxy, or a shared store for the supervised-bridges list so any instance can answer for any registered tx.
- The `instance_id` / `config_sha1` fields of the [health endpoint](#health) help diagnosing the multi-instance issues above (they identify which instance/configuration answered each request).
- **Terminal bridges are eventually forgotten**: once a bridge reaches a terminal state — `finished` (final claim), or `error` because the tracker gave up resolving the tx at all — its status stays queryable for a retention period (default 10 minutes), after which the tracker forgets it to bound memory. Polling or subscribing within that window observes the terminal `tracking_status` normally. Asking about the tx **after** it was forgotten registers it again from scratch (`tracking_status: registered`, `bridge_status: null`) and tracking restarts. This is also how a client **retries** a tx the tracker gave up on (e.g. it was not mined yet back then): wait out the retention and request it again — the new attempt either resolves normally this time or fails again after the unresolved timeout.
