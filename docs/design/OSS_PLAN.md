# Open source control plane: implementation plan

Status: Step 0 (reconnaissance) done. No code changed. Phase 1 waits for a "go".
Baseline commit: `c815ca1`.

## 1. What exists today

This checkout is the FinOps and AI gateway product, not the LMS. The backend is already Go, so the target design applies without translation.

| Item | Finding |
|---|---|
| Language | Go 1.27, module `github.com/torqbit/torqbit`, one entry point `cmd/torqbit/main.go`, stdlib `flag` for the CLI |
| Commands | `audit`, `proxy`, `serve`, `version`, all in `cmd/torqbit/main.go` |
| Tests | Unit tests in every package. Only Azure has an end-to-end scan test (a fake ARM server). There is no `testdata/` folder |
| CI | `.github/workflows/release.yml` only. Nothing runs on pull requests |
| Deploy | Helm chart `deploy/helm/torqbit`, distroless Dockerfile, Grafana dashboard, install scripts |
| License | Apache 2.0 in `LICENSE`, with `ee/` excluded (the file was missing before Phase 1) |
| Docs | `README.md` only. The four docs pages named in the prompt are sections of it |
| UI, database, authentication | None |
| Git | SHA-256 object format, so `actions/checkout` does not work here (see the comment in `release.yml`) |

### Where things live

- **Pipeline:** `audit.Run` (`internal/audit/types.go`) runs each `Scanner` concurrently and returns an `AuditSummary` of `WasteFinding`s. `serve` repeats this every 6 hours and keeps only the latest result in memory.
- **Rules:** written in Go and mixed into the scanners. Discovery, metric reads and rule decisions happen in the same functions.
- **Thresholds, configurable in `quotas.yaml` (`audit:`):** `vm_idle_cpu_percent` 5, `db_idle_cpu_percent` 10, `lookback_days` 7, Kubernetes headroom and floors, minimum savings. The VM idle rule is therefore already configurable.
- **Thresholds, hardcoded:**
  - VM sizing: `vmSteps` in `cloud.go` (average 2, p95 15 and 30, busiest hour 25 and 50)
  - Database busiest hour: 40 (AWS, GCP, Azure)
  - Nodes: 30% low use, 80% target fill (`k8s.go`)
  - Minimum rightsizing reduction: 10% (`k8s.go`)
  - AI downgrade: 50 requests, 350 completion tokens (`ai.go`)
  - Severity: $50 and $500 a month (`types.go`)
- **Credentials:** each scanner's `Detect()` looks at environment variables and standard files without network calls (GCP may query the metadata server in-cluster). They come from the SDK default chains, or `DIGITALOCEAN_TOKEN`.
- **Patches:** `GeneratePatches` in `report.go` builds one unified diff per Kubernetes workload and one `remediation.sh` with all cloud commands. Torqbit prints or writes them and never runs them.

## 2. Gap against the prompt

| Area | Today | Missing |
|---|---|---|
| A. Store | In-memory latest result | SQLite, migrations, fingerprints, snooze, auto-resolve |
| B. Rules | Go code | Rule files, loader, user rules directory, golden regression test |
| C. Collectors | 5 providers plus gateway usage | `Discover`/`Metrics` split, fixtures, LiteLLM, vLLM, GitHub Actions, Trivy, new detections |
| D. Extension points | None | `internal/ext`, `internal/license`, `ee/`, boundary lint |
| E. API and auth | Unauthenticated `/torqbit/v1/audit` on the metrics port | OpenAPI, server, sessions, tokens |
| F. UI | None | Everything |
| G. Helm, metrics, docs | Good base; ClusterRole is already read-only | Data volume, Secrets, Ingress, 2 metrics, docs |

## 3. Decisions

D1 to D7 are decided.

| # | Question | Decision or proposal |
|---|---|---|
| D1 | `docs/design/ee-boundary-and-license.md` defines the token format, feature names and grace periods | **Decided:** L1 to L4 approved on 2026-12-29. The signing key holder (L5) and the `ee/` legal text (L6) are open and block an enterprise release, not development |
| D2 | No `LICENSE` file at the root | **Decided:** added on 2026-12-29, Apache 2.0 with `ee/` excluded |
| D3 | New public config and flags | **Decided: opt-in.** A `server:` block in `quotas.yaml` (`listen`, `data_dir`, `rules_dir`), `TORQBIT_DATA_DIR`, and `--data-dir` on `audit` and `serve`. With no data directory, both commands behave exactly as today and no UI starts |
| D4 | UI and API port | **Decided.** New listener on `127.0.0.1:8081`; Helm sets `:8081`. Ports 8080 and 9090 are unchanged |
| D5 | `:9090/torqbit/v1/audit` returns resource names with no login, which conflicts with "no anonymous access" | **Decided: off when the new server is on.** Setups without a data directory keep it unchanged. With one, the route is not registered and the data is available only through the authenticated API. `/metrics` and `/healthz` stay on 9090 |
| D6 | The README lists "historical savings and spend trends" as Cloud only, while `metric_daily` stores history in open source | **Decided.** Fixed 30-day retention, no trend screens |
| D7 | `go install ...@latest` is a documented install path and cannot run npm | **Decided: build in CI only.** `web/dist` is not committed. Release binaries and containers include the UI. A `go install` or plain `go build` binary has the API but serves a short page saying the UI is not included and how to get it; the README will say so |

## 4. Design choices

**Rules as data.** A YAML rule holds id, area, severity, description, thresholds, savings method, fix template and the name of a Go evaluator. Price tables, size ladders and algorithms such as node bin-packing stay in Go. YAML-only rules can tune or disable existing evaluators, but a new kind of detection needs Go. Severity is `auto` for existing rules because it depends on savings today.

**Threshold precedence.** Embedded default, then user rules directory, then a value set explicitly in `quotas.yaml` or by flag.

**Fingerprint.** Rule id plus provider, account, region, resource type and resource id (and namespace and container for Kubernetes). Existing finding IDs cannot be used alone: `gcp/disk/<name>` is identical in two projects, and Kubernetes IDs omit the cluster. The IDs in current output stay as they are.

**Auto-resolve.** A finding is resolved only if its source finished without error and the scan covered that resource. Failed, skipped or partial scans, `--namespaces` and `--providers` must not resolve anything outside their scope. The store receives findings before the `--min-savings` display filter.

**Demo data.** Kept in a separate database file so it never mixes with real findings, and labelled "demo data".

**Destructive fixes.** Some fixes delete resources after a snapshot. The API exposes the existing `destructive` flag and the UI shows a warning beside Copy fix.

### New dependencies

| Dependency | Why |
|---|---|
| `modernc.org/sqlite` | Pure-Go SQLite, required by the no-CGO rule. Adds binary size; all six release targets must be cross-compiled to confirm support |
| `golang.org/x/crypto` | argon2id. Already an indirect dependency |
| `oapi-codegen`, `openapi-typescript` | Code generation only, at pinned versions; generated files are committed |
| `oapi-codegen/runtime` | Small library the generated server uses to parse parameters |
| Vite, React, TypeScript | UI build only |
| Tailwind CSS, shadcn components (`cn`, `class-variance-authority`, two Radix packages) | UI build only. Requested for the interface in the style of Clerk's Mosaic theme |

GitHub, LiteLLM, vLLM and Trivy use `net/http` and `encoding/json`, with no SDKs.

## 5. Phases and files

Work happens on a branch, `feat/oss-control-plane`, with one commit per phase. After each phase: lint, vet, race tests, a summary, then the commit.

### Phase 1: store, rules, collectors
1. Before refactoring, record golden output (table, JSON, Markdown, patches) from the demo data, and add recorded-response tests for the AWS, GCP, DigitalOcean and Kubernetes scans, which have none today.
2. New: `internal/store/` (with `migrations/`), `internal/rules/`, `rules/embed.go`, `rules/{cloud,k8s,ai}/*.yaml`, `internal/audit/testdata/`.
3. Changed: `internal/audit/*.go` (collect and evaluate split behind `Discover()` and `Metrics()`), `internal/config/config.go`, `cmd/torqbit/main.go`, `quotas.yaml`, `go.mod`.

Golden tests need a fixed clock: output contains the generation time, scan durations and a dated RDS snapshot name.

### Phase 2: extension points and license
New: `internal/ext/`, `internal/license/`, `ee/README.md`, `ee/LICENSE` (placeholder), `.github/workflows/ci.yml`, an import-boundary check. Changed: `cmd/torqbit/main.go` (`license status`), `Makefile`. The new workflow must use `git clone`, as `release.yml` does.

### Phase 3: API and authentication
New: `api/openapi.yaml`, `internal/api/`, `internal/auth/`, a migration for sessions and API tokens. Changed: `cmd/torqbit/main.go` (new listener, and the D5 change to the audit route), `internal/config/config.go`.

### Phase 4: UI
New: `web/` (source, self-hosted Geist and Fragment Mono with their license files, `embed.go`). Changed: `internal/api/` (static files and `index.html` fallback), `Makefile` (`make ui`, used by `build` and `dist`), `Dockerfile` (a Node build stage), `scripts/build.sh`, `ci.yml`, `release.yml`, `.dockerignore`, `README.md`.

`web/dist` stays ignored by git, but `go:embed` fails to compile without a matching file. The UI is therefore embedded behind a build tag (`ui`), with the "UI not included" page as the untagged default. In `release.yml` one job builds the UI and the six platform builds reuse it. A release check confirms the binary really serves the UI, so a missing tag cannot ship unnoticed.

### Phase 5: collectors and detections
New collectors, each with fixtures: LiteLLM, vLLM, GitHub Actions, Trivy report. Then AI-01, AI-03, AI-04 and CI-01.
- **CLOUD-02 is already covered** by the unattached-volume checks on AWS, GCP, Azure and DigitalOcean. It becomes the id of that rule.
- **AI-01 has no input today.** Gateway events carry token counts but nothing about prompt prefixes. Detecting repeats needs a salted hash of the prefix, held in memory only, or cached-token counts from LiteLLM. I will confirm LiteLLM's fields against its documentation first. *Outcome:* LiteLLM reports cached and total prompt tokens per key and model, so AI-01 uses those and stores no hashes. The repeated share is an assumption and a rule parameter. On vLLM the rule fires only when prefix caching is off.
- **New sources are off until configured** under `audit:`. A `GITHUB_TOKEN` in the environment alone changes nothing. Findings of the new rules ignore `min_monthly_savings_usd`, because AI-03 and AI-04 have no saving. `audit --demo` is unchanged; only `serve --demo` with the web interface shows the new sources.
- **Trivy has no rule** in the plan, so its reports are inventory only.

### Phase 6: Helm, metrics, docs
Changed: `deploy/helm/torqbit/**`, `internal/telemetry/prometheus.go`, `README.md`. New: `docs/rules.md`, `docs/integrations.md`, `docs/data-and-auth.md`.
- **The admin password in Kubernetes** comes from a Secret, not from the generated file: the distroless image has no shell to read that file with. Without an existing Secret the chart creates one.
- **The web interface has its own Service**, so a load balancer for the gateway does not expose it.
- **SQLite needs one replica.** The chart refuses `replicaCount` above 1 unless `ui.enabled` is false.

## 6. Risks

| Risk | Mitigation |
|---|---|
| The collector refactor changes live results that demo data does not exercise | Recorded-response tests written before the refactor |
| A partial scan wrongly resolves findings | Scope-aware resolve, with tests for error, skip and filter cases |
| Turning on the UI removes `:9090/torqbit/v1/audit`, which existing scripts or the Helm notes may call | Log it at startup, document it, and update `NOTES.txt` in Phase 6 |
| SQLite with more than one replica | One replica when the store is on; the chart fails with a clear message otherwise |
| Helm persistence is off by default (64Mi), so snoozes and the generated password would be lost on restart | Document it and recommend an existing admin Secret; raise the default size |
| `/metrics` and the gateway listen on all interfaces today | Unchanged for compatibility; only the new UI listener is local by default |
| The GCP scanner requests the `sqlservice.admin` OAuth scope because Cloud SQL has no read-only one | Existing behaviour. Read-only access depends on granting `roles/cloudsql.viewer`; document it |

## 7. Not verifiable on this machine at present

- Installing the Helm chart in a cluster. Rendering is covered by `deploy/helm/chart_test.go`.
- Container builds: the Docker daemon is not running.
- `golangci-lint`: not installed, so `make lint` falls back to `go vet` and `gofmt`.
- Live cloud scans: excluded by design. Tests use recorded responses.
