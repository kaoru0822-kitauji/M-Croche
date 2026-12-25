import json
import re
import sys

paper = json.load(sys.stdin)
findings = []
for n, line in enumerate(paper["paper_lines"], 1):
    for match in re.finditer(r"\bp\s*=\s*([+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?)", line, re.I):
        if not 0 <= float(match[1]) <= 1:
            findings.append({
                "category": "numeric", "severity": "major", "line_refs": [n],
                "claim": line, "evidence": f"{match[0]} is outside [0, 1].",
                "status": "verified"
            })
json.dump({"triggered": True, "findings": findings, "error": ""}, sys.stdout)
