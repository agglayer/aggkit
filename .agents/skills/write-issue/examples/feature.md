# Example: a feature with a config change

An invented issue, never published. Its facts were checked against the code at the commit that it names.

**Title:** Operators can set how long the REST servers keep an idle connection

**Body:**

````markdown
<!-- issue-format: v1 -->

## Summary

The REST servers of aggkit and of the proxy keep an idle keep-alive connection open for as long as `ReadTimeout`, five minutes by default. A new option, `IdleTimeout`, sets that time on its own, so an operator can release idle connections sooner without giving clients less time to send a request. A config that does not set it behaves as today.

## Why

It affects operators whose REST servers receive many clients that connect, ask once and stay connected: each connection holds a file descriptor and memory until it is closed.

`HTTPServer.Start` in `aggkit/common/httpserver.go` creates the `http.Server` without `IdleTimeout`, and Go then uses `ReadTimeout` for idle connections. The default of `ReadTimeout` is `5m`. Lowering it is the only way to close idle connections sooner, and it also cuts the time allowed for reading a request.

## Scope

**In:** the field `IdleTimeout` in `RESTConfig`, used by the shared HTTP server; its default, `0s`, in the three config sections of that type (`[PublicREST]` and `[AdminREST]` of aggkit, `[REST]` of the proxy); its documentation. `0` means the value of `ReadTimeout`, which is what happens today.

**Out:** changing the default of any other timeout; the metrics, profiling and gRPC servers; `ger_validator_signer`; the exit certificate claimer.

## Proposed approach

Add `IdleTimeout` to `RESTConfig`, the config that the three REST sections share, and pass it to the HTTP server that they also share. One change covers the three.

No extra logic is needed for the default: when the idle timeout of a Go server is 0, it uses `ReadTimeout`, as today. The default configs show the option as `0s`, so that operators can find it.

## Acceptance criteria

1. AC1 [test]: The server closes an idle connection after `IdleTimeout` when `ReadTimeout` is longer. Check: a test in `aggkit/common/httpserver_test.go` starts the server with an `IdleTimeout` of at most 500 ms and a `ReadTimeout` of at least 5 s, makes one request, leaves the connection idle and expects it to be closed in less than 3 s.
2. AC2 [test]: With `IdleTimeout` at 0, the server closes an idle connection after `ReadTimeout`. Check: a test in `aggkit/common/httpserver_test.go` starts the server with `IdleTimeout` 0 and a `ReadTimeout` of at most 500 ms, makes one request, leaves the connection idle and expects it to be closed in less than 3 s.
3. AC3 [test]: A value of `IdleTimeout` in a config file reaches the loaded config. Check: a test in `aggkit/config/config_test.go` loads a file with `IdleTimeout = "30s"` under `[PublicREST]` and expects 30 s in `PublicREST.IdleTimeout`.
4. AC4 [diff]: The default config of `[PublicREST]` has `IdleTimeout = "0s"`. Check: that section in `aggkit/config/default.go`.
5. AC5 [diff]: The default config of `[AdminREST]` has `IdleTimeout = "0s"`. Check: that section in `aggkit/config/default.go`.
6. AC6 [diff]: The default config of the proxy's `[REST]` has `IdleTimeout = "0s"`. Check: that section in `aggkit/proxy/config/default.go`.
7. AC7 [diff]: The config reference says that an `IdleTimeout` of `0` means the value of `ReadTimeout`. Check: the row `IdleTimeout` of the `RESTConfig` table in `docs/common_config.md`.

## Pointers for the implementer

- `aggkit/common/config.go`: `RESTConfig`, with `ReadTimeout` and `WriteTimeout` of type `types.Duration` as the model for the new field.
- `aggkit/common/httpserver.go`: `HTTPServer.Start` builds the `http.Server`. The three sections share this code: `aggkit/cmd/run.go` creates the public and admin servers, and `aggkit/proxy/restserver.go` the one of the proxy.
- `aggkit/common/httpserver_test.go`: `testRESTConfig` and `freePort` help to start a server in a test.
- `docs/rest_api.md`, "Server configuration", lists the fields of `RESTConfig` by name.
- Compatibility: existing config files keep loading and keep their behaviour.

Verified on 2026-12-28 at f1d9c01e

## Open questions

None

## Dependencies

Blocked by: None
Blocks: None
````
