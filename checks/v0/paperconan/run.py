"""Screen complete numeric columns for exact reuse and concentrated decimal tails."""
import csv
import io
import itertools
import json
import sys
from collections import Counter
from decimal import Decimal, InvalidOperation

doc = json.load(sys.stdin)
findings = []
first = next((i for i, line in enumerate(doc["paper_lines"]) if line.strip()), None)
for file in doc["attachments"] or []:
    if not file["name"].lower().endswith(".csv"):
        continue
    rows = list(csv.reader(io.StringIO(file["text"])))
    if len(rows) < 7:
        continue
    columns, evidence = [], []
    for name, *values in zip(*rows):
        try:
            nums = [Decimal(x) for x in values]
        except InvalidOperation:
            continue
        if not all(x.is_finite() for x in nums) or len(set(nums)) < 3:
            continue
        # An arithmetic progression can be a row index or sampling grid.
        if len({b - a for a, b in zip(nums, nums[1:])}) > 1:
            columns.append((name, nums))
        tails = [x[-2:] for x in values if "." in x and len(x.split(".")[-1]) >= 4 and x[-2:].isdigit()]
        for tail, count in Counter(tails).most_common(1):
            if tail != "00" and count >= max(6, 0.65 * len(values)):
                evidence.append(f"{name}: {count}/{len(values)} values end in {tail}")
    for (a,x), (b,y) in itertools.combinations(columns, 2):
        pairs = list(zip(x,y))
        if x == y:
            evidence.append(f"{a} and {b} are identical")
        elif len({j-i for i,j in pairs}) == 1:
            evidence.append(f"{b} equals {a} plus {y[0]-x[0]}")
    if evidence:
        if first is None:
            raise ValueError("no nonempty manuscript line for CSV evidence")
        n = next((i for i,s in enumerate(doc["paper_lines"]) if file["name"] in s), first)
        findings.append(dict(category="numeric", severity="major", line_refs=[n+1],
            claim=doc["paper_lines"][n], evidence=file["name"] + ": " + "; ".join(evidence), status="unresolved", impact="substantive"))
json.dump(dict(triggered=True, findings=findings, error=""), sys.stdout)
