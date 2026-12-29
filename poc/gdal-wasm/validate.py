"""按输入网格、独立掩膜及理论值或 Native 实际文件分块验收。"""
import json
import math
import shutil
from contextlib import ExitStack

import numpy as np
import rasterio as rio

from fixtures import DATA, LAB, PLANES, SIZES, digest


def require(condition, message):
    if not condition:
        raise ValueError(message)


def check_input(d):
    t = d.transform
    require(d.driver == "GTiff" and d.dtypes == ("float32",) and d.units == ("m",)
            and d.crs and d.crs.is_projected and d.crs.linear_units_factor[1] == 1
            and d.scales == (1,) and d.offsets == (0,)
            and t.a > 0 and t.e < 0 and t.b == t.d == 0 and d.nodata == -9999,
            "输入不是规定的单波段米制 DEM")


def grid(src, dst):
    require(dst.driver == "GTiff" and dst.dtypes == ("float32",)
            and dst.shape == src.shape and dst.nodata == -9999 and dst.crs == src.crs,
            "格式、波段、尺寸、NoData 或 CRS 不符")
    for a, b in [(src.transform, dst.transform), (src.bounds, dst.bounds)]:
        require(np.allclose(a, b, rtol=0, atol=1e-8), "地理变换或范围不符")


def compare(key, output, baseline=None):
    with ExitStack() as stack:
        def read(path):
            return stack.enter_context(rio.open(path))

        src, dst = read(DATA / (key + ".tif")), read(output)
        check_input(src)
        grid(src, dst)
        ref = read(baseline) if baseline else None
        if ref:
            grid(src, ref)
        target = math.degrees(math.atan(math.hypot(*PLANES[key]))) if key in PLANES else None
        n = invalid = wrong = extra = over = ref_wrong = 0
        total = squared = 0.
        peak = -1
        worst = None
        for row in range(0, src.height, 128):
            end = min(src.height, row + 128)
            block = ((row, end), (0, src.width))
            # 用输入邻域独立构造预期，边界以无效值填充。
            z = src.read(1, window=((row-1, end+1), (-1, src.width+1)),
                         boundless=True, fill_value=-9999)
            hole = z == -9999
            mask = np.zeros((end-row, src.width), bool)
            for i in range(3):
                for j in range(3):
                    mask |= hole[i:i+end-row, j:j+src.width]
            y = dst.read(1, window=block)
            bad = y == -9999
            invalid += int(bad.sum())
            wrong += int((bad != mask).sum())
            ok = ~bad & np.isfinite(y) & (y >= 0) & (y <= 90)
            extra += int((~ok & ~bad).sum())
            ok &= ~mask
            if ref:
                x = ref.read(1, window=block)
                ref_wrong += int(((x == -9999) != mask).sum())
                ok &= x != -9999
            count = int(ok.sum())
            n += count
            if not count or (not ref and target is None):
                continue
            delta = np.abs(y[ok].astype("float64") - (x[ok] if ref else target))
            over += int((delta > 1e-4).sum())
            total += float(delta.sum())
            squared += float((delta * delta).sum())
            k = int(delta.argmax())
            if delta[k] > peak:
                peak = float(delta[k])
                i, j = np.unravel_index(np.flatnonzero(ok)[k], ok.shape)
                worst = dict(row=int(row+i), col=int(j), value=float(y[i, j]),
                             expected=float(x[i, j]) if ref else target)
        measured = n > 0 and (ref is not None or target is not None)
        rmse = math.sqrt(squared/n) if measured else None
        passed = bool(n and not (extra or wrong or over or ref_wrong)
                      and (not measured or (peak <= 1e-4 and rmse <= 1e-5)))
        return dict(passed=passed, valid=n, nodata=invalid, mask_diff=wrong,
                    reference_mask_diff=ref_wrong, invalid=extra, max=peak if measured else None,
                    mae=total/n if measured else None, rmse=rmse, worst=worst,
                    over=over if measured else None, ratio=over/n if measured else None)


def verify(key, output, native):
    result = compare(key, output, native)
    if key in PLANES and native:
        result["theory"] = compare(key, output)
        result["passed"] &= result["theory"]["passed"]
    return result


def negatives(folder, reference):
    results = {}
    for kind in ("value", "mask", "transform", "nan", "empty"):
        path = folder / (kind + ".tif")
        shutil.copyfile(reference, path)
        with rio.open(path, "r+") as d:
            if kind == "transform":
                d.transform *= rio.Affine.translation(.5, 0)
            else:
                z = d.read(1)
                if kind == "empty":
                    z.fill(-9999)
                elif kind == "mask":
                    z[0, 0] = 0
                else:
                    z[2, 2] = np.nan if kind == "nan" else z[2, 2]+1
                d.write(z, 1)
        try:
            result = compare("hole", path, reference)
            require(not result["passed"], "误收 " + kind)
            results[kind] = result
        except ValueError as e:
            if kind != "transform" or "变换" not in str(e):
                raise
            results[kind] = str(e)
    (folder / "negative.json").write_text(json.dumps(results, ensure_ascii=False, indent=2)+"\n")


if __name__ == "__main__":
    import sys
    folder = LAB / sys.argv[1]
    for route in sys.argv[2:] or ["native", "wasi", "docker", "container", "web"]:
        rows = [json.loads(line) for line in (folder / route / "runs.jsonl").read_text().splitlines()]
        expected = [(key, i) for key in [*PLANES, *SIZES] for i in range(4 if key in ("S","M") else 1)]
        require([(r["key"],r["sample"]) for r in rows] == expected, "矩阵缺项或顺序不符")
        for r in rows:
            key = r["key"]
            require(r["input"] == digest(DATA / (key+".tif")) and r["exit"] == 0, "输入或退出码不符")
            path = folder / route / r["file"]
            ref = folder / "native" / f"{key}-0.tif" if route != "native" else None
            require(r["sha256"] == digest(path) and verify(key, path, ref)["passed"], str(path))
        print(route, len(rows), "PASS")
