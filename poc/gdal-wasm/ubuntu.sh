#!/usr/bin/env bash
set -euo pipefail
mkdir -p .lab/debs .lab/sys
fetch_deb() {
    local sha=$1 path=$2 file=.lab/debs/${2##*/}
    if ! echo "$sha  $file" | sha256sum --check --status 2>/dev/null; then
        curl -fsSL --retry 2 --max-time 150 "https://archive.ubuntu.com/ubuntu/$path" -o "$file" || return 1
    fi
    echo "$sha  $file" | sha256sum --check
}
export -f fetch_deb
xargs -n 2 -P 5 bash -c 'fetch_deb "$@"' _ <ubuntu.lock
while read -r sha path; do
    dpkg-deb -x ".lab/debs/${path##*/}" .lab/sys
done <ubuntu.lock
