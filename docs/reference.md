# Nakama reference

English | [简体中文](reference.zh-CN.md) | [日本語](reference.ja.md)

This page holds the complete rules for configuration, commands, state and recovery, for readers who are troubleshooting or need the implementation constraints. To get started, read the [README](../README.md).

## The engine picker and `up`

Press `prefix+u` in the target pane to open the engine picker (overlay): choose the Owner engine, then the Worker engine, then the number of Workers (1–4), then the Advisor engine and, only when the Advisor is not `none`, the number of Advisors (1–4) (Enter takes the default; you may type an `engine_map` shorthand or a full `<launcher>/<model>[:effort]`; Advisor accepts `none`). After you confirm the summary, a team is created anchored at the pane that was focused when you pressed the key. `Ctrl-C` cancels (nothing is created before confirmation). When the pane is a team's anchor or one of its role panes, the picker shows that team's management menu instead (add, remove or replace Workers / Advisors, clean task directories — see "Changing roles mid-task"). The engine of an instance on the team stays frozen; changing the model means replacing the instance. The creation flow only creates: if any team (including a half-built one) appears on that pane while you are confirming, it refuses — no recovery, no takeover. A signal received during creation lets the in-flight operation persist, then exits non-zero instead of staying on the result page. Once the agents are up, press `prefix+i` to initialize; inspect results with `herdr plugin action invoke status --plugin forsakesoul.nakama` or `herdr plugin log list --plugin forsakesoul.nakama`.

> The `up` action keeps its original behavior (create a team from `default_profile`, or pass `--owner/--worker/--advisor` on the CLI) and is also used to resume half-built teams. `herdr plugin action invoke up/init/pick` from a shell does not carry the caller's pane and uses the pane currently focused in the UI as the anchor, so trigger `pick` / `up` / `init` via key bindings (or while the target pane has focus).

## Requirements

- macOS
- Go toolchain (to build the binary; go.mod declares 1.24), `git`
- No Ruby / YAML / jq (shared protocol and role prompts are `prompts/<lang>/*.md`)

## Layout

```
herdr-plugin.toml       manifest (actions: up / init / status / rebind / version / update / pick; pane: picker)
cmd/nakama/      implementation (package main: config / engine / state / lock / identity / prompts / team …)
bin/nakama       build output (not committed, see below)
prompts/{en,zh,ja}/      protocol.md + owner.md / worker.md / advisor.md per language
config.example.json     example config (no personal provider / credentials)
cmd/nakama/*_test.go  go test (the test binary acts as a fake herdr and records argv as JSON lines)
tests/fixtures/         real Herdr 0.9.3 output (sanitized)
```

## Build, install / link

The manifest's `[[build]]` only runs on `herdr plugin install`; `herdr plugin link` only registers and does **not build** (Herdr 0.9.3 `plugin.rs`). Run the same build command manually before linking locally:

```sh
go build -trimpath -o bin/nakama ./cmd/nakama
herdr plugin link /path/to/nakama
herdr plugin action list --plugin forsakesoul.nakama
```

`up` / `init` require a pane context (`contexts = ["pane"]`); `status` is global and read-only.

Maintainers: to release, change `version` in `herdr-plugin.toml` in a PR. After the PR is merged to `main`, `.github/workflows/release.yml` creates the `v<version>` release and uploads the packages automatically; no manual tag is needed.

## Configuration

Config directory: `$HERDR_PLUGIN_CONFIG_DIR` (injected by Herdr), otherwise `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`.
Copy [config.example.json](../config.example.json) to `config.local.json` in that directory. Set role defaults, model aliases, provider and local paths there. If `config.local.json` is missing, Nakama reads the existing `config.json`.

- **Language**: CLI output and agent prompts follow `NAKAMA_LANG=en|zh|ja`, otherwise `LC_ALL` / `LC_MESSAGES` / `LANG` (`zh*`, `ja*`), otherwise English. The variable is read by the plugin process, so set it in the environment Herdr is started from. New teams keep the template language chosen by `up`. Legacy teams without a snapshot still require the original language.
- Precedence: CLI > `default_profile` > built-in neutral defaults (missing config is an error; no personal provider is built in).
- **`compact_pct`**: `default_profile.compact_pct` sets the consolidation threshold per role (a percentage of the effective window, an integer from 1 to 90), e.g. `{"owner": 35, "advisor": 30, "worker": 40, "worker_codex": 60}`; roles left out use the defaults, which are those four numbers. `worker_codex` applies only to Workers on the Codex engine; other Workers use `worker`. Codex keeps about 15% of the window after a compaction (Claude about 2%), so at 40% a Codex Worker compacted every 5–8 minutes (measured in #44). The Owner default was 20%; #44 found Claude Owners rarely consolidated at 20% and were mostly compacted by the 50% backstop, so it is now 35%. When upgrading: a config that sets only `fallback`, at 35 or less, must also set `"owner": 20` (or raise `fallback` above 35), or `up` fails. `status` reads the config every time, so a change takes effect on `OVER` at once without recreating the team; the Worker's native threshold is injected at start, so a change applies to Workers started afterwards. `fallback` (default 50) is the native auto-compaction backstop injected when the Owner and Advisors start: normally they consolidate through long-task at a safe stop point using the thresholds above, and if they miss it (for example during a long direct conversation with the user, without looking at the reading) the engine compacts on its own at this percentage. It must be greater than `owner` and `advisor`, and also applies only to roles started afterwards. An invalid value (not an object, an unknown key, outside 1–90, not an integer, `fallback` not greater than `owner`/`advisor`) makes `up` fail; `status` falls back to the defaults. `default_profile.compact_pct_by_engine` overrides these per engine: an object whose keys are non-empty prefixes of the role's full engine string (e.g. `cc/haiku`, `codex/gpt-6-luna`, `agy/gemini-4-`) and whose values are objects with the keys `owner`, `worker`, `advisor`, `fallback` (integers 1–90), e.g. `{"codex/": {"worker": 45}, "cc/haiku": {"owner": 20, "fallback": 70}}`. The entry with the longest matching prefix wins; a role key in it beats `compact_pct`, which beats the defaults. For a Codex Worker the entry uses `worker` (`worker_codex` is not allowed there), and if the entry has no `worker` the `compact_pct.worker_codex` value still applies. The Owner and Advisor start-time `fallback` is resolved from their own engine's entry. Each entry's effective `fallback` must still be greater than its effective `owner` and `advisor`. An invalid entry makes `up` fail and `status` fall back to ignoring the setting. `default_profile.model_windows` registers model windows: an object from model-name prefix (compared with the model in the record or the configured model, like the built-in table) to a positive integer token count. It beats the built-in table (longest prefix wins) but not a `[1M]` engine suffix or the window the session reports; Codex's injected `model_auto_compact_token_limit` follows it. An invalid value makes `up` fail and `status` ignore the setting. JSON has no comments; to record why a value was chosen, add a key the plugin does not read, such as `"_compact_pct_note": "…"`.
- **`auto_init`**: with `default_profile.auto_init: true`, `up` (for a newly created team) and `add` / `swap` run `init` right after the launch succeeds, releasing their locks first. It is off by default: the two-step flow exists so that you can check each pane's model and permissions before any prompt is sent. A half-built team resumed with `up` is not initialized automatically.
- Engine syntax: `<launcher>/<model>[:effort]`, or an `engine_map` shorthand.
- `cc` without a configured alias uses your local Claude Code defaults. `cc/<model>` selects a model and leaves effort to Claude unless you specify it. Codex and Pi use `medium` when effort is omitted.
- **provider**: the provider for `pi` roles comes from `default_profile.pi_provider` (private, never commit); if missing, `up` refuses before any split.
- **`ccenv` launcher**: sources an env file in the pane (e.g. setting `ANTHROPIC_BASE_URL` to point at your own gateway), then starts `cc --model <model>`; `model` is required and effort is not accepted. `default_profile.cc_env_file` must point to a regular readable file on this machine; it is checked before `up` (`-f` and `-r`, content is never read or printed), and directories are rejected. If sourcing fails (including a non-zero `return`), the non-zero status is kept and `cc` is not started. The path appears in the **command text of the corresponding panes** (a path is not a secret); the env file's **content** is never put into commands / state / prompts / logs.
- **Named `ccenv` environments**: `ccenv.<name>/<model>` loads a private env file from `default_profile.cc_env_files.<name>`. A missing entry fails before any pane is created.
- **`agy` launcher**: `agy/<model>` starts the Google Antigravity CLI. `model` is required. nakama does not pass `--effort`; choose the level through the model id (list them with `agy models`), and the forms `agy/<model>:<effort>` and `agy/<model>[1M]` are rejected. Like cc and pi it starts in the pane with `pane run` and is renamed and bound at init (so a Worker can carry environment variables), with `--dangerously-skip-permissions`; the status bar showing `auto` is normal. A first start in a new directory shows a trust dialog: Herdr reports `blocked`, and startup evidence waits within the wait budget for you to confirm it in the pane.
- A relative `context_file` resolves against its Git worktree root, or the team directory outside Git.
- Teams in unregistered projects retain the original protocol and source-file digest checks at initialization and on rule rereads.

### Project context and related repositories

In the entry repository, pass `.` for a single repository or include the paths of its peers. In a regular shell, first select the same configuration directory as Herdr. If `nakama` is outside your PATH, use the executable path printed in the first-use hint.

```sh
export HERDR_PLUGIN_CONFIG_DIR="$(herdr plugin config-dir forsakesoul.nakama)"
nakama project init . ../portal
```

The command prints the absolute path of each editable `projects/<id>/context.md` and the shared `projects/relations.json`. The ID uses the local Git common directory. Linked worktrees share a context and independent clones register separately. Registering again preserves edits and existing links and updates the supplied worktree paths. Any existing `projects.<repo>.context_file` is also included.

In an unregistered Git repository, the picker and `up` show the setup command. You can exit to register first or continue creating the team. By default only the entry repository is included. For cross-repository work, confirm the listed peers in the picker or use `nakama up --related` to include directly linked repositories. The entry repository uses the current worktree and each peer uses its registered worktree.

In a role pane, run `nakama rules --team <id>` to see worktrees, sources and contents. For registered projects, team creation writes the selected contexts to a team-specific file (0600) under `project-contexts/` in the state directory. It is retained with the team record. Editing or deleting global context files or registering peers again affects future teams. Separate references to worktree `AGENTS.md` files still follow repository rules.

For repositories already listed in `projects`, register the pair once with `nakama project init . ../portal`. Their existing `context_file` entries are included. Use `nakama project unlink . ../portal` to remove that link. If the peer was deleted, use the worktree path printed at registration. Unlinking removes both directions of this one link and preserves edited context files and other links.

`--related` selects the scope at team creation. Existing teams keep their snapshot. If the index is damaged, single-repository mode reports the problem and still loads the entry repository’s local context. Cross-repository mode rejects affected links. If the entire `relations.json` is unreadable as JSON, move the damaged file aside and restore a backup or register the desired links again. A link grants no write, commit, push or deployment permissions.

### Everyday Claude teams

Based on the [Claude model selection guide](https://claude.dev/blog/which-claude-model-should-you-build-with/) (2026-11-09), keep Owners and Advisors on Opus / medium for design decisions and review. This project's preference is Haiku / medium for routine Workers. The guide recommends Sonnet for scoped coding; starting on Haiku here still requires full verification, with Sonnet / Opus assessed before creating a team for complex work.

Merge `default_profile.engine_map.claude` from `config.example.json` into the Herdr plugin config described above. In the target pane press `prefix+u`, enter `claude` for Owner / Worker / Advisor and confirm the summary to create the team. Check the launches, then press `prefix+i` to initialize. Use the plugin picker to keep the config and state directories consistent.

This optional preset is selected by entering `claude` for a role. Check the actual model and effort after launch. Enter `none` for Advisor without independent review. For a known harder task, enter `cc/sonnet:medium` or `cc/opus:medium` for Worker. Verify gateway and Pi model availability with the provider.

Follow the [shared protocol's Claude rules](../prompts/en/protocol.md) for failure verification, model escalation and adjustment authorization. Instances on a team keep their frozen engines; when adjustment is needed, hand off at a safe stop and replace that role instance (see "Changing roles mid-task"), or create a team in a new pane under that protocol.

### Upgrades and rule recovery

New teams freeze `protocol.md`, `owner.md`, `worker.md` and `advisor.md` in `rule-snapshots/<team-id>.json` in the state directory. Initialization, `rules`, `rules --section` and membership changes use that verified snapshot. Later teams pick up the upgraded templates.

For a legacy team, use the original language directory from a trusted checkout or backup. Use the same plugin state directory as the team (the error prints the command prefix). Nakama checks the full recorded protocol SHA-256 before binding the four files to the specified team. Legacy records lack role hashes, so the source of all four files matters. If the team already has a snapshot, the whole bundle must match. The command can be rerun. Each affected member can then repeat its original `rules` command.

```sh
nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/en
```

## Usage

```sh
nakama project init [REPO ...]
nakama project unlink REPO PEER
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--pane P] [--cwd C]
nakama init --team <id>
nakama status [--team <id>]
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <member-key|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <member-key>]...
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <member key> --title <title> --file <body file> [--status DONE|BLOCKED|CONTEXT_READY] [--responds-to <req>] [--reply sync|async] [--set key=value]... [--no-deliver] [--from <member key>]
nakama send --team <id> --resend <req> [--to <member key>] [--from <member key>]
nakama rules --team <id> [--from <member key>] [--section <key>[,<key>]]
nakama restore-rules --team <id> --from <old-prompts-language-dir>
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

- **`version` / `update`**: `version` prints the `version` of the `herdr-plugin.toml` in the plugin root and makes no network request; `--check` also resolves the latest release. `update` asks Herdr how the plugin was installed: a GitHub install runs `herdr plugin update`; a source checkout (a `.git` in the plugin root) is refused with the commands to run; a linked release package is downloaded for this machine's architecture, verified against the release's `SHA256SUMS` (integrity, not a signature), unpacked next to the plugin root and swapped in entry by entry — files that are not part of the package stay. It needs `--yes` when not interactive, reports when the shared protocol changed, and only upgrades, never downgrades. Both are also plugin actions (`version`, `update`).
- New team names: `<project short name ≤8>_<12hex>`, or `task_` when no project matches. The suffix mixes a nanosecond timestamp with 6 bytes of cryptographic randomness and takes the first 6 bytes of its SHA-256, keeping a fixed format that external tools can recognize. Role names are `<prefix>_design/_execute/_advisor`, full name ≤32; existing teams keep their names.
- The anchor pane/cwd come from the injected context (`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`) and are verified read-only with `herdr pane get/current`; **the plugin root `$PWD` is never used as the project directory** — if it cannot be determined, it refuses.
- Every Herdr call goes through `HERDR_BIN_PATH` (default `herdr`) with argv passed per argument — no eval, no shell concatenation.
- `split` always passes `--pane/--cwd/--no-focus` explicitly.
- If a role stops at an authorization/trust dialog after launch, `up` waits for you to approve it in that pane; each role's capture has a single wait limit `NAKAMA_START_WAIT_SECONDS` (default 600 s), and no input is sent while waiting.
- The `init` anchor may be any role pane of a team: when a role pane is focused, the team is found by pane, and the caller is first verified to still be that team's role instance (read-only, refused before any prompt/rename). If multiple teams match, it errors and requires `--team`. `up` still decides existing teams by the anchor pane only; `pick` opens the team's management menu from the anchor or any role pane. An existing member pane cannot serve as the anchor for a new team.

## Changing roles mid-task

After a team is initialized you can add, remove or replace Workers / Advisors, including a stuck one. The Owner cannot be replaced. A team holds one Owner, 1–4 Workers and 0–4 Advisors (default: 1 Worker, plus 1 Advisor when the Advisor engine is not `none`, otherwise no Advisor); these limits apply to members at the same time, not to instance numbers. When a kind has more than one member, `swap` and `drop` require `--instance N`. New panes are always split inside the anchor's own tab; if that cannot be verified the operation stops, and no tab or window is created.

- **Entry point**: press `prefix+u` in the anchor or any role pane; for an existing team it shows a management menu (`a` add an Advisor, `n` add a Worker, `x` remove an Advisor, `r` remove a Worker (never the last one), `v` replace an Advisor, `w` replace a Worker, `c` clean task directories; when a kind has several members you type a member key such as `W2`, while the CLI `--instance` takes the number, e.g. `2`). Pick the engine and confirm. The CLI equivalents are `nakama add / drop / swap --team <id>`.
- **Rebind and disband**: the same menu shows `b` (rebind) only when the anchor or a member looks like a rebind candidate (after a restart, or after a session change at runtime) or a rebind plan is unfinished, and always shows `d` (disband). See "Restoring teams after a computer or Herdr restart" and "Disbanding a team".
- **Two steps**: `add` / `swap` only create the pane and launch the new instance. After checking its model and permissions, press `prefix+i`: `init` initializes the new role, then delivers one `[TEAM_UPDATE]` (the latest mapping plus that role's new division of work) to each other role on the team. `drop` has no new instance and delivers right away.
- **Only idle roles are notified**: `[TEAM_UPDATE]` goes only to roles whose identity verifies and that are idle/done. A busy or dialog-blocked role keeps a pending flag (`status` shows `team_update=pending`); press `prefix+i` again once it is idle.
- **Old instances**: a replaced or removed instance is recorded under `retired` in the state. Its pane is not closed or renamed and receives no further input from the plugin. Before replacing a Worker, make sure the old one has stopped writing, then deal with that pane yourself.
- **Instance numbers are never reused**: new instances are `W2`, `A2`…, named `<prefix>_execute2`, `<prefix>_advisor2`…; the first instance keeps the original name.
- **Preconditions**: the team is `initialized`, has no unconfirmed side effect and no unfinished rebind, and the hashes of `protocol.md` and the context file are unchanged.
- **Recovery**: if a change fails midway the team stays at `phase=changing` and `init` refuses; check, then rerun the same command or `up` to finish it.

## Task directory and cleanup

A newly created team has a task directory `<project dir>/.nakama/<team id>/`; its path is recorded in the state and written into every role's init prompt. `.nakama/.gitignore` contains `*`, so the whole directory stays out of `git status` and diffs.

- **Purpose**: every message between members is one file here. `nakama send` creates the `<task_id>/` subdirectory on first use and writes each message as `<member key>-<sequence>.md` (for example `O1-000.md`, `W1-003.md`) — the message header and correlation fields first, then the full body — plus a `ledger.jsonl` that records every delivery attempt; delivery rows written by this version carry `wait_ms` (milliseconds waited for the recipient before delivery, excluding the prompt itself); rows written before the upgrade have no such field. Message files are never modified afterwards. A role that joins or is replaced mid-task reads the latest handoff from here. See "Messages between members" and the [shared protocol](../prompts/en/protocol.md).
- **No automatic cleanup**: finishing a task is not authorization to delete. The Owner reports the directory path once at delivery, and runs the cleanup command given in its prompt only after you explicitly say it may be deleted.
- **Cleaning it yourself**: `c` in the management menu, or `nakama clean`. Without a selection it lists every task directory (file count, size, last modified) and, in a terminal, lets you pick by number and confirm; `--team <id> --task <task_id>` or `--all` select directly, and a non-interactive run needs `--yes`.
- **Safeguards**: only direct subdirectories of the task directory recorded in the state are deleted, and symlinks are not followed; while that team's Worker or Advisor (including replaced instances) is working/blocked, or its state cannot be confirmed, it refuses by default, and deletes only with `--force`. Whether requests are settled is judged by the Owner under the protocol; the plugin cannot know.
- **Older teams**: teams created before this version have no task directory and keep inlining message bodies.

## Messages between members

Roles deliver every business message with `nakama send` instead of a hand-written `herdr agent prompt`; the exact command line, with the state directory and team id filled in, is part of each role's init prompt.

- **What one send does**: it allocates the request number `<task_id>/<member key>-<sequence>` from the files already in the task directory, writes the message file, verifies the recipient's frozen identity, and delivers a prompt that holds only the header, the correlation fields and `file=<path>`. `--reply sync` waits up to 120 seconds and then prints the recipient's latest output.
- **Size limits**: a body over 16KB prints a hint to pass paths instead; a body over 64KB is refused, and so is a message header (title plus all `--set` fields) over 2KB. Both are checked before a request number is allocated, so no message file or ledger line is left behind. The `--reply sync` read-back keeps only the last 16KB and prints the command that reads it in full.
- **When the recipient is not available**: only an idle/done recipient receives input. A working recipient is waited on once for at most 60 seconds; if it is still working, blocked or unknown, or its identity drifted, nothing is sent, the command prints `delivery=NOT_SENT` and exits non-zero. The message and its number stay on disk, and `--resend <req>` delivers the same message later; or run `--resend <req> --wait-idle <duration>` (1s–60m) in the background: it waits outside any lock for the recipient to become idle (polling the compaction lock while the recipient is in a long-task compaction window), re-delivers only a message whose last result is still `NOT_SENT`, exits once it finds the message delivered, and stops on an unknown result. Background re-delivery trusts only the recipient and sender identities frozen in the ledger at the first send, and before submitting it checks that neither the request nor its linked execution request was cancelled, replaced or invalidated; engines whose idle state is unreliable (Pi, Qoder, agy) refuse it. The first send, explicit re-deliveries and background re-deliveries of the same request number are serialized by a request attempt lock (kept in the plugin state directory), so a background re-delivery started while the first send is still waiting never delivers twice.
- **Delivery gate**: before any input is submitted to a role (business messages, initialization, `[TEAM_UPDATE]`), the sender takes the input lock of that role's identity, `${XDG_STATE_HOME:-~/.local/state}/long-task/compactions/input/<digest>.lock` (flock), and re-checks identity, status and long-task's compaction lock inside it; long-task creates its compaction lock under the same lock, so "start compacting" and "submit input" never interleave. A recipient in a compaction window gives `NOT_SENT` with reason `compacting`; an unreadable compaction state gives `compaction_state_unreadable`; a lock held too long gives `input_busy`. When the recipient's context reading is at 90% or more and no native auto-compaction is in effect, new requests are not delivered (`context_full`); reports and control messages such as resumes and cancellations are delivered as usual. A draft, a scrolled viewport or an unrecognized editor gives `input_draft_or_unknown`. Finish editing and return to the bottom before retrying. Herdr 0.9.5 reads the screen and submits in separate calls, so typing during submission can still race.
- **Delivery states**: `SENT`; `NOT_SENT`; `UNKNOWN` (the prompt command failed in a way that cannot prove whether the input arrived — check with `herdr agent read` before resending); and `SYNC` (`--no-deliver`: a synchronous answer that is recorded but not prompted back). A delivery is recorded as `UNKNOWN` before the prompt is sent, so a killed process never leaves a possibly delivered message marked as unsent.
- **General forwarding**: `--resend <req> --to <member>` run by a member other than the author forwards the message unchanged and adds `relayed_by` to the header. Workers do not use this as a Worker → Advisor → Owner relay strategy.
- **Sender**: the member whose pane is `HERDR_PANE_ID`. `--from` is only needed where that variable is missing, and must agree with it otherwise.
- **`status`**: for each task that has a ledger it prints the message count and the open items — requests with no `DONE` answer yet (`WAITING`, `BLOCKED`, `PAUSED`) and messages whose last delivery is `NOT_SENT` or `UNKNOWN`. The view is derived from the ledger; whether a request is settled is still decided by the roles under the protocol. Each undelivered message is followed by a hint naming the member who can resend it and the `--resend` command. Both `NOT_SENT` and `UNKNOWN` hints first ask you to confirm the original `send` has ended and rerun `status`; if it is still `UNKNOWN`, check with `herdr agent read` before resending. If the recipient is not initialized, the hint asks for `init` and then a rerun of `status`; if its identity needs checking (stale or missing), the Owner handles it. If the resending member or the recipient is no longer on the roster, no command is given. The hints only suggest and never resend.
- **No lock**: `send` only reads team state and does not take the team lock. Request numbers are allocated with an exclusive hard link, so an interrupted `send` cannot leave a stale lock that blocks the team.
- **Without a task directory** (the `.nakama` path is a symlink): `send` refuses, and roles fall back to inlining bodies as the protocol describes.

## Disbanding a team

`nakama down --team <id>` (or `d` in the management menu) moves the team's state file to `$HERDR_PLUGIN_STATE_DIR/archive/<id>.json`. The anchor pane can then host a new team, and `init` / `send` / `rebind` / `status` no longer see the old one.

- No pane is closed or renamed and no input is sent to any member; the command lists the member panes for you to deal with.
- An empty task directory is removed; one that holds messages is kept and its path is printed.
- It asks for confirmation, and a non-interactive run needs `--yes`. `--team` is required and is never inferred from the pane.
- It also works when the state file no longer passes validation — the case that would otherwise keep the anchor occupied.

## Settling an unconfirmed delivery

When `init` or a `[TEAM_UPDATE]` ends with an unknown result (for example `agent_prompt_stalled`), the team stops and nothing is resent. Look at the pane, then tell the plugin what you saw: `nakama resolve --team <id> --delivered` records the role as initialized (after verifying its identity again) or the update as delivered; `--not-delivered` clears the mark so that the next `init` sends it again. `status` prints this hint whenever it applies.

- It covers the `prompt`, `team_update` and `rename` steps only. An unknown `split` or launch involves pane and process ownership and is not guessed at: disband with `down` and create a new team.
- `--not-delivered` is refused when a role recorded with an empty session now reports one: Codex and agy create their session on the first input, so that is evidence the prompt arrived.
- A failed identity capture after launch needs no `resolve`: capture is read-only, so the next `up` / `init` simply tries it again, and `up` then launches the members that were not started yet.

## State and safety

- State: `$HERDR_PLUGIN_STATE_DIR/teams/<safe-id>.json` (default: `${XDG_STATE_HOME:-$HOME/.local/state}/herdr/plugins/forsakesoul.nakama` if that directory exists, otherwise `${XDG_STATE_HOME:-$HOME/.local/state}/nakama`); directory 0700, files 0600, atomic replace via a temp file in the same directory + `os.Rename`; JSON is only parsed, never executed; missing required fields / null are always invalid — Go zero values never pass as valid.
- Locks: `mkdir` locks (not flock: auto-release on process exit would break "stale locks are never taken over"). Lock order is fixed anchor → team; a new team holds the team lock before publishing discoverable state until the transaction ends, and every write to an existing team uses the same team lock. **Stale locks are never taken over automatically** — it errors and asks for manual inspection. State and pending are re-read inside the lock before deciding; only the exact paths acquired by this process are released.
- Instance identity: after each role launches / is verified, `terminal|pane|kind|session` is persisted; before `init` / re-entry / `rename` / `prompt` it is re-checked with `agent get`, and a missing or drifted pane/identity field → refuse. Identity comparison has a single implementation comparing terminal/pane/kind/session in full (empty ↔ non-empty session also counts as drift). For manual launchers (`cc`/`ccenv`/`pi`), before `rename` the pane's current instance must match the launch observation — later occupants are never renamed; after `rename` the full fingerprint is checked again against the same baseline (launch observation or frozen identity), and only then is it frozen and prompting allowed (`rename` cannot be undone; on drift the one `rename` already done remains).
- Side-effect ordering: `pending` is written before every `split`/`pane run`/`rename`/`prompt` and updated afterwards; a successful `split` persists the pane immediately. Re-entry verifies first; `UNKNOWN` stops without resending. Only "`agent_pane_busy` before launch" has bounded retries.
- Initialization that hit `timeout`/`agent_prompt_stalled` is marked "delivered, unconfirmed", and `status` points you to a manual `get/read`.
- During launch capture, every observation (including the first) that is `blocked` (authorization/trust dialog) or `unknown` is re-observed within the same wait budget until it leaves those states, then frozen; `start` returning `agent_not_ready` (name reserved) enters the same wait. The budget is `NAKAMA_START_WAIT_SECONDS` per capture (default 600 s) and is not reset by switching between `unknown`/`blocked`; a timeout is treated as a launch failure and reported as an authorization-wait timeout. While waiting it only observes and never sends input; each role is notified once. cc/ccenv/pi waiting time does not count toward the `NAKAMA_START_POLL_TRIES` session polling window.
- When `init`'s `prompt` returns `agent_blocked`, the input was not sent: pending is cleared and it exits non-zero; handle the dialog and press `prefix+i` (or run `init`) again. This is not UNKNOWN.
- For manual launchers (cc/ccenv/pi) the session is reported by a SessionStart hook only after the process is recognized: the launch observation waits for the session within the same bounded polling (`NAKAMA_START_POLL_TRIES`) before persisting, so the first freeze does not treat empty → non-empty as drift; if it is never reported it is recorded as empty.
- Roles frozen with an empty session (codex and agy report their session only after the first prompt): on `init` re-entry, an observed non-empty session may be filled into the identity one-way (terminal/pane/kind must be identical); any later change is drift. This exception applies only to re-entering roles that are inited and not stale; stale roles are never cleared automatically and need manual handling (`up` a new team). Known limit: replacement by a new instance in the same terminal with the same kind before the fill-in cannot be distinguished.
- After SIGHUP/SIGINT/SIGTERM, the one Herdr operation that already passed the dispatch checkpoint completes and is persisted, and no new side effect starts; the command exits non-zero and locks are released on the normal exit path. SIGKILL cannot be handled; stale locks fail closed per "never taken over" and must be removed after manual inspection.
- `up` re-entry checks the protocol/context hash only on the `starting` path (which performs new writes); the launched/initialized paths add no Herdr writes and `init` checks the hash.
- Never closes or renames the user's existing panes; never takes over running old teams.

## Restoring teams after a computer or Herdr restart

**What happens.** After Herdr (or the computer) restarts, each role pane's `pane_id` and kind usually stay the same, but every `terminal_id` changes (including the anchor's).
Task names may be cleared, or auto-renamed by an external tool (Bridge) to `<project slug>-<terminal digest>`. The claude conversation is usually still the same one; codex and agy sessions only appear after their first prompt.
`status` still shows the roles, but the terminal and name checks of `init` / `prompt` refuse, so the team is unusable for the runtime.

**What to do.**
1. Run a read-only preflight first (zero writes): `nakama rebind --team <id> --preflight`. It prints, per role and anchor, `terminal old → new` and the differences in session and task name.
2. Add the confirmation arguments from the output and run: `nakama rebind --team <id> [--confirm-session <member-key|anchor>=<session>]...`; add `--confirm-anchor <new terminal>` only when the preflight lists it (a shell anchor without an identity). The member key is O1, W1, W2, A1… (for example `--confirm-session W2=<session>` confirms the session of the second Worker).
   - `--confirm-session` covers only two cases: a recorded session that is empty (e.g. codex or agy frozen before its first prompt, including after a restart that also changed the terminal and name), or a session change while the role's terminal is unchanged and its task name is still the role name (verify the candidate against the foreground session ID in the engine). For an anchor with an identity, replacing a recorded non-empty session additionally requires the original terminal to be unchanged. The value must equal the non-empty session observed now.
   - Codex native compaction preserves the session ID. For a session change on the same terminal, preflight looks up the candidate and frozen native transcripts and checks the frozen file for growth over one polling interval. If no growth is observed, compare the displayed modification time with the first known drift. For Codex and Claude, if the frozen transcript is available but a unique candidate transcript cannot be verified, both confirmation and retrying an interrupted plan are refused even during a quiet sample. Check the foreground ID using the transcript directory of the relevant engine. Once you verify that the foreground session uses the frozen ID, follow the preflight instructions in the same Herdr instance, check `agent_session.value` with `herdr pane get <pane>`, and rerun preflight. Herdr 0.9.5 supports `--session-start-source resume`. The correction also supplies a fresh nanosecond sequence number to follow the integration hook’s reports. Omitting the source or sequence may return success without updating the record.
   - `--confirm-anchor` is only for shell anchors without an identity; the value must equal the new terminal observed now.
   - A recorded non-empty session replaced by a different non-empty value is refused, even with a confirmation value, when the terminal or task name also changed (evidence is insufficient): rebuild that member with `swap` / `up`. Filling in an empty recorded session is not affected.
   - `--retire <member-key>` (repeatable) is for a Worker or Advisor that cannot be recovered (pane closed, or session replaced): the same rebind moves it to `retired` (as `drop` does; the pane is kept, not closed), does not observe it, and rebinds the other members as usual. The Owner cannot be retired, and at least one Worker must remain. On commit `team_rev` goes up by one and current members get a pending `[TEAM_UPDATE]`; run `init` to deliver it. After a restart the anchor terminal has changed, so `drop` refuses on the anchor check; that is why retiring is part of `rebind`.
3. If no rebind is needed (identity and names already match), it prints `no rebind needed` and writes no state; repeated runs are a full no-op, without incrementing `team_rev` or adding audit entries.

**From the management menu.** `b` appears when the team looks like a rebind candidate (after a restart, or after a member's session changed at runtime). It prints the same preflight, lists the values that need explicit confirmation, and after you confirm runs `rebind` with exactly those values; `rebind` observes again and refuses if they no longer match.

**Refusal conditions (always zero renames, zero state writes).** The team is neither `initialized` nor `launched` (for example `changing`), has a pending operation, or any role is stale or uninitialized; a pane is unreadable;
a pane's workspace/tab/cwd differs from the record; kind changed; the observed session is empty, or a recorded non-empty session is replaced by a different non-empty value while the terminal or task name also changed; the task name is neither empty nor the exact Bridge auto-name (possibly taken by someone else);
the target task name is taken by another pane; a confirmation value differs from the observation or targets a field that needs no confirmation. On refusal only the candidate differences are printed; they are never written as a new identity. When the failing role is a Worker or Advisor, it also suggests adding `--retire <member-key>` (a suggestion only; nothing is retired automatically). `init` also refuses while an unfinished rebind plan exists: re-run `rebind` to reconcile it, or abandon it with `rebind --discard-pending`.

**Semantics: acceptance, not proof.** Same pane + same kind + non-empty session only means the user explicitly accepts "the same conversation resumed in a new terminal"; it does not prove the same process or credentials.
The CLI cannot prove the Herdr server namespace; anchor evidence is the continuity of workspace/tab/cwd from `pane get` plus the pane id.

**Execution and interruption.** After preflight passes, the complete plan (old/new identities, rename steps) is persisted as `rebind_pending`, then per role: re-read before renaming → `agent rename` → verify both by pane and by task name,
persisting each step's result. Only after all verifications pass are the current identities and anchor terminal (and `pane_terminal`) committed at once, `team_rev` incremented, pending cleared and an audit record appended. The audit (`rebinds`) records the operation id, time, result (`committed` or `discarded`), confirmation method, each step's full old/new identity (including the session before and after confirmation), and the anchor's old/new terminal; when the anchor has an identity, its full old/new identity is also recorded. No output excerpts are recorded.
`launch_identity` is kept as launch history and no longer used for current checks. On failure, signal or unknown result midway, pending and completed steps are kept and it exits non-zero — **no blind rollback**.
Before execution and before commit the whole team is re-verified: stable-team conditions, each planned role's pane context (workspace/tab/cwd) and full identity, and the anchor's context and identity (also when the anchor is unchanged). Completed steps are re-verified too; they just don't rename again. Before any execution or resumption starts, the current observation must equal the planned new identity; if it is still the old identity it stops (preflight again or wait) with zero new renames, and partially renamed results never count as success. Any drift stops before any new rename, keeping the plan and the current identity. If the persisted plan is inconsistent with the team record across fields (missing or duplicated steps, nonexistent roles, different old identities, unconfirmed session changes, etc.), it is treated as corrupt: execution and commit are refused and no defaults are filled in.

**Manual checks after partial failure.**
1. Use `herdr agent get <pane>` and `herdr agent get <name>` to check each role's pane, terminal, kind, session and task name.
2. If reconciliation can continue, re-run `rebind --team <id>` with the original confirmation arguments (they may only echo values already confirmed in the plan; different values are refused).
3. If identities no longer match the plan (e.g. another restart happened), abandon it with `rebind --team <id> --discard-pending`; identity records are unchanged and completed renames stay in Herdr. Then run `--preflight` again before executing.
   Discarding is safe because the plan changes no current identity before commit; the next preflight re-evaluates from current observations.

**Racing with Bridge.** Herdr's rename has no compare-and-swap semantics, so Bridge auto-naming between read and rename cannot be ruled out mathematically.
On detected drift it stops and keeps the plan; the plugin does not chase or modify Bridge. Success does not mean the name never changes; later `init` / `prompt` still apply strict checks.

**State compatibility.** New teams for registered projects reference their snapshot through the schema 5 `context.file`, so a CLI supporting schema 5 can still read the shared state directory. Registering projects and creating other teams do not migrate existing teams. Schemas 1–4 retain their original upgrade to 5 on save. Schema 6 teams created by the preview keep their format and original source-file digest checks.

**Never automatic.** `init` and `up` never rebind; when `init` detects a "candidate with only terminal, name or session changes" it only hints that `an explicit rebind --team <id> may be needed`,
without marking stale or writing state. `status` is read-only, observes by recorded pane, prints `binding=bound|candidate|unverified`, and distinguishes the lifecycle `status` from whether the binding is valid. `bound` also requires the current task name to equal the recorded role name; a foreign or empty name gives at most `unverified`. `candidate` is only a candidate (same pane and kind, terminal, name or session changed; a runtime session drift counts as a candidate too) and does not guarantee `rebind` passes preflight — check with `--preflight` first.

## Protocol source

`prompts/<lang>/{protocol,owner,worker,advisor}.md` are the single source of truth for the shared protocol and role prompts and are captured when a team is created; `protocol_version` is the sha256 of the selected language's `protocol.md`. The Chinese text is the original; English and Japanese are translations that must keep the same `<!-- … -->` markers (checked by tests). Downstream projects reusing these templates should sync from this directory and verify the source version themselves. Authorization for manual Skills is written in the project context file or the request; the protocol itself ships no Skill allowlist.

In `protocol.md`, the lines between `<!-- role:owner,worker -->` and `<!-- /role -->` are sent only to the listed roles; everything else goes to every role. `protocol_version` remains the sha256 of the whole file. Lines between `<!-- section:<key> -->` and `<!-- /section -->` are on-demand sections: a default `rules` re-read omits them, `rules --section <key>` prints only the listed sections, and the init prompt includes them in full. Section markers are never printed.

For architecture tasks, the `architecture` Skill (user-defined, not provided by the plugin) is read per role when installed; otherwise the original handoff contract continues and the gap is noted. The plugin does not install Skills, change role division or spawn teams. Template changes do not refresh existing role contexts; old teams that have not finished initialization remain protected by the original protocol-hash drift check, which is never bypassed by clearing state.

When the user asks any role to compact its context, the automatic compaction branch of an installed [`long-task`](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) Skill (a user-defined compaction Skill, not bundled with the plugin) is used; this plugin only keeps the rules connecting it to existing duties, pause/resume authorization and request state. Background control targets only the caller's own session; when not installed or unsupported by the control plane, recovery information is kept and the gap reported. The Owner and Advisor compact natively at the threshold on their own only if the project context file or the request explicitly authorizes automatic compaction; otherwise they report "threshold reached, not compacted" and the manual /compact entry.

`status` ends each role line with a context reading such as `ctx=412k/1M(41%)`. The reading comes only from the native record of the role's frozen session (Claude Code transcript, Codex rollout, Pi session file, agy transcript), never from a guessed newest file. Usage includes the turn's output (Codex `total_tokens`; Pi matches its native calculation; agy sums `input_tokens + cache_read_tokens + output_tokens`). The window is taken, in order, from the value the session reports (Codex), a `[1M]` suffix in the engine, `default_profile.model_windows` (longest prefix), or a table measured on this machine (by the model in the record, else the configured model); when none applies only the usage is shown (`/?`). After a compaction boundary with no new usage yet, or when the record cannot be located uniquely, it prints `ctx=unknown(<reason>)`; when the observed identity no longer matches the frozen one (new session, terminal or name) it prints `ctx=unknown(identity_drift)` instead of the old session's reading. `OVER` marks a role at its threshold (see the `compact_pct` setting); run from an Owner's or Advisor's own pane, the command also prints a `WARN` line on stderr when that role is at its threshold, so it survives grep on stdout. Workers are started with a native auto-compaction threshold (the Worker threshold): `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE` for Claude Code, and for Codex a `model_auto_compact_token_limit` derived from the window (not set when the window is unknown or the limit would be under 60k). agy gets `AGY_CLI_AUTO_COMPACT_OVERRIDE=40%`; Pi and Qoder get none. On supported engines Owners and Advisors get the fallback percentage `compact_pct.fallback` (default 50%) the same way, with the same skip conditions; normally the protocol has them compact through long-task at `OVER` and a safe stop point. The percentage actually injected is recorded as the instance's `native_compact_pct`: delivery skips the 90% `context_full` guard only for instances with that record, so old records, instances started without injection and rebound instances stay guarded. `auto_compact=enabled` at the end of an Owner or Advisor line means the conditions hold (the engine's usage is readable, long-task supports the engine, its idle state is reliable, and the installed long-task's `compact.py contract` reports `input_lock≥1` and includes the engine in `agents`); otherwise it prints `auto_compact=disabled(<reason>)`. long-task is optional: the reason is `long_task_missing` when it is not installed, `long_task_outdated` when it is too old to support the input lock, and `long_task_no_engine` when the installed long-task does not include that engine in `agents` (an older contract without `agents` covers `claude/codex/pi` only); nothing else depends on it. A role in a compaction window is marked `compacting`, and `compaction-stuck` after 10 minutes without finishing (the lock is never removed automatically; check it by hand). The decision recursively expands the candidates (following symlinks; a directory named `long-task` or whose `SKILL.md` declares `name: long-task` counts) from where the member's engine actually loads Skills (user, project, plugin and engine-config directories) and lists them under the row as `long_task=`: every trusted install must meet the conditions above (intersection), a directory whose script is unreadable gives `long_task_unreadable`, a `contract` run that exits with status 2 is treated as an old version without that subcommand (`long_task_outdated`), while one that times out, fails otherwise or prints something other than JSON gives `long_task_contract_failed`, and an `agents` value that is not an array (such as `null`) gives `long_task_no_engine`. Any long-task copy in the project (the start directory and its parents, up to the Git root when there is one; for Claude Code also `.claude/skills` in subdirectories below the start directory, for Codex also the project config layer `.codex/skills`), in a plugin or in a directory declared by the engine's config, or a user-level entry that actually points at a file inside the project or a plugin, gives `long_task_untrusted_copy` (marked `(untrusted)` in the list) even if it is byte-identical to the user install, and that copy is never executed. A source that exists but cannot be queried, or a Skill source in the engine config that Nakama does not parse (such as agy's `skills.json`, or `project_root_markers` or a `[[skills.config]]` that may disable long-task in a Codex config), or a `SKILL.md` whose `name` cannot be determined, gives `long_task_coverage_unproven` (marked `(unproven)`). The decision runs only in the role's own pane with the row showing `binding=bound`; a row seen from another terminal is display-only, shows `other_terminal`, and does not probe the viewer's own installs. A role whose own terminal also carries an Orca context gives `dual_context`. Trusted installs are the explicit `NAKAMA_LONG_TASK_DIR` plus the per-engine user directories: `~/.claude/skills` for Claude Code (follows `CLAUDE_CONFIG_DIR`, including `synced/` and the enterprise managed directory), `~/.codex/skills` (follows `CODEX_HOME`, including `.system/`), `~/.agents/skills` and `/etc/codex/skills` for Codex, `~/.gemini/config/skills` and `~/.agents/skills` for agy, each taking its `long-task`. When the Git root is HOME (such as a dotfiles repository) or the user install is a link into the current repository (such as a team opened in the long-task repository itself), the user install also counts as a project copy, so auto compaction is unavailable in such repositories. Sources added by a manual `/add-dir` in the session or by launch flags such as `--add-dir` or `--plugin-dir` are outside the guarantee (Nakama passes no such flags when it starts members); see `spec/v1/profiles/herdr.md`.

Engine capabilities (checked on this machine on 2026-12-05; features are enabled only by this table):

| Engine | Reads usage | Native threshold | long-task | Reliable idle | Owner can send `/compact` |
|---|---|---|---|---|---|
| cc / ccenv | ✅ | ✅ (trigger observed) | ✅ | ✅ | ✅ |
| codex | ✅ | ✅ (trigger observed on 0.172.0) | ✅ | ✅ | ✅ |
| pi | ✅ | ❌ (global or project settings only) | ✅ | not verified | ✅ |
| agy | ✅ | ✅ (`AGY_CLI_AUTO_COMPACT_OVERRIDE`, trigger observed) | ✅ | ✅ | ✅ |
| qoder | ❌ | ❌ | ❌ | ❌ | ❌ |

## Tests

```sh
gofmt -l .
go vet ./...
go test ./...
go build -trimpath -o bin/nakama ./cmd/nakama
```

The fixtures `tests/fixtures/agent_get.json` / `pane_get_shell.json` come from real Herdr 0.9.3 output (sanitized): plain shell panes also have a `terminal_id`; in `agent get`, the `agent` field is the kind and `agent_session.value` is the session.

`plugin_context_invoke.json` is the `context` from a real `plugin.action.invoke` response (source-confirmed to equal the injected `HERDR_PLUGIN_CONTEXT_JSON`; the sample comes from the invoke response, not a child-process environment): its `tab_label` / `focused_pane_agent` are per-field overrides from the UI's active tab and differ from the explicitly passed tab/pane, so the program only uses `focused_pane_id`. `agent_start.json` is the stdout of native `agent start` from a real `up` action log (sanitized), kept only as a sample and never parsed.

## Known limitations

- The Herdr server namespace cannot be proven directly from the CLI; anchor evidence uses `terminal_id` continuity from `pane get` (compared at init / for existing teams) instead, and this page documents that boundary.
- There is an unavoidable race window between `rebind` renames and Bridge auto-naming (see "Restoring teams after a computer or Herdr restart"); on drift it stops and keeps the plan.
- `rebind`'s Herdr calls are only verified with the fake herdr harness; the return of `agent rename` and the argument passing of `plugin action invoke` on real Herdr 0.9.3 were not sampled in this version.
- `send` and `down` were run end to end on real Herdr 0.9.5 with Claude Code, Codex, Pi and Qoder members: each engine received a handoff, did the work and reported back by running `send` itself; also covered were the bounded wait on a working recipient followed by `NOT_SENT`, `--resend`, synchronous requests answered with `--no-deliver`, and 30 concurrent sends. Not sampled on real Herdr: rebind from the menu and the timing of `auto_init` right after launch.
- Everything the plugin knows about a member's state comes from Herdr's status detection. Qoder CLI 1.1.89 matches no rule in Herdr's detection manifest and is always reported `idle`, so a working Qoder still receives prompts, and `--reply sync` or `init` can end with `agent_prompt_stalled` although the prompt arrived (use `resolve`). Codex was once reported idle in the middle of a turn; `send` therefore requires two consecutive idle observations, which narrows that window but cannot close it.
- Startup dialogs that Herdr reports as idle swallow input. `init` refuses when the pane shows a dialog footer of the form `enter … · esc …` (seen on Codex: folder trust, hook review, and one more); this is a text match against the screen, so other dialogs — Qoder's folder trust keeps no distinguishable footer — are not caught. A Codex instance that was still starting has also accepted an init prompt without answering it.
- agy 1.5.25 has been verified on Herdr 0.9.5 for transcript context reading (`gemini-4-*` window `1,048,576`, within ±2% of `/context`), Worker native threshold auto-compaction (`AGY_CLI_AUTO_COMPACT_OVERRIDE=40%` triggered `CHECKPOINT`, post-compact baseline ~1.9%–2.5%, keeping `compact_pct.worker`), Owner `/compact` + `worker-recovery` continuation, all four idle-state scenarios, `--resend --wait-idle` background redelivery, and Owner `OVER` auto-compaction via `long-task` (including `compacting` veto and background redelivery after unlock). When two senders race, agy queues the second message after the current turn instead of dropping it, which is safer than Claude Code while keeping Nakama's delivery rules unchanged. `rebind` and the `cc/haiku`-based `tests/live-recovery` matrix have not been run in this pass.
- `send` checks the recipient's status and then prompts; two senders that both see the same recipient idle can both deliver, and the second prompt arrives while the recipient is already working. Herdr offers no compare-and-send, so receivers still rely on the protocol's rule of advancing each req only once.
- The first freeze of manual launchers (pi/cc/ccenv) requires "terminal_id recorded at split == terminal_id from the first agent get" + "kind equals the expected kind" + "the instance is not named by someone else"; if any fails it stops with UNKNOWN. The only name compatibility is the exact external Bridge auto-name (project directory slug + first 4 hex of SHA-256 of terminal_id): it may be replaced by the role name while the full launch fingerprint still matches; other names, missing launch fingerprints or fingerprint drift are still refused. Timestamps distinguish creation batches; this compatibility keeps auto-naming from blocking init.
- Rebuilding a half-built team only launches when the pane occupancy is `idle` (confirmed `agent_not_found`); `occupied` and `unknown` (get failed / incomplete object) both terminate non-zero before launch.
- The response structure of `agent start` was not sampled and is not relied on for capture; native identity always uses a bounded `agent get`.

## Not yet supported

popup / TUI, `startup` / `events`, replacing the Owner, `sync`, taking over old teams, CI.
