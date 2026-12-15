# AGENTS.md

Keera Gateway is the one endpoint every AI request passes through; see
[README.md](README.md). This is one Go module: the gateway, the `keera` CLI and
the packages under `internal/`, plus the image (`Containerfile`) and the
compose deployment (`compose`).

`vendor/` is gitignored. Run `go mod vendor` after cloning and whenever `go.mod`
changes, and do not edit it.

## Layout

| Path                 | What it is                                                |
| -------------------- | --------------------------------------------------------- |
| `cmd/keera-gateway`  | The server binary. It only starts `internal/server`.      |
| `cmd/keera`          | The CLI, over the control API.                            |
| `internal/server`    | Wiring and lifecycle of the server.                       |
| `internal/cli`       | Every `keera` subcommand and its help.                    |
| `internal/gateway`   | Inference: guardrails, streaming, accounting.             |
| `internal/control`   | Control plane: tenancy, guardrails, reports, audit.       |
| `internal/authn`     | Roles, permissions, OIDC, LDAP, passkeys, CLI sign-in.    |
| `internal/auth`      | API key hashing and verification.                         |
| `internal/webui`     | The control panel, embedded in the binary.                |
| `internal/policy`    | The tenancy model and how limits combine.                 |
| `internal/catalog`   | The model template file and hosted-provider catalogue.    |
| `internal/registry`  | The gateway's in-memory view of the control plane.        |
| `internal/connect`   | The client list the panel and `keera connect` share.      |
| `internal/ratelimit` | Request and token rate limits.                            |
| `internal/usage`     | The usage recorder behind billing and reports.            |
| `internal/payment`   | Prepaid credit by card, through PostFinance Checkout.     |
| `internal/metrics`   | Prometheus on `/metrics`.                                 |
| `internal/secret`    | Encryption for stored credentials and refresh tokens.     |
| `internal/store`     | Postgres schema and queries.                              |
| `internal/config`    | Every setting, read from the environment.                 |
| `internal/httpx`     | Shared HTTP plumbing: prefixes, compression, request ids. |
| `internal/openapi`   | The OpenAPI spec, served at `/openapi.json`.              |
| `internal/id`        | Identifiers for rows and keys.                            |
| `internal/version`   | The build version both binaries report.                   |
| `scripts`            | Third-party notices, and demo data for an organisation.   |

## Commands

```sh
make build             # both binaries
make check             # test + vet + fmt-check, and check-js when node is there
make test-integration  # tests against Postgres and Redis
make check-all         # check + test-integration
make lint              # golangci-lint
make dev               # backends in containers, gateway under air
make dev TIER=gpu      # the same with vLLM instead of llama.cpp, for tool calls
make dev-down          # remove the dev containers, keep the volumes
make image             # localhost/keera-gateway:latest
make dist              # the keera command for every release platform
nix build .#keera -o build/result  # update vendorHash in flake.nix when go.mod changes
```

Everything goes to `build/` (`make clean` removes it), except `compose/.env`.
The Makefile has the rest: `sbom`, `notices`, `check-js`.

Run `make check` before handing work back. Never add yourself to commits.

## Conventions

- Format with `golangci-lint fmt` (gofumpt).
- Standard library first. No new dependencies unless asked.
- Comments say why, not what.
- Comments, docs and user-facing text are short and in simple language.
- Tests live beside the code. Tests needing Postgres or Redis skip without
  `KEERA_TEST_DATABASE_URL` / `KEERA_TEST_REDIS_URL`.
- Never log secrets. Never store keys in plaintext.
- Every control route checks permissions in its handler and needs a case in
  `internal/control/isolation_integration_test.go`, which calls it as another
  tenant.
- Every route is in `internal/openapi/openapi.yaml`; a test in
  `internal/server` fails otherwise.
- `internal/store/migrations` has one file per release that changes the
  schema, like `0002_v0.5.0.sql`. Changes go in the next release's file,
  created with the first change. Never edit a shipped release's file: each runs
  once and is remembered by name.
- The CLI paints output only on a terminal, and the words alone must say the
  same. Paint through `style`/`styleErr` in `internal/cli/style.go`, and write
  table rows to `*table`.

## Docs

The docs live at https://docs.keera.ch, from the keera-docs repository. This
repository has no docs folder; code, help, errors, the panel and `openapi.yaml`
link there. When behaviour changes, update keera-docs too.

## Instructions

- Never add yourself as a commit author
