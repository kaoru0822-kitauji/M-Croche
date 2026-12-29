import json
import re
import sys

# Match the quantity being assigned, not an unrelated p elsewhere in the sentence.
assignment = re.compile(
    r"\b(?:(?:p[-_ ]?val(?:ue)?|probability)\b(?:\s+p)?|Pr\s*\([^()]+\))"
    r"\s*(?:=|:|\bis\b)\s*([+-]?(?:\d+(?:\.\d+)?|\.\d+))"
    r"(?!\w|\.\d|\s*(?:\\times|\\cdot|\\?%|[×^/]))", re.I
)

paper = json.load(sys.stdin)
findings = []
for n, line in enumerate(paper["paper_lines"], 1):
    for match in assignment.finditer(line):
        if not 0 <= float(match[1]) <= 1:
            findings.append({
                "category": "numeric", "severity": "major", "line_refs": [n],
                "claim": line, "evidence": f"{match[0]} is outside [0, 1].",
                "status": "unresolved", "impact": "substantive"
            })
json.dump({"triggered": True, "findings": findings, "error": ""}, sys.stdout)
