"""Fail closed before loading any submitted code or rules."""
import os
from pathlib import Path
import runpy
import sys


def check():
    memory, pids, temporary = map(int, sys.argv[1:4])
    cg = Path("/sys/fs/cgroup")
    status = dict(line.split(":", 1) for line in Path("/proc/self/status").read_text().splitlines())
    quota, period = (cg / "cpu.max").read_text().split()
    if not all((
        os.geteuid() != 0,
        os.getpid() == 1,
        int(status["Seccomp"]) == 2,
        int(status["NoNewPrivs"]) == 1,
        int(status["CapEff"], 16) == int(status["CapBnd"], 16) == 0,
        int((cg / "memory.max").read_text()) == memory * 1048576,
        int((cg / "memory.swap.max").read_text()) == 0,
        int((cg / "pids.max").read_text()) == pids,
        int(quota) == int(period),
        os.statvfs("/tmp").f_blocks * os.statvfs("/tmp").f_frsize <= temporary * 1048576,
        os.statvfs("/").f_flag & os.ST_RDONLY,
        os.statvfs("/input").f_flag & os.ST_RDONLY,
        set(os.listdir("/sys/class/net")) == {"lo"},
    )):
        raise ValueError()


try:
    check()
except Exception:
    sys.exit(78)

sys.path.insert(0, "/opt/afr")
runpy.run_path("/input/" + sys.argv[4], run_name="__main__")
