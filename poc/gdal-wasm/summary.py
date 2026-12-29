"""保留每次观测值，另外汇总首轮和后续样本。"""
import json
from pathlib import Path
import statistics
import sys

from fixtures import DATA, LAB, SIZES, digest

root = LAB/sys.argv[1]
summary = dict(run_id=root.name, tool="terrain.slope", version="0.1",
               options="slope -of GTiff -b 1 -alg Horn -s 1", unit="degree", edges=False,
               nodata=-9999, inputs=json.loads((DATA/"manifest.json").read_text()),
               image_id=(root/"image.id").read_text().strip(), routes={})
raw = []
for route in ("native", "web", "wasi", "docker", "container"):
    folder = root/route
    rows = [json.loads(s) for s in (folder/"runs.jsonl").read_text().splitlines()]
    raw.extend(rows)
    if route != "web":
        raw.extend(json.loads(s) for s in (folder/"controls.jsonl").read_text().splitlines())
    stats = summary["routes"][route] = {}
    for key in SIZES:
        group = [r for r in rows if r["key"] == key]
        first = group[0]
        repeats = [r["seconds"] for r in group[1:]]
        peaks = [r["rss_kib"]*1024 if "rss_kib" in r else r["cgroup_peak"] for r in group]
        peak = max((v for v in peaks if v is not None), default=0)/2**20 or None
        times = [statistics.median(repeats), min(repeats), max(repeats)] if repeats else []
        stats[key] = dict(first_s=first["seconds"], next_median_min_max_s=times,
                          peak_mib=peak, n=len(group), max=first["check"]["max"],
                          rmse=first["check"]["rmse"])
        print(route, key, *(round(x, 3) for x in [first["seconds"], *times]),
              round(peak, 1) if peak else "-", first["check"]["max"], first["check"]["rmse"])
summary["artifacts"] = {str(p):dict(bytes=p.stat().st_size, sha256=digest(p)) for p in (
    LAB/"sys/usr/bin/gdaldem", LAB/"sys/usr/lib/x86_64-linux-gnu/libgdal.so.34",
    LAB/"sys/usr/lib/x86_64-linux-gnu/libproj.so.25", LAB/"wasmtime",
    LAB/"extension-gdal-standalone-wasi/dist/gdal.wasm",
    LAB/"chrome/chrome-headless-shell-linux64/chrome-headless-shell",
    root/"web/offline.png", *sorted(Path("web/dist").glob("**/*.*")))}
(root/"summary.json").write_text(json.dumps(summary,indent=2)+"\n")
(root/"observations.jsonl").write_text("".join(json.dumps(row,separators=(",",":"))+"\n" for row in raw))
