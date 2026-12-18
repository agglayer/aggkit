# Configuration Guide

This app is configured through `config.json` at the project root. The app fetches
`/config.json` **at runtime**, once per page load — it is not imported as a module or
bundled into the JS at build time. This is what lets a single built app (in particular, a
single Docker image — see [`docs/docker.md`](./docker.md)) be repointed at different
configuration without a rebuild.

The dev server does **not** hot-reload changes to `config.json` — it never watches the
file, because nothing imports it anymore. The actual workflow is cheaper than the old
Next-rebuild-on-import behavior: after editing the root `config.json`, run

```bash
node ./scripts/syncPublicConfig.mjs
```

in a second terminal (this validates the file and byte-copies it to the gitignored
`public/config.json`, which the dev server serves as a static file), then reload the
browser tab. No Next build/recompile is involved. `pnpm run dev` and `pnpm run build`
both already run this sync automatically before starting/building — you only need to run
it manually mid-session, after an edit, without restarting the dev server.

**Syncing from a config file outside the repo:** set `DEV_UI_CONFIG_PATH` to sync
`public/config.json` from a different source file instead of the repo-root `config.json`
— useful for switching between saved configs (e.g. a devnet config kept outside the repo)
without overwriting the tracked `config.json`. Accepts an absolute path, a path relative
to the repo root, or a `~`-prefixed path (expanded against the home directory, since a
value set via an IDE launch config is not passed through a shell):

```bash
DEV_UI_CONFIG_PATH=~/my-configs/config-devnet.json pnpm run dev
```

This only affects `public/config.json` (what the dev server serves) — the repo-root
`config.json` is left untouched. See [`DEV_UI_CONFIG_PATH`](#dev_ui_config_path-script-level-not-a-next_public_-variable)
under [Environment Variables](#environment-variables) below.

**Devnet corollary:** `scripts/kurtosisDevnetEnv.mjs` writes the **root** `config.json`
only. `public/config.json` — and therefore what the dev server actually serves — stays
stale until the next `pnpm run dev` (which re-syncs on start) or a manual
`node ./scripts/syncPublicConfig.mjs`. If you already have `pnpm run dev` running when
you re-run `kurtosisDevnetEnv.mjs`, re-sync (or restart `pnpm run dev`) before reloading
the browser.

**Config is read once per page load — there is no live reconfiguration.** The app fetches
`/config.json` a single time when it mounts (plus once per explicit user "Retry" after a
failed fetch), and never polls or re-fetches it afterward. To pick up a new
`config.json`, reload the page after the new file is being served (dev: after a sync;
container: after a restart with a different mount — see
[`docs/docker.md`](./docker.md)). This is a deliberate design constraint, not a gap:
`@agglayer/sdk`'s chain registry is an append-only singleton with no reset/clear method,
so silently re-initializing the app in place against different config (without a reload)
could leave stale chain data resident from the previous config.

## WalletConnect / Reown: `walletConnect.projectId`

A single required top-level field:

```json
{
  "walletConnect": {
    "projectId": "your-real-reown-cloud-project-id"
  }
}
```

This is the [Reown Cloud](https://cloud.reown.com) (formerly WalletConnect Cloud) project
id used to initialize AppKit (`app/context/wallet.tsx`). It is **read from the runtime
config, not baked into the JS bundle** — this is what lets a single built Docker image be
repointed at a different project id per deployment, with no rebuild (see
[`docs/docker.md`](./docker.md)).

**Required, but a placeholder is a valid value.** `walletConnect.projectId` must be
present and non-empty (a config.json missing it, or with an empty string, fails both the
app's Zod validation and the container's structural `jq` check — see
[Validation](#validation) below). The checked-in placeholder `YOUR_PROJECT_ID_HERE`
satisfies that requirement while still triggering the graceful degraded `basic: true` mode
described below — leaving the placeholder in place is a supported, working configuration;
an empty string or a missing field is not.

If left at the placeholder `YOUR_PROJECT_ID_HERE` (or any other non-real-shaped/empty
value), AppKit runs in a degraded `basic` mode: injected-wallet connect fully works, only
WalletConnect-cloud features (wallet directory images, remote config) are skipped, along
with a handful of benign 401/403 console lines from Reown endpoints. Get a real id at
https://cloud.reown.com.

### Environment override (local dev / Cloudflare only)

`NEXT_PUBLIC_PROJECT_ID`, if set, overrides `walletConnect.projectId` — the same
precedence rule as `NEXT_PUBLIC_AGGKIT_PROXY` below (env wins over the served config when
both are present). This exists purely as a local-dev/Playwright convenience, so
`pnpm run dev` and the Playwright configs keep working without editing `config.json`.

**This override is build-time only and has no effect in a prebuilt container image.**
`build:production`'s `.env.production` deliberately never sets `NEXT_PUBLIC_PROJECT_ID`
(see that file's own header comment), so a published Docker image never has an override to
fall back to and always reads the mounted `config.json`'s value — exactly the property the
two-configs-one-image proof in `docs/docker.md` demonstrates. The Cloudflare Workers
deploy path is unaffected: `deploy.yaml` sets `NEXT_PUBLIC_PROJECT_ID` as a real build-time
secret, which still takes effect there since that path has no runtime config bind mount at
all — the entire app config, including `walletConnect.projectId`, is decided once at build
time for that deployment target.

Supporting files:
- `config/configSchema.mjs` — shared Zod schema (single source of truth)
- `config/configValidator.mjs` — schema + validator used by CLI and app startup
- `config/configLoader.mjs` — shared browser-safe validate-and-normalize path (also resolves a relative `aggkitProxy` URL — see below)
- `config/configLoaderNode.mjs` — Node-side loader (CLI scripts, `scripts/syncPublicConfig.mjs`)
- `app/configLoader.ts` — browser `fetch` adapter, used by the app's startup gate
- `app/config.ts` — transforms JSON into typed objects
- `app/types/config.ts` — type definitions
- `app/utils/config.ts` — config utilities

## Aggkit Bridge APIs: `aggkitProxy`

Each app mode's aggkit backend is configured with a single field:

| Field | Shape | Use when |
|---|---|---|
| `aggkitProxy` | A single URL (or origin-relative path) | One `aggkit-proxy` instance (PROXY + TRACKER components, see [`docs/deployment.md`](./deployment.md)) fronts **every** network in the mode, multiplexing by the `network_id` query parameter. This is every shipped mode's shape — `mainnet`, `testnet`, and `devnet` all use `aggkitProxy` in the committed `config.json`. |

The app appends `/bridge/v1` to whichever URL it resolves for a mode when making bridge
API requests.

```json
{
  "appModes": {
    "configs": {
      "devnet": {
        "aggkitProxy": "http://127.0.0.1:33460/aggkitapi"
      }
    }
  }
}
```

This is the correct shape whenever one `aggkit-proxy` instance multiplexes every network
in the mode (any number of L2s, including just one) — routing happens server-side, keyed
off the `network_id` query parameter, so the URL itself never varies per chain. Internally,
the app fans this single value out to every non-L1 chain's network ID before handing it to
the SDK, so every downstream consumer (the SDK aggregator, `app/utils/appMode.ts`) still
sees one URL per network — `aggkitProxy` only changes what you write in `config.json`, not
how the app calls aggkit.

`aggkitProxy` may be omitted entirely to mark a mode "not yet configured" — see
[Validation](#validation) below.

To load-test an `aggkitProxy` deployment at scale (many simulated users bridging
concurrently through it), see [`loadtest/README.md`](../loadtest/README.md).

### Removed: the per-network `aggkitBridgeApis` map

Earlier versions of this schema also accepted `aggkitBridgeApis` — an object mapping L2
network IDs to distinct per-network aggkit REST base URLs, for a mode whose networks were
**not** behind one shared proxy — mutually exclusive with `aggkitProxy`. That field has
been **removed from the schema entirely** (`config/configSchema.mjs`'s `.strict()` check
now rejects it as an unrecognized key): every mode this app ships now goes through one
aggkit-proxy, so the per-network map no longer models anything this repo's own
`config.json` needs, and keeping a second, unused form around was pure surface area.

**This is a deliberate, temporary, tracked cross-repo skew, not an oversight:**
kurtosis-cdk's dev-ui config template
(`static_files/additional_services/bridge-ui/aggkit-dev-ui-config.json.tmpl`) still
generates the old `aggkitBridgeApis` field as of this writing. A config produced by that
template will fail this schema's validation (`Unrecognized key: "aggkitBridgeApis"`)
until that template is migrated to emit `aggkitProxy` instead — a follow-up tracked
separately, kurtosis-cdk-side.

If you have an existing `config.json` using `aggkitBridgeApis`, convert each entry to a
single `aggkitProxy` per mode. If a mode's networks genuinely have distinct, non-proxied
backends, there is currently no supported way to express that in this schema — front them
with an aggkit-proxy instance first (see [`docs/deployment.md`](./deployment.md)).

### Environment overrides

If set, `NEXT_PUBLIC_AGGKIT_PROXY` (a bare URL string) overrides every mode's `aggkitProxy`
value for that build environment: it is fanned out over every non-L1 network ID in every
app mode, exactly like a mode's own `aggkitProxy` field would be, and wins over the served
config.json when both are present.

This merge happens at page-load time, inside the app's config bootstrap — not at build
time — but the *value* of the variable is still fixed at build time, because Next.js
inlines `NEXT_PUBLIC_*` variables into the JS bundle when it builds.

**This override is build-time only and has no effect in a prebuilt container image.**
A published Docker image (see [`docs/docker.md`](./docker.md)) is built with it unset, so
the override is a structural no-op there — the mounted `config.json` is the *only*
configuration mechanism in a container. It remains useful for local dev and Cloudflare
Workers builds (see the Kurtosis setup below, and `.env.example`), where it is genuinely
evaluated at each build.

### Relative `aggkitProxy` URLs

An `aggkitProxy` value may be an absolute URL, or a single origin-relative path (exactly
one leading slash, e.g. `/aggkitapi`). A relative value is resolved against the page's own
origin (`window.location.origin` in the browser) the moment the config is loaded, so every
consumer downstream — the SDK, the tracker preflight check — only ever sees an absolute
URL. Protocol-relative values (`//host`) are deliberately rejected: they would change
origin, reintroducing the cross-origin surface that relative URLs exist to remove. This is
the single-origin reverse-proxy path described in [`docs/deployment.md`](./deployment.md)
(`/aggkitapi/* → aggkit-proxy`).

A relative URL is **only** accepted for `aggkitProxy`. `rpcUrl`, `explorerUrl`, and
`iconUrl` on a chain, and every `externalLinks` value, remain absolute-URL-only — wallets
require an absolute RPC URL, and explorer/icon/external links are inherently cross-origin.

### Kurtosis / Local Devnet Setup

When running agglayer against a Kurtosis enclave (local devnet), the aggkit service is accessed through an enclave proxy. The proxy routes RPC calls by path and aggkit bridge calls by network ID query parameter.

**Automated setup (recommended):**

```bash
cd /path/to/agglayer-dev-ui

# Run this after bringing up the enclave
node scripts/kurtosisDevnetEnv.mjs --enclave cdk [--l2-suffixes 001,002] [--proxy-service <name>]
```

This script automatically:
1. Discovers L2 suffixes from the enclave (defaults to `[001, 002]`, or override with `--l2-suffixes`)
2. Resolves all RPC URLs (L1 and both L2s)
3. Discovers the haproxy proxy service name (defaults to automatic discovery, or override with `--proxy-service`)
4. Writes `config.json` with `chains.DEVNET_L1`, `chains.DEVNET_L2_001`, `chains.DEVNET_L2_002`, and `appModes.configs.devnet.aggkitProxy` set to the enclave's live proxy URL
5. Writes `.env.local` with `NEXT_PUBLIC_AGGKIT_PROXY` set to that same proxy URL, as a fallback override that takes effect at runtime (see [Environment overrides](#environment-overrides) above)

**Manual setup:**

1. Get the proxy port:
```bash
kurtosis port print cdk agglayer-dev-ui-proxy-002 http
# Example output: 127.0.0.1:33460
```

2. Set `NEXT_PUBLIC_AGGKIT_PROXY` to the proxy URL (matching `config.json`'s own `aggkitProxy` field, and what the automated setup above writes):
```bash
export NEXT_PUBLIC_AGGKIT_PROXY='http://127.0.0.1:33460/aggkitapi'
```

3. Ensure `config.json` has matching `chainKeys` for all configured networks.

### RPC URL Semantics

The haproxy proxy (`agglayer-dev-ui-proxy-00X`) routes RPC calls by path:

| Path | Chain | RPC Endpoint |
|------|-------|--------------|
| `/l1rpc` | L1 | L1 EL RPC |
| `/l2rpc` | L2-1 | L2-1 RPC (back-compat alias, never "current") |
| `/l2rpc-001` | L2-1 | L2-1 RPC |
| `/l2rpc-002` | L2-2 | L2-2 RPC |
| `/aggkitapi` | All (via `?network_id=`) | AggKit proxy multiplexer |

The dev-ui app automatically constructs these paths from the configured chains and `appModes.configs.devnet.chainKeys`; no manual URL construction is needed.

## Logo badge: `logoBadge`

```json
{
  "logoBadge": "MAINNET"
}
```

Optional text for the small badge shown next to the Agglayer logo in the header (max 16
characters). If omitted it defaults to `DEV`; set it to an empty string to hide the badge.

## External Links

```json
{
  "externalLinks": {
    "privacyPolicy": "https://example.com/privacy",
    "termsOfUse": "https://example.com/terms",
    "contactSupport": "https://example.com/support"
  }
}
```

Set any link to an empty string to hide it in the UI.

## Chains

Chains are defined in the `chains` object, keyed by an uppercase identifier:

```json
{
  "chains": {
    "MY_CHAIN": {
      "id": 42,
      "name": "My Chain",
      "rpcUrl": "https://rpc.my-chain.org",
      "explorerUrl": "https://explorer.my-chain.org",
      "currency": { "name": "Ether", "symbol": "ETH", "decimals": 18 },
      "iconUrl": "https://example.com/icons/my-chain.svg",
      "networkId": 10,
      "isTestnet": true
    }
  }
}
```

### Chain fields

| Field | Required | Description |
|-------|----------|-------------|
| `id` | Yes | Chain ID (e.g. `1` for Ethereum mainnet) |
| `name` | Yes | Display name |
| `rpcUrl` | Yes | RPC endpoint URL |
| `explorerUrl` | Yes | Block explorer URL |
| `currency` | Yes | Native currency `{ name, symbol, decimals, address?, wethToken? }` (see below) |
| `iconUrl` | Yes | URL for the chain/native token icon shown in the UI |
| `networkId` | Yes | AggLayer network ID |
| `isTestnet` | Yes | Whether this is a test network |
| `etaL1Minutes` | No | Per-chain override (minutes) of the enclosing mode's `etaL1Minutes` default: estimated bridging time when this chain is the source and the destination is L1 (a withdrawal). Omit to inherit the mode's value (see [Per-chain `etaL1Minutes`/`etaL2Minutes` override](#per-chain-etal1minutesetal2minutes-override) below). |
| `etaL2Minutes` | No | Per-chain override (minutes) of the enclosing mode's `etaL2Minutes` default: estimated bridging time when the destination is any L2 (a deposit, or an L2-to-L2 transfer). Omit to inherit the mode's value. |
| `bridgeAddress` | No | Per-chain override of the enclosing mode's `bridgeAddress` (see below). Omit to inherit the mode's value. |
| `nativeBridgeURL` | No | This chain's own native/canonical bridge UI (see below). Omit for no advisory and no link in the "not enough gas" warning. |
| `gasToken` | No | This chain's real native gas token, `{ symbol, decimals }` (see below). Only needed on a custom gas token chain (`currency.wethToken` set). |
| `autoclaim` | No | Per-chain override of the global `autoclaim` block, same shape (see [Per-chain `autoclaim` override](#per-chain-autoclaim-override) below). Omit to use the global config. |

#### `currency.address` override

`currency.address` is optional and defaults to the zero address
(`0x0000...0000`) when omitted — the identity/display address the UI's native
gas token entry for this chain uses (its dedup key in `app/context/token.tsx`
and the address shown in the token selector). Set it only if you need that
entry to carry a specific address (e.g. a canonical wrapped-native-token
address some chains use as a convention for their gas token).

This does **not** change what gets bridged on-chain: a native-asset bridge
deposit always submits the zero address to the bridge contract regardless of
this value (`app/hooks/useBridgeExecution.ts` hardcodes it, per the AggLayer
bridge contract's "native asset" convention). It also does not add a
*second*, separate wrapped-token entry to the token list — it only changes
the address of the existing native-currency entry. To offer a chain's
wrapped-native ERC-20 as an additional, separately selectable token, users
still need to import it manually via "Manage tokens" (see
[Tokens](#tokens) below) — there is no config-level mechanism for
pre-populating extra tokens per chain.

#### `currency.wethToken` override

`currency.wethToken` is optional and defaults to the zero address
(`0x0000...0000`) when omitted, which changes nothing. Set it on a network
whose native/gas token is **not** ether but a custom `gasToken` — on such a
network, the AggLayer bridge contract deploys a wrapped-ETH contract to
represent mainnet ETH bridged in, exposed as the contract's own `WETHToken`
state variable (see `AgglayerBridge.sol`, agglayer/agglayer-contracts
v12.2.3: *"WETH address will only be present when the native token is not
ether, but another gasToken"*). Set `currency.wethToken` to that contract's
address. It drives two things, both gated on this same value being non-zero:

- **Displayed balance** (`app/hooks/useTokenBalance.ts`): instead of reading
  the wallet's native balance, the UI reads this ERC-20's `balanceOf` for the
  connected wallet — the actual balance users hold for this chain's gas token
  lives here, not as native balance.
- **Bridge deposit** (`app/hooks/useBridgeExecution.ts`): bridging this
  chain's native token out calls `bridgeAsset` with `token: <wethToken>`
  instead of the zero address. The AggLayer bridge contract special-cases
  `token === WETHToken` into a privileged burn
  (`tokenWrapped.burn(msg.sender, amount)`, no ERC-20 allowance needed) and
  *requires* `msg.value` to be `0` — unlike the `token === address(0)` branch,
  which requires `msg.value` to equal the amount. `buildBridgeAsset` derives
  whether to attach `value` purely from `token === ZERO_ADDRESS`, so passing
  a non-zero `token` here already omits `value` correctly without any other
  code change.

It is independent of `currency.address` above (that one only affects the
token's identity/display address, never the bridge call) — setting one does
not require or affect the other.

#### `nativeBridgeURL` advisory

`nativeBridgeURL` is optional and omitted by default, which shows nothing.
Set it on a chain whose native/gas token isn't ether (a `currency.wethToken`
chain — see above) that also has its own native/canonical bridge UI (distinct
from this app). Bridging mainnet ETH into such a chain through the AggLayer
bridge mints wrapped ETH (WETH, the same `WETHToken` contract
`currency.wethToken` points at) on arrival — it does **not** produce that
chain's native currency. If the user actually wants native ETH there, they
need that chain's own native bridge instead, since the AggLayer bridge has no
way to mint native currency directly.

When the user selects that chain as the **destination** while bridging
**native ETH** (`isNative`) **from mainnet** (`fromChain.networkId === 0`),
the bridge form shows an advisory explaining this and pointing at
`nativeBridgeURL` (see `app/hooks/useBridge.ts`'s `nativeBridgeUrl`
derivation and `app/components/bridge/bridgeCard.tsx`). The advisory names
the destination chain's native gas token — `gasToken.symbol` when set (see
[`gasToken`](#gastoken-not-enough-gas-warning) below), otherwise
`currency.symbol` if `currency.wethToken` is not set, otherwise the generic
*"the native gas token"* — rather than assuming it is ETH. It is purely
informational: it never disables the bridge button, blocks the flow, or
otherwise changes what `app/hooks/useBridgeExecution.ts` does — the user can
still bridge through this app's AggLayer flow and receive WETH if they
choose to.

The condition is intentionally narrow — only mainnet-origin native ETH
triggers it, not every route into that chain, and not an ERC-20 selected as
the token — so setting this never surfaces the advisory for routes where it
wouldn't apply.

#### `gasToken` ("not enough gas" warning)

Before a bridge or a manual claim is sent, the app checks that the connected
wallet can pay for gas on the chain that sends the transaction — the source
chain for a bridge, the destination chain for a claim. The check always reads
the wallet's **real native balance** there, also on a `currency.wethToken`
chain, where the balance the form displays is WETH and says nothing about
gas.

- **Bridge form** (`app/hooks/useBridge.ts`): a warning states what the
  wallet holds, e.g. *"You have 0 tTJR on tajir-testnet to pay for gas."*
  - When the native balance is exactly `0`, the `INSUFFICIENT_GAS` validation
    error also disables the bridge button: no transaction can be paid for.
  - When the balance is positive but below the form's fee figure, the same
    warning shows and the button stays enabled. That figure is an
    approximation (fixed gas units per route at the current gas price), not
    an estimate of the transaction, so it never blocks and no cost is quoted.
- **Failed bridge** (`app/hooks/useBridgeExecution.ts`): when a bridge fails
  anyway, the failure modal names the cause. It says *"Insufficient funds for
  gas"*, with the same sentence and link as the form, if the error is an
  insufficient-funds one or the native balance re-read after the failure is
  `0`. Other failures read *"Request rejected"*, *"Transaction reverted"* or
  the generic *"Transaction failed"*, and all but a rejection carry the raw
  wallet/node error under a collapsed *"Technical details"*.
- **Manual claim** (`app/hooks/useClaimExecution.ts`): the claim stops before
  anything is sent to the wallet when the native balance is `0`, or below the
  claim's real gas estimate × the current gas price, with a message such as
  *"You have 0.0001 tTJR on tajir-testnet, not enough to pay for this claim's
  gas."*

If the balance can't be read, the app shows nothing and never blocks; without
an estimate or a gas price only a `0` balance is reported.

The optional chain-level `gasToken` field (a sibling of `currency`, not
inside it) makes that warning specific:
`{ "symbol": string, "decimals": integer ≥ 0 }`, no other keys. It names the
token the wallet pays gas in. Set it on a custom gas token chain: there
`currency` describes the bridge's WETH, so nothing else in the config names
the gas token. It is also used for the fee estimate shown in the bridge form.
When omitted, the app uses `currency.symbol` if `currency.wethToken` is not
set, and the generic wording *"the native gas token"* if it is. It never
changes which balance is checked.

When the chain that sends the transaction also sets `nativeBridgeURL` (see
above), the warning links to it as the place to get that gas token: *"Get
more through its native bridge."* Without it the warning carries no link.

```json
"TAJIR_TESTNET": {
  "currency": { "name": "Ether", "symbol": "ETH", "decimals": 18, "wethToken": "0x…" },
  "gasToken": { "symbol": "tTJR", "decimals": 18 },
  "nativeBridgeURL": "https://bridge.example.com"
}
```

(Excerpt: the other required chain fields are omitted.)

#### Per-chain `bridgeAddress` override

Every mode's `bridgeAddress` (see [App Modes](#app-modes) below) is the *default* bridge
contract address applied to every chain in that mode's `chainKeys` — this is the correct
shape whenever all of a mode's chains share one deterministic bridge address, which is
every mode this app currently ships.

If one specific chain's bridge contract genuinely differs from the rest of its mode (e.g.
a chain onboarded with its own deployment), set `bridgeAddress` directly on that chain
entry in `chains`:

```json
{
  "chains": {
    "MY_CHAIN": {
      "...": "...",
      "bridgeAddress": "0x000000000000000000000000000000000000dd"
    }
  }
}
```

The chain's own value always wins; it is resolved once per mode by
`app/config.ts`'s `buildModeConfig` before the chain reaches any UI code, so every
consumer (the SDK's per-chain `chains` registration in
`app/context/aggLayerSdk.tsx`, the bridge/claim execution hooks) already sees the
effective address and never needs to know whether it came from the chain or the mode.
Because `chains` is a single global map (not nested per mode), a chain-level override
applies in every mode that lists that chain key, not just one.

#### Per-chain `etaL1Minutes`/`etaL2Minutes` override

Every mode's `etaL1Minutes`/`etaL2Minutes` (see [App Modes](#app-modes) below) are the
*default* estimated bridging times (minutes) applied to every chain in that mode's
`chainKeys` — set them on a chain only when its own estimated time genuinely differs
from the rest of its mode:

```json
{
  "chains": {
    "MY_CHAIN": {
      "...": "...",
      "etaL1Minutes": 180,
      "etaL2Minutes": 20
    }
  }
}
```

Each field is resolved independently, so overriding one and omitting the other
(inheriting the mode's default for it) is fine. `etaL1Minutes` is the estimated time
for a bridge FROM this chain TO L1 (a withdrawal); `etaL2Minutes` is the estimated time
TO any L2 (a deposit, or an L2-to-L2 transfer) — see `app/utils/chains.ts`'s
`getEtaMinutes`, which every UI consumer uses to pick between the two based on the
transaction's actual destination. Like `bridgeAddress` above, both are resolved once
per mode by `app/config.ts`'s `buildModeConfig` before the chain reaches any UI code.

#### Per-chain `autoclaim` override

The top-level `autoclaim` block sets, per route (`l1_to_l2`, `l2_to_l1`, `l2_to_l2`),
whether an autoclaim service is expected (`expectedAutoclaim`) and how long the UI waits
(`waitForAutoclaimMs`, measured from when the deposit becomes ready to claim) before showing
the manual claim button. It applies to every network. A chain can override it, using the
same shape, when its own autoclaim setup differs:

```json
{
  "chains": {
    "MY_L2": {
      "...": "...",
      "autoclaim": {
        "l1_to_l2": { "expectedAutoclaim": false },
        "l2_to_l1": { "expectedAutoclaim": false },
        "l2_to_l2": { "expectedAutoclaim": true, "waitForAutoclaimMs": 120000 }
      }
    }
  }
}
```

| Route | Override read from | Meaning |
|-------|--------------------|---------|
| `l1_to_l2` | the destination L2 | Bridges from L1 to this L2 |
| `l2_to_l1` | the source L2 | Bridges from this L2 to L1 |
| `l2_to_l2` | the destination L2 | Bridges from any other L2 to this L2 |

Each route is resolved independently: a route the chain does not set uses the global value,
and so does an omitted `waitForAutoclaimMs` (the global wait of that route, not `0`). Note
that this means enabling `expectedAutoclaim` on a route whose global wait is `0` (the default
for `l2_to_l1`) without a `waitForAutoclaimMs` of its own shows no grace period, so set one.
Resolution happens in `app/utils/autoclaim.ts`'s `getAutoclaimRouteConfig`, which is scoped to
the current app mode's chains.

## App Modes

Supported modes are fixed: `mainnet`, `testnet`, `devnet`. Do not add new modes.

A mode is **enabled** only if `chainKeys` has at least two entries (bridging requires a source and destination chain). Disabled modes are hidden from the UI mode switcher.

```json
{
  "appModes": {
    "default": "devnet",
    "configs": {
      "mainnet": {
        "label": "Mainnet",
        "bridgeAddress": "0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",
        "etaL1Minutes": 180,
        "etaL2Minutes": 180,
        "aggkitProxy": "https://mainnet-aggkit-proxy.example.com",
        "chainKeys": ["MAINNET", "KATANA", "FORKNET"],
        "defaultFromChainKey": "MAINNET",
        "defaultToChainKey": "KATANA"
      }
    }
  }
}
```

(This mirrors the committed `config.json`'s shape, minus the real values — its `mainnet`
and `testnet` `aggkitProxy` are `PLACEHOLDER-*` URLs, since no real aggkit-proxy is
deployed for them yet. See [Aggkit Bridge APIs](#aggkit-bridge-apis-aggkitproxy) above.)

### Mode config fields

| Field | Required | Description |
|-------|----------|-------------|
| `label` | Yes | Display label in the mode switcher |
| `bridgeAddress` | Yes | Default bridge contract address for every chain in `chainKeys`, unless a chain sets its own override (see [Per-chain `bridgeAddress` override](#per-chain-bridgeaddress-override)) |
| `etaL1Minutes` | Yes | Default estimated bridging time (minutes) to L1, for every chain in `chainKeys`, unless a chain sets its own override (see [Per-chain `etaL1Minutes`/`etaL2Minutes` override](#per-chain-etal1minutesetal2minutes-override)) |
| `etaL2Minutes` | Yes | Default estimated bridging time (minutes) to any L2, for every chain in `chainKeys`, unless a chain sets its own override (see above) |
| `aggkitProxy` | Conditional | A single URL fronting every network in this mode via one multiplexing aggkit-proxy. May be omitted as the "not yet configured" escape hatch (see [Validation](#validation)). |
| `chainKeys` | Yes | Array of chain keys from `chains` (need >= 2 to enable) |
| `defaultFromChainKey` | No | Default source chain (defaults to first in `chainKeys`) |
| `defaultToChainKey` | No | Default destination chain (defaults to second in `chainKeys`) |

### Testing Default: appModes.default

The committed `config.json` ships with `appModes.default` set to `"testnet"`. Devnet
mode is opt-in: CI copies `config/config.ci.devnet.json` over it (see below), and
`scripts/kurtosisDevnetEnv.mjs` rewrites it in place for a live Kurtosis enclave.
Never commit a `config.json` left in `"devnet"` mode.

### `config/config.ci.devnet.json` — the CI fixture

`config/config.ci.devnet.json` is a **fixed-port** sibling of the committed `config.json`, used only by `.github/workflows/dev_ui-e2e.yml`'s "Configure devnet fixture" step:

```bash
cp config/config.ci.devnet.json config.json
pnpm run validate:config
```

It is **byte-identical to the committed `config.json` except for two things**:
`appModes.default` is `"devnet"` instead of `"testnet"`, and the `autoclaim` block sets
`expectedAutoclaim: false` on every route (the devnet runs aggkit rc17, which has no autoclaim
component, so the UI must offer `Claim tokens` immediately; real environments keep their own
expectations in `config.json`). Everything else it relies on is already in the committed file:

- `chains` already carries the three fixed-URL entries — `DEVNET_L1` (chain id `271828`), `DEVNET_L2_001` (`20201`), `DEVNET_L2_002` (`20202`) — with `rpcUrl` pointed at `http://127.0.0.1:8555/l1rpc`, `/l2rpc-001`, `/l2rpc-002` respectively. `8555` is the vendored compose bundle's fixed haproxy port (`DEVNET_PROXY_PORT`, see [`tests/devnet/README.md`](../tests/devnet/README.md) and kurtosis-cdk's [Anvil-Flavor Devnet Snapshot](https://github.com/0xPolygon/kurtosis-cdk/blob/feat/aggkit-bridge-ui-backend/docs/docs/advanced/anvil-devnet-snapshot.md#the-bundle-contract) doc), never an ephemeral `kurtosis port print` value — this file is only valid against the fixed-port compose bundle, not a live Kurtosis enclave (use `scripts/kurtosisDevnetEnv.mjs` for that instead, which writes the committed `config.json` directly).
- `appModes.configs.devnet.chainKeys` is already `["DEVNET_L1", "DEVNET_L2_001", "DEVNET_L2_002"]`, `bridgeAddress` is the deterministic devnet bridge address `0xC8cbEBf950B9Df44d987c8619f092beA980fF038`, and `aggkitProxy` is `http://127.0.0.1:8555/aggkitapi` — the single aggkit-proxy origin fronting both L2s, selected per-network server-side via `?network_id=`.

This file is committed and never overwrites `config.json` in git — the workflow copies it over the working tree's `config.json` inside the CI job only, and no step ever commits the result. Run `pnpm run validate:config -- config/config.ci.devnet.json` to validate it directly without copying it over `config.json` first.

## Tokens

On first load, the UI shows **only the native gas token** for each configured chain. Users can import additional tokens via the UI. Imported tokens are stored in local storage and can be removed.

## Environment Variables

Required: none.

Optional — both are local-dev/Cloudflare-build-time overrides of a `config.json` value,
and **neither has any effect in a prebuilt container image** (see
[`docs/docker.md`](./docker.md)); the mounted `config.json` is the only configuration
mechanism there:

| Variable | Description |
|----------|-------------|
| `NEXT_PUBLIC_PROJECT_ID` | Overrides `walletConnect.projectId`; optional, placeholder/empty → graceful degradation (see README and [WalletConnect / Reown](#walletconnect--reown-walletconnectprojectid) above). |
| `NEXT_PUBLIC_AGGKIT_PROXY` | Bare URL (or origin-relative path); fanned out over every non-L1 network ID in every app mode, overriding `aggkitProxy`. Used for ephemeral devnet proxies. |

Set them in `.env.local`:
```bash
cp .env.example .env.local
# Optionally set NEXT_PUBLIC_PROJECT_ID to override config.json's walletConnect.projectId
# locally (see README for degraded-mode behavior)
# Optionally set NEXT_PUBLIC_AGGKIT_PROXY for devnet/kurtosis setups
```

### `DEV_UI_CONFIG_PATH` (script-level, not a `NEXT_PUBLIC_` variable)

Unlike the two variables above, `DEV_UI_CONFIG_PATH` is not inlined into the JS bundle —
it is read only by `scripts/syncPublicConfig.mjs` (which both `pnpm run dev` and
`pnpm run build` run automatically) to pick which file to sync into `public/config.json`.
Set it to point the sync at a config file other than the repo-root `config.json` — see the
"Syncing from a config file outside the repo" note near the top of this doc. It has no
effect on a prebuilt container image either: that image's entrypoint serves a mounted
`config.json` directly and never runs this script.

## Migration from Bridge Hub API (Old Config)

If you have an older `config.json` using `bridgeHubApiBaseUrl` and `proofApiSuffix`, update it to the current `aggkitProxy` format:

**Old format (no longer supported):**
```json
{
  "bridgeHubApiBaseUrl": "http://localhost:8080",
  "appModes": {
    "configs": {
      "mainnet": {
        "proofApiSuffix": "mainnet"
      }
    }
  }
}
```

**Current format:**
```json
{
  "appModes": {
    "configs": {
      "mainnet": {
        "aggkitProxy": "http://localhost:8080"
      }
    }
  }
}
```

The validator will reject the old format with a clear error message pointing you to the current field. If your `config.json` instead uses the intermediate per-network `aggkitBridgeApis` map (from a version of this app between the Bridge Hub API era and this one), see [Removed: the per-network `aggkitBridgeApis` map](#removed-the-per-network-aggkitbridgeapis-map) above.

## Validation

Run config validation locally before opening a PR:

```bash
pnpm run validate:config
```

To vet a config file that is not the repo-root `config.json` — for example a candidate
file you are about to mount into the Docker image (see [`docs/docker.md`](./docker.md)) —
pass its path:

```bash
pnpm run validate:config -- /path/to/your/config.json
```

CI also runs this command before deployment. The app also validates config at startup through `config/configValidator.mjs`.

All absolute URLs in `config.json` must use the `http` or `https` scheme. Other schemes
(`javascript:`, `data:`, `file:`, …) are rejected: `externalLinks.*` and `explorerUrl`
are rendered into links and passed to `window.open`, so a non-http(s) scheme there would
be script execution in the app's origin.

### History: the retired per-network cross-field checks

Before the per-network `aggkitBridgeApis` map was removed from the schema (see
[Removed: the per-network `aggkitBridgeApis` map](#removed-the-per-network-aggkitbridgeapis-map)
above), the validator enforced three cross-field rules that applied only to a mode using
that map form:

| Retired rule | Rejected when |
|---|---|
| Every non-L1 chain has a backend | A chain in `chainKeys` with `networkId !== 0` had no `aggkitBridgeApis` entry for that networkId |
| Every backend has a chain | An `aggkitBridgeApis` key matched no `networkId` among the mode's `chainKeys` |
| networkIds are unique | Two chains in `chainKeys` shared a `networkId` (L1 chains, `networkId 0`, were exempt) |

These rules never applied to a mode using `aggkitProxy`: one proxy fronts every network in
the mode by construction, so per-chain key agreement is meaningless for it — this is
exactly why a multi-L2 devnet used to hand-duplicate one URL under every network ID in an
`aggkitBridgeApis` map before `aggkitProxy` existed. The "networkIds are unique" rule
mattered for the map form specifically because `networkId` — not the chain id — is what
keyed `aggkitBridgeApis` and what the SDK keys its per-network clients by; two chains
sharing a networkId would have collapsed onto one backend and merged one chain's
transactions into the other's, while still satisfying the other two map-form rules.

**With every shipped mode (`mainnet`, `testnet`, `devnet`) now on `aggkitProxy`, and the map
form removed from the schema entirely, this validator no longer performs any per-chain
networkId-agreement check at all** — that is an inherent, by-design consequence of the
single-proxy model, not a gap: with one backend fronting every network in a mode, there is
no per-chain key agreement left to check. There is currently no equivalent check for
`aggkitProxy` mode, and none is planned — inventing a replacement would be checking
something that structurally cannot go wrong for a single shared proxy.

If validation fails with errors like `Unrecognized key: "proofApiSuffix"`,
`Unrecognized key: "bridgeHubApiBaseUrl"`, or `Unrecognized key: "aggkitBridgeApis"`, see
the "Migration from Bridge Hub API" section above.

## Checklist: add a chain

1. Add the chain entry to `chains` in `config.json`.
2. Add the chain key to the desired mode's `chainKeys` array in `config.json`.
