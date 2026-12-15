#!/bin/sh
# Drive one run prepared by start.sh from another terminal: bring the team up, accept the
# trust prompt for this run's temporary directory, initialise, and give O1 the README task.
# Afterwards only observe; audit with audit.py.
set -eu
run=${1:?pass the run directory printed by start.sh}
s=$(basename "$run" | tr . -)
task=$(sed -n 's/^   > //p' "$(dirname "$0")/README.md")
[ -n "$task" ] || { echo "task text not found in README.md" >&2; exit 1; }
h() { herdr --session "$s" "$@"; }
anchor() { h pane read w1:p1 --source recent-unwrapped --lines 200 2>/dev/null || true; }

# Trust prompts can show up as idle, so keep accepting them until init, not only until up prints NEXT:.
# Returns 1 when it pressed keys this round, so the caller looks again before trusting the idle state.
# The Codex hook review box is accepted only on W1's pane of a codex-worker run with exactly one hook;
# anything else that shows it is an error, never a key press.
worker=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["default_profile"]["worker"])' "$run/config/config.local.json" 2>/dev/null || true)
done2= done3= hooks2= hooks3=
hook_screen_ok() {
    case $1 in *"1 hook is new or changed."*) ;; *) return 1 ;; esac
    case $1 in *"› 1. Review hooks"*) ;; *) return 1 ;; esac
    case $1 in *"2. Trust all and continue"*) return 0 ;; esac
    return 1
}
trust() {
    acted=0
    for p in 2 3; do
        v=$(h pane read w1:p$p --source visible 2>/dev/null || true)
        # Codex's hook review box comes after folder trust and has its own flag: otherwise the
        # folder flag would hide it. Option 2 (Trust all and continue) is "down enter".
        case $v in
        *"Hooks need review"*)
            if [ "$p" != 3 ] || [ "${worker%%/*}" != codex ] || ! hook_screen_ok "$v"; then
                echo "unexpected Codex hook review on w1:p$p (worker=${worker:-unknown}); expected only W1 of a codex run with one hook. Stop and inspect." >&2
                exit 1
            fi
            eval "[ -z \"\$hooks$p\" ]" || continue
            if ! h pane send-keys w1:p$p down enter >/dev/null; then
                echo "send-keys failed for w1:p$p (hook review)" >&2
                exit 1
            fi
            eval "hooks$p=1"
            acted=1
            echo "trusted hooks w1:p$p"
            continue ;;
        esac
        eval "[ -z \"\$done$p\" ]" || continue
        # Claude preselects "No, exit"; agy, Codex and Qoder preselect trust, so a stray
        # Down there would exit the CLI.
        case $v in
        *"Claude Code"*"Yes, I trust this folder"*) keys="down enter" ;;
        *"Do you trust the contents"* | *"Trust and continue"* | *"1. Trust folder"*) keys=enter ;;
        *) continue ;;
        esac
        if ! h pane send-keys w1:p$p $keys >/dev/null; then
            echo "send-keys failed for w1:p$p (folder trust)" >&2
            exit 1
        fi
        eval "done$p=1"
        acted=1
        echo "trusted w1:p$p"
    done
    [ $acted = 0 ]
}

h pane run w1:p1 './nk up --cwd "$PWD"' >/dev/null
i=0
until anchor | grep -q '^NEXT:'; do
    i=$((i + 1)); [ $i -le 80 ] || { echo "nk up timed out" >&2; exit 1; }
    sleep 3
    trust || :
done

team=$(basename "$run"/state/teams/*.json .json)
# init needs both member panes recognised as agents and idle (Claude is only named by init).
i=0
until trust && h agent list | python3 -c "import json, sys
a = {x['pane_id']: x['agent_status'] for x in json.load(sys.stdin)['result']['agents']}
sys.exit(not all(a.get(p) in ('idle', 'done') for p in ('w1:p2', 'w1:p3')))"; do
    i=$((i + 1)); [ $i -le 80 ] || { echo "members not ready" >&2; exit 1; }
    sleep 3
done
h pane run w1:p1 "./nk init --team $team" >/dev/null
i=0
initout() { anchor | sed -n '/nk init --team/,$p'; }
until initout | grep -q 'READY:'; do
    i=$((i + 1)); [ $i -le 80 ] || { echo "nk init timed out" >&2; exit 1; }
    if initout | grep -qE '^ERROR|"error"|NOT_SENT|UNKNOWN|stalled'; then initout | tail -5 >&2; exit 1; fi
    sleep 3
done
date -u +%FT%TZ >"$run/accept.start"
h agent prompt "${team}_design" "$task" >/dev/null
echo "team=$team started=$(cat "$run/accept.start") audit: python3 $(dirname "$0")/audit.py $run"
