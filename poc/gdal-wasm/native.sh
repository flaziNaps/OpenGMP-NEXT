#!/usr/bin/env bash
set -eu
base=$PWD/.lab/sys/usr
export LD_LIBRARY_PATH="$base/lib:$base/lib/x86_64-linux-gnu:$base/lib/x86_64-linux-gnu/blas:$base/lib/x86_64-linux-gnu/lapack"
export GDAL_DATA="$base/share/gdal" PROJ_DATA="$base/share/proj"
exec "$base/bin/$1" "${@:2}"
