# Working on toSub2-go-port

These instructions apply to the entire repository. Start with [README.md](README.md) for current behavior and [README-Go.md](README-Go.md) for build, runtime, and troubleshooting details. Treat the `*-legacy.md` guides as historical references.

## Where to make changes

- `cmd/tosub2/` contains the CLI, server startup, and embedded console. Follow requests through `internal/console/` to the application and job logic in `internal/application/` and `internal/jobs/`.
- `internal/inventory/` manages local credential inventory. `internal/inventoryremote/` handles remote operations, and `internal/replenish/` coordinates monitoring and replenishment. Check [the inventory protocol](docs/inventory-protocol.md) and [storage format](docs/inventory-storage.md) before changing persisted records or recovery behavior.
- `web/src/` contains the React console. Keep user-facing text consistent with the existing Simplified Chinese UI. When changing an API, update the Go handler, its frontend consumers, and the corresponding contract tests together.
- `internal/jshost/` and `internal/legacyruntime/` run JavaScript through embedded Sobek. Keep the production build and runtime self-contained. The frontend uses Go's esbuild API and libraries in `web/vendor/`.

## Behavior and data safety

- Preserve the distinction between accounts and credential-only entries in the [account directory](docs/account-directory.md). Credential-only entries do not support login, password, or two-factor authentication actions.
- Keep [monitor settings](docs/unified-monitor/README.md) in draft state while browsing targets. In v3, only an explicit save applies the selected target, master switch, and that target's complete automation and replenishment policies. Preserve the other target's saved settings and every independent feature switch.
- Give automatic pool work one orchestration owner. Account and credential sources share the same replenishment run and capacity limits; account preparation must not upload independently, and credential-only entries must never enter login. Honor source ordering without bypassing eligibility, ownership, or receipt checks.
- Treat waiting input, worker cleanup, and uncertain persistence or delivery as unfinished work. When relogin precedes replenishment, wait for the complete child outcome and obtain a fresh observation before deciding whether to replenish, including after a failed login. Browsing must not cancel work; reject a busy save while retaining the current policy and page draft.
- Migrate legacy monitor settings only on explicit save. Preserve the exact prior configuration bytes and independent legacy files; never reactivate previously paused behavior during projection. Keep v1/v2 runtime compatibility distinct from the v3 editor, and do not represent historical test or deployment evidence as validation of a newer version.
- Use temporary directories, synthetic fixtures, and local test servers. Keep real account data, keys, tokens, and raw service responses out of logs, test fixtures, screenshots, and commits. Reuse `internal/logging/` for redaction and `internal/privatefile/` for private file operations.
- Preserve existing local state. On macOS, use `stop` to stop the local instance. The `clean --yes` command deletes its data and Keychain entries. See [local macOS operations](docs/local-macos.md).

## Build and generated files

Run commands from the repository root. The minimum Go version is 1.26.0. Follow the toolchain selection in `go.mod`.

| Command | Purpose |
| --- | --- |
| `make frontend` | Rebuild both tracked copies of the console after frontend changes. |
| `go run ./cmd/build-web -check` | Compare both copies with the source without replacing them. |
| `make build` | Rebuild the console and compile the production binary into `bin/`. |
| `make run` | Run the Go application with the existing embedded assets. |

Edit frontend sources and regenerate `web/dist/` and `cmd/tosub2/web/dist/` together. Include both sets of generated changes, including removed assets. Never edit bundles by hand. Run builds and asset checks sequentially in a shared workspace. Leave `.build-web.lock` in place.

## Verification

- Format changed Go files with `gofmt`. Add regression tests alongside the affected package and run focused tests first, for example `go test -count=1 ./internal/console`.
- For console changes, check the Go tests under `internal/console/` and browser fixtures under `web/test/`. See [the CI workflow](.github/workflows/go.yml) for Chrome tests using `-upload-browser`. Report skipped browser and platform checks explicitly.
- For broader changes, run `make test`, `make race`, and `make vet`. For full local validation, use `./scripts/verify.sh`. It also checks generated assets, runtime fixtures, the nested engine probe module, and the production build.
- Update the relevant user guide when behavior changes. Review the final diff and check for unintended generated files or local data.

## Subagent Collaboration and Parallel Execution

### Core Principles

- Proactively use subagents whenever parallel execution can meaningfully reduce completion time or improve the quality, correctness, or completeness of the result. No explicit user request is required.
- Handle simple, tightly coupled, or sequential tasks directly when delegation would introduce unnecessary overhead.
- Evaluate the benefits of parallelization against the costs of context transfer, coordination, synchronization, review, and integration.
- Use the smallest number of agents that can efficiently accomplish the task.
- Continuously look for opportunities to improve efficiency without compromising correctness, maintainability, or quality.

### Concurrency and Resource Management

- Allow up to 20 concurrent subagents per session, shared across all levels of delegation. Respect any lower runtime or environment limits.
- Treat the concurrency limit as a ceiling. Determine the actual number of agents based on task complexity, independence, available resources, and expected benefits.
- The primary agent is responsible for managing the overall concurrency budget and preventing excessive nested delegation.
- Adjust concurrency dynamically according to available memory, CPU utilization, disk I/O, and other relevant resource constraints.
- Account for internal parallelism in build systems, compilers, test runners, and other resource-intensive tools.
- Stagger or serialize resource-intensive operations when concurrent execution could cause resource exhaustion, contention, interference, or unreliable results.
- Reuse existing subagents for related follow-up work when their retained context is useful.

### Task Decomposition and Delegation

- Identify independent workstreams, dependencies, shared resources, and the critical path before parallelizing complex tasks.
- Delegate independent work as early as practical. Keep work that immediately blocks progress with the primary agent when doing so is more efficient.
- Give each subagent a clearly defined objective, relevant context, scope of responsibility, constraints, and expected deliverables.
- Provide sufficient context for autonomous execution while avoiding unnecessary context duplication.
- Assign complementary responsibilities and avoid redundant investigation or implementation unless independent verification provides a clear benefit.
- Continue making progress on other meaningful work while subagents are running. Wait only when further progress depends on their results.
- Reassess the delegation strategy as new information emerges. Adjust assignments, resolve blockers, and stop unnecessary work promptly.

### Shared Workspace and Change Coordination

- Establish clear ownership of files, modules, and shared interfaces before delegating implementation work.
- Avoid concurrent modifications to the same file. Coordinate or serialize overlapping changes when necessary.
- Define shared contracts and dependencies before parallel implementation when multiple workstreams depend on them.
- Preserve existing user changes and changes made by other agents. Never overwrite, revert, or discard unrelated work.
- Coordinate operations that affect shared mutable state, including generated files, build artifacts, databases, caches, and running services.
- Require subagents to stay within their assigned scope and report significant findings, unexpected dependencies, or necessary changes outside that scope.

### Independent Review and Verification

- Use independent review when it can meaningfully improve confidence, uncover omissions, or reduce regression risk.
- Whenever practical, assign review to a subagent that was not involved in implementing the changes under review.
- Ask reviewers to actively challenge assumptions, identify counterexamples, and examine edge cases, failure paths, boundary conditions, and related code paths.
- Verify that changes satisfy the original requirements and remain compatible with surrounding functionality and established project conventions.
- Require review findings to include concrete evidence, relevant file locations, and actionable recommendations where applicable.
- Evaluate findings critically and resolve disagreements through evidence, targeted inspection, and appropriate testing.

### Integration and Final Responsibility

- The primary agent retains responsibility for planning, coordination, technical decisions, integration, verification, and final delivery.
- Treat subagent reports as inputs to evaluate. Independently verify consequential claims and inspect relevant changes before accepting them.
- Reconcile conflicting results, resolve integration issues, remove unnecessary duplication, and maintain consistency across the final implementation.
- Run appropriate checks against the integrated result, including relevant tests, builds, static analysis, and regression checks.
- Confirm that all requested work has been completed and that no unresolved dependencies, conflicting changes, or unintended modifications remain.
- Clearly communicate any remaining limitations, unresolved issues, failed checks, or verification gaps.
- Optimize for end-to-end task completion, correctness, maintainability, and efficient resource usage. Never sacrifice quality for speed or parallelism.
