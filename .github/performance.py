"""Compare the same Go benchmarks on two revisions of Kestrel."""
import os
import statistics
import subprocess
import sys
from pathlib import Path

PAYLOAD = {"Proxy": "upstream-B/op", "Home": "response-B/op", "Login": "response-B/op",
           "Chat": "response-B/op", "Coach": "response-B/op"}
ROUNDS = 7


def sample(binary):
    output = subprocess.check_output([
        binary, "-test.run=^$", "-test.bench=^BenchmarkGateway$",
        "-test.cpu=1", "-test.benchmem", "-test.benchtime=300ms",
    ], text=True)
    print(output, flush=True)
    result = {}
    for line in output.splitlines():
        if not line.startswith("BenchmarkGateway/"):
            continue
        name, _, *fields = line.split()
        case = name.split("/")[1]
        metrics = dict(zip(fields[1::2], map(float, fields[::2]), strict=True))
        for unit in ("ns/op", PAYLOAD[case], "B/op", "allocs/op"):
            value = metrics[unit]
            if not 0 < value < float("inf"):
                raise ValueError(line)
            result[case, unit] = value
    if len(result) != 4 * len(PAYLOAD):
        raise ValueError("Incomplete benchmark output")
    return result


def compare(base, candidate):
    rows = ["## Gateway benchmarks", "Median of seven runs. Negative changes are improvements.",
            "", "| Case | Metric | Base | Candidate | Change | Result |",
            "|---|---|---:|---:|---:|---|"]
    failed = False
    for case, unit in sorted(base[0]):
        before, after = ([run[case, unit] for run in runs] for runs in (base, candidate))
        a, b = statistics.median(before), statistics.median(after)
        change = (b - a) / a
        if unit == "ns/op":
            # Require a repeatable slowdown, even on a noisy shared runner.
            bad = change > .25 and sum(y > x * 1.25 for x, y in zip(before, after)) >= 6
        elif unit == PAYLOAD[case]:
            bad = len(set(before)) != 1 or len(set(after)) != 1 or change > .05
        else:
            bad = False
        failed |= bad
        rows.append(f"| {case} | {unit} | {a:g} | {b:g} | {change:+.2%} | {'FAIL' if bad else ''} |")
    rows.extend(["", "Fails on variable payloads, payload growth over 5%, or a slowdown over 25% "
                 "in both the median and at least six pairs. Allocations are informational."])
    return "\n".join(rows), failed


if __name__ == "__main__":
    binaries = sys.argv[1:]
    runs = [[], []]
    for i in range(ROUNDS):
        for j in (i % 2, 1 - i % 2):
            runs[j].append(sample(binaries[j]))
    report, failed = compare(*runs)
    print(report)
    if "GITHUB_STEP_SUMMARY" in os.environ:
        with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a") as summary:
            print(report, file=summary)
    sys.exit(failed)
