"""Summarize TestLiveFreeHandMatrix output or the retained JSONL sample."""
import argparse
from collections import defaultdict
import json
import math
from pathlib import Path
import sys

TOKEN_FIELDS = ("Uncached", "CacheRead", "CacheWrite", "Output")
VARIANTS = ("default", "prompt", "tools", "both", "autonomous")


def summarize(rows, rates):
    passed = sum(r["Status"] == "pass" for r in rows)
    totals = {key: sum(row[key] for row in rows) for key in
              (*TOKEN_FIELDS, "Calls", "Reported", "Millis", "ContextCalls", "Blocked")}
    complete = totals["Reported"] == totals["Calls"]
    cost = "—"
    if rates is not None and complete and passed:
        prices = [rates[key] for key in TOKEN_FIELDS]
        if not all(math.isfinite(p) and p >= 0 for p in prices):
            raise ValueError("prices must be finite and nonnegative")
        cost = f'{sum(totals[k] * rates[k] for k in TOKEN_FIELDS) / 1e6 / passed:.6f}'
    inputs = totals["Uncached"] + totals["CacheRead"] + totals["CacheWrite"]
    return [
        f"{passed}/{len(rows)}", f'{totals["Millis"] / len(rows) / 1000:.2f}',
        totals["Calls"], totals["Reported"], inputs, totals["CacheRead"],
        totals["CacheWrite"], totals["Output"], totals["ContextCalls"], totals["Blocked"], cost,
    ]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=argparse.FileType("r"), nargs="?", default=sys.stdin)
    parser.add_argument("--prices", type=Path, help="JSON object of per-million rates by model")
    args = parser.parse_args()
    prices = json.loads(args.prices.read_text()) if args.prices else {}
    groups = defaultdict(list)
    for line in args.results:
        if "FREEHAND_EVAL " in line:
            line = line.split("FREEHAND_EVAL ", 1)[1]
        elif not line.startswith("{"):
            continue
        row = json.loads(line)
        variant = "directed" if row["Task"] == "directed" else row["Variant"]
        groups[row["Model"], row["Effort"], variant].append(row)
    if not groups:
        parser.error("no FREEHAND_EVAL records")
    print("| Model | Effort | Variant | Pass | Mean s | Calls | Metered | Input | Cache read | Cache write | Output | Context calls | Blocked | Cost/pass |")
    print("|" + "---|" * 14)
    for model, effort in sorted({key[:2] for key in groups}):
        for variant in (*VARIANTS, "directed"):
            rows = groups.get((model, effort, variant))
            if not rows:
                continue
            if variant != "directed" and {r["Task"] for r in rows} != {"join", "fix", "history"}:
                print(f"Partial suite for {model}/{effort}/{variant}", file=sys.stderr)
            cells = [model, effort, variant, *summarize(rows, prices.get(model))]
            print("| " + " | ".join(map(str, cells)) + " |")


if __name__ == "__main__":
    main()
