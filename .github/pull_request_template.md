## What and why

<!-- What changes, why, and the issue it fixes. -->

## Tests

<!-- What you ran (`gofmt -l .`, `go vet ./...`, `go test ./...`, a real Herdr run) and on which machine. -->

## Local Herdr acceptance

Run both [local recovery cases](https://github.com/forsakesoul/herdr-nakama/tree/main/tests/live-recovery) for each Worker before requesting review. Keep the PR in draft while a case is pending. Record the tested full HEAD SHA, macOS and CLI versions, UTC time and redacted request IDs. Include the Codex threshold, compaction counts, before/after input tokens and time to BLOCKED.

Herdr acceptance SHA: <full tested commit>

<!-- Fill each cell as PASS followed by the actual request chain or an evidence reference. -->

| Worker / actual model | gain DONE / open=0 | tight BLOCKED / open=1 |
| --- | --- | --- |
| Claude Code / <model> | | |
| Codex / <model> | | |
| Pi / <model> | | |
| agy / <model> | | |
| Qoder / <model> | | |

## Languages and docs

- [ ] `herdr-plugin.toml` `version` bumped before running local Herdr acceptance (for feature/fix PRs), or no release needed.
- [ ] `prompts/zh` changes are mirrored in meaning in `prompts/en` and `prompts/ja`, or prompts are unchanged.
- [ ] README (EN / 中文 / 日本語) updated, and `docs/index.html` regenerated with `python3 tools/build_pages.py`, or not needed.
