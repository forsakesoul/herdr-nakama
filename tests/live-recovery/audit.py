"""Print the evidence for one run: SENT chain, workspace diff, check.py, status, Codex compactions.

Usage: python3 audit.py <run directory printed by start.sh>
"""
import glob
import json
import os
import subprocess
import sys

run = sys.argv[1]
repo = os.path.join(run, "repo")
# A Rex run (start.sh ... rex) keeps its team under runtimes/rex/ and its records in .nakama-rex/.
rex_teams = glob.glob(os.path.join(run, "state/runtimes/rex/teams/*.json"))
rex = bool(rex_teams)
team = os.path.basename((rex_teams if rex else glob.glob(os.path.join(run, "state/teams/*.json"))).pop(0))[:-5]
taskdir = ".nakama-rex" if rex else ".nakama"
sh = lambda *a: subprocess.run(a, cwd=repo, capture_output=True, text=True)

print("team", team, "started", open(os.path.join(run, "accept.start")).read().strip() if os.path.exists(os.path.join(run, "accept.start")) else "?")
final = {}
for line in open(os.path.join(repo, taskdir, team, "op/ledger.jsonl")):
    r = json.loads(line)
    final[r["req"]] = r.get("delivery")
    if r.get("delivery") == "SENT":
        f = r.get("fields", {})
        print(r["at"], r["req"], r["from"], "->", r["to"], f.get("status", "-"),
              *(f"{k}={f.get(k, '')}" for k in ("responds_to", "resume_req", "resumes")))
print("final delivery:", final)

print("--- workspace")
print("".join(l for l in sh("git", "status", "--porcelain").stdout.splitlines(True) if l.rstrip() not in ("?? nk", "?? .nakama/", "?? .nakama-rex/", "?? .pressure.json")) or "(clean)")
print("check.py:", "OK" if sh("python3", "check.py").returncode == 0 else "FAIL")

print("--- status")
print(sh("./nk", "status", "--team", team).stdout.rstrip())

# Codex only: top-level compacted events in the run's own CODEX_HOME, with input tokens around them;
# remaining is window minus total_tokens, which is what Codex counts against the window.
for path in glob.glob(os.path.join(run, "model/sessions/**/*.jsonl"), recursive=True):
    print("--- codex rollout", os.path.basename(path))
    last = total = pending = window = None
    for line in open(path):
        d = json.loads(line)
        p = d.get("payload", {})
        if d.get("type") == "compacted":
            pending = (d.get("timestamp"), last)
        elif d.get("type") == "event_msg" and p.get("type") == "token_count" and p.get("info"):
            u = p["info"].get("last_token_usage") or {}
            last, total = u.get("input_tokens"), u.get("total_tokens")
            window = p["info"].get("model_context_window")
            if pending and last:
                print("compacted", pending[0], "input", pending[1], "->", last, "remaining", window - total if window and total else "?")
                pending = None
    if pending:
        print("compacted", pending[0], "input", pending[1], "-> ?")
    print("window", window)
