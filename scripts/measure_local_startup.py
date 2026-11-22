#!/usr/bin/env python3
"""Measure readiness and RSS for a native GoDex binary with empty state."""

import argparse
import json
import math
import os
import socket
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path


def positive_int(value):
    number = int(value)
    if number <= 0:
        raise argparse.ArgumentTypeError("must be a positive integer")
    return number


def unused_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def stop(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


def measure(binary, number):
    with tempfile.TemporaryDirectory(prefix="godex-startup-") as directory:
        root = Path(directory)
        address = f"127.0.0.1:{unused_port()}"
        url = f"http://{address}/api/meta"
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        environment = {
            "HOME": str(root),
            "GODEX_HOME": str(root / "state"),
            "PATH": os.environ.get("PATH", os.defpath),
        }
        log_path = root / "serve.log"
        with log_path.open("wb") as log:
            started = time.monotonic()
            process = subprocess.Popen(
                [binary, "serve", "--addr", address],
                cwd=root, env=environment, stdout=log, stderr=subprocess.STDOUT,
            )
            try:
                while time.monotonic() - started < 20:
                    if process.poll() is not None:
                        raise RuntimeError(f"exited with {process.returncode}")
                    try:
                        with opener.open(url, timeout=0.5) as response:
                            metadata = json.load(response)
                    except (OSError, ValueError):
                        time.sleep(0.02)
                        continue
                    if not isinstance(metadata, dict) or not metadata.get("version"):
                        raise RuntimeError("/api/meta response lacks a version")
                    elapsed = (time.monotonic() - started) * 1000
                    rss = int(subprocess.check_output(
                        ["ps", "-o", "rss=", "-p", str(process.pid)], text=True, timeout=5
                    ).strip())
                    return {"ready_ms": elapsed, "rss_kib": rss}
                raise RuntimeError("readiness timed out after 20 seconds")
            except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
                tail = "\n".join(log_path.read_text(errors="replace").splitlines()[-8:])
                raise RuntimeError(f"sample {number}: {error}\n{tail}") from error
            finally:
                stop(process)


def summarize(values):
    return {
        "median": statistics.median(values),
        "p95": sorted(values)[math.ceil(len(values) * 0.95) - 1],
    }


def main():
    parser = argparse.ArgumentParser(description="Measure native GoDex startup readiness.")
    parser.add_argument("binary", type=Path)
    parser.add_argument("--samples", type=positive_int, default=5)
    args = parser.parse_args()
    binary = args.binary.expanduser().resolve(strict=True)
    samples = [measure(binary, number) for number in range(1, args.samples + 1)]
    print(json.dumps({
        "samples": samples,
        "ready_ms": summarize([sample["ready_ms"] for sample in samples]),
        "rss_kib": summarize([sample["rss_kib"] for sample in samples]),
    }))


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError) as error:
        sys.exit(f"measure_local_startup: {error}")
