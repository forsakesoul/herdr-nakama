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
# Member panes are w1:p2 (O1) and w1:p3 (W1); the helpers below hide how each host addresses them.
member() { h pane read w1:p$1 --source visible 2>/dev/null || true; }
keys() { p=$1; shift; h pane send-keys w1:p$p "$@" >/dev/null; }
run_anchor() { h pane run w1:p1 "$1" >/dev/null; }
members_ready() {
    h agent list | python3 -c "import json, sys
a = {x['pane_id']: x['agent_status'] for x in json.load(sys.stdin)['result']['agents']}
sys.exit(not all(a.get(p) in ('idle', 'done') for p in ('w1:p2', 'w1:p3')))"
}
prompt_owner() { h agent prompt "${team}_design" "$1" >/dev/null; }
statedir=state
if [ -S "$run/rex.sock" ]; then
    # Rex: the private server started by start.sh; members are found by the O1/W1 labels Nakama gives them.
    statedir=state/runtimes/rex
    rexbin=${REX_BIN_DIR:-"$HOME/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS"}/rex
    r() { REX_SERVER="unix://$run/rex.sock" "$rexbin" --autostart=false "$@"; }
    # The API wants the session ID, not its label.
    s=$(r api call session.list | python3 -c 'import json, sys
print(next(x["session_id"] for x in json.load(sys.stdin)["sessions"] if x.get("label") == sys.argv[1]))' "$s")
    blocks() { r api call -s "$s" session.list_blocks | python3 -c 'import json, sys
for b in json.load(sys.stdin)["blocks"]: print(b["block_id"], b.get("label") or "-")'; }
    a_block=$(blocks | head -1 | cut -d' ' -f1)
    blk() { case $1 in 2) blocks | awk '$2 == "O1" {print $1}' ;; 3) blocks | awk '$2 == "W1" {print $1}' ;; esac; }
    # Nobody is attached to this server, so give every block a real size before reading or typing.
    sized() { for b in $(blocks | cut -d' ' -f1); do r block call -s "$s" -b "$b" resize '{"columns":160,"rows":48}' >/dev/null 2>&1 || :; done; }
    anchor() { sized; r capture -s "$s" -b "$a_block" --unwrap --trim 2>/dev/null | tail -n 200 || true; }
    member() { b=$(blk "$1"); [ -n "$b" ] || return 0; r capture -s "$s" -b "$b" --format text 2>/dev/null | tail -n 48 || true; }
    keys() { p=$1; shift; r send-key -s "$s" -b "$(blk "$p")" "$@" >/dev/null; }
    run_anchor() { r send -s "$s" -b "$a_block" "$1" >/dev/null && r send-key -s "$s" -b "$a_block" enter >/dev/null; }
    members_ready() {
        for p in 2 3; do
            b=$(blk $p); [ -n "$b" ] || return 1
            r block call -s "$s" -b "$b" program_status | python3 -c 'import json, sys
recs = [x for x in json.load(sys.stdin).get("records", []) if x.get("app")]
sys.exit(not recs or any(x.get("state") not in ("idle", "done") for x in recs))' || return 1
        done
    }
    prompt_owner() {
        b=$(blk 2)
        python3 -c 'import json, sys; print(json.dumps({"session_id": sys.argv[1], "block_id": sys.argv[2], "event": {"type": "paste", "payload": {"text": sys.argv[3]}}}))' "$s" "$b" "$1" |
            r api call -s "$s" block.event - >/dev/null
        sleep 0.3
        r send-key -s "$s" -b "$b" enter >/dev/null
    }
fi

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
        v=$(member $p | tr '\r\n' '  ' | tr -s ' ')
        # Codex's hook review box comes after folder trust and has its own flag: otherwise the
        # folder flag would hide it. Option 2 (Trust all and continue) is "down enter".
        case $v in
        *"Hooks need review"*)
            if [ "$p" != 3 ] || [ "${worker%%/*}" != codex ] || ! hook_screen_ok "$v"; then
                echo "unexpected Codex hook review on w1:p$p (worker=${worker:-unknown}); expected only W1 of a codex run with one hook. Stop and inspect." >&2
                exit 1
            fi
            eval "[ -z \"\$hooks$p\" ]" || continue
            if ! keys $p down enter; then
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
        if ! keys $p $keys; then
            echo "send-keys failed for w1:p$p (folder trust)" >&2
            exit 1
        fi
        eval "done$p=1"
        acted=1
        echo "trusted w1:p$p"
    done
    [ $acted = 0 ]
}

run_anchor './nk up --cwd "$PWD"'
i=0
until anchor | grep -q '^NEXT:'; do
    i=$((i + 1)); [ $i -le 80 ] || { echo "nk up timed out" >&2; exit 1; }
    sleep 3
    trust || :
done

team=$(basename "$run"/$statedir/teams/*.json .json)
# init needs both member panes recognised as agents and idle (Claude is only named by init).
i=0
until trust && members_ready; do
    i=$((i + 1)); [ $i -le 80 ] || { echo "members not ready" >&2; exit 1; }
    sleep 3
done
run_anchor "./nk init --team $team"
i=0
initout() { anchor | sed -n '/nk init --team/,$p'; }
until initout | grep -q 'READY:'; do
    i=$((i + 1)); [ $i -le 80 ] || { echo "nk init timed out" >&2; exit 1; }
    if initout | grep -qE '^ERROR|"error"|NOT_SENT|UNKNOWN|stalled'; then initout | tail -5 >&2; exit 1; fi
    sleep 3
done
date -u +%FT%TZ >"$run/accept.start"
prompt_owner "$task"
echo "team=$team started=$(cat "$run/accept.start") audit: python3 $(dirname "$0")/audit.py $run"
