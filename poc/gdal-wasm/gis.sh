#!/usr/bin/env bash
set -euo pipefail
if [[ ${2-} != inside ]]; then
    export GISBASE=$PWD/.lab/sys/usr/lib/grass83 GRASS_PROJSHARE=$PWD/.lab/sys/usr/share/proj
    export HOME=$PWD/.lab/grasshome GRASS_MESSAGE_FORMAT=plain
    mkdir -p "$HOME"
    exec ./native.sh grass --tmp-location EPSG:32611 --exec bash gis.sh "$1" inside
fi
g.proj -g
for name in dem native web wasi docker container; do
    path=.lab/$1/$name/S-0.tif
    if [[ $name == dem ]]; then path=.lab/fixtures/S.tif; fi
    r.in.gdal --quiet input="$path" output="$name"
    g.region raster="$name"
    echo "$name"
    r.info -gr map="$name"
    r.univar -g map="$name" | grep -E '^(n|null_cells)='
done
r.what map=dem,native,web,wasi,docker,container coordinates=255015,4194985,258015,4191985,270375,4179625,282015,4167985
