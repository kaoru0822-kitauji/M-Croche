"""Match standardized sequences from Python random.Random under unknown location/scale."""
import csv
import io
import json
import math
import random
import sys

def signature(xs):
    span = xs[1] - xs[0]
    if not span:
        return None
    return [(v-xs[0])/span for v in xs[2:]]

def match(target):
    for seed in range(4096):
        for dist in ("random", "gauss"):
            rng = random.Random(seed)
            draw = rng.random if dist == "random" else lambda: rng.gauss(0, 1)
            ref = signature([draw() for _ in range(8)])
            if ref and all(math.isclose(a,b,rel_tol=1e-6,abs_tol=1e-6) for a,b in zip(target,ref)):
                return seed,dist

doc = json.load(sys.stdin)
findings = []
first = next((i for i, line in enumerate(doc["paper_lines"]) if line.strip()), None)
for file in doc["attachments"] or []:
    if not file["name"].lower().endswith(".csv"):
        continue
    rows = list(csv.reader(io.StringIO(file["text"])))
    if len(rows) < 9:
        continue
    for name,*values in zip(*rows[:9]):
        try:
            target = signature(list(map(float,values)))
        except ValueError:
            continue
        result = target and match(target)
        if result:
            if first is None:
                raise ValueError("no nonempty manuscript line for CSV evidence")
            n = next((i for i,s in enumerate(doc["paper_lines"]) if file["name"] in s), first)
            findings.append(dict(category="numeric", severity="major", line_refs=[n+1],
                claim=doc["paper_lines"][n], evidence=f"{file['name']} {name}: first eight values match Python Random seed {result[0]} ({result[1]}) up to location and scale", status="unresolved", impact="substantive"))
json.dump(dict(triggered=True, findings=findings, error=""), sys.stdout)
