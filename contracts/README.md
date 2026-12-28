# Contracts

The bridge is the **consumer** of emeet-pixyd's HTTP JSON API; emeet-pixyd is
the **provider**. The contract is consumer-driven: it holds only what the
bridge sends and reads.

| Path | What it is |
| --- | --- |
| `provider/emeet-pixyd.openapi.json` | The provider's OpenAPI description, pinned at the emeet-pixyd build the bridge is tested with: commit `d54624438da6e3056922472a6f81033509003f3e` of [NNTin/emeet-pixyd](https://github.com/NNTin/emeet-pixyd) (`website/public/openapi.json`, `info.version` is `dev` in the repository and the commit SHA on a nix build). The pixyd client in `internal/pixyd/pixydapi` is generated from it. |
| `pacts/emeet-onvif-bridge-emeet-pixyd.json` | The consumer pact (Pact specification v3), written by the consumer tests in `internal/pixyd/pact_test.go`. Do not edit it by hand. |

## How it is checked

1. `go test -tags pact ./internal/pixyd/` drives the bridge's real pixyd client
   against a Pact mock server for every operation the bridge uses
   (`pixyd.RequiredOperations`) and rewrites the pact. CI fails when the
   committed pact differs from the regenerated one.
2. `go test -tags pact ./internal/fakepixyd/` replays the committed pact
   against the fake daemon (`internal/fakepixyd`, served by `cmd/fake-pixyd`)
   with the pact-go provider verifier, so the fake used by the Frigate probe
   and other integration tests keeps the same contract as the real
   emeet-pixyd. The verifier sets up each interaction's provider state through
   the fake's state handler (`providerStates` in `internal/fakepixyd`), which
   resets the daemon first; the test fails when the pact names a state the
   fake does not know. CI runs it in its own job. Do not run it in the same
   `go test` invocation as step 1, which rewrites the pact file. When the
   fake fails the pact, fix the fake, not the pact.
3. `scripts/verify-contract.sh [SPEC]` checks every interaction of the pact
   (paths, methods, request bodies, status codes, response bodies) against a
   provider spec with
   [swagger-mock-validator](https://github.com/pactflow/swagger-mock-validator).
   CI runs it against the pinned spec on every change, and a scheduled
   workflow runs it daily against the latest spec of NNTin/emeet-pixyd and
   LarsArtmann/emeet-pixyd.
4. At startup, and with `emeet-onvif-bridge check`, the bridge fetches the
   running daemon's `/openapi.json` and reports required operations it lacks.

There is no Pact broker. Verifying the pact against a running emeet-pixyd
build without a camera is planned (issue #17, steps 2 and 3).

### Provider states

| State (`Given`) | How fake-pixyd sets it up |
| --- | --- |
| the camera is online and idle | reset: online, idle, centered, no presets |
| the camera is offline | reset, then the camera is disconnected |
| the camera is online and a preset named door exists | reset, then preset `door` at pan -40, tilt 5, zoom 120 |
| the camera is online and no preset named xyz exists | reset |

A consumer test with a new state needs a matching entry in `providerStates`.

### Outside the pact

The pact covers only the JSON calls of the bridge's pixyd client
(`pixyd.RequiredOperations`). The video endpoints are not in it:

- `GET /api/stream` (MJPEG) is read by go2rtc in the deployment, not by the
  bridge, so neither the consumer tests nor the provider verification check
  it. fake-pixyd serves synthetic frames there for the integration tests.
- Snapshots come from go2rtc's frame endpoint by default. When
  `-snapshot-source` points at pixyd's `GET /api/snapshot` instead, the
  bridge only passes the image through; that call is not in the pact either.

## Updating the pinned spec

When the bridge is moved to a newer emeet-pixyd build:

```sh
gh api "repos/NNTin/emeet-pixyd/contents/website/public/openapi.json?ref=<sha>" \
  --jq .content | base64 -d > contracts/provider/emeet-pixyd.openapi.json
go generate ./...
scripts/verify-contract.sh
```

and update the commit above.

## Known provider spec quirks

- `info.license` is `{"name": "MIT"}` without the `url` or `identifier` that
  OpenAPI 3.1 requires; `scripts/verify-contract.sh` drops it before
  validating.
- The 503 response of `GET /api/health` is declared with the `Health` schema
  (which is what the daemon sends), but its example is a problem-details body.
