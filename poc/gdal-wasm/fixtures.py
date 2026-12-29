"""生成唯一一套输入，所有路线只读这些字节。"""
import hashlib
import json
import shutil
from pathlib import Path

import numpy as np
import psutil
import rasterio as rio
from rasterio.warp import reproject, Resampling

LAB = Path(".lab")
DATA = LAB / "fixtures"
SIZES = dict(S=1024, M=4096, L=8192, XL=16384)
PLANES = {f"rise{i}": (i / 10, 0) for i in (0, 1, 5, 10, 20)}
PLANES.update(north=(0, .5), hole=(.5, 1), rectangle=(.5, 1))
SOURCE = "0ef5f2cd935b20dac2bbe96e0402e1e9fc67a631b2efb9c82493e42c133fab84"


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def guard():
    if min(psutil.virtual_memory().available, shutil.disk_usage(LAB).free) < 8 << 30:
        raise RuntimeError("资源低于安全余量")


def metadata(path):
    with rio.open(path) as d:
        return dict(path=str(path), sha256=digest(path), bytes=path.stat().st_size,
                    raw=d.width*d.height*4, shape=d.shape, dtype=d.dtypes,
                    crs=d.crs.to_string(), bounds=list(d.bounds), nodata=d.nodata,
                    transform=d.transform.to_gdal(), unit=d.units,
                    compression=d.compression.value if d.compression else "none")


def generate(key):
    guard()
    n = SIZES.get(key, 17)
    dx, dy = (10, 20) if key == "rectangle" else (10, 10)
    if key in SIZES:
        dx = dy = 30
    path = DATA / (key + ".tif")
    transform = rio.transform.from_origin(255000, 4195000, dx, dy)
    with rio.open(path, "w", driver="GTiff", crs="EPSG:32611", transform=transform,
                  width=n, height=n, count=1, dtype="float32", nodata=-9999) as dst:
        dst.set_band_unit(1, "m")
        if key == "S":
            with rio.open(LAB / "source.tif") as src:
                reproject(rio.band(src, 1), rio.band(dst, 1), dst_nodata=-9999,
                          resampling=Resampling.bilinear, num_threads=1)
        elif key in PLANES:
            a, b = PLANES[key]
            y, x = np.indices((n, n))
            values = (100 + a*dx*x - b*dy*y).astype("float32")
            if key == "hole":
                values[8, 8] = -9999
            dst.write(values, 1)
        else:
            rng = np.random.default_rng(20261229)
            x = np.arange(n)
            for row in range(0, n, 128):
                y = np.arange(row, row+128)[:, None]
                z = 800 + 340*np.sin(x/50)*np.cos(y/61) + rng.normal(0, 4, (128, n))
                z[(x+y) % 3797 == 0] = -9999
                dst.write(z.astype("float32"), 1, window=((row, row+128), (0, n)))
    return metadata(path)


if __name__ == "__main__":
    if digest(LAB / "source.tif") != SOURCE:
        raise ValueError("公开源数据摘要不符")
    DATA.mkdir()
    files = {"source": metadata(LAB / "source.tif")}
    for key in [*PLANES, *SIZES]:
        files[key] = generate(key)
        print(key, files[key]["sha256"], flush=True)
    (DATA / "manifest.json").write_text(json.dumps(files, indent=2) + "\n")
