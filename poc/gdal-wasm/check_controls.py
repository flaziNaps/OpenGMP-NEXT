"""验证异常路径和 GIS 交接，不将被取消、截断或零字节输出交付。"""
import json
import sys

import rasterio as rio

from fixtures import LAB, digest
from validate import require, verify


def controls(root):
    web = json.loads((root/"web/network.json").read_text())
    require(web["passed"] and web["cutAfter"] >= 6 and len(web["controls"]) == 4, "浏览器记录")
    require((root/"web/offline.png").stat().st_size and
            digest(root/"web/recover.tif") == digest(root/"web/S-0.tif"), "取消后恢复")
    gis = (root/"grass.txt").read_text().splitlines()
    for line, n in [("srid=EPSG:32611", 1), ("north=4195000", 6), ("south=4164280", 6),
                    ("west=255000", 6), ("east=285720", 6), ("ewres=30", 6), ("nsres=30", 6),
                    ("null_cells=4092", 5), ("null_cells=0", 1)]:
        require(gis.count(line) == n, "GRASS " + line)
    samples = [line.split("|")[3:] for line in gis if "|" in line]
    require(len(samples) == 4 and samples[0][1:] == ["*"]*5, "GRASS 边界")
    for sample, expected in zip(samples[1:], [8.197874, 11.92274, 9.691001]):
        require(len(sample) == 6 and all(abs(float(v)-expected)<1e-4 for v in sample[1:]),
                "GRASS 样点")
    result = {}
    for route in ("native", "wasi", "docker", "container"):
        folder = root/route
        rows = {r["mode"]: r for r in map(json.loads, (folder/"controls.jsonl").read_text().splitlines())}
        require(rows["invalid"]["exit"] != 0, "非法输入")
        if route in ("native", "wasi"):
            require(rows["cancel"]["exit"] in (-9, 137), "进程取消")
        else:
            require(rows["cancel-XL"]["exit"] != 0 and rows["cancel-XL"]["stopped"], "XL 取消")
            require(all(r["removed"] for r in rows.values()), "未确认移除")
            for name in ("cold", "cold-2GB", "default-M", "cancel", "cancel-XL"):
                if name not in rows:
                    continue
                r = rows[name]
                key = r["key"]
                path = folder/r["file"]
                require(digest(path) == r["sha256"], "负例文件变化")
                try:
                    check = verify(key, path, root/"native"/(key+"-0.tif"))
                    result[route+"-"+name] = check
                    passed = check["passed"]
                except (rio.errors.RasterioIOError, ValueError) as e:
                    result[route+"-"+name] = str(e)
                    passed = False
                if name == "cold-2GB":
                    require(passed and r["exit"] == 0, "冷启动加内存复测")
                if name == "default-M":
                    require(not passed, "限额负例未能复现")
    (root/"controls-check.json").write_text(json.dumps(result, indent=2)+"\n")


if __name__ == "__main__":
    controls(LAB/sys.argv[1])
    print("controls PASS")
