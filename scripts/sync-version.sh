#!/usr/bin/env bash
# Sync the plugin manifests to the VERSION file.
set -euo pipefail
cd "$(dirname "$0")/.."
v=$(tr -d '[:space:]' < VERSION)
python3 - "$v" <<'PY'
import json
import sys

for path in ("plugins/claude-code/.claude-plugin/plugin.json", "plugins/grok/plugin.json"):
    with open(path, encoding="utf-8") as f:
        data = json.load(f)
    data["version"] = sys.argv[1]
    with open(path, "w", encoding="utf-8") as f:
        json.dump(data, f, ensure_ascii=False, indent=2)
        f.write("\n")
    print(f"{path} -> {sys.argv[1]}")
PY
