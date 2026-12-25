"""Verify reference identifiers against syntax, local citations and dated DOI metadata."""
import json
import re
import sys

doc = json.load(sys.stdin)
records = {r["id"].lower(): r["title"] for r in doc.get("references") or []}
findings = []
keys = set()
for line in doc["paper_lines"]:
    keys.update(re.findall(r"\\bibitem\{([^}]+)\}", line))

for n, line in enumerate(doc["paper_lines"], 1):
    problems = []
    for key in re.findall(r"\\cite\w*\{([^}]+)\}", line):
        missing = set(map(str.strip, key.split(","))) - keys
        if keys and missing:
            problems.append("Undefined bibliography keys " + ", ".join(sorted(missing)))
    for match in re.finditer(r"(?:doi\s*:|doi\.org/)\s*([^\s]*)", line, re.I):
        doi = match[1].rstrip(".,;").lower()
        if not re.fullmatch(r"10\.\d{4,9}/\S+", doi):
            problems.append("Missing or malformed DOI at " + match[0])
        elif doi in records:
            words = set(re.findall(r"\w+", records[doi].lower()))
            if len(words) >= 4 and not words.intersection(re.findall(r"\w+", line[:match.start()].lower())):
                problems.append(f"DOI {doi} resolves to a different title: {records[doi]}")
    if problems:
        findings.append(dict(category="citation", severity="major", line_refs=[n],
                             claim=line, evidence="; ".join(problems), status="verified"))
json.dump(dict(triggered=True, findings=findings, error=""), sys.stdout)
