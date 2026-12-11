# herdr-nakama Agent Guidelines

## Versioning & Release (Before Local Acceptance)

- For any PR with user-facing features or bug fixes (skip for doc-only, CI-only, or pure chore/refactor PRs), bump `version` in `herdr-plugin.toml` (next patch unless minor/major is requested) **before** running `tests/live-recovery` and marking the PR ready for review.
- Bump minor (major from 1.0) for any incompatible change: something users or existing teams must act on, such as removed or renamed CLI flags/actions, config or persisted state needing migration, or protocol changes existing teams must adopt. `update`, `version --check` and the stale-binary warning flag a jump as incompatible when it changes the minor version on 0.x or the major version (a minor jump within 1.x such as `1.2.0 → 1.3.0` is not flagged) and send users to the release notes, which link this PR, so state the required user steps in the PR body.
- Verify the bumped version on a local build (`go build -trimpath -o /tmp/nk-ver ./cmd/nakama && /tmp/nk-ver version && rm -f /tmp/nk-ver`).
- Merging to `main` triggers `.github/workflows/release.yml` to publish `v<version>` automatically; completing the bump before local acceptance keeps `Herdr acceptance SHA` aligned with the final PR HEAD.

## Tests & Gates

- Before every commit, pass `gofmt -l .` (empty output), `go vet ./...`, and `go test -count=1 ./...`.
- In non-interactive or detached agent shells where `SIGHUP` is inherited as `SIG_IGN`, restore `SIGHUP` to `SIG_DFL` when running `go test` so `TestPickSignalDuringInput/hangup` receives the signal cleanly:
  ```sh
  python3 -c 'import signal, os; signal.signal(signal.SIGHUP, signal.SIG_DFL); os.execvp("go", ["go", "test", "-count=1", "./..."])'
  ```
- Keep zero third-party Go dependencies (Go standard library only).

## Cross-Repo Contracts & i18n

- `cmd/nakama/compactgate.go` (`locks/<D>/`, `input/<D>.lock`, `ltDigest`, `contract.agents`) and `cmd/nakama/composer.go` (`emptyComposer`) are cross-process contracts shared with `awesome-skills/long-task/scripts/compact.py`. Update both repositories and their matching fixtures (`spec/conformance/v1/herdr/{composer,lock_key}.json` ↔ `awesome-skills/tests/fixtures/composer.json` and its golden digests) in lockstep.
- `spec/` is the protocol specification; `spec/conformance/v1/` is the single source of cross-language fixtures. When a fixture changes, regenerate `spec/conformance/v1/MANIFEST.sha256` (`TestConformanceManifest` prints the expected content) and update the matching `spec/v1/` clause in the same PR. Herdr persisted bytes (team state, ledger, identity fields, lock key D0, rule snapshots) are frozen by `spec/v1/profiles/herdr.md`.
- Route every user-facing Chinese string literal in non-test `.go` files through `L(...)` with matching `en` and `ja` entries in `cmd/nakama/i18n_catalog.go` (`TestCatalogComplete`).
- Keep `prompts/{zh,en,ja}/*.md` semantically mirrored with identical `<!-- ... -->` markers (`TestPromptsPerLanguage`), and update `docs/reference{,.zh-CN,.ja}.md` together.

## Local Herdr Acceptance

- Follow `tests/live-recovery/README.md`: for non-draft feature/fix PRs, run both `gain` and `tight` across all 5 engines (`Claude Code`, `Codex`, `Pi`, `agy`, `Qoder`) built from the exact PR HEAD SHA.
- Audit every run before marking PASS:
  - Chronological 4-message `SENT` chain in the ledger (`op/O1-000 → op/W1-000 → op/O1-001 → op/W1-001`).
  - Workspace diff (`gain`: only `twice.py` modified and `python3 check.py` passes; `tight`: `twice.py` and `check.py` unchanged).
  - Codex independent rollout top-level `compacted` counts (`gain ≥ 1`, `tight ≥ 2`).
- Record the exact tested commit in `Herdr acceptance SHA: <full HEAD SHA>`. If a tiny non-behavioral follow-up commit lands afterward, leave `Herdr acceptance SHA` pointing to the actually tested commit and state the exact post-acceptance diff in the PR body.
