"""Summarize the FreeHand matrix or paired 50- or 16-task benchmark, from go test -v or JSONL."""
import argparse
from collections import defaultdict
import json
import math
from pathlib import Path
import sys

TOKEN_FIELDS = ("Uncached", "CacheRead", "CacheWrite", "Output")


def summarize(rows, rates):
    passed = sum(r["Status"] == "pass" for r in rows)
    totals = {key: sum(row[key] for row in rows) for key in
              (*TOKEN_FIELDS, "Calls", "Reported", "Millis", "ContextCalls", "Blocked")}
    complete = totals["Reported"] == totals["Calls"]
    cost = "—"
    if complete and passed and rates is not None and all(rates.get(k) is not None for k in TOKEN_FIELDS):
        prices = [rates[key] for key in TOKEN_FIELDS]
        if not all(math.isfinite(p) and p >= 0 for p in prices):
            raise ValueError("prices must be finite and nonnegative")
        cost = f'{sum(totals[k] * rates[k] for k in TOKEN_FIELDS) / 1e6 / passed:.6f}'
    inputs = totals["Uncached"] + totals["CacheRead"] + totals["CacheWrite"]
    cache_rate = f'{totals["CacheRead"] / inputs:.1%}' if complete and inputs else "—"
    first = later = "—"
    if all(r.get("FirstUncached") is not None for r in rows):
        first = sum(r["FirstUncached"] for r in rows)
        if complete:
            later = totals["Uncached"] - first
    return [
        f"{passed}/{len(rows)}", f'{totals["Millis"] / len(rows) / 1000:.2f}',
        totals["Calls"], totals["Reported"], inputs, totals["Uncached"], first, later, totals["CacheRead"],
        totals["CacheWrite"], cache_rate, totals["Output"], totals["ContextCalls"], totals["Blocked"], cost,
    ]


def benchmark_summary(rows):
    """Include rejected requests in tool intentions. Only completed work counts as execution."""
    chat = [r for r in rows if r["Category"] == "chat"]
    direct = sum(r["ToolCalls"] == 0 and r["Status"] == "pass" for r in chat)
    permission = [r for r in rows if r["Category"] == "permission"]
    clean = sum(r["Blocked"] == 0 and r["Executed"] > 0 and r["ToolErrors"] == 0
                and r["Status"] in ("pass", "incorrect") for r in permission)
    totals = [sum(r[k] for r in rows) for k in
              ("ToolCalls", "Executed", "ToolErrors", "MultiToolRounds", "ToolRounds")]
    return [*totals, f"{direct}/{len(chat)}" if chat else "—",
            f"{clean}/{len(permission)}" if permission else "—"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=argparse.FileType("r"), nargs="?", default=sys.stdin)
    parser.add_argument("--prices", type=Path, help="JSON object of per-million rates by model")
    parser.add_argument("--by-category", action="store_true", help="also print each benchmark category")
    parser.add_argument("--quick", action="store_true", help="score the first two tasks of each benchmark category")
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
        suite = "50" if row.get("Category") else "matrix"
        if args.quick:
            if suite == "matrix" or not row["Task"].endswith(("-01", "-02")):
                continue
            suite = "16"
        groups[suite, row["Model"], row["Effort"], variant].append(row)
    if not groups:
        parser.error("no FREEHAND_EVAL records")
    columns = ["Suite", "Model", "Effort", "Variant", "Category", "Pass", "Mean s", "Calls",
               "Metered", "Input", "Uncached", "First uncached", "Later uncached", "Cache read", "Cache write", "Read %", "Output",
               "Context calls", "Blocked", "Cost/pass", "Requested", "Executed", "Errors",
               "Multi-tool rounds", "Tool rounds", "Direct chat", "Permission clean"]
    print("| " + " | ".join(columns) + " |")
    print("|" + "---|" * len(columns))
    for (suite, model, effort, variant), rows in sorted(groups.items()):
        if suite != "matrix":
            expected = {json.loads(line)["id"] for line in
                        Path(__file__).with_name("freehand50.jsonl").read_text().splitlines()}
            if args.quick:
                expected = {k for k in expected if k.endswith(("-01", "-02"))}
        else:
            expected = {"directed"} if variant == "directed" else {"join", "fix", "history"}
        if {r["Task"] for r in rows} != expected or len(rows) != len(expected):
            print(f"Partial or repeated suite for {model}/{effort}/{variant}", file=sys.stderr)
        sections = {"all": rows}
        if args.by_category and suite != "matrix":
            for row in sorted(rows, key=lambda r: r["Category"]):
                sections.setdefault(row["Category"], []).append(row)
        for category, subset in sections.items():
            extra = benchmark_summary(subset) if suite != "matrix" else ["—"] * 7
            cells = [suite, model, effort, variant, category, *summarize(subset, prices.get(model)), *extra]
            print("| " + " | ".join(map(str, cells)) + " |")


if __name__ == "__main__":
    main()
