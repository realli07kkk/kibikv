# Repository Guidelines

## Project Structure & Module Organization

KibiKV uses Go modules (`go.mod` / `go.sum`, `go 1.26.1`) as its default build path. The module is `github.com/realli07kkk/kibikv`. Executable entry points live in `cmd/` (`core`, `proxy`, `admin`, `ha`, `console`, `shake`). The standalone `kibikv-bench` module lives under `tools/kibikv-bench/`. Core packages live in `pkg/`, including proxy routing, topology management, models, Redis protocol helpers, and utilities. Runtime configs are under `config/`. Deployment resources are in `deploy/` and `ansible/`. Engineering docs and shared references are in `doc/`. The public Hugo/OINK site is a separate module in `site/`. Examples and helper scripts are in `example/` and `scripts/`. `kibikv-server` builds exclusively from Valkey 9.2.2 in `extern/valkey-9.2.1/`. The `cgo_jemalloc` build tag uses the KibiKV binding in `internal/jemalloc/` and upstream C sources in `third_party/jemalloc-5.2.1/`. On Linux run `make jemalloc-config` before direct tagged Go commands. Old `vendor/` and `Godeps/` directories have been retired.

## Build, Test, and Development Commands

- `make`: builds all binaries, embedded Valkey 9.2.2 KibiKV Server, frontend assets, and default configs.
- `make gotest`: runs `go test ./cmd/... ./pkg/... ./internal/...` after preparing build dependencies.
- `make gobench`: runs package benchmarks with inlining disabled.
- `make kibikv-proxy` or `make kibikv-core`: builds one binary and refreshes its default config.
- `make clean`: removes `bin/`, `scripts/tmp`, and test temp files.
- `make distclean`: also cleans the embedded Valkey 9.2.2 tree and jemalloc build output.

## Coding Style & Naming Conventions

Use standard Go formatting: run `gofmt` on changed `.go` files. Follow existing naming: short lowercase package names, clear exported identifiers, and `*_test.go` beside the package under test. Preserve the project’s error style (`log.PanicError`, utility wrappers, and explicit error returns). Do not restore old vendor/Godeps dependency paths or downgrade from Go modules to GOPATH builds unless that is the explicit task.

## Testing Guidelines

Tests use Go’s built-in `testing` package. Add focused unit tests near changed code, using names like `TestFormatClientList` or `TestClientListRequiresAuth`. Run `make gotest` before submitting changes. For proxy or topology changes, prefer targeted package tests first, for example `go test ./pkg/proxy -run TestName`, then run the full command.

## Commit & Pull Request Guidelines

History keeps the scoped summaries inherited from Codis (`utils: close redis connection immediately`, `fix issue #1453, ...`); recent commits mainly use `scope: 中文摘要` such as `proxy, topom: …` and `validation: …`. Keep commits focused and reference issues when relevant. Pull requests should describe the behavior change, compatibility impact, test commands run, and any operational notes. Include screenshots only for Core or Console changes that affect the UI.

## Agent-Specific Instructions

Avoid editing generated build output in `bin/` or vendored code unless the task specifically requires it. Preserve user changes in the working tree. Prefer small, compatible fixes over broad rewrites; this project values stable Redis/proxy behavior and backward compatibility.

Use the [Linux functional validation SOP](doc/validation/linux_validation_sop_zh.md) as the single execution guide for real-machine validation. Before provisioning or reusing hosts, select the single-host or three-host topology, follow the role, port and readiness tables, and record any topology override explicitly authorized by the user. Use the SOP's report template and cleanup checks. Maintain execution instructions only in that file.

Prefer **Ego Lite** (the `ego-browser` skill) for browser validation, including local console checks and remote Linux runs. Use Playwright only as a fallback when Ego Lite is unavailable or cannot perform a required check, or when the user requests it. Honor any restriction to a single tool. Record the actual browser and any fallback reason. See the [browser procedure](doc/validation/linux_validation_sop_zh.md#本地-runner-执行).

## Project Knowledge Base

Follow **this file → `doc/README.md` → the relevant engineering document → its code anchors**. Start every non-trivial task by reading `doc/README.md` and choosing documents by their one-line descriptions. Do not locate documentation by fuzzy-searching the repository for topic keywords. Search code only after reading the relevant document, using the paths or identifiers it names.

### Spec-anchored development

Use the [engineering workflow](doc/workflow_zh.md). Before non-trivial work, check the [roadmap](doc/roadmap_zh.md) and [Issue index](doc/issues/README.md). Create or update the relevant Issue with scope, non-goals and verifiable acceptance criteria before implementing. Link the [Spec](doc/specs/README.md) for cross-module or high-risk changes and an [ADR](doc/adr/README.md) for consequential decisions, including alternatives and costs. Small local fixes need not create paperwork.

Keep the Issue as the handoff: distinguish implementation, independent review and validation. Record the reproducible revision and any uncommitted dependencies, evidence, deviations, blockers and next action. Never infer acceptance from code or local tests alone. Use the [templates](doc/templates/README.md), update the indexes and run `python3 doc/check.py` and `python3 doc/portal/portal.py check`. Keep the [internal reader](doc/portal/README.md) loopback-only; never publish it or its sources to the user site.

### Maintaining the two documentation sets

- Follow the [KibiKV terminology guide](doc/terminology_zh.md) for Console text, CLI help, diagnostics, alerts, dashboards, configuration comments and documentation. Read it before editing user-facing text. Define new terms there first, use them consistently across the affected surfaces, and run `python3 site/check.py`. Preserve protocol identifiers, exported field names and historical design records.
- Follow the [maintenance rules](doc/README.md#两套文档的维护机制). Keep design, code references, historical behavior, plans and validation evidence in `doc/`. Add current user tasks, console walkthroughs and troubleshooting to [the Chinese user site](site/README.md) under `site/content/docs/`. Preserve existing engineering tutorials and their historical context.
- For user-facing changes to console actions, policies, administrative commands or operational settings, check the [operations coverage checklist](doc/operations_coverage_zh.md) and update the affected guides and navigation together.
- For every user-visible change, check **both** sets against the same version of the implementation, configuration and tests. In the same change, update affected behavior, prerequisites, examples, limits, failures and upgrade guidance. If one side needs no edits, explain why in the handoff. Internal-only work need not create a user page.
- For every feature, behavior change or bug fix, [review metric coverage](doc/opentelemetry_zh.md#变更时的指标检查) even if no telemetry code changed. Check whether the [OTel dictionary](doc/shared/otel_metrics_zh.md) still describes what is measured and whether new behavior or failure modes need additional metrics. Close any gaps in the same change, including affected tests, Grafana dashboards and user guides.
- Maintain each shared table once in `doc/shared/`. Link it from the engineering document and mount that file individually as an asset for OINK `include`. Read published defaults from the generated sample configs through the explicit field list in `site/layouts/_shortcodes/defaults.html`. Never publish the entire engineering tree, configuration files, secrets or validation evidence.
- When adding or moving engineering material, update `doc/README.md` or its sub-index. For user pages, maintain the section index, title, description, weight and incoming links. Keep the [site guide](site/README.md) in sync with page and section changes. Run `python3 site/check.py` for site or shared-source changes and verify the affected examples. Inspect search and agent outputs as well as HTML. Keep Hugo dependencies in `site/go.mod` and `site/go.sum`, independent of the root build.
- The [documentation review record](doc/documentation_review_zh.md) logs each drift review with its commit, scope, verified facts, open findings and blind spots. Check its open findings before relying on a line-number anchor or a historical SHA in the docs. When asked to review documentation, follow its 核对方法 and append a new round with the reviewed commit; do not rewrite earlier rounds. Fixes are ordinary changes whose outcome is marked in the next round.

### Engineering references and constraints

Four documents apply across topics.

- `doc/architecture_zh.md`: read before architecture-sensitive changes, bug root-cause analysis, or module onboarding. Its 代码地图 section is the entry point into the code.
- `doc/capability_boundaries_zh.md`: check what each capability supports and explicitly does not before changing behavior or making promises about it.
- `doc/build_and_release_zh.md`: build, test, and release constraints.
- `doc/validation/README.md`: Linux validation status and environment history. Consult it before claiming a capability is validated. Local macOS tests do not count. Register each Linux run here and link its redacted report in `doc/validation/functional_regression_zh.md`.

Hard constraints worth repeating here:

- Do not run a full `go mod tidy` to "fix" the module graph; drive minimal, mechanical `go.mod`/`go.sum` changes from the commands that actually verify the change.
- Regenerate `config/core.toml` with `go run ./cmd/core --default-config` (prints `DefaultConfig` with comments), not `Config.String()`.
- Keep the embedded Valkey 9.2.2 sources under `extern/valkey-9.2.1/` tracked so patches show up in `git status`.
- Building `kibikv-server` requires a C/C++ toolchain, autotools (`gcc`, `gcc-c++`, `autoconf`, `automake`, `libtool` on EL/Rocky or apt equivalents) and `python3` (the upstream `commands.def` generation rule is silently skipped without an interpreter, so the Makefile enforces it and passes `PYTHON=python3`); jemalloc configure/make runs automatically.
- On darwin, `/bin/true` and `/bin/false` usually live under `/usr/bin`; in `os/exec` tests use `exec.LookPath` or a multi-path fallback instead of hardcoding `/bin/xxx`.
- Use `python3`, not `python`, for repository scripts.
