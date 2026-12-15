# Bridge service API revisions

The bridge service reports the version of its wire API contract as `api_revision` in the health endpoint
(`GET /` and `GET /health`), backed by `bridgeservice.CurrentAPIRevision` (`bridgeservice/revision.go`):

```bash
curl -s <bridge-service-url>/health | jq .api_revision
```

It lets a client tell which contract an instance speaks without diffing response bodies, and pick the right
behaviour per instance. It is purely informational: the service never rejects or alters its behaviour based on
it. The field is always present, whatever the `sync_status`.

This is the bridge service's own counter, independent of the bridge tracker's `api_revision`
(`GET /tracker/v1/health`, see `bridgetracker/api/revision.go`). The two numbers are unrelated.

For the full description of every endpoint see the swagger files in this directory
(`swagger.json` / `swagger.yaml`) and [docs/bridge_service.md](../../../docs/bridge_service.md).

## When to bump the revision

Bump `CurrentAPIRevision` by one, in the same PR, whenever a change could break an existing client:

- a response field added, removed or renamed, even an optional one: it is how a client tells that an instance
  has the field;
- the set of values of an enum-like field changed;
- a query parameter whose absence changes the response shape, or whose default changed;
- an endpoint added, removed or renamed;
- any behaviour change an existing client could trip over (ordering, pagination, filtering semantics, HTTP
  status codes...).

Then add an entry for the new revision to this file **and** to the revision history in
`bridgeservice/revision.go`. `TestCurrentAPIRevisionHasHistoryEntry` fails if the constant, the history in
`revision.go` and this file get out of sync.

Revisions before `api_revision` existed are not back-filled: revision 1 is the contract of the release that
introduced the field.

## Revision history

Newest first. Each entry lists what changed with respect to the previous revision and what a client should
do about it.

### Revision 2

- `GET /bridges` accepts an optional `txn_sender` query parameter: it returns only the bridges whose
  transaction was sent by that address (`tx.from`, the `txn_sender` field of each bridge). It is combined
  with AND with the other filters (`deposit_count`, `network_ids`, `from_address`), is case-insensitive,
  and a value that is not a hex address is answered with `400 Bad Request` naming the parameter. Unlike
  `from_address`, the direct caller of the bridge contract, it matches the user of bridges made through an
  intermediate contract (e.g. Vault Bridge deposits), where `from_address` is that contract.

What a client should do: only send `txn_sender` to an instance with `api_revision` >= 2. An older instance
does not know the parameter and ignores it, so it would answer with the **unfiltered** page (every bridge
of the network) rather than an error.

### Revision 1

The contract of the release that introduced `api_revision`; there is nothing to compare it with. Instances
older than this release don't return `api_revision` at all, so for a client:

- no `api_revision` in `GET /` / `GET /health`: an instance from before this contract, which has none of the
  fields below;
- `api_revision` >= 1: the instance has everything listed here.

What revision 1 contains that older instances don't:

- `GET /` and `GET /health` return `api_revision`.
- Responses tied to a block carry an optional `block_finalized` (`true`, `false` or absent): `/bridges`,
  `/bridge-by-deposit-count`, `/bridges-by-content`, `/claims`, `/claims-by-ger`, `/root-by-ler`,
  `/settlements` and `/injected-l1-info-leaf`. It is absent when the syncer that served the item can't
  determine it, so an absent value must be read as "unknown", not as `false`.
