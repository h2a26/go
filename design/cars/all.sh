#!/bin/sh
# all.sh [MODEL...]: draws every model in models.json (or the ones named), in every colour and view, into
# out/<model>/<view>-<colour>.png. Four Chrome processes at a time; about a minute per 50 pictures.
set -eu
cd "$(dirname "$0")"
python3 -I - "$@" <<'P' | xargs -P 4 -n 4 ./render.sh
import json, sys, urllib.parse
m = json.load(open("models.json")); want = set(sys.argv[1:])
for mod in m["models"]:
    if want and mod["id"] not in want: continue
    shape = urllib.parse.quote(json.dumps(mod["shape"], separators=(",", ":")), safe="")
    for view, v in m["views"].items():
        for name, hexc in m["colours"].items():
            p = f"view={view}&col={hexc}&half={v['half']}&shape={shape}" + (f"&shadow={v['shadow']}" if "shadow" in v else "")
            print(f"{mod['id']}/{view}-{name}.png", v["w"], v["h"], p)
P
