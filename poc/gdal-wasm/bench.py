"""一次一个进程和独立副本，输出关闭后才计算摘要和对照。"""
import json
import os
import shutil
import subprocess as sp
import sys
import time
import re
from pathlib import Path

import rasterio as rio

from fixtures import DATA, LAB, PLANES, SIZES, digest, guard
from validate import check_input, negatives, require, verify

OPTIONS = "-of GTiff -b 1 -alg Horn -s 1".split()
LIMIT = 64 << 20


def command(route, src, out):
    if route == "native":
        return ["./native.sh", "gdaldem", "slope", src, out, *OPTIONS]
    args = ["slope", "/inputs/dem.tif", "/outputs/slope.tif", *OPTIONS]
    if route == "wasi":
        return ["./wasi.sh", src.parent, out.parent, *args]
    if route == "docker":
        return ["/bin/sh", "/opt/wasi.sh", "/inputs", "/outputs", *args]
    return ["/opt/lib/ld-linux-x86-64.so.2", "--library-path", "/opt/lib",
            "/opt/gdaldem", *args]


def process(cmd, log, cancel):
    # 由小型独立进程派生目标，避免把校验器 fork 时的 RSS 带进高水位。
    usage = log.with_suffix(".usage")
    measure = ["/usr/bin/time", "-o", usage, "-f", "%M %U %S"]
    start = time.monotonic()
    with log.open("w") as f:
        result = sp.run([*measure, "timeout", "-s", "KILL", ".05" if cancel else "300",
                         *cmd], stdout=f, stderr=sp.STDOUT)
    elapsed = time.monotonic()-start
    rss, user, system = usage.read_text().splitlines()[-1].split()
    return dict(exit=result.returncode, seconds=elapsed, rss_kib=int(rss),
                cpu=float(user)+float(system))


def docker(*args):
    return sp.check_output(["docker", *args], text=True, timeout=30).strip()


def container(cmd, src, out, log, limit, mode):
    tmp = "rw,noexec,nosuid,nodev,mode=1777,size="
    out.touch(exist_ok=False)
    out.chmod(0o666)
    mem = (2000000000 if mode == "cold-2GB" else 1000000000) // 4096 * 4096
    image = (log.parent.parent/"image.id").read_text().strip()
    args = ["create", "--pull=never", "--user=65532:65532", "--network=none",
            "--ipc=private", "--cgroupns=private", "--read-only", "--cap-drop=ALL",
            "--security-opt=no-new-privileges", "--security-opt=apparmor=docker-default",
            "--security-opt=seccomp=.lab/seccomp.json", "--cpus=1",
            f"--memory={mem}", f"--memory-swap={mem}", "--pids-limit=128",
            "--ulimit=core=0:0", f"--ulimit=fsize={limit}:{limit}",
            "--log-driver=local", "--log-opt=max-size=1048576", "--log-opt=max-file=2",
            "--log-opt=compress=false", "--tmpfs=/workspace:"+tmp+str(LIMIT),
            "--tmpfs=/tmp:"+tmp+str(16 << 20), "--shm-size=16777216",
            "--mount", f"type=bind,src={src.parent.resolve()},dst=/inputs,readonly,bind-recursive=disabled",
            "--mount", f"type=bind,src={out.resolve()},dst=/outputs/slope.tif,bind-recursive=disabled",
            "-w", "/workspace", "--no-healthcheck", "--entrypoint=/usr/local/bin/python3",
            "--label=org.opengmp.poc02a="+log.parent.parent.name]
    if mode.startswith("cold"):
        args.append("--env=CACHE=cache=n")
    args += [image, "-I", "-B", "-c", (LAB/"guard.py").read_text(),
             "1", str(mem), "128", str(LIMIT), "16777216", str(limit), *cmd]
    start = time.monotonic()
    cid = docker(*args)
    require(len(cid) == 64 and docker("inspect", "-f", "{{.Image}}", cid) == image, "容器身份")
    log.with_suffix(".id").write_text(cid)
    cg = Path("/sys/fs/cgroup/system.slice") / ("docker-"+cid+".scope")
    peak = cpu = None
    stopped = False
    try:
        docker("start", cid)
        wait = sp.Popen(["docker", "wait", cid], stdout=sp.PIPE, text=True)
        while wait.poll() is None:
            try:
                peak = int((cg/"memory.peak").read_text())
                cpu = int((cg/"cpu.stat").read_text().split()[1])/1e6
            except (OSError, ValueError):
                pass
            if time.monotonic()-start > 300 or mode.startswith("cancel"):
                docker("stop", "--time=2", cid)
                stopped = True
                break
            time.sleep(.05)
        code = int(wait.communicate(timeout=20)[0])
        elapsed = time.monotonic()-start
        state = json.loads(docker("inspect", "-f", "{{json .State}}", cid))
        require(not state["Running"] and code == state["ExitCode"], "退出状态")
        with log.open("w") as f:
            sp.run(["docker", "logs", cid], stdout=f, stderr=sp.STDOUT, check=True, timeout=20)
    finally:
        if docker("inspect", "-f", "{{.State.Running}}", cid) == "true":
            docker("stop", "--time=2", cid)
        docker("rm", cid)
        require(not docker("ps", "-aq", "--no-trunc", "--filter=id="+cid), "容器未移除")
    return dict(exit=code, seconds=elapsed, cgroup_peak=peak, cpu=cpu,
                oom=state["OOMKilled"], stopped=stopped, removed=True, fsize=limit, memory=mem)


def run(folder, route, key, sample, mode="matrix"):
    guard()
    file = f"{key}-{sample}" if mode == "matrix" else mode
    work = folder / route / (file+".work")
    src, out = work/"in/dem.tif", work/"out/slope.tif"
    log = work.parent / (file+".log")
    src.parent.mkdir(parents=True)
    out.parent.mkdir()
    if mode == "invalid":
        src.write_bytes(b"invalid")
    else:
        shutil.copyfile(DATA/(key+".tif"), src)
        with rio.open(src) as d:
            check_input(d)
    sha = digest(src)
    src.chmod(0o444)
    src.parent.chmod(0o555)
    cmd = command(route, src, out)
    if route in ("docker", "container"):
        limit = LIMIT if mode == "default-M" else max(LIMIT, src.stat().st_size + (1 << 20))
        stats = container(cmd, src, out, log, limit, mode)
    else:
        stats = process(cmd, log, mode == "cancel")
    require(sha == digest(src), "输入被改变")
    others = [p.name for p in out.parent.iterdir() if p != out]
    stats.update(key=key, sample=sample, mode=mode, input=sha, extra_files=others,
                 log=log.name, bytes=out.stat().st_size if out.exists() else 0)
    if out.exists():
        path = out.rename(work.parent / (file+".tif"))
        stats.update(file=path.name, sha256=digest(path))
        if not stats["exit"] and mode == "matrix":
            ref = folder/"native"/(key+"-0.tif") if route != "native" else None
            stats["check"] = verify(key, path, ref)
    src.parent.chmod(0o755)
    src.unlink()
    src.parent.rmdir()
    if not others:
        out.parent.rmdir()
        work.rmdir()
    stats.update(route=route, run_id=folder.name)
    print(route, file, round(stats["seconds"], 3), stats["exit"],
          stats.get("check", {}).get("passed"), flush=True)
    name = "runs.jsonl" if mode == "matrix" else "controls.jsonl"
    with (work.parent/name).open("a") as f:
        print(json.dumps(stats), file=f)
    if mode == "matrix":
        require(not others and stats.get("check", {}).get("passed"), str(log))
    elif mode in ("invalid", "cancel-XL") or (mode == "cancel" and route in ("native", "wasi")):
        require(stats["exit"] != 0, str(log))


if __name__ == "__main__":
    require(re.fullmatch(r"[a-zA-Z0-9_-]+", sys.argv[1]), "运行标识")
    folder = LAB / sys.argv[1]
    for route in sys.argv[2:] or ["native", "wasi", "docker", "container"]:
        require(route in ("native", "wasi", "docker", "container"), "路线")
        (folder/route).mkdir(parents=True)
        for key in [*PLANES, *SIZES]:
            for i in range(4 if key in ("S", "M") else 1):
                run(folder, route, key, i)
            if key == "hole" and route == "native":
                negatives(folder/route, folder/route/"hole-0.tif")
        if route == "docker":
            run(folder, route, "S", 0, "cold")
        if route in ("docker", "container"):
            run(folder, route, "M", 0, "default-M")
        run(folder, route, "S", 0, "invalid")
        run(folder, route, "L", 0, "cancel")
        if route in ("docker", "container"):
            run(folder, route, "XL", 0, "cancel-XL")
        if route == "docker":
            run(folder, route, "S", 0, "cold-2GB")
