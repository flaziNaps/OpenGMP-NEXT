#!/usr/bin/env bash
set -euo pipefail
# 从当前仓库锁定的 Moby 默认规则移除与 Runtime 相同的系统调用。
profile=$(go env GOPATH)/pkg/mod/github.com/moby/profiles/seccomp@v0.3.0/default.json
echo "6416b47770785a41ac59073cdc77d9fe98517df2799dc83ef207e622de3053f6  $profile" | sha256sum -c
python3 - "$profile" <<'PY'
from pathlib import Path
import json,sys
profile = json.load(open(sys.argv[1]))
for rule in profile["syscalls"]:
    rule["names"] = [n for n in rule["names"] if n != "fallocate" and not n.startswith("io_uring_")]
Path(".lab/seccomp.json").write_text(json.dumps(profile))
source = Path("../../internal/compute/runtime/sandbox_linux.go").read_text()
Path(".lab/guard.py").write_text(source.split("const guard = `")[1].split("`")[0])
PY
dir=$(mktemp -d .lab/image.XXXXXX)
mkdir -p "$dir/lib" "$dir/extension-gdal-standalone-wasi/dist"
cp -p .lab/sys/usr/bin/gdaldem .lab/wasmtime wasi.sh "$dir/"
cp -r .lab/extension-gdal-standalone-wasi/dist/{gdal.wasm,data} "$dir/extension-gdal-standalone-wasi/dist/"
cp -r .lab/sys/usr/share/{gdal,proj} "$dir/"
cp -r .lab/cache "$dir/"
printf '[cache]\ndirectory = "/opt/cache"\n' >"$dir/cache.toml"
# Python 基镜像使用 musl。独立调用可信 Ubuntu 二进制配套的动态加载器与共享库。
base=$PWD/.lab/sys/usr/lib
LD_LIBRARY_PATH="$base:$base/x86_64-linux-gnu" ldd "$dir/gdaldem" "$dir/wasmtime" >.lab/ldd
! grep 'not found' .lab/ldd || exit 1
awk '$2=="=>" && $3 ~ /^\// {print $3}' .lab/ldd |sort -u |while read -r path; do
    cp -L "$path" "$dir/lib/"
done
cp -L /lib64/ld-linux-x86-64.so.2 "$dir/lib/"
(cd "$dir" && sha256sum lib/* gdaldem wasmtime extension*/dist/gdal.wasm >SHA256SUMS)
cp "$dir/SHA256SUMS" .lab/image.sha256
timeout 240 docker build --network=none --iidfile "$dir/id" -f Dockerfile "$dir"
cp "$dir/id" .lab/image.id
docker image inspect "$(cat .lab/image.id)" --format '{{.Id}} {{.Size}} {{json .RepoDigests}}'
