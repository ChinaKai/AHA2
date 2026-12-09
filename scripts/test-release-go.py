#!/usr/bin/env python3
"""Run the root Go suite with long packages sharded, or shard one Go package."""

import argparse
from collections import Counter
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import tempfile
import time


ROOT = Path(__file__).resolve().parent.parent
RELEASE_SHARDS = {"knowledgevault": 8, "app": 4, "httpapi": 4, "store": 4}
VAULT_SCALE_TEST = "TestExportHandlesAcceptanceScale"
RUN = re.compile(r"^=== RUN\s+(\w+)$")
RESULT = re.compile(r"^--- (PASS|FAIL|SKIP): (\w+) \(")


def report(message):
    print(message, flush=True)


class Runner:
    def __init__(self, temporary, logs):
        self.temporary = temporary
        self.logs = logs
        self.running = {}
        self.statuses = {}
        self.finished = {}

    def artifact(self, name, extension):
        return self.logs / f"{name}.{extension}"

    def start(self, name, command, directory=ROOT, **environment):
        temp = self.temporary / name
        temp.mkdir(parents=True)
        self.artifact(name, "log").parent.mkdir(parents=True, exist_ok=True)
        # A nonempty whitespace value also overrides GOFLAGS saved by go env -w.
        env = dict(os.environ, GOFLAGS=" ", PWD=str(directory), **environment)
        env.update(TMPDIR=str(temp), GOTMPDIR=str(temp))
        with self.artifact(name, "log").open("wb") as log:
            process = subprocess.Popen(
                command, cwd=directory, env=env, stdout=log, stderr=subprocess.STDOUT,
                start_new_session=True,
            )
        self.running[name] = (process, time.monotonic())

    def finish(self, name, status):
        process, started = self.running.pop(name)
        if status:
            self.signal_group(process, signal.SIGKILL)
        if status < 0:
            status = 128 - status
        self.artifact(name, "exit").write_text(f"{status}\n")
        self.finished[name] = time.monotonic()
        report(f"{name}: exit={status} wall={self.finished[name] - started:.2f}s")
        self.statuses[name] = status

    def wait(self, names):
        while any(name not in self.statuses for name in names):
            for name, (process, _) in list(self.running.items()):
                status = process.poll()
                if status is not None:
                    self.finish(name, status)
            if any(name not in self.statuses for name in names):
                time.sleep(0.1)
        return {name: self.statuses[name] for name in names}

    def read_output(self, name):
        status = self.wait([name])[name]
        if status:
            raise RuntimeError(f"{name} failed (exit {status})")
        return self.artifact(name, "log").read_text(encoding="utf-8").splitlines()

    def output(self, name, command, directory=ROOT, **environment):
        self.start(name, command, directory, **environment)
        return self.read_output(name)

    @staticmethod
    def signal_group(process, signum):
        try:
            os.killpg(process.pid, signum)
        except ProcessLookupError:
            pass

    def stop(self):
        for process, _ in self.running.values():
            self.signal_group(process, signal.SIGKILL)
        for name, (process, _) in list(self.running.items()):
            self.finish(name, process.wait())


def inventory(lines, prefixes):
    return [line for line in lines if line.startswith(prefixes) and re.fullmatch(r"\w+", line)]


def split_tests(names, shard_count, is_vault):
    groups = []
    remaining = list(names)
    if is_vault and shard_count > 1 and VAULT_SCALE_TEST in remaining:
        remaining.remove(VAULT_SCALE_TEST)
        groups.append([VAULT_SCALE_TEST])
        shard_count -= 1
    groups.extend(remaining[offset::shard_count] for offset in range(shard_count))
    return [group for group in groups if group]


def verify_execution(name, log, expected):
    started = Counter()
    finished = Counter()
    outcomes = Counter()
    with log.open(encoding="utf-8", errors="replace") as lines:
        for line in lines:
            if match := RUN.match(line):
                started[match[1]] += 1
            if match := RESULT.match(line):
                outcome, test_name = match.groups()
                finished[test_name] += 1
                outcomes[outcome] += 1
    for action, actual in (("started", started), ("finished", finished)):
        if actual != expected:
            report(f"{name}: {action} coverage mismatch; "
                   f"missing={dict(expected - actual)} extra={dict(actual - expected)}")
    report(f"{name}: started={sum(started.values())} passed={outcomes['PASS']} "
           f"skipped={outcomes['SKIP']} failed={outcomes['FAIL']}")
    return started == finished == expected and not outcomes["FAIL"]


def start_shards(runner, name, package_dir, binary, shard_count, timeout, test_env):
    tests = inventory(runner.read_output(f"{name}/list-tests"), ("Test",))
    if not binary.is_file():
        raise RuntimeError(f"{name} did not produce a test binary")
    # The default suite also runs examples and seed inputs of fuzz tests.
    extras = inventory(runner.output(f"{name}/list-examples-fuzz", [
        str(binary), "-test.list", "^(Example|Fuzz)",
    ], package_dir, **test_env), ("Example", "Fuzz"))

    expected = Counter(tests + extras)
    if not expected or len(expected) != len(tests) + len(extras):
        raise RuntimeError("top-level test inventory is empty or contains duplicate names")
    groups = split_tests(tests + extras, min(shard_count, len(expected)),
                         Path(package_dir) == ROOT / "internal/knowledgevault")
    if Counter(name for group in groups for name in group) != expected:
        raise RuntimeError("shard coverage differs from the discovered test inventory")
    report(f"{name}: coverage verified; {len(tests)} tests, {len(extras)} examples/fuzz targets, "
           f"{len(groups)} shards, no missing or duplicate names")

    # Keep the total t.Parallel slots near the default for one package.
    procs = os.environ.get("GOMAXPROCS", "")
    cpu_count = int(procs) if procs.isdecimal() and int(procs) else len(os.sched_getaffinity(0))
    parallel = str(max(1, cpu_count // len(groups)))
    shards = {}
    for number, group in enumerate(groups, 1):
        shard = f"{name}/shard-{number:02}"
        runner.artifact(shard, "tests").write_text("\n".join(group) + "\n", encoding="utf-8")
        pattern = "^(" + "|".join(group) + ")$"
        runner.start(shard, [str(binary), "-test.run", pattern, "-test.count=1", "-test.parallel", parallel,
                             "-test.timeout", timeout, "-test.v"], package_dir, **test_env)
        shards[shard] = Counter(group)
    return shards


def run_suite(runner, go, package, shard_count, timeout):
    targets = [package] if package else [f"./internal/{name}" for name in RELEASE_SHARDS]
    package_info = runner.output(
        "shard-packages", [go, "list", "-f", '{{.ImportPath}}{{"\\t"}}{{.Dir}}', *targets],
    )
    if len(package_info) != len(targets):
        raise RuntimeError("each shard target must resolve to exactly one Go package")
    packages = dict(row.split("\t", 1) for row in package_info)
    goroot, = runner.output("goroot", [go, "env", "GOROOT"])
    test_env = {"PATH": str(Path(goroot) / "bin") + os.pathsep + os.environ.get("PATH", os.defpath)}

    jobs = []
    if package is None:
        root_packages = runner.output("root-packages", [go, "list", "./..."])
        if not packages.keys() <= set(root_packages):
            raise RuntimeError("could not identify all shard targets in the root Go suite")
        ordinary = [path for path in root_packages if path not in packages]
        runner.start("other-packages", [go, "test", "-count=1", "-timeout", timeout, *ordinary])
        jobs.append("other-packages")
        report(f"root package coverage: {len(root_packages)} packages "
               f"({len(ordinary)} ordinary, {len(packages)} sharded)")

    prepared = []
    for import_path, directory in packages.items():
        name = Path(directory).name
        binary = runner.temporary / f"{name}.test"
        started = time.monotonic()
        # -o saves the same binary go test uses for discovery, without a second link.
        runner.start(f"{name}/list-tests", [
            go, "test", "-list", "^Test", "-o", str(binary), "-count=1", "-timeout", timeout, import_path,
        ])
        prepared.append((name, directory, binary, started))

    branches = []
    for name, directory, binary, started in prepared:
        count = shard_count or (RELEASE_SHARDS[name] if package is None else 8)
        shards = start_shards(runner, name, directory, binary, count, timeout, test_env)
        branches.append((name, shards, started))

    statuses = {}
    coverage = []
    for name, shards, started in branches:
        statuses.update(runner.wait(shards))
        ended = max(runner.finished[shard] for shard in shards)
        report(f"{name}: shard branch wall={ended - started:.2f}s (compile, discovery and tests)")
        coverage.extend(verify_execution(shard, runner.artifact(shard, "log"), names)
                        for shard, names in shards.items())

    statuses.update(runner.wait(jobs))
    if jobs:
        with runner.artifact("other-packages", "log").open(encoding="utf-8", errors="replace") as log:
            for line in log:
                if line.partition("\t")[0].rstrip() in {"ok", "?", "FAIL"}:
                    print(line, end="")
    return all(coverage) and not any(statuses.values())


def positive_int(value):
    number = int(value)
    if number < 1:
        raise argparse.ArgumentTypeError("must be at least 1")
    return number


def interrupted(signum, _frame):
    raise SystemExit(128 + signum)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--package", help="shard only this Go package (default: run the root suite)")
    parser.add_argument("--shards", type=positive_int, help="override shard count (standalone default: 8)")
    parser.add_argument("--timeout", default="20m", help="Go test timeout per package/shard (default: 20m)")
    parser.add_argument("--log-dir", type=Path, help="existing directory under which to retain all run logs")
    args = parser.parse_args()
    if args.package is not None and (not args.package or args.package.startswith("-")):
        parser.error("--package requires a Go package path")
    go = shutil.which(os.environ.get("GO_BIN", "go"))
    if go is None:
        parser.error("Go executable not found; check GO_BIN or PATH")
    go = os.path.abspath(go)

    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    started = time.monotonic()
    ok = False
    log_parent = args.log_dir or os.environ.get("TMPDIR")
    logs = Path(tempfile.mkdtemp(prefix="aha2-go-logs-", dir=log_parent)).resolve()
    try:
        with tempfile.TemporaryDirectory(prefix="aha2-go-work-", dir=os.environ.get("TMPDIR")) as temporary:
            runner = Runner(Path(temporary).resolve(), logs)
            try:
                ok = run_suite(runner, go, args.package, args.shards, args.timeout)
            finally:
                runner.stop()
    except (OSError, RuntimeError, ValueError) as error:
        report(str(error))
    finally:
        if args.log_dir or not ok:
            report(f"logs and exit codes: {logs}")
        else:
            shutil.rmtree(logs)
        report(f"release Go tests: {'PASS' if ok else 'FAIL'} wall={time.monotonic() - started:.2f}s")
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
