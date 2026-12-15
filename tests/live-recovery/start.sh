#!/bin/sh
# Start in a regular macOS terminal. The initial pane is the test anchor.
set -eu
umask 077
engine=${1:?pass the Worker engine}
case_name=${2:?pass gain or tight}
case "$engine" in cc/*|codex/*|pi/*|agy/*|qoder/*) ;; *) exit 2 ;; esac
case "$case_name" in gain|tight) ;; *) exit 2 ;; esac
src=$(cd "$(dirname "$0")/../.." && pwd -P)
rev=$(git -C "$src" rev-parse HEAD)
run=$(mktemp -d "${TMPDIR:-/tmp}/nakama-pr.XXXXXXXX")
session=$(basename "$run" | tr '.' '-')
mkdir -p "$run"/repo "$run"/config "$run"/state "$run"/model "$run"/candidate/bin "$run"/tools
# Build only the committed candidate; do not relink the user's installed plugin.
git -C "$src" archive -o "$run/source.tar" "$rev" go.mod cmd internal prompts herdr-plugin.toml tests/live-recovery
(cd "$run/candidate" && tar xf "$run/source.tar" && go build -trimpath -o bin/nakama ./cmd/nakama)
rm "$run/source.tar"
export HERDR_PLUGIN_CONFIG_DIR="$run/config" HERDR_PLUGIN_STATE_DIR="$run/state"
export CODEX_HOME="$run/model"
if [ "${engine%%/*}" = codex ]; then
    printf '%s\n' 'tool_output_token_limit = 50000' > "$CODEX_HOME/config.toml"
    # Herdr 的 codex 集成（SessionStart 钩子）只写 $CODEX_HOME；没有它 Herdr 报不出 agent_session。
    herdr integration install codex >/dev/null
    grep -q '^tool_output_token_limit = 50000$' "$CODEX_HOME/config.toml" || { echo 'integration install overwrote tool_output_token_limit' >&2; exit 2; }
    # Authenticate in the isolated home using the installed CLI's own flow, or
    # copy the operator's login when NAKAMA_TEST_CODEX_AUTH=copy (remove it after the run).
    if [ "${NAKAMA_TEST_CODEX_AUTH:-}" = copy ]; then
        cp "$HOME/.codex/auth.json" "$CODEX_HOME/auth.json"
    fi
    codex login status || codex login
fi
python3 - "$engine" "$case_name" "$run" <<'PY'
import json, os, pathlib, sys
engine, case, directory = sys.argv[1:]
run = pathlib.Path(directory)
profile = dict(owner="cc/haiku:low", worker=engine, advisor="none", compact_pct={"worker": 40, "worker_codex": 60})
if engine.startswith("pi/"):
    profile["pi_provider"] = os.environ["NAKAMA_TEST_PI_PROVIDER"]
(run / "config/config.local.json").write_text(json.dumps({"default_profile": profile}))
step = {"required_input": 128 if case == "gain" else 170000, "step_budget": 155040}
if engine.startswith("codex/"):
    # The Worker must encounter the native boundary before it can decide the business outcome.
    (run / "next-step.json").write_text(json.dumps(step))
    step = {"boundaries": 1 if case == "gain" else 2, "input_source": "python3 batch.py"}
(run / "repo/manifest.json").write_text(json.dumps(step))
PY
cp "$run/candidate/tests/live-recovery/H1.md" "$run/candidate/tests/live-recovery/batch.py" "$run/repo/"
cd "$run/repo"
printf 'def twice(x):\n    return x + 2\n' > twice.py
printf 'from twice import twice\nassert twice(7) == 14\n' > check.py
git init -q
git add H1.md batch.py manifest.json twice.py check.py
git -c user.name=Acceptance -c user.email=acceptance@example.invalid -c commit.gpgsign=false commit -qm fixture
printf '#!/bin/sh\nexec claude "$@"\n' > "$run/tools/cc"
printf '#!/bin/sh\nexec herdr --session "%s" "$@"\n' "$session" > "$run/tools/bound-herdr"
chmod 700 "$run/tools/cc" "$run/tools/bound-herdr"
export HERDR_BIN_PATH="$run/tools/bound-herdr" PATH="$run/tools:$PATH"
export HERDR_CONFIG_PATH="$run/herdr.toml"
python3 - "$run" <<'SETUP'
import json, os, pathlib, shlex, sys
run = pathlib.Path(sys.argv[1]).resolve()
keys = ("HERDR_PLUGIN_CONFIG_DIR", "HERDR_PLUGIN_STATE_DIR", "HERDR_BIN_PATH",
        "HERDR_CONFIG_PATH", "CODEX_HOME", "PATH")
env = "".join(f"export {key}={shlex.quote(os.environ[key])}\n" for key in keys)
def script(path, command):
    path.write_text("#!/bin/sh\nset -eu\n" + env + command + "\n")
    path.chmod(0o700)
repo = shlex.quote(str(run / "repo"))
script(run / "shell", f"cd {repo}\nexec /bin/zsh -f -i")
script(run / "repo/nk", "exec " + shlex.quote(str(run / "candidate/bin/nakama")) + ' "$@"')
(run / "herdr.toml").write_text(
    "onboarding=false\n[terminal]\nshell_mode=\"non_login\"\ndefault_shell="
    + json.dumps(str(run / "shell")) + "\nnew_cwd=" + json.dumps(str(run / "repo")) + "\n")
SETUP
printf 'Candidate %s\nRun directory %s\nSession %s\nIn its anchor: cd "%s/repo" && ./nk up --cwd "$PWD"\nOr from another terminal: %s/tests/live-recovery/drive.sh %s\n' "$rev" "$run" "$session" "$run" "$src" "$run"
exec herdr --session "$session"
