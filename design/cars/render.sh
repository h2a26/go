#!/bin/sh
# render.sh OUT WIDTH HEIGHT PARAMS: draws OUT (a .png path under out/) on a transparent background, with the local Chrome.
set -eu
cd "$(dirname "$0")"
d="${TMPDIR:-/tmp}/go-cars-$$"; mkdir -p "$(dirname "out/$1")"
"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new --user-data-dir="$d" --no-first-run --hide-scrollbars \
  --default-background-color=00000000 --force-device-scale-factor=1 --window-size="$2,$3" --timeout=8000 \
  --screenshot="$PWD/out/$1" "file://$PWD/car.html#w=$2&h=$3&$4" 2>/dev/null >/dev/null
rm -rf "$d"
