#!/bin/bash
# check.sh <chromium>: ends with an error unless every kind of text in check.html has its font. Its
# first page also makes the list of the fonts in /var/cache/fontconfig, which each browser would
# otherwise make for itself.
set -euo pipefail
page=$("$1" --no-sandbox --disable-gpu --dump-dom "file://$(dirname "$(readlink -f "$0")")/check.html")
grep -o '<p id="result">.*</p>' <<<"$page"
grep -q '<p id="result">fonts: ok</p>' <<<"$page"
