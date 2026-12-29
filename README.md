# ClockWise

ClockWise is a time and attendance system: attendance recording, work schedules, absences, working-time
settlement and reports. It is built as microservices — the calculation engine in Rust, the remaining
services in Go — communicating through REST at the edge and Kafka events between services.

## Status

Development follows numbered stages; each ends with a working, tested increment.

| Stage | Scope | State |
|---|---|---|
| 0 | Foundation: toolchain, instance prefix, routing, CI | done |
| 1 | Calculation engine (Rust) and its benchmark | done |
| 2 | Working time on the database: data copies, bulk loading, policies, report output | done |
| 3 | Events, organization service, authentication and authorization (Zitadel) | done |
| 4 | Attendance: kiosk and online punches, corrections and requests | done |
| — | Web vertical slice and trial instance (Helm chart, point-in-time restore) | done |
| 5 | Schedules and absences | done |
| 6 | Period settlement and reports | done |
| 7 | Frontend: Angular web app with all MVP screens, kiosk app | in progress |
| 8 | Readiness: security, rollout strategy, per-customer installer, backups and archiving | planned |

Stage 7: the web app has navigation by permissions and the manager screens (department, person record, settlement
approval), with Playwright end-to-end tests per screen. HR screens (people and import, absence entitlements, badges and
devices, organization and policies), closings and reports, schedules and absences are in review; the kiosk app follows.
A native mobile app for employees is outside the MVP.

## Requirements

| Tool | Version | Notes |
|---|---|---|
| [Go](https://go.dev/dl/) | ≥ 1.26.11 (see `go.work`) | `gcc` for `go test -race` |
| [rustup](https://rustup.rs) | any | installs the toolchain pinned in `rust-toolchain.toml` |
| [Node.js](https://nodejs.org) | 24 (see `.nvmrc`) | |
| [pnpm](https://pnpm.io/installation) | see `packageManager` in `package.json` | e.g. `corepack enable` |
| Docker with Compose | | local infrastructure and Testcontainers |
| [SOPS](https://getsops.io) + [age](https://age-encryption.org) | | secrets generated per person (`deploy:secrets`) |
| [kubectl](https://kubernetes.io/docs/tasks/tools/) | within one minor of the cluster | `deploy:install` applies the Envoy Gateway CRDs (too large for a Helm release) |

Every other tool is pinned in the repository and needs no separate install:

- Go tools (`buf`, `oasdiff`, `oapi-codegen`, `govulncheck`, `golangci-lint`, `helm`) in `tools/go.mod`;
  `gitleaks`, `actionlint`, `sops` with `age-keygen`, `oras`, `cosign`, `syft` and `grype` in their own
  modules (`tools/<name>`),
  run through `tools/run <tool>`; Go builds each one on first use.
- Cargo tools (`cargo-nextest`, `cargo-deny`, `zizmor`) in `tools/rust-tools.txt`, installed by
  `tools/install-rust-tools.sh`.

## Getting started

```sh
pnpm install
tools/install-rust-tools.sh
pnpm nx show projects
```

## Local environment

Secrets never live in the repository. Everyone generates their own set, encrypted with SOPS to their own age key,
in `~/.config/clockwise/secrets/` (override with `CLOCKWISE_SECRETS`):

```sh
age-keygen -o ~/.config/sops/age/keys.txt        # once per person; keep an offline copy
pnpm nx run deploy:secrets -- local              # local.sops.env for compose; never overwrites
pnpm nx run deploy:secrets -- vm                 # vm.sops.yaml for the chart; fill pending values with sops
```

```sh
pnpm nx run deploy:up     # Postgres, Redpanda, Zitadel, Envoy, Grafana LGTM, RustFS
pnpm nx run deploy:ps
pnpm nx run deploy:down
CLOCKWISE_INSTANCE=test pnpm nx run deploy:up   # separate instance (default: dev)
sops ~/.config/clockwise/secrets/local.sops.env  # edit secrets
```

| Service | Address |
|---|---|
| API gateway (Envoy) | http://localhost:8088/<service>/v1/ |
| Zitadel console | http://localhost:8081/ui/console |
| Grafana | http://localhost:3000 |
| OTLP | gRPC `localhost:4317`, HTTP `localhost:4318` |
| RustFS (S3) | http://localhost:9000 |
| Postgres | `localhost:5432`, database `<instance>_<service>` |
| Kafka API (Redpanda) | `localhost:19092` |

Service ports on the host: organization 8101, attendance 8102, schedules 8103, absences 8104, worktime 8105,
reports 8106, organization-access 8107.

## Services

| Service | Language | Run locally | Port |
|---|---|---|---|
| organization | Go | `pnpm nx run organization:serve` | 8101 |
| organization-access (accounts, roles, devices; same binary) | Go | `pnpm nx run organization:serve-access` | 8107 |
| attendance | Go | `pnpm nx run attendance:serve` | 8102 |
| schedules | Go | `pnpm nx run schedules:serve` | 8103 |
| absences | Go | `pnpm nx run absences:serve` | 8104 |
| worktime | Rust | `pnpm nx run worktime:serve` | 8105 |
| reports | Go | `pnpm nx run reports:serve` | 8106 |

`serve` runs the service on the host against `deploy:up`, with `DATABASE_URL` built from the SOPS
secrets. `pnpm nx run <service>:check` is the full quality gate (format, lint, vulnerabilities, tests).

First run of an instance:

```sh
pnpm nx run deploy:up
pnpm nx run organization:zitadel-setup   # project (token audience), MFA login policy, web client; ids in project-id, client-id
pnpm nx run organization:migrate
pnpm nx run attendance:migrate
pnpm nx run schedules:migrate
pnpm nx run absences:migrate
pnpm nx run worktime:migrate
(cd services/organization && ../../deploy/with-env.sh organization go run ./cmd/organization bootstrap \
  --login admin --first-name Admin --last-name Local --email admin@example.com)   # first administrator, once; prints a code valid 1 h
```

Zitadel creates the organization adapter's machine account and key on its first start
(`~/.local/state/clockwise/<instance>/zitadel/organization.json`); `serve-access` creates people's accounts from it.
Every `/v1` request needs `Authorization: Bearer <JWT>` from Zitadel whose `sub` belongs to a person.

Badge QR codes are signed with an Ed25519 key kept only in the secret. `organization badge-keys generate` prints a new
`<id>:<seed>` line for `ORGANIZATION_BADGE_KEYS`, `badge-keys activate <id>` makes it the signing key (the previous one
keeps verifying old badges) and `badge-keys revoke <id>` invalidates a retired key. `serve` refuses to start when the
active key has no seed.

A kiosk is paired with a one-time code: `POST /v1/devices/{id}/pairing-code` (`device.manage`, valid 15 min), then the
kiosk sends the code with its RSA public key to `POST /v1/pairings` (no token). Organization creates the device's
machine account in Zitadel (`sub` = device id) with that key; the kiosk gets tokens with JWT Profile and no secret.
Blocking a device deactivates the account.

Attendance takes punches from kiosks and from the web and mobile apps. A paired kiosk asks for the server time
(`GET /v1/kiosk/anchor`), the badge keys and revoked badges (`GET /v1/kiosk/config`), and sends its queued scans in
batches (`POST /v1/kiosk/attendance-events`, idempotent by punch id). A person punches online with
`POST /v1/me/attendance-events`. Punches are never refused because of a badge or the clock: they are flagged (`drift`,
`uncertain_time`, `badge_revoked`, `unknown_badge`, `multi_device`) and published on `attendance.events`; a badge revoked
later flags the punches made with it since then.

Schedules keeps a plan per employment and day: a day type (`work`, `day_off`, `sunday_holiday`) and shifts in local
time of the employment's department (`22:00`-`06:00` ends the next day). A manager saves drafts (`PUT /v1/drafts`) and
gets warnings: a collision with another employment of the same person, less than 11 h of rest in a working day, less than
35 h of rest in a calendar week, a day outside the employment. Publishing a date range of a department
(`POST /v1/departments/{id}/publications`) refuses collisions with published plans of other employments and needs
`acceptWarnings` for the rest; every published day is audited. Published months go to `schedules.plans` (key
`<employment>:<YYYY-MM>`) with shifts as UTC instants, so consumers never convert time zones.

Absences keeps absence types (a behaviour from a fixed catalogue and one limit: annual leave pool, own yearly limit, limit
per event or none; a starter set is created by `migrate`), requests with a manager's decision, withdrawal, requests to
cancel an approved absence, and direct or bulk entries by HR. Usage is counted in minutes from the published plan of the
day (copy of `schedules.plans`), or the daily norm times the employment fraction on working days without a plan. The
leave pool carries the unused part of the previous year over (warning after 30 September); blocking limits (leave on
demand, own yearly limits, per-event limits, overlapping absences) answer 422. Every state change goes to
`absences.absences` with hour spans as UTC instants.

| Variable | Required | Default |
|---|---|---|
| `CLOCKWISE_INSTANCE` | yes | — (`^[a-z][a-z0-9]{0,15}$`) |
| `DATABASE_URL` | yes | — (database name must be `<instance>_<service>`) |
| `HTTP_ADDR` | no | `:8101` / `:8102` / `:8103` / `:8104` / `:8105` |
| `SHUTDOWN_TIMEOUT` | no | `25s` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | no | unset = no trace export |
| `KAFKA_BROKERS` | yes (`serve`, `api`) | `with-env.sh`: `localhost:19092` |
| `OIDC_ISSUER`, `OIDC_AUDIENCE`, `OIDC_JWKS_URL` | yes (`serve`, `api`) | `with-env.sh`: local Zitadel, audience from `zitadel-setup` |
| `ZITADEL_URL`, `ZITADEL_KEY_FILE` | yes (organization `serve-access`) | `with-env.sh`: local Zitadel and its machine key |
| `ORGANIZATION_BADGE_KEYS` | no (needed to issue badges) | `<key id>:<base64 Ed25519 seed>`, comma-separated; generated into `local.sops.env`, activate with `badge-keys activate <id>` |
| `ATTENDANCE_DRIFT`, `ATTENDANCE_MULTI_DEVICE` | no | `2m`, `10m` (kiosk clock drift, two kiosks for one person) |

`GET /livez` and `GET /readyz` are served on the API port and are not exposed by the gateway.

## Commands

| Command | What it does |
|---|---|
| `pnpm nx show projects` | list projects |
| `pnpm nx affected -t check build` | run targets for projects changed since `main` |
| `pnpm nx run-many -t test` | run tests in every project |
| `pnpm nx graph` | project dependency graph |

## Engine benchmark

The calculation engine (`services/worktime/crates/engine`) is a pure function: facts + policy → measures.
`pnpm nx run worktime:bench` times it on deterministic synthetic people (`crates/synth`: shift patterns,
two employments, absences, breaks, record errors, DST changes, Polish holidays), generated outside the
measured time and calculated on a `rayon` pool.

AMD Ryzen 9 7900X (24 threads), seed `0xC10C4715E`, year 2026, engine only (no database):

| Scenario | Time |
|---|---|
| 400 people × year | 0.021 s |
| 10 000 people × year | 0.44 s |
| 100 000 people × year | 4.5 s |
| 1 person × month, single thread | p50 0.050 ms, p95 0.066 ms |

Throughput stays at ~0.045 ms per person-year from 400 to 100 000 people; peak memory 350 MB.

The first version took 78 s for 100 000 people. Timing each pipeline step showed 84% of the time in the
per-day measures loop, which scanned every attendance event, segment and plan of the year for every day. Indexing those
facts by date once, and finding shifts and working days by binary search instead of linear scans, made one
person-year 6.8× faster on one thread (4.89 ms → 0.72 ms) and the 100 000-people run 7.3× faster.

That version still ran 12 cores no faster than 6. The per-day loops converted dates with `to_zoned(tz.clone())`, and
`jiff` hands every person in the same zone a clone of one shared `Arc`: each clone and drop was an atomic write to
one cache line bouncing between the two CCDs of the CPU. Converting through `tz.to_timestamp(datetime)` borrows the
zone instead (same disambiguation, same results) and scales the engine 14.5× on 24 threads instead of 6.3×.

With the database, `pnpm nx run worktime:bench-live` serves `GET /v1/persons/{id}/calculation` for a random person ×
month out of 100 000 people × year in Postgres (10 s per run), with a signed JWT and the permission check of every
request (the benchmark serves its own JWKS and grants itself `measures.read`):

| Clients | Requests/s | p50 | p95 | p99 |
|---|---|---|---|---|
| 1 | 615 | 1.6 ms | 1.9 ms | 2.1 ms |
| 16 | 3 279 | 4.8 ms | 5.4 ms | 6.3 ms |
| 64 | 3 274 | 19.5 ms | 20.6 ms | 21.3 ms |

Reports run in the `worker-reports` role: batches of 1 000 people, eight batches loading ahead, each batch calculated
on the `rayon` pool while the previous one is compressed (zstd on 4 threads), uploaded to S3 and freed.
`pnpm nx run worktime:bench-reports` starts its own Redpanda, `api` and `worker-reports` as separate processes and
probes the API with one authenticated client during the report. On one machine shared by Postgres, the API and the
worker:

| Report | Time | Target | API p95 during |
|---|---|---|---|
| 400 people × year | 0.23–0.24 s | < 0.5 s | 2.2–2.4 ms |
| 10 000 people × year | 1.57–1.71 s | < 3.5 s | 5.8–6.4 ms |
| 100 000 people × year | 12.7–13.2 s | < 27 s | 12.7–16.1 ms |

With `BENCH_API_CPUS=0-5,12-17 BENCH_WORKER_CPUS=6-11,18-23` and Postgres pinned to the API's CPUs
(`docker update --cpuset-cpus`), the worker gets one CCD and the rest the other, closer to separate machines in
production: 10 000 × year 1.91 s with API p95 3.4 ms, 100 000 × year 15.8 s with API p95 2.6 ms.

Targets are twice the slower measured run; the live target is p95 < 5 ms with one client. Loading dominated the
first version (62 s for 100 000 people): Postgres scanned the whole 79-million-row attendance table for every batch
because it overestimated `person_id = ANY($1)`. Joining `unnest($1)` instead, a covering index, binary plans and
no JIT brought one batch from 1.15 s to 0.3 s.

Copies of other services' data are rebuilt from compacted topics when a consumer starts from scratch.
`pnpm nx run worktime:bench-replay` produces the organization events of 100 000 people with 3 years of history
(490 941 events) to its own Redpanda and times the `api` role consumers until they catch up on an empty database:

| Topic | Events | Events/s |
|---|---|---|
| `organization.employments` | 390 189 | 88 000–91 000 |
| `organization.persons` | 100 000 | 65 000–72 000 |
| all four topics | 490 941 | full replay 4.3–4.4 s (target < 9 s) |

`pnpm nx run worktime:bench-replay -- <people>` also produces attendance events from `synth` (about 2 350 per person
over 3 years) to `attendance.events` and times the attendance copy:

| People | Attendance events | Time | Events/s | `attendance_events_copy` | Peak disk |
|---|---|---|---|---|---|
| 1 000 | 2 348 800 | 23.1 s | 101 600 | 498 MB | — |
| 10 000 | 23 468 497 | 231.0 s | 101 610 | 4 977 MB | +14.5 GB |

The rate does not change with scale, so 100 000 people (~235 million events) extrapolate to ~38.5 minutes,
~50 GB of copy and ~145 GB of peak disk; the target is < 77 minutes.

## Contracts

- `contracts/proto/` — Protobuf event types (`buf`, lint `STANDARD`, breaking `FILE`)
- `contracts/openapi/<service>/v1.yaml` — REST API of each service (OpenAPI 3.0)
- `contracts/permissions.yaml` — permission catalog

`pnpm nx run contracts:lint` validates all three; `pnpm nx run contracts:breaking` compares them with
`main` (`buf breaking`, `oasdiff breaking`).

## CI

GitHub Actions runs the checks below. Toolchain versions come from the same files as locally
(`go.work`, `rust-toolchain.toml`, `.nvmrc`, `.java-version`, `packageManager`, `tools/`), set up by
composite actions in `.github/actions/`. Every action is pinned to a commit SHA, workflows start with
`permissions: {}` and grant the minimum per job.

| Workflow | Runs on | What it does |
|---|---|---|
| `ci.yml` | pull requests, pushes to `main` | lists affected projects by Nx tag, then runs `check` (and `build` on `main`) in parallel jobs: `go` (one job per project), `rust`, `web`, `contracts` (`lint`, `breaking` against `main`); `secrets` scans the new commits with gitleaks; `workflows` runs actionlint and zizmor. `ci-ok` is the only required check. |
| `images.yml` | pushes to `main` and `release/X.Y`, manual | builds the changed images, writes their SBOMs, publishes the release artifact `clockwise-release:sha-<7>` with image digests and signs it with cosign |
| `release.yml` | tags `vX.Y.Z` | takes the signed `sha-<7>` artifact of the tagged commit, scans it, waits for approval, adds the chart, publishes and signs `clockwise-release:X.Y.Z` and creates the GitHub release |
| `e2e.yml` | pushes to `main`, manual, pull requests labelled `e2e`, nightly when `main` changed | `attendance:e2e` on the compose stack, with throwaway secrets generated in the runner |
| `security.yml` | nightly, manual | gitleaks over the whole history, `govulncheck` in every Go module, `cargo deny check`, vulnerability scan of the newest release and of the third-party images |

Dependabot opens grouped weekly updates for Go, Cargo, npm and Actions, after a 7-day cooldown.

Same checks locally:

```sh
pnpm nx affected -t check build
pnpm nx run-many -p contracts -t lint breaking
tools/run actionlint
zizmor .github/
```

Security issues are reported privately, see `SECURITY.md`.

## Layout

```text
contracts/   OpenAPI and Protobuf contracts
services/    backend services (Go; worktime in Rust)
libs/        shared technical code per language
apps/        web, mobile and kiosk clients
deploy/      local compose, Helm chart, secrets generator
tools/       pinned developer tools
```
