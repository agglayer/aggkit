# Example: a bug

An invented issue, never published. Its facts were checked against the code at the commit that it names.

**Title:** The generic health check declares its answer as JSON on any HTTP server

**Body:**

````markdown
<!-- issue-format: v1 -->

## Summary

The generic health check answers with a JSON body, but it sets the header that says so too late. Served by the standard HTTP server of Go, the answer is declared as plain text. A running node hides the mistake today, because Gin delays the headers. After this change the header is right in both cases and the rest of the answer stays the same.

## Why

No running node is affected today. It affects whoever serves or tests this handler without Gin, and it would reach the clients of a node if the way the handler is mounted changed. The existing test does not see it.

**What happens:** `HealthCheckHandler.ServeHTTP` calls `w.WriteHeader(http.StatusOK)` before it sets `Content-Type`. The standard server fixes the headers at that call, so the later value is lost and a type is guessed from the body: `Content-Type: text/plain; charset=utf-8`. A node serves the handler through `gin.WrapH`, which keeps the headers open until the first byte of the body, and its clients receive `application/json`.

**What should happen:** `Content-Type: application/json` with any server.

**How to reproduce:** serve `healthcheck.NewHealthCheckHandler` with `httptest.NewServer`, without Gin, request it and print the header of the response.

**Version or commit:** `develop` at `f1d9c01e`.

**Logs:** none; nothing is logged.

## Scope

**In:** the header of the generic health check, and a test of what a client receives.

**Out:** the health check of the bridge service (`RegisterHealthRoutes`), the routes, any new information in the answer, and other servers.

## Proposed approach

Set the header before the status is written. Today it is the other way round, and the standard server drops a header that comes after the status. Only the order of those two lines changes: the rest of the handler and the way a node serves it stay as they are.

The test checks the header of the response that a client gets, because the header map of the test recorder also shows the late one.

## Acceptance criteria

1. AC1 [test]: A client of the generic health check receives `Content-Type: application/json`. Check: a test in `aggkit/healthcheck/handler_test.go` reads the header from the HTTP response (`httptest.NewServer`, or `Result()` of the recorder), without Gin, and expects exactly that value.
2. AC2 [test]: The status of the answer is still 200. Check: a test in `aggkit/healthcheck/handler_test.go` expects `http.StatusOK`.
3. AC3 [test]: The body of the answer is still `{"is_healthy": true}`. Check: a test in `aggkit/healthcheck/handler_test.go` expects that text.

## Pointers for the implementer

- `aggkit/healthcheck/handler.go`: the handler; `ServeHTTP` has the two lines.
- `aggkit/healthcheck/handler_test.go`: `TestHealthCheckHandler_ServeHTTP_Healthy` checks the status and the body.
- The `Header()` map of `httptest.ResponseRecorder` also shows headers that were set too late, so a test that reads it passes with the bug. `Result().Header` has the ones that were sent.
- `aggkit/cmd/run_rest.go`: `registerHealth` serves this handler through Gin for `/` and `/health` when the bridge component does not run. A test that goes through it passes with the bug.

Verified on 2026-12-28 at f1d9c01e

## Open questions

None

## Dependencies

Blocked by: None
Blocks: None
````
