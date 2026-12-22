# AggLayer SDK

[![License: Source Available](https://img.shields.io/badge/License-Source%20Available-blue.svg?style=flat-square)](./LICENSE-SOURCE-AVAILABLE)
[![TypeScript](https://img.shields.io/badge/TypeScript-4.9+-blue?style=flat-square&logo=typescript)](https://www.typescriptlang.org/)
[![Node.js](https://img.shields.io/badge/Node.js-18+-green?style=flat-square&logo=node.js)](https://nodejs.org/)
[![NPM Version](https://img.shields.io/npm/v/@agglayer/sdk?style=flat-square)](https://www.npmjs.com/package/@agglayer/sdk)

A comprehensive TypeScript SDK for interacting with the AggLayer ecosystem, providing seamless integration with ARC API services and blockchain operations. Engineered with enterprise-grade architecture, **flexible zero-config setup**, strict type safety, and exceptional developer experience.

> **Do you need the SDK?** For [supported transfers](https://docs.trails.build/resources/supported-chains), [Trails](https://docs.trails.build/get-started) is the recommended
> path: one signature, and Trails claims on the destination network. Use this SDK for permissionless access through the
> AggKit proxy, when you manage claims yourself, or for custom messaging (`buildBridgeMessage`). See the
> [decision guide](../README.md#moving-assets-between-networks-trails-or-direct-access). To try the flow interactively
> first, use the [dev UI](../dev_ui/README.md).

## 🚀 Quick Start

### Installation

```bash
# Production (stable) - NOT YET AVAILABLE
npm install @agglayer/sdk

# Beta (testing)
npm install @agglayer/sdk@beta
```

### Basic Usage

```typescript
import { AggLayerSDK, SDK_MODES } from '@agglayer/sdk';

// 🎯 NEW: Flexible Configuration - Zero setup required!
// No configuration needed - uses intelligent defaults
const sdk = new AggLayerSDK();

// Or explicitly configure modes and settings
const sdkWithConfig = new AggLayerSDK({
  mode: [SDK_MODES.CORE, SDK_MODES.NATIVE],
  core: {
    apiBaseUrl: 'https://api.agglayer.com',
    apiTimeout: 30000,
  },
  native: {
    defaultNetwork: 1, // Ethereum mainnet
  },
});

// Access modules
const core = sdk.getCore();
const native = sdkWithConfig.getNative();
```

## Usage Examples

### Core Module - ARC API Operations

The Core module provides high-level abstractions for AggLayer's ARC API, enabling route discovery, transaction building, and chain metadata management.

#### Chain & Token Metadata

```typescript
const core = sdk.getCore();

// Retrieve metadata for all supported chains
const chains = await core.getAllChains();
console.log(`Found ${chains.chains.length} supported chains`);

// Get specific chain metadata by Chain ID
const chainData = await core.getChainMetadataByChainIds([1, 137, 11155111]);
console.log('Chain metadata:', chainData);

// Get all tokens grouped by Chain (expensive operation - use sparingly)
const allTokens = await core.getAllTokens();

// Recommended: Get chain data with tokens for specific chains
const chainTokenData = await core.getChainDataAndTokensByChainIds([1, 137]);

// NOTE: All above functions manage pagination internally
```

#### Route Discovery & Transaction Building

```typescript
// Find optimal bridging routes
const routes = await core.getRoutes({
  fromChainId: 1, // Ethereum Mainnet
  toChainId: 137, // Polygon
  fromTokenAddress: '0xA0b86a33E6441b8c4C8C0e4b8c4C8C0e4b8c4C8C0',
  toTokenAddress: '0xB0b86a33E6441b8c4C8C0e4b8c4C8C0e4b8c4C8C0',
  amount: '1000000000000000000', // 1 token in wei
  fromAddress: '0x2254E4D1B41F2Dd3969a79b994E6ee8C3C6F2C71',
  slippage: 0.5, // 0.5% slippage tolerance
});

// Get unsigned transaction from route
const unsignedTx = await core.getUnsignedTransaction(routes);
console.log('Transaction data:', unsignedTx.data);

// Build claim transaction for completed bridge
const claimTx = await core.getClaimUnsignedTransaction({
  sourceNetworkId: 1,
  depositCount: 12345,
});
```

> NOTE: `getClaimUnsignedTransaction()` expects Agglayer Network ID, not Chain ID

#### Transaction History & Monitoring

```typescript
// Get transaction history with pagination
const transactions = await core.getTransactions({
  limit: 50,
  startAfter: 'nextStartAfterCursor', // cursor-based pagination
});

console.log(`Retrieved ${transactions.transactions.length} transactions`);
```

### Native Module - Blockchain Operations

The Native module provides direct blockchain interaction capabilities with agglayer chains.
Majority of interaction will happen via the `ERC20` class

#### Network & Balance Management

```typescript
const native = sdk.getNative();

const chainDetails = getNetwork(1);
// Get native token balance (ETH, MATIC, etc.)
const nativeBalance = await native.getNativeBalance(
  '0xFromAddress12345678901234567890123456789012345',
  1
);
console.log(`ETH balance: ${nativeBalance} wei`);

// Access chain registry for network information
const chainRegistry = native.getChainRegistry();
const ethereumConfig = chainRegistry.getChain(1);
const ethereumConfig = native.getNetwork(1); // OR for convinence
console.log(`RPC URL: ${sepoliaConfig.rpcUrl}`);
```

#### ERC20 Token Operations (balance, approve, transfer)

```typescript
// Create ERC20 instance for USDC on Sepolia
const usdc = native.erc20(
  '0x44499312f493F62f2DFd3C6435Ca3603EbFCeeBa',
  11155111
);

// Read operations
const balance = await usdc.getBalance(
  '0xFromAddress12345678901234567890123456789012345'
);
const allowance = await usdc.getAllowance(
  '0xFromAddress12345678901234567890123456789012345', // owner
  '0x1234567890123456789012345678901234567890' // spender
);

// Build approve transaction (not executed)
const approveTx = await usdc.buildApprove(
  '0xSpenderAddress1234567890123456789012345678901', // spender
  '1000000', // 1 USDC allowance
  '0xFromAddress12345678901234567890123456789012345' // from
);

// Build transaction parameters (not executed)
const transferTx = await usdc.buildTransfer(
  '0xRecipientAddress123456789012345678901234567890',
  '1000000', // 1 USDC (6 decimals)
  '0xFromAddress12345678901234567890123456789012345' // from
);

// Build transferFrom transaction
const transferFromTx = await usdc.buildTransferFrom(
  '0xFromAddress12345678901234567890123456789012345', // from
  '0xToAddress1234567890123456789012345678901234567', // to
  '500000', // 0.5 USDC
  '0xFromAddress12345678901234567890123456789012345' // spender
);
```

#### Cross-Chain Bridge Operations

```typescript
// Direct token bridging via ERC20 instance
const bridgeTx = await usdc.bridgeTo(
  137, // Polygon destination
  '0xRecipientOnPolygon1234567890123456789012345678',
  '1000000', // 1 USDC
  '0xFromAddress12345678901234567890123456789012345', // from
  {
    forceUpdateGlobalExitRoot: true,
    permitData: '0x', // optional permit data
  }
);

// Advanced bridge operations via Bridge instance
const bridge = native.bridge(
  '0x528e26b25a34a4A5d0dbDa1d57D318153d2ED582', // bridge contract
  11155111 // Sepolia
);

// Build bridge asset transaction
const bridgeAssetTx = await bridge.buildBridgeAsset(
  {
    destinationNetwork: 137,
    destinationAddress: '0xRecipientAddress123456789012345678901234567890',
    amount: '1000000000000000000', // 1 token in wei
    token: '0x44499312f493F62f2DFd3C6435Ca3603EbFCeeBa',
    forceUpdateGlobalExitRoot: true,
  },
  '0xFromAddress12345678901234567890123456789012345'
);

// Build claim transaction from bridge tx hash
const claimAssetTx = await bridge.buildClaimAssetFromHash(
  '0xBridgeTxHash123456789012345678901234567890123456789012345678',
  11155111, // source network where bridge tx occurred
  10000, // leaf index for the claim proof
  0, // bridge event index in tx (usually 0)
  '0xFromAddress12345678901234567890123456789012345' // claimer address
);

// Check if bridge deposit is already claimed
const isClaimed = await bridge.isClaimed({
  leafIndex: 12345,
  sourceBridgeNetwork: 11155111,
});

// Get wrapped token address on destination chain
const wrappedToken = await bridge.getWrappedTokenAddress({
  originNetwork: 11155111,
  originTokenAddress: '0x44499312f493F62f2DFd3C6435Ca3603EbFCeeBa',
});
```

#### Bridge Message Operations

```typescript
// Build bridge message transaction (for arbitrary data)
const bridgeMessageTx = await bridge.buildBridgeMessage(
  {
    destinationNetwork: 137,
    destinationAddress: '0xRecipientContract123456789012345678901234567',
    forceUpdateGlobalExitRoot: true,
    metadata: '0x1234', // arbitrary data payload
  },
  '0xFromAddress12345678901234567890123456789012345'
);

// Build claim message transaction from bridge tx hash
const claimMessageTx = await bridge.buildClaimMessageFromHash(
  '0xBridgeMessageTxHash12345678901234567890123456789012345678901234',
  11155111, // source network
  10000, // leaf index for the claim proof
  0, // message event index
  '0xFromAddress12345678901234567890123456789012345' // claimer
);
```

### aggkit Module - Bridge Tracking & Activity

The `AggkitBridgeAggregator` talks to two distinct aggkit services, each
with its own root URL:

- **Bridge service** (`/bridge/v1`) — one instance per L2 network.
  `AggkitAggregatorConfig.networks` maps networkId -> that network's
  bridge-service base URL. It answers per-network bridge/claim/token-mapping/
  proof queries and has no cross-network view of its own.
- **Bridge tracker** (`/tracker/v1`) — a **different aggkit service**: its
  own binary on its own port unless an aggkit-proxy fronts both alongside
  every bridge service. It already holds the cross-network view: it fans
  out server-side across every bridge service it is itself configured with
  and answers for all of them from ONE endpoint, so it is addressed by a
  single URL, not a per-network map — `AggkitAggregatorConfig.aggkitProxyUrl`.
  This field is **required** because it cannot be derived from `networks`
  (a bridge-service root does not serve `/tracker/v1`). Its
  `/tracker/v1/activity` route is also opt-in server-side: an aggkit
  deployment that has not configured/enabled the tracker for a network
  returns a plain 404 for it.

```typescript
import { AggkitBridgeAggregator } from '@agglayer/sdk';

const aggregator = new AggkitBridgeAggregator({
  networks: {
    1101: 'https://zkevm-bridge-service.example.com', // per-network bridge service
    1: 'https://ethereum-bridge-service.example.com',
  },
  // The bridge TRACKER — a separate aggkit service, not one of the URLs above.
  aggkitProxyUrl: 'https://aggkit-tracker.example.com',
});
```

Behind a single aggkit-proxy fronting everything, `aggkitProxyUrl` is simply
the same origin as every `networks` value — see the "Multi-Network Proxy
Configuration" example in `src/aggkit/index.ts`'s module doc for that
topology.

#### Token origin and wrapped tokens

Two on-chain helpers (no bridge-service involved, so they do not depend on
any syncer being up to date). Both need the network registered with a
`bridgeAddress` in the chain registry.

```typescript
// Is this token a wrapped token of another network's token?
// `isWrapped: false` means it originates on the queried network. It does not
// prove the address is a token: validate it first (e.g. getTokenMetadata).
const origin = await aggregator.getTokenOrigin(tokenAddress, networkId);
// { originNetwork: 0, originTokenAddress: '0x...', isWrapped: true }

// Where does each origin token live on `networkId`?
const results = await aggregator.getWrappedTokens({
  networkId,
  origins: [{ originNetwork: 0, originTokenAddress: '0x...' }],
});
// status 'found'  -> wrappedTokenAddress (the origin address on its own network)
// status 'absent' -> not deployed yet (it appears after the first bridge); re-check later
// status 'error'  -> lookup failed; do not treat it as 'absent'
```

#### Cross-Network Activity

```typescript
// One request: the tracker fans out server-side across every configured
// bridge service and returns one page (newest first) of the address's bridge
// history in a unified, deduped, already-claim-checked list. `count` is the
// total across all pages. `revision` is only sent by a tracker at
// `api_revision` 7 (`undefined` otherwise): see "Reorgs and finality" below.
const { bridges, count, revision, warnings } = await aggregator.getActivity({
  fromAddress: '0xFromAddress12345678901234567890123456789012345',
  pageNumber: 1, // 1-based, default 1
  pageSize: 20, // default 20, max 200
});
const totalPages = Math.ceil(count / 20);

// Ready-to-claim bridges: filter on `claim_status`. This is resolved
// server-side even without `includeTracking: true`.
const readyToClaim = bridges.filter(
  (item) => item.claim_status === 'readyToClaim'
);

// Claimed bridges: use the helper (`import { isAggkitClaimedStatus } from
// '@agglayer/sdk'`), not `claim_status === 'claimed'`. A
// tracker at `api_revision` 7 reports `'claimed_finalized'` once the claim is
// final, and the helper is true for both.
const claimed = bridges.filter((item) =>
  isAggkitClaimedStatus(item.claim_status)
);

// Or let the tracker filter by bridge status
// (`filterBridges=all|claimed|pending|readyToClaim|error`). Prefer this over
// client-side filtering: `count` and the pages are computed over the filtered
// set. `claimed` returns both `'claimed'` and `'claimed_finalized'` rows;
// `claimed_finalized` itself is not a filter value.
const { bridges: pending } = await aggregator.getActivity({
  fromAddress: '0xFromAddress12345678901234567890123456789012345',
  filterBridges: 'pending',
});
```

Pages are **not a consistent snapshot**: the tracker can add new bridges
between two requests, shifting older ones down. When walking every page,
deduplicate by `bridge.global_index` and, if `revision` changed (or, against
a tracker that does not send it, if `count` grew), start again from page 1.

##### Reorgs and finality (tracker `api_revision` 7)

A tracker at `api_revision` 7 follows reorgs. Everything in this section is
**optional in the types and only sent by `api_revision` 7**: against a
tracker at `api_revision` 6 the fields are `undefined` (meaning "unknown",
not `false`), `'claimed_finalized'` never appears, and the SDK works
unchanged.

- `claim_status` has a new value, `'claimed_finalized'`: the claim's block is
  final and the status never changes again. It is the only final state.
  `'claimed'` is **no longer final**: if a reorg removes the claim, the
  bridge goes back to `'readyToClaim'` or `'pending'`. Use
  `isAggkitClaimedStatus(status)` for "is it claimed?", and handle
  `'claimed_finalized'` wherever you `switch` over `AggkitClaimStatus`.
- `item.finalized` is `true` when a reorg can no longer change the row: its
  bridge is final and, if it is claimed, its claim is final too. An unclaimed
  row whose bridge is final also reads `true`, and goes back to `false` when
  it is claimed, until the claim is final.
- `item.creation_timestamp` (the sort key) can change if a reorg moves the
  bridge to another block. Identify a row by `bridge.global_index`.
- `revision` tells you when the pages you loaded went stale. It is an opaque
  hash of all of the address's activity (`v1:` + 64 hex characters), the same
  for every page and filter. It changes when a bridge is added, removed,
  corrected after a reorg or changes `claim_status`; it does **not** change
  when a row only becomes final. Compare it for equality only: it is not a
  counter.

```typescript
// 1. Load the pages you need and keep the revision of the first response.
let known = revision;

// 2. Poll cheaply and compare.
const poll = await aggregator.getActivity({
  fromAddress: '0xFromAddress12345678901234567890123456789012345',
  pageSize: 1,
});
if (poll.revision !== undefined && poll.revision !== known) {
  // 3. Something changed somewhere: reload the pages you had loaded.
  known = poll.revision;
}
// 4. After the last page of a full traversal, compare again and restart
//    from page 1 if it changed meanwhile.
```

`includeTracking` defaults to **`false`**, matching the tracker's own
server-side default. Passing `includeTracking: true` is not simply a richer
read — it **registers every still-unclaimed bridge in the result with the
tracker's supervised list**, i.e. it is a server-side write triggered by
what looks like a read. `claim_status` already resolves `'pending'` vs.
`'readyToClaim'` without it, so reserve `includeTracking: true` for callers
that specifically need the per-row step detail (`item.tracking`) that
requires it.

#### Bridge Transaction Tracking

```typescript
// Poll the aggkit bridge tracker for a single transaction's route/status,
// keyed by the SOURCE network id and the tx hash that created the bridge.
const trackingData = await aggregator.getBridgeTracking(
  11155111, // source network where the bridge tx occurred
  '0xBridgeTxHash123456789012345678901234567890123456789012345678'
);
```

The aggkit tracker (`tracker/v1`) has no push/subscription transport — only
this REST lookup — so callers must poll. ~5s between calls is a good
default (matches the dev-ui consumer). Stop polling as soon as either
terminal condition is met:

- `tracking_status === 'finished'`, or
- `tracking_status === 'error'` with `bridge_status: null` (the tracker gave
  up resolving the bridge at all — distinct from a step-level error, which
  reports `tracking_status: 'error'` too but with `bridge_status` populated
  and is retried by the tracker on its own).

Since tracker `api_revision` 7, `'finished'` means claimed **and final**
(`claim_status === 'claimed_finalized'`). With the claim done but its block
not final yet, the response stays `tracking_status: 'running'` with
`claim_status: 'claimed'`, and a reorg can move the tracking **backwards**
(to `'readyToClaim'` or `'pending'`, at an earlier step), so do not assume
it only moves forward. To show "claimed" before finality, use
`isAggkitClaimedStatus(trackingData.claim_status)`. The optional
`bridge_status.block_finalized` (also `api_revision` 7 only) says whether
the origin bridge block is final. A tracker at `api_revision` 6 reports
`'finished'` as soon as it sees the claim.

Keep polling through any other non-terminal state, including a regression
back to `'registered'` with `all_steps: null` — the FIRST call for a given
`(networkId, txHash)` pair registers it with the tracker, and the tracker
is stateful with a bounded retention window (`RetentionPeriod`); if a
tracked-but-not-yet-terminal bridge is evicted, the next poll silently
re-registers it from scratch (`'registered'`, `all_steps: null` again)
rather than erroring.

`tracking_status`, `bridge_type`, and each step's `status`/`step_name` ship
as bare string unions on the wire — not a numeric value with a `_string`
companion field, unlike `error_type` and certificate `status`, which do
keep the int + `_string` pair. See the `AggkitTrackingData` /
`AggkitBridgeStepPath` JSDoc in `src/aggkit/types.ts` for the full
wire-format reference.

A step's `status` can also be `'skipped'`
([agglayer/sdk#38](https://github.com/agglayer/sdk/issues/38)): the tracker
decided this step no longer needs verifying, e.g. because the bridge was
already claimed on the destination network before the tracker's own step
machine caught up. Do NOT assume a `'skipped'` step carries `error`,
`start_date`, or `end_date` — a live capture
(`src/aggkit/__fixtures__/tracker_l2l2_skipped_live.json`) shows a response
where only the step that had already started retrying before being
superseded keeps its dates and its last `transient` (0) `error`, while every
step downstream of it is entirely bare: `{step_index, step_name, status:
'skipped'}` and nothing else. A `error_type: 3`/`'skipped'` value has also
been observed (see the proxy's own example in the issue, modeled by the
synthetic `tracker_l2l2_skipped.json` fixture) on the step actually being
short-circuited, but this is not guaranteed either. See `AggkitStepStatus`
and `AggkitTrackerErrorType` in `src/aggkit/types.ts`.

`TrackingData` also carries `claim_status`
(`'pending' | 'readyToClaim' | 'claimed' | 'claimed_finalized' | 'error'`,
[agglayer/aggkit#1823](https://github.com/agglayer/aggkit/issues/1823), PR
[#1829](https://github.com/agglayer/aggkit/pull/1829);
`'claimed_finalized'` only from a tracker at `api_revision` 7) — use it instead of
inspecting `step_index`/`all_steps` by hand to decide whether to show a claim
button. Same PR adds a `WaitingL1InfoLeafAvailable` step, inserted
immediately before `WaitingClaim` on all three routes (L1->L2, L2->L1,
L2->L2): the resolving bridge-service (origin's, or destination's when the
origin is mainnet) syncing its L1 Info Tree far enough to include this
deposit's leaf, a prerequisite for the claim proof. See `AggkitClaimStatus`
and `AggkitBridgeStep` in `src/aggkit/types.ts`.

The activity endpoint's `AggkitActivityItem.claim_status`
([agglayer/aggkit#1830](https://github.com/agglayer/aggkit/issues/1830), PR
[#1831](https://github.com/agglayer/aggkit/pull/1831)) now reports this same
`'pending' | 'readyToClaim' | 'claimed' | 'claimed_finalized' | 'error'`
vocabulary, replacing the
old `claimed: 'true' | 'false' | 'error'` tri-state — **breaking**: a
consumer filtering on `claimed !== 'true'` to find claimable bridges must
switch to `claim_status === 'readyToClaim'`. `'readyToClaim'` vs `'pending'`
is resolved server-side even without `includeTracking: true` — no `tracking`
snapshot required on the item to tell them apart.

**Caveat ([agglayer/aggkit#1786](https://github.com/agglayer/aggkit/issues/1786), OPEN)**:
the tracker's `WaitingClaim` step routinely precedes actual claimability by
seconds to tens of seconds — it reflects only the tracker's own fast-path
read of the settlement tx's L1 receipt, not aggkit's separate bridge-service
L1-info-tree sync that a claim's proof fetch depends on. Gate claim-readiness
UX on your own check (e.g. the bridge-service's own status/proof
availability), not on the tracker reaching `WaitingClaim` (nor on
`claim_status === 'readyToClaim'`, which is derived from the same step
machine). `getClaimInputs`, documented next, is exactly that check. Whether
`WaitingL1InfoLeafAvailable` narrows this gap is not yet confirmed — it's a
new step, not a stated fix for #1786; treat the caveat as still in force
until #1786 itself closes.

#### Claim Readiness & Claim Inputs

```typescript
// Resolve the proof inputs needed to claim a single bridge deposit.
// `recordingNetworkId` is the network whose LOCAL EXIT TREE recorded the
// deposit — from an `AggkitActivityItem` row (`getActivity`) this is
// `item.bridge_network_id`, NOT the asset's `origin_network`.
const result = await aggregator.getClaimInputs({
  recordingNetworkId: item.bridge_network_id,
  destinationNetworkId: item.bridge.destination_network,
  depositCount: item.bridge.deposit_count,
});

if (!result.claimable) {
  // Not yet claimable is data, not an error: a well-formed request whose
  // deposit simply has not settled yet. `reason` is an OPEN union — always
  // keep a `default` branch, never an exhaustive `assertNever` switch.
  switch (result.reason) {
    case 'SOURCE_NOT_ON_L1_INFO_TREE':
      // still settling on the source network
      break;
    case 'DESTINATION_GER_NOT_INJECTED':
      // waiting for the destination to inject the global exit root
      break;
    default:
      // e.g. 'SYNCER_INCONSISTENT' (a syncer is resolving a reorg) — keep polling
      break;
  }
} else {
  // result.proof, result.leafIndex, result.sourceL1InfoTreeIndex
}
```

`getClaimInputs` throws **only** for genuine failures — `AggkitApiError` for
a real non-2xx response, a plain `Error` for a backend-contract violation or
a configuration problem, or a plain `Error` (its `.cause` carries the
original network error) for a transport failure after retries are
exhausted. A transport failure does **not** produce `AggkitApiError` — that
class is only ever constructed from an actual HTTP response, and a transport
failure never gets one; a caller branching on `instanceof AggkitApiError`
should treat the plain-`Error`/`.cause` case as a distinct outcome. It never
throws to signal "not ready yet"; not yet claimable is data, not an error,
and is always returned as the `{ claimable: false, reason, detail }` branch
above — there is no thrown not-ready state anywhere on this path.

**Routing.** `recordingNetworkId` is REQUIRED and keys the `network_id` sent
to both the L1-info-tree-index probe and the claim-proof call. It also keys
which aggkit instance answers **except** when `recordingNetworkId === 0`
(L1 has no dedicated instance): there, the destination L2's instance is used
instead, since it is the one that must also answer the injected-GER probe
(falling back to any configured instance if the destination itself isn't
configured). It is **not** the asset's `origin_network` — the two diverge for
native-gas-token withdrawals and for transfers of a token whose origin
differs from the network the transfer executed on. Passing `origin_network`
in those cases silently builds a well-formed proof for a different,
unrelated deposit, with no error raised anywhere. There is no
`originNetworkId` parameter to fall back to; it was removed rather than
deprecated, so a stale call site fails to compile instead of mis-routing at
runtime.

**Minimum supported aggkit: v0.11.0-rc9.** rc6 is the floor for the not-ready
classification described in this section only. This module also depends on
the tracker's activity endpoint (`getActivity`, `/tracker/v1/activity/from/{from_address}`),
which raises the effective floor further: that route did not exist before
rc8 (rc6/rc7 return a plain 404 for it), and `claim_status` on both the
activity rows and `AggkitTrackingData` did not land until
agglayer/aggkit#1829/#1831 — #1831's merge commit **is** the rc9 tag. On
rc8, `claim_status` is `undefined` at runtime despite being declared
required, so a `claim_status === 'readyToClaim'` filter (as this README
instructs) silently returns zero rows forever, with no error raised
anywhere. The effective minimum for this SDK is therefore **v0.11.0-rc9**.
Earlier releases (rc4/rc5) are not supported for the not-ready
classification below either — this SDK does not attempt to classify their
wire shapes, and a deployment on rc4/rc5 will see a genuine failure
(`AggkitApiError`) for any not-ready state these endpoints report. On the
rc6+ floor for that classification, the client
absorbs aggkit's not-ready wire shapes across `/l1-info-tree-index`,
`/injected-l1-info-leaf`, and `/claim-proof` into the same stable
`AggkitNotReadyReason` values — a 404 with a fixed not-ready prose, or a 503
while a syncer resolves a reorg (`SYNCER_INCONSISTENT` — reachable from ALL
THREE of those endpoints, not just `/l1-info-tree-index`) — while any 500 on
any of the three is unconditionally a genuine fault and throws
`AggkitApiError`. `AggkitNotReadyReason` currently has five members:
`SOURCE_NOT_ON_L1_INFO_TREE` and `DESTINATION_GER_NOT_INJECTED` (shown in the
switch above), plus `SYNCER_INCONSISTENT`, `L1_INFO_LEAF_NOT_INDEXED` (the
destination's GER _is_ already injected; a different syncer is merely a few
blocks behind indexing that leaf), and `CLAIM_PROOF_NOT_AVAILABLE` (the
`/claim-proof` call itself is waiting on one of several syncers). The union
is open — see the `default` branch above.

## ⚙️ Configuration

### SDK Configuration Options

The SDK provides comprehensive configuration capabilities for both modules with sensible defaults and extensive customization options.

#### Complete Configuration Example

```typescript
import { AggLayerSDK, SDK_MODES } from '@agglayer/sdk';

const sdk = new AggLayerSDK({
  // Module Selection - Choose which modules to enable
  mode: [SDK_MODES.CORE, SDK_MODES.NATIVE],

  // Core Module Configuration
  core: {
    // ARC API Configuration
    apiBaseUrl: 'https://api.agglayer.com', // Default: 'https://api.agglayer.com'
    apiTimeout: 30000, // Default: 30000 (30 seconds)
    // Implementation pending for websocket
    // websocketBaseUrl: 'wss://ws.agglayer.com', // Optional: For transactions history
  },

  // Native Module Configuration
  native: {
    // Default network for operations
    defaultNetwork: 1, // Default: 1 (Ethereum)

    // Custom chain configurations
    chains: [
      {
        chainId: 1,
        networkId: 1,
        name: 'Ethereum Mainnet',
        rpcUrl: 'https://eth-mainnet.g.alchemy.com/v2/your-api-key',
        nativeCurrency: {
          name: 'Ether',
          symbol: 'ETH',
          decimals: 18,
        },
        blockExplorer: {
          name: 'Etherscan',
          url: 'https://etherscan.io',
        },
        bridgeAddress: '0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe',
        proofApiUrl: 'https://proof-api.polygonzkevmchain.com',
        isTestnet: false,
      },
      {
        chainId: 137,
        networkId: 137,
        name: 'Polygon Mainnet',
        rpcUrl: 'https://polygon-mainnet.g.alchemy.com/v2/your-api-key',
        nativeCurrency: {
          name: 'MATIC',
          symbol: 'MATIC',
          decimals: 18,
        },
        bridgeAddress: '0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe',
        isTestnet: false,
      },
    ],

    // Override RPC URLs for existing chains
    customRpcUrls: {
      1: 'https://your-premium-ethereum-rpc.com',
      137: 'https://your-premium-polygon-rpc.com',
      11155111: 'https://sepolia.infura.io/v3/your-project-id',
    },
  },
});
```

#### Core Module Configuration

```typescript
interface CoreConfig {
  apiBaseUrl?: string; // ARC API base URL
  apiTimeout?: number; // Request timeout in milliseconds
  // websocketBaseUrl?: string;  // WebSocket endpoint for real-time updates
}
```

**Default Values:**

- `apiBaseUrl`: `'https://arc-api.polygon.technology'`
- `apiTimeout`: `30000` (30 seconds)

#### Native Module Configuration

```typescript
interface NativeConfig {
  defaultNetwork?: number; // Default chain ID for operations
  chains?: ChainConfig[]; // Custom chain configurations
  customRpcUrls?: Record<number, string>; // Override RPC URLs by chain ID
}

interface ChainConfig {
  chainId: number; // EIP-155 chain identifier
  networkId: number; // Network identifier (usually same as chainId)
  name: string; // Human-readable chain name
  rpcUrl: string; // RPC endpoint URL
  nativeCurrency: {
    // Native token configuration
    name: string;
    symbol: string;
    decimals: number;
  };
  blockExplorer?: {
    // Optional block explorer
    name: string;
    url: string;
  };
  bridgeAddress?: string; // Bridge contract address
  proofApiUrl?: string; // Proof generation API endpoint
  isTestnet?: boolean; // Network type flag
  isLocal?: boolean; // Local development network flag
}
```

**Default Values:**

- `defaultNetwork`: `1` (Ethereum mainnet)
- `chains`: Built-in registry with major networks
- `customRpcUrls`: `{}`

### Module-Specific Configurations

#### Core-Only Setup (API Integration)

```typescript
const coreOnlySDK = new AggLayerSDK({
  mode: [SDK_MODES.CORE],
  core: {
    apiBaseUrl: 'https://api.agglayer.com',
    apiTimeout: 45000, // Increased timeout for complex operations
    // websocketBaseUrl: 'wss://ws.agglayer.com'
  },
});

const core = coreOnlySDK.getCore();
```

#### Native-Only Setup (Blockchain Operations)

```typescript
const nativeOnlySDK = new AggLayerSDK({
  mode: [SDK_MODES.NATIVE],
  native: {
    defaultNetwork: 1, // Ethereum Mainnet
    customRpcUrls: {
      1: 'https://eth-mainnet.g.alchemy.com/v2/your-key',
      137: 'https://polygon-mainnet.g.alchemy.com/v2/your-key',
    },
  },
});

const native = nativeOnlySDK.getNative();
```

#### Environment-Specific Configurations

```typescript
// Development Configuration
const devConfig = {
  mode: [SDK_MODES.CORE, SDK_MODES.NATIVE],
  core: {
    apiBaseUrl: 'http://localhost:3001', // Local development server
    apiTimeout: 10000,
  },
  native: {
    defaultNetwork: 11155111, // Sepolia testnet
    customRpcUrls: {
      11155111: 'http://localhost:8545', // Local Ethereum fork
    },
  },
};

// Production Configuration
const prodConfig = {
  mode: [SDK_MODES.CORE, SDK_MODES.NATIVE],
  core: {
    apiBaseUrl: 'https://api.agglayer.com',
    apiTimeout: 30000,
  },
  native: {
    defaultNetwork: 1, // Ethereum Mainnet
    customRpcUrls: {
      1: process.env.ETHEREUM_RPC_URL,
      137: process.env.POLYGON_RPC_URL,
    },
  },
};

// Use environment-appropriate config
const config = process.env.NODE_ENV === 'production' ? prodConfig : devConfig;
const sdk = new AggLayerSDK(config);
```

### Built-in Chain Registry

The SDK includes a comprehensive registry of popular networks:

- **Ethereum Mainnet** (Chain ID: 1)
- **Katana** (Chain ID: 747474)
- **Sepolia Testnet** (Chain ID: 11155111)

<!-- - **Bokuto Testnet** (Chain ID: 2442) -->

Additional networks can be added via the `chains` configuration option.

## 🔧 Architecture & Design Principles

The SDK employs a **modular microservice architecture** with strict separation of concerns:

### Core Module (`SDK_MODES.CORE`)

Core module primarily supports the features based on ARC API

- **Chain Registry**: Comprehensive chain management
- **Route Discovery**: Intelligently find routes for bridging, across agglayer bridge and other aggregators
- **Transaction Orchestration**: Prepare unsigned executable transactions based on routes
- **Transactions Activity and History**: Track status of transactions to perform aadditional functions like claim or view history of transactions.

### Native Module (`SDK_MODES.NATIVE`)

Interact with blockchain and agglayer bridge directly, this does not involve any additional APIs(except for proof generation)

- **ERC20 Token Operations**: Standards-compliant token interactions(getBalance, getAllowance, buildApprove, etc)
- **Bridge Infrastructure**: Cross-chain asset transfer protocols (like bridgeTo, claimAsset, etc via ERC20 interface)

### Key Design Principles

- **Type-First Development**: 100% TypeScript with strict mode enabled
- **Flexible Configuration**: Zero-config defaults with progressive customization
- **Immutable Data Structures**: Predictable state management
- **Error-First Callbacks**: Comprehensive error handling patterns
- **Smart Defaults**: Intelligent fallbacks that work out-of-the-box
- **Modular Loading**: Tree-shakeable imports for optimized bundles

## � Release Channels & Versioning

The SDK follows semantic versioning with multiple release channels for different stability requirements:

| Channel  | Description                | Stability           | Installation                      | Use Case                        |
| -------- | -------------------------- | ------------------- | --------------------------------- | ------------------------------- |
| `latest` | Stable production releases | ✅ Production Ready | `npm install @agglayer/sdk`       | Production applications         |
| `beta`   | Release candidates         | ⚠️ Testing          | `npm install @agglayer/sdk@beta`  | Pre-production testing          |
| `alpha`  | Early feature previews     | 🚧 Experimental     | `npm install @agglayer/sdk@alpha` | Feature development             |
| `dev`    | Internal use               | 🔧 Development      | `npm install @agglayer/sdk@dev`   | SDK development & bleeding edge |

### Release Strategy

- **Stable releases** (`v1.0.0`, `v2.0.0`): Thoroughly tested, API-stable versions
- **Beta releases** (`v1.0.0-beta.1`): Feature-complete candidates with minimal changes expected
- **Alpha releases** (`v1.0.0-alpha.1`): Early access to new features, API may change
- **Dev releases** (`v1.0.0-dev.1`): Internal use

The source of the SDK lives in the `sdk/` folder of [agglayer/aggkit](https://github.com/agglayer/aggkit). Releases are
still published from [agglayer/sdk](https://github.com/agglayer/sdk) until publishing moves to this repository; see
[RELEASE.md](./RELEASE.md).

## Quick Reference

### Common Configuration Patterns

```typescript
// Development with testnet
const devSdk = new AggLayerSDK({
  mode: [SDK_MODES.CORE, SDK_MODES.NATIVE],
  core: {
    apiBaseUrl: 'https://api-testnet.agglayer.com',
  },
  native: {
    defaultNetwork: 11155111, // Sepolia testnet
  },
});

// Production with custom timeouts
const prodSdk = new AggLayerSDK({
  core: {
    apiTimeout: 60000, // 60 second timeout
  },
});

// Multi-chain setup
const multiChainSdk = new AggLayerSDK({
  mode: [SDK_MODES.NATIVE],
  native: {
    defaultNetwork: 1,
    customRpcUrls: {
      1: 'https://ethereum-mainnet.infura.io/v3/YOUR_KEY',
      137: 'https://polygon-mainnet.infura.io/v3/YOUR_KEY',
      42161: 'https://arbitrum-mainnet.infura.io/v3/YOUR_KEY',
    },
  },
});
```

## 🔧 Development & Contributing

### Prerequisites

- **Node.js** 24 and **pnpm** (the package itself supports Node.js 18+)
- **TypeScript** 4.9+
- **Git** for version control

### Local Development Setup

```bash
# Clone the repository: the sdk is the sdk/ folder of agglayer/aggkit
git clone https://github.com/agglayer/aggkit.git
cd aggkit

# Install the dependencies of the workspace, from the root
pnpm install --frozen-lockfile

# Build the sdk
pnpm --filter @agglayer/sdk run build

# Start development mode with hot reload
cd sdk && pnpm run dev
```

The scripts below are run in the `sdk/` folder with `pnpm run <script>`, or from the root of the repository with
`pnpm --filter @agglayer/sdk run <script>`. The workspace installs no dependency script and does not accept a version
that is younger than 14 days; add dependencies with `pnpm --filter @agglayer/sdk add <name>` and commit the root `pnpm-lock.yaml`.

### Available Development Scripts

| Script                  | Description                                | Usage                                 |
| ----------------------- | ------------------------------------------ | ------------------------------------- |
| `npm run build`         | Production build with optimizations        | CI/CD and release preparation         |
| `npm run dev`           | Development build with watch mode          | Local development with hot reload     |
| `npm run typecheck`     | TypeScript type checking without emit      | Validate types before commits         |
| `npm run test`          | Run complete test suite                    | Continuous testing during development |
| `npm run test:run`      | Single test run without watch              | CI/CD pipeline testing                |
| `npm run test:coverage` | Generate test coverage reports             | Quality assurance metrics             |
| `npm run test:watch`    | Interactive test runner with file watching | TDD development workflow              |
| `npm run lint`          | ESLint code quality analysis               | Code style enforcement                |
| `npm run lint:fix`      | Auto-fix ESLint issues                     | Automated code style corrections      |
| `npm run format`        | Prettier code formatting                   | Consistent code style across codebase |
| `npm run format:check`  | Validate code formatting                   | CI/CD formatting verification         |
| `npm run clean`         | Remove build artifacts                     | Clean slate rebuilds                  |

## 🚨 Error Handling & Debugging

### Comprehensive Error Types

The SDK provides detailed error information for all failure scenarios:

```typescript
try {
  const routes = await core.getRoutes({
    fromChainId: 1,
    toChainId: 137,
    fromTokenAddress: '0xinvalid',
    toTokenAddress: '0x...',
    amount: '1000000000000000000',
    fromAddress: '0x...',
  });
} catch (error) {
  if (error instanceof ValidationError) {
    console.error('Input validation failed:', error.message);
    console.error('Field:', error.field);
    console.error('Value:', error.value);
  } else if (error instanceof NetworkError) {
    console.error('Network request failed:', error.message);
    console.error('Status:', error.status);
    console.error('Endpoint:', error.url);
  } else if (error instanceof ContractError) {
    console.error('Contract interaction failed:', error.message);
    console.error('Contract:', error.address);
    console.error('Function:', error.functionName);
  }
}
```

## ⚠️ Breaking Changes

### `ChainRegistry.getChainByNetworkId()` registration precedence (base branch, commit `b9a990c`)

**Not introduced by this PR** — this shipped on the base branch
(`origin/feat/aggkit-bridge-client`), independent of anything in this fix
branch. Recorded here because its blast radius crosses module boundaries and
was otherwise undocumented (reviewer comment 3862898221).

`ChainRegistry.getChainByNetworkId()` now resolves networkId collisions with
consumer precedence in every case, not just when the consumer picks a
brand-new chainId. Previously, `defaultChainIds` was frozen at construction
and never cleared, so a consumer re-registering one of the SDK's own
built-in default chainIds (e.g. the real Sepolia chainId, `11155111`) stayed
flagged as a default alongside the SDK's pre-seeded entry for that same
networkId, and `getChainByNetworkId()` fell back to whichever of the two was
registered first — in practice, always the SDK's own default (e.g. Ethereum
mainnet at networkId 0), never the consumer's override. `registerChain()`
now deletes a chainId from `defaultChainIds` on every call, so any
re-registration — whether it introduces a brand-new chainId or reuses one of
the SDK's own defaults — immediately graduates that chainId to
consumer-registered status and wins the collision, independent of
registration order.

Consumers who register a chain at a networkId already used by an SDK
default, using the SDK's own default chainId for that chain, will now see
`getChainByNetworkId()` (and everything downstream of it) resolve to their
registration instead of the SDK default; this is the intended fix, but is a
behavior change for anyone who was relying on (or unaware of) the previous
frozen-defaults fallback. **The blast radius is not limited to aggkit**: it
includes the existing NATIVE path via `BridgeUtil.fromNetworkId`
(`src/native/bridge/bridge.ts:280`, `:307`, `:330`), which resolves chain
configuration for native bridge operations, in addition to
`AggkitBridgeAggregator.getTokenMetadata` (`src/aggkit/aggregator.ts`). Any
consumer relying on the old first-registered/frozen-defaults fallback for a
re-registered default chainId will see different resolution results after
this change.

### `AggkitBridgeAggregator.getClaimInputs` (this PR)

Two related breaking changes to this method:

1. **`originNetworkId` removed, `recordingNetworkId` now required.** The
   parameter was routing claim-proof lookups by the asset's `origin_network`,
   which silently builds a well-formed proof against the wrong network's
   exit tree for native-gas-token withdrawals and for cross-network
   transfers of a token whose origin differs from the network the transfer
   executed on (comment 3847422009). `originNetworkId` is declared as
   `never` rather than deprecated, so a stale call site is a compile error;
   a JS caller that still passes it gets a thrown migration `Error` at
   runtime. Replace `originNetworkId` with `recordingNetworkId` —
   `AggkitActivityItem.bridge_network_id` from `getActivity` rows — never
   the asset's `origin_network`.
2. **"Not yet claimable" changed from a thrown, fabricated `AggkitApiError`
   to a returned result union.** Previously a not-ready source or
   destination state was reported as a thrown `AggkitApiError` with an
   `httpStatus` that did not correspond to any real aggkit response
   (comments 3847523270 / 3847600104). `getClaimInputs` now returns
   `AggkitClaimInputsResult = AggkitClaimInputsReady | AggkitClaimInputsNotReady`
   (discriminated on `claimable`) — a not-ready deposit is
   `{ claimable: false, reason, detail }`, not a `catch` branch. Callers that
   wrapped `getClaimInputs` in a `try`/`catch` to detect "not ready yet" must
   switch to checking `result.claimable` instead; genuine failures (a real
   non-2xx response, a transport failure, or a config/contract violation)
   still throw.

### `AggkitBridgeAggregator.getActivity` now wraps aggkit's bridgetracker `/tracker/v1/activity`, not a client-side `/bridge/v1` fan-out; `getReadyToClaimCount` is REMOVED (issues #30, #31)

`getActivity` previously fanned out client-side across every configured
network's `/bridge/v1` instance (`getBridges` x2 + `getClaims` x2 per
network, plus per-row `/l1-info-tree-index` / `/injected-l1-info-leaf`
probes), paginated with an opaque cursor. It now does none of that: it is a
thin passthrough to aggkit's bridgetracker
`GET /tracker/v1/activity/from/{from_address}`, which already fans out
server-side across every bridge service it is configured with and returns
one unified, deduped, already-claim-checked list in a single request. The
tracker component owns the cross-network view, not any single bridge service.

- **BREAKING: `AggkitAggregatorConfig.aggkitProxyUrl` is new and required.**
  The tracker is a _different aggkit service_ from the bridge services in
  `networks` (its own binary on its own port unless an aggkit-proxy fronts
  both), so it gets its own root URL — one URL, not a per-network map, since
  the tracker already answers for every network from one endpoint. Behind an
  aggkit-proxy this is simply the same origin as the `networks` values.
  Consequently `getActivity` issues exactly one request and no longer tries
  each configured network in turn: that loop was never real failover, only N
  guesses at where the single tracker lives (each per-network client derived
  its own `<baseUrl>/tracker/v1`), and it rewrapped errors so an
  `AggkitApiError` reached callers as a plain `Error`. Errors from the
  tracker now propagate unchanged. `AggkitBridgeClientConfig` gains an
  optional `trackerBaseUrl` for the same reason; omitted, it falls back to
  `baseUrl`, which is correct only behind such a proxy.

- **New signature and return shape.** `getActivity(params: { fromAddress:
string; includeTracking?: boolean; filterBridges?: AggkitActivityFilter;
pageNumber?: number; pageSize?: number })` (page-number pagination, no more
  `cursor`/`order`) returns `AggkitActivityResult = { bridges:
AggkitActivityItem[]; count: number; warnings:
AggkitActivityWarning[] }` — see its module doc in `types.ts` for the full
  contract and trade-offs versus the old fan-out (server-side pagination;
  `claim_status: AggkitClaimStatus` + optional `tracking` instead of the old
  BRIDGED/LEAF_INCLUDED/READY_TO_CLAIM/CLAIMED derivation; `warnings` instead
  of `failedNetworks`).
- **Removed types**: `AggkitTransaction`, `AggkitTransactionStatus`,
  `AggkitFailedNetwork`, `AggkitActivityPage`, `AggkitPageCursor`,
  `AggkitSourceCursorState`, `AggkitReadyToClaimCountResult`, and the
  `decodeCursor` export. Replaced by `AggkitActivityBridge`,
  `AggkitActivityClaim`, `AggkitActivityItem`, `AggkitActivityWarning`,
  `AggkitActivityResult`.
- **`AggkitBridgeAggregator.getReadyToClaimCount` is REMOVED entirely**
  (it can no longer disagree with `getActivity` on the same row the way
  issue #31 described, because there is no separate fan-out left to
  disagree). Derive a ready-to-claim count yourself from `getActivity`'s
  result: filter `claim_status === 'readyToClaim'` (mirrors how a consumer
  already has to interpret this result for status display —
  agglayer-dev-ui's own `app/services/activity.ts` `deriveStatus` is one
  worked example).
- **New**: `AggkitBridgeClient.getActivity` (the client method the aggregator
  delegates to) is available directly for callers that already talk to one
  aggkit origin and don't need the aggregator. It is not network-scoped —
  it hits `trackerBaseUrl` (default `baseUrl`) and ignores the client's
  `networkId`.

### `AggkitActivityItem.claimed` renamed to `claim_status`, revalued to the tracker's own vocabulary (agglayer/aggkit#1830, PR [#1831](https://github.com/agglayer/aggkit/pull/1831))

`GET /tracker/v1/activity/from/{from_address}`'s per-bridge claim field used
to be a plain tri-state mirroring only the destination bridge contract's
`isClaimed()` call. It is now `claim_status: AggkitClaimStatus` — the same
`'pending' | 'readyToClaim' | 'claimed' | 'error'` vocabulary
`AggkitTrackingData.claim_status` already used (PR #1829) — so a consumer no
longer needs `includeTracking: true` and a `tracking` inspection just to
tell "still pending" apart from "ready to claim": the tracker resolves
`readyToClaim` directly against the bridge-service `/l1-info-tree-index` +
`/injected-l1-info-leaf` endpoints server-side either way.

- **Breaking**: `claimed: 'true' | 'false' | 'error'` is GONE. Replace
  `claimed !== 'true'` with `claim_status === 'readyToClaim'` (not
  `!== 'claimed'` — that would still include `'pending'`) to find claimable
  bridges; replace `claimed === 'error'` with `claim_status === 'error'`
  unchanged.
- `errors` may now carry a `readiness` key (in addition to the existing
  `claim` key) when the direct readiness probe itself failed while the
  bridge was still unclaimed — `claim_status` conservatively stays
  `'pending'` in that case rather than surfacing as `'error'`.
- No fixture yet captures this field (all `__fixtures__/tracker_*.json`
  predate #1831).

## 📈 Roadmap & Future Development

### Upcoming Features

- User input validations
- Runtime api response validation using zod
- WebSocket support for real-time updates of transactions and their status

---

<div align="center">

**Built with ❤️ by the AggLayer Team**

[⭐ Star us on GitHub](https://github.com/agglayer/aggkit) • [🐛 Report Issues](https://github.com/agglayer/aggkit/issues)

</div>
