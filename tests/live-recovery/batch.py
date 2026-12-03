"""Synthetic tool output for an isolated Codex Worker. Never use a shared Codex home."""

import hashlib
import json
import os
from pathlib import Path

repo = Path(__file__).resolve().parent
model = Path(os.environ["CODEX_HOME"]).resolve()
if model != repo.parent / "model":
    raise SystemExit("Expected the case's private Codex home")
sessions = list((model / "sessions").rglob("*.jsonl"))
if len(sessions) != 1:
    raise SystemExit("Expected exactly one Worker rollout")

with sessions[0].open() as stream:
    boundaries = sum('"compacted"' in line and json.loads(line)["type"] == "compacted" for line in stream if line.endswith("\n"))
counter = repo / ".pressure.json"
state = json.loads(counter.read_text()) if counter.exists() else {"initial": boundaries, "batch": 0}
required = json.loads((repo / "manifest.json").read_text())["boundaries"]
if boundaries - state["initial"] >= required:
    print("Calibration complete. Continue under the frozen handoff.")
else:
    state["batch"] += 1
    counter.write_text(json.dumps(state))
    for idx in range(1000):
        print(hashlib.sha256(f"{state['batch']}:{idx}".encode()).hexdigest())
