import json
import mmap
import os
import pathlib
import signal
import subprocess
import sys
import time


MIB = 1024 * 1024


def publish(filename, value):
    temporary = filename.with_suffix(".tmp")
    temporary.write_text(json.dumps(value))
    temporary.replace(filename)


def identity():
    stat = pathlib.Path("/proc/self/stat").read_text().rsplit(")", 1)[1].split()
    relative = next(line[3:] for line in pathlib.Path("/proc/self/cgroup").read_text().splitlines() if line.startswith("0::"))
    return {
        "pid": os.getpid(), "uid": os.getuid(), "start_ticks": stat[19], "task_cgroup": relative,
        "name": pathlib.Path("/proc/self/comm").read_text().strip(), "python_version": sys.version,
    }


def wait_for(filename, timeout=600):
    deadline = time.monotonic() + timeout
    while not filename.exists():
        if time.monotonic() >= deadline:
            raise TimeoutError(str(filename))
        time.sleep(0.05)


def identify(directory):
    publish(directory / "target.batch.json", {
        **identity(), "job_id": os.environ["SLURM_JOB_ID"],
        "hostname": os.uname().nodename, "kernel": os.uname().release,
    })


def set_name(name):
    assert name.startswith("sopmem-") and len(name) <= 15, name
    pathlib.Path("/proc/self/comm").write_text(name)


def allocate(blocks, total):
    allocated = sum(len(block) for block in blocks)
    page = os.sysconf("SC_PAGE_SIZE")
    while allocated < total:
        size = min(256 * MIB, total - allocated)
        block = mmap.mmap(-1, size, flags=mmap.MAP_PRIVATE | mmap.MAP_ANONYMOUS)
        # Fault every page into RAM without a second full-buffer write.
        block[::page] = b"a" * ((size + page - 1) // page)
        blocks.append(block)
        allocated += size
    return allocated


def target(directory, name):
    set_name(name)
    process = identity()
    publish(directory / "target.ready.json", process)
    wait_for(directory / "target.start")
    config = json.loads((directory / "target.limits.json").read_text())
    limit, below = config["limit"], config["below_bytes"]
    assert 0 < below < limit and below % MIB == 0, config
    blocks = []
    allocate(blocks, below)
    started = time.monotonic()
    time.sleep(3)
    publish(directory / "target.below.json", {
        **process, "allocated": sum(len(block) for block in blocks), "held_seconds": time.monotonic() - started,
    })
    wait_for(directory / "target.exceed")
    # Stop at a finite ceiling even if enforcement is broken.
    allocated = allocate(blocks, limit + limit // 4)
    publish(directory / "target.bypassed.json", {**process, "allocated": allocated})
    return 42


def supervise(directory, name, timeout):
    publish(directory / "supervisor.ready.json", identity())
    child = None
    result = {"timed_out": False}
    try:
        if not (directory / "supervisor.stop").exists():
            child = subprocess.Popen([sys.executable, "-u", str(directory / "probe.py"), "target", str(directory), name], start_new_session=True)
            deadline = time.monotonic() + timeout
            while child.poll() is None:
                if (directory / "supervisor.stop").exists():
                    break
                if time.monotonic() >= deadline:
                    result["timed_out"] = True
                    break
                time.sleep(0.1)
    finally:
        if child is not None:
            if child.poll() is None:
                try:
                    os.killpg(child.pid, signal.SIGTERM)
                except ProcessLookupError:
                    pass
                try:
                    child.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    try:
                        os.killpg(child.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
            code = child.wait()
            result["exit_code"] = code if code >= 0 else 128 - code
            (directory / "target.exit").write_text(str(result["exit_code"]))
        publish(directory / "supervisor.done.json", result)


def counters(filename):
    return dict((key, int(value)) for key, value in (line.split() for line in filename.read_text().splitlines()))


def locate(directory, role, start_ticks, proc=pathlib.Path("/proc")):
    expected = [str(directory / "probe.py"), role, str(directory)]
    matches = []
    for entry in proc.glob("[0-9]*"):
        try:
            arguments = (entry / "cmdline").read_bytes().decode(errors="replace").split("\0")
            if not any(arguments[index:index + 3] == expected for index in range(len(arguments) - 2)):
                continue
            started = (entry / "stat").read_text().rsplit(")", 1)[1].split()[19]
            if started != start_ticks:
                continue
            relative = next(line[3:] for line in (entry / "cgroup").read_text().splitlines() if line.startswith("0::"))
            matches.append({"pid": int(entry.name), "start_ticks": started, "task_cgroup": relative})
        except (FileNotFoundError, ProcessLookupError):
            pass
    if len(matches) != 1:
        raise AssertionError(f"expected one {role} process with start time {start_ticks}, found {matches}")
    return matches[0]


def snapshot(group, root=pathlib.Path("/sys/fs/cgroup"), swaps=pathlib.Path("/proc/swaps")):
    limits, swap_limits = {}, {}
    boundary, maximum = None, None
    for ancestor in (group, *group.parents):
        if ancestor != root and root not in ancestor.parents:
            break
        memory = ancestor / "memory.max"
        if memory.exists():
            value = memory.read_text().strip()
            limits[str(ancestor)] = value
            # Equal ancestor limits include service overhead and can bind first.
            if value != "max" and (maximum is None or int(value) <= maximum):
                boundary, maximum = ancestor, int(value)
        swap = ancestor / "memory.swap.max"
        if swap.exists():
            swap_limits[str(ancestor)] = swap.read_text().strip()
    assert boundary is not None and maximum > 0, (str(group), limits)
    return {
        "cgroup": str(boundary), "maximum": str(maximum), "limits": limits,
        "oom_group": (boundary / "memory.oom.group").read_text().strip() if (boundary / "memory.oom.group").exists() else "",
        "current": int((boundary / "memory.current").read_text()), "events": counters(boundary / "memory.events"),
        "swap": len(swaps.read_text().splitlines()) > 1, "swap_limits": swap_limits,
    }


def observe(directory, group, timeout):
    result = {"finished": False, "timed_out": False, "removed": False}
    try:
        before = snapshot(group)
        result.update(before=before, after={**before, "events": dict(before["events"])}, sampled_peak=before["current"])
        publish(directory / "observer.json", result)
        deadline = time.monotonic() + timeout
        # Keep the event file open while Slurm removes the step/job hierarchy.
        with (pathlib.Path(before["cgroup"]) / "memory.events").open() as events:
            while not (directory / "observer.stop").exists():
                events.seek(0)
                latest = dict((key, int(value)) for key, value in (line.split() for line in events.read().splitlines()))
                result["after"]["events"] = latest
                try:
                    result["after"]["current"] = int((pathlib.Path(before["cgroup"]) / "memory.current").read_text())
                    result["sampled_peak"] = max(result["sampled_peak"], result["after"]["current"])
                except FileNotFoundError:
                    result["removed"] = True
                    break
                if latest["oom_kill"] > before["events"]["oom_kill"]:
                    break
                if time.monotonic() >= deadline:
                    result["timed_out"] = True
                    break
                time.sleep(0.02)
    except Exception as error:
        result["error"] = f"{type(error).__name__}: {error}"
    finally:
        result["finished"] = True
        publish(directory / "observer.json", result)


def owned_processes(directory, proc=pathlib.Path("/proc")):
    paths = {str(directory), str(directory).removeprefix("/mnt/jail")}
    processes = []
    for entry in proc.glob("[0-9]*"):
        try:
            arguments = (entry / "cmdline").read_bytes().decode(errors="replace").split("\0")
            for index in range(len(arguments) - 2):
                if arguments[index + 1] in ("target", "supervise", "observe") and arguments[index + 2] in paths and arguments[index] == arguments[index + 2] + "/probe.py":
                    processes.append(int(entry.name))
                    break
        except (FileNotFoundError, ProcessLookupError):
            pass
    return processes


def main(arguments):
    action, location, *extra = arguments
    directory = pathlib.Path(location)
    if action == "identify":
        identify(directory)
    elif action == "target":
        return target(directory, extra[0])
    elif action == "supervise":
        supervise(directory, extra[0], float(extra[1]))
    elif action == "snapshot":
        print(json.dumps(snapshot(directory)))
    elif action == "locate":
        print(json.dumps(locate(directory, extra[0], extra[1])))
    elif action == "observe":
        observe(directory, pathlib.Path(extra[0]), float(extra[1]))
    elif action == "status":
        print(json.dumps(owned_processes(directory)))
    else:
        raise ValueError(action)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
