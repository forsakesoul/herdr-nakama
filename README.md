# Nakama

English | [简体中文](README.zh-CN.md)

Nakama is role-based multi-agent orchestration for AI coding teams: one Owner designs and accepts the work, 1–4 Workers implement it, and 0–4 optional Advisors review it independently. Nakama is not a terminal or a runtime; it runs these teams inside supported runtimes. [Herdr](https://herdr.dev) is the supported native runtime: Nakama creates the team, initializes it, adds or removes members mid-task, and brings the same team back after a computer or Herdr restart. [Rex](https://www.superlogical.com/rex) is supported with the same full workflow; see [Running on Rex](#running-on-rex). [Orca](https://orca.dev) support is a preview for Codex and Claude Code members only; see [Running on Orca (preview)](#running-on-orca-preview).

https://github.com/user-attachments/assets/bc844c03-a698-421f-832f-380a46a49d62

▶ 121-second usage video · [中文版](https://github.com/user-attachments/assets/544a21dd-4909-4f8d-86e6-9d06c26cc2ed) · [Project page](https://forsakesoul.github.io/nakama/)

## Nakama at a glance

![Nakama overview: one Owner, 1–4 Workers and 0–4 optional Advisors work in defined roles; Nakama creates the team with the counts you choose, initializes it, shows its status, rebinds it after a restart, and adds, removes or replaces members mid-task.](docs/media/nakama-overview-en.png)

Each member runs in its own pane within the same Herdr tab; role responsibilities are defined by prompts and a shared collaboration protocol, and each Worker edits only its own non-overlapping scope. See below for operating instructions and recovery conditions.

## Why "Nakama"

*Nakama* (仲間) is the word Monkey D. Luffy uses for his crew in *One Piece*: not staff or tools, but companions who each own a part of the voyage and trust the others with theirs. That is the shape of the team this plugin builds:

- **Owner — the captain.** Sets the course: investigates, freezes the handoff, accepts the result. Writes project code only for trivial changes (a version number, plain doc wording) when nothing else is in flight.
- **Worker — the crew at work.** Changes the rest of the code, and reports back when done, blocked or running out of context.
- **Advisor — the navigator.** Optional; checks the plan and reviews the diff independently.

Each nakama sails in its own pane with its own engine, and the shared protocol is how they talk: frozen handoffs, NOTICEs, nobody answering for someone else. When a storm — a computer or Herdr restart — scatters the crew, `nakama rebind` finds every member again, like a Vivre Card pointing home: the same team, not a new one.

The name is a tribute, not an affiliation: this project is not associated with *One Piece*, Eiichiro Oda, Shueisha or Toei Animation.

## Moving from herdr-nakama

The repository moved to [forsakesoul/nakama](https://github.com/forsakesoul/nakama). The old GitHub URLs redirect, and the old project page redirects to the new one. The plugin ID `forsakesoul.nakama`, the `nakama` CLI, `NAKAMA_*` variables, config, state and task directories, team IDs and key bindings are unchanged, so running teams need no migration, and there is nothing to roll back.

Installs at 0.0.44 or earlier need a one-time upgrade, because their `nakama update` and `version --check` cannot follow the rename redirect:

- GitHub install: `herdr plugin update forsakesoul.nakama`.
- Release package: rerun the release download command in Install, or run `NAKAMA_RELEASE_BASE_URL=https://github.com/forsakesoul/nakama nakama update --yes`.
- Source checkout: optionally run `git remote set-url origin https://github.com/forsakesoul/nakama.git`, then `git pull` and rebuild.

Japanese was removed in 0.1.0. Japanese locales now get English CLI output and prompts; set `NAKAMA_LANG=zh` or `en` explicitly if you prefer another language. Teams created with rule snapshots keep their frozen rules. A team created before rule snapshots existed with Japanese prompts must run `nakama restore-rules --team <id> --from <prompts/ja from release v0.0.44>`, or be recreated.

## Install

Requires macOS and Herdr 0.9.3 or later. The install command below builds the plugin on your machine and needs Go 1.24 or later; without Go, use the release package that follows.

```sh
# 1. Install (runs the build declared in the manifest). For local development use: go build … && herdr plugin link "$PWD" --enabled, and rebuild after every git pull
herdr plugin install forsakesoul/nakama
# 2. Private config: create config.local.json from the example only if neither config file exists (0600). Set your model aliases, pi_provider and cc_env_file there.
cfg="$(herdr plugin config-dir forsakesoul.nakama)/config.local.json"
[ -e "$cfg" ] || [ -e "${cfg%/*}/config.json" ] || (umask 077 && mkdir -p "${cfg%/*}" && curl -fsSL https://raw.githubusercontent.com/forsakesoul/nakama/main/config.example.json -o "$cfg.tmp" && mv "$cfg.tmp" "$cfg")
# 3. Bind keys (append to ~/.config/herdr/config.toml), then reload
herdr server reload-config
```

### Without Go: use a release package

The release archive already contains the compiled binary, so you need neither Go nor a clone:

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/herdr-nakama"
mkdir -p "$dir" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
herdr plugin link "$dir" --enabled
```

To pin a version, replace `latest/download` with `download/v0.0.3`. Re-run the same block to upgrade. Packages are provided from v0.0.3 onward.

Key binding example (`config.toml`):

```toml
[[keys.command]]
key = "prefix+u"
type = "plugin_action"
command = "forsakesoul.nakama.pick"
description = "nakama: pick engines and create a team anchored at the current pane"

[[keys.command]]
key = "prefix+i"
type = "plugin_action"
command = "forsakesoul.nakama.init"
description = "nakama: init (initialize the team of the current anchor)"
```

## Quick start

1. **Create a team.** In a pane inside your project directory, press `prefix+u` and choose the engines for the Owner, Workers and Advisors, plus how many Workers and Advisors you want (Enter takes the default; the Advisor can be `none`). After you confirm, the plugin splits one pane per member in the current tab, labels each pane with its member key (O1, A1…, W1…; display only), and starts the agents.
2. **Initialize.** Once the agents are up (clear any approval dialog first), press `prefix+i`. Each member receives its role description and the collaboration rules.
3. **Start working.** Describe the task in the Owner's pane. The Owner splits it up and hands it to the Workers, the Workers report back when done, and the Advisors review on request.
4. **Split work from an agent session you are already in.** If you are working in an agent pane and want to divide the task, have that agent run `nakama up --roles ow --handoff ./task.md` (use `oaw` with an Advisor engine). It creates the team with the given roles, initializes it and sends the task to the Owner as its first task. See [`up --roles` and `up --handoff`](docs/reference.md#usage).

To see team status: `herdr plugin action invoke status --plugin forsakesoul.nakama`.

## Changing members mid-task

Press `prefix+u` again in any pane of the team to open its management menu:

| Key | Action |
|---|---|
| `n` / `a` | Add a Worker / an Advisor |
| `r` / `x` | Remove a Worker / an Advisor |
| `w` / `v` | Replace a Worker / an Advisor (to change its engine, or to swap out a member that is stuck) |
| `c` | Clean up task records |
| `b` | Rebind the team after a restart (shown only when needed) |
| `d` | Disband the team: its state is archived and panes stay open |

- After adding or replacing, wait for the new member to start, then press `prefix+i` once more: the new member is initialized and the others receive the updated member list.
- New members only open in the current tab. A team keeps at least 1 Worker, has at most 4 Workers and 4 Advisors, and its Owner cannot be replaced.
- The pane of a removed or replaced member is left open for you to close. Before replacing a Worker, make sure the old one has stopped writing, so two Workers never edit the same scope at once.
- When a role has more than one member, removing or replacing first asks for the member key (for example `W2`).

## Restoring after a restart

After a computer or Herdr restart every pane gets a new terminal ID, so the team has to be rebound before you can use it again:

```sh
nakama rebind --team <id> --preflight      # read-only: lists what changed
nakama rebind --team <id> --confirm-anchor <new anchor terminal>
```

Add the confirmation arguments the preflight asks for. You get the original team back, and each member keeps its conversation. For the refusal conditions and what to do after a partial failure, see the [reference](docs/reference.md).

If a Worker or Advisor cannot be recovered (its pane was closed, or its session was replaced by another one), the preflight refuses and suggests adding `--retire <member-key>`: that retires those members in the same rebind (panes kept) and rebinds the others as usual. Use `add` afterwards to bring the team back to size.

You can also press `prefix+u` in any pane of the team and choose `b`: it shows the same preflight and, once you confirm, rebinds with the values it observed.

## Running on Rex

Nakama runs the same full workflow in [Rex](https://www.superlogical.com/rex): create and initialize a team, send messages, add or remove members, automatic compaction, and rebinding after a restart, with all five engines.

- **Get `nakama`.** Use the [release package](#without-go-use-a-release-package) or `go build -trimpath -o bin/nakama ./cmd/nakama` in a checkout. Rex has no plugin manager; Nakama never starts a Rex server on its own.
- **Actions and key bindings.** Add `dofile("/path/to/nakama/rex/nakama.lua")` to `~/.config/rex/init.lua` and run `rex config reload`. The command palette then has *Nakama: pick engines and create a team*, *up*, *init*, *status* and *rebind*. Each opens a floating terminal in the focused block's directory and uses that block as the anchor; bind them with `rex.bind`, for example `rex.bind("shift+cmd+t", "nakama_pick")`.
- **From the command line.** In a Rex terminal in your project directory, `nakama up …` and `nakama init --team <id>` work as in Herdr. Members open as split blocks labelled O1, A1…, W1…; init runs once each agent reports its status in Rex.
- **Automatic compaction** needs a [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) that supports Rex (its `contract` lists `rex` under `hosts`); with an older one `status` shows `auto_compact=disabled(long_task_no_host)`. Codex members are started with `--no-daemon` so Nakama can find their session.
- **After a Rex restart.** Blocks and their labels come back as shells. Run `nakama rebind --team <id> --preflight` first: it is read-only, starts no member and rebinds nothing. Then run `nakama rebind --team <id>` with the confirmation arguments the preflight asks for, as in the two steps above. That run starts each member again in its own session (`claude --resume`, `codex resume`, `pi --session`, `agy --conversation`, `qodercli --resume`) and rebinds the team. The anchor shell needs `--confirm-anchor` as in Herdr.
- **Where data lives.** Team state is under `runtimes/rex/` in the state directory and task records in `.nakama-rex/<team id>/`, separate from Herdr and Orca teams. When a team id exists in more than one runtime, choose with `NAKAMA_RUNTIME=herdr|orca|rex`. Herdr running inside a Rex terminal is treated as Herdr.

To create or continue a team from your iPhone, see [Using Nakama on Rex for iOS](docs/rex-ios.md). For runtime details, see [Running on Rex in the reference](docs/reference.md#running-on-rex).

## Running on Orca (preview)

Nakama can also create and run a team in Orca terminals. The first release supports Codex and Claude Code members only.

https://github.com/user-attachments/assets/f6404f73-84cd-421e-a3b9-58ffbfe51fd3

Running on Orca · 55 seconds, Mandarin audio and Chinese captions

- **Get `nakama`.** Orca has no Herdr plugin or key bindings, so you use the command line. Get the executable the same way as in [Install](#install): the [release package](#without-go-use-a-release-package) or `go build ./cmd/nakama`.
- **Create and initialize.** In an Orca terminal opened in your project directory, run `nakama up --owner <cc/model> --worker <codex/model:effort>` with engines you can actually use, wait until the agents show up in Orca, then run `nakama init --team <id>`. Always write the Codex model explicitly: Orca's default Codex model is not available on some accounts.
- **Limits of the first release.** Only `codex` and `cc`/`ccenv` (Claude Code) are supported. There is no automatic compaction (`status` shows `auto_compact=disabled(orca_unsupported)`). There is no `rebind`: after Orca restarts, run `nakama down` and create the team again. Interrupting a member is manual.
- **Where data lives.** Team state is under `runtimes/orca/` in the state directory, and task records are in `.nakama-orca/<team id>/` inside the project. Both are separate from Herdr teams, so a Herdr team and an Orca team never overwrite each other.
- **Using Herdr and Orca together.** If you start Herdr inside an Orca terminal, or a Herdr team and an Orca team share an id, choose the host with `NAKAMA_RUNTIME=herdr` or `NAKAMA_RUNTIME=orca`.

Details and refusal conditions: [Running on Orca in the reference](docs/reference.md#running-on-orca-first-release).

## Task records

Each team has a `.nakama/<team id>/` directory inside the project that holds handoffs, reports and review conclusions; it is kept out of Git by default. Nothing is deleted when a task finishes: the Owner cleans up only after you say so, or you can do it yourself with `c` in the management menu or `nakama clean`. Before delivery the Owner must pass `nakama accept --team <id> --task <task_id> --strict`, which checks the acceptance checklist in the handoff against each report's evidence. Evidence covers only the code snapshot it was taken from, so a code change within that scope or a missing required review is listed as a gap with a remedy. `clean` repeats the same check before deleting and keeps a task with gaps; the one exception is a legacy team without an index that meets the conditions in the reference, which is deleted with a warning and no `--force`. `--force` deletes any task with gaps, and that does not mean acceptance passed. See [Task directory and cleanup](docs/reference.md#task-directory-and-cleanup). Members exchange messages through `nakama send`, which numbers each message, stores its body here and records delivery in a ledger; `nakama status` lists requests still waiting for an answer and messages that were not delivered.

## Configuration

Config directory: `$HERDR_PLUGIN_CONFIG_DIR` (injected by Herdr), otherwise `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`.
Copy [config.example.json](config.example.json) to `config.local.json` in that directory. Set role defaults, model aliases, provider and local paths there. If `config.local.json` is missing, Nakama reads the existing `config.json`.

- An engine is written as `<launcher>/<model>[:effort]`, or as a shorthand you define in `engine_map`.
- `projects` gives a repository its team-name prefix and a project context file that every member receives at initialization. To let an Owner or Advisor compact natively at the threshold on its own, authorize that in this context file or in the request; otherwise it only reports the threshold and the manual /compact entry.
- On first use, Nakama shows the `nakama project init` command to generate context and link repositories. Use `nakama project unlink` to remove a link. [Project context and related repositories](docs/reference.md#project-context-and-related-repositories)
- `default_profile.auto_init: true` initializes the team right after it is created or a member is added or replaced. It is off by default so that you can check each pane's model and permissions first. An `up` with `--handoff` always initializes that time, whatever this setting says.
- The language of the interface and prompts is set by `NAKAMA_LANG=en|zh` and otherwise follows the system locale; set it in the environment that starts Herdr.
- Launcher details (the `pi` provider, `ccenv`, the Claude model preset) are in the [reference](docs/reference.md).

Project context and cross-repository teams · 49 seconds, Mandarin audio and Chinese captions

https://github.com/user-attachments/assets/17e57c2f-5797-4bd9-993b-0c3ef1a781c2

## Commands

```sh
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--handoff FILE|-] [--pane P] [--cwd C]
nakama init --team <id> [--pane P] [--cwd C]
nakama status [--team <id>] [--repo]
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <member-key|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <member-key>]...
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama accept --team <id> --task <task_id> [--strict]
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <member key> --title <title> --file <body file> [...]
nakama rules --team <id> [--from <member key>] [--section <key>[,<key>] | --initial]   # re-read this role's rules (read-only; after compaction or session recovery); --section reads only the listed on-demand sections
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

## Upgrading

Check what you have and what is available with `herdr plugin action invoke version --plugin forsakesoul.nakama`, and upgrade with the `update` action (or `bin/nakama update` in the plugin directory). How it upgrades depends on how you installed: a GitHub install is handed to `herdr plugin update`; a linked release package is downloaded, checked against `SHA256SUMS` and replaced in place; a source checkout is left alone and you are told to `git pull` and rebuild. A linked source checkout must be rebuilt after every `git pull`: until you do, every `nakama` command warns on stderr that the binary is older than the checkout. Incompatible changes bump the minor version (`0.0.x → 0.1.0`); upgrades and that warning then point you to the release notes, so read them before continuing with existing teams. Run `herdr server reload-config` afterwards.

Teams created with 0.0.16 keep their shared protocol and role templates across upgrades. An older team reporting drift can recover from the trusted templates used at creation. Run `nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/en` with the team's original language, then reread `rules` in each affected member pane.

## Reporting problems

When a command fails in your terminal or in the picker, Nakama prints a link to a new GitHub issue prefilled with the version, environment and the error log of that run. Nothing is sent automatically; review the text, remove anything you do not want to share, then submit.

## More

- [Reference](docs/reference.md): full configuration, command details, state and safety, every rule for restoring after a restart, protocol source, tests and known limitations.
- [Shared protocol and role prompts](prompts/en/): what each role actually receives.
- [Project page](https://forsakesoul.github.io/nakama/)
- Community link: [LINUX DO](https://linux.do/)

## Acknowledgements

- [Herdr](https://herdr.dev) ([herdrdev/herdr](https://github.com/herdrdev/herdr), Apache-2.0) — the terminal multiplexer for coding agents that Nakama plugs into; every pane, agent and rename goes through its CLI.
- [Rex](https://www.superlogical.com/rex) — the terminal multiplexer that Nakama also runs on; blocks, program status and input go through its CLI.
- [Orca](https://orca.dev) ([stablyai/orca](https://github.com/stablyai/orca), MIT) — the agent terminal workspace that Nakama can also run on (preview); members are driven through its CLI.
- [motion-use](https://github.com/leeguooooo/motion-use) (MIT) — used to direct and render the usage video, including its subtitle, text and narration checks.
- [Azure AI Speech](https://azure.microsoft.com/products/ai-services/ai-speech) — neural text-to-speech for the video narration.

## License

[MIT](LICENSE)
