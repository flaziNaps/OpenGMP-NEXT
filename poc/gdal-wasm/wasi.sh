#!/bin/sh
set -eu
root=${ROOT:-.lab}
dist=$root/extension-gdal-standalone-wasi/dist
input=$1
output=$2
shift 2
set -- "$root/wasmtime" run -S p3=y -S inherit-network=n -S allow-ip-name-lookup=n -S tcp=n -S udp=n \
    -C "${CACHE:-cache-config=$root/cache.toml}" -W max-memory-size=536870912 \
    --dir="$input::/inputs" --dir="$output::/outputs" --dir="$dist/data/gdal::/gdal" --dir="$dist/data/proj::/proj" \
    --env GDAL_DATA=/gdal --env PROJ_DATA=/proj --env GDAL_NUM_THREADS=1 --env GDAL_CACHEMAX=64 \
    --argv0 gdaldem "$dist/gdal.wasm" "$@"
if [ "$root" = /opt ]; then
    export LD_LIBRARY_PATH=/opt/lib
fi
exec "$@"
