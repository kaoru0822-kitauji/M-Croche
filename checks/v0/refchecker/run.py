"""Compare parsed references with temporally eligible bibliographic records."""
import json
import re
import sys
import unicodedata

doc = json.load(sys.stdin)
lines = doc["paper_lines"]
records = doc.get("references") or []
findings = []
definitions = re.findall(
    r"\\bibitem\s*(?:\[[^]]*\]\s*)?\{([^}]+)\}|@\w+\s*\{([^,]+),",
    "\n".join(lines),
)
keys = {(a or b).strip() for a, b in definitions}


def words(s):
    return re.findall(r"\w+", s.casefold())


def author_conflict(authors, names):
    # Transliteration cannot establish a contradiction. Accommodate
    # diacritics and publishers joining family and given names.
    def tokens(text):
        text = unicodedata.normalize("NFKD", text)
        text = "".join(c for c in text if not unicodedata.combining(c))
        return [w for w in words(text) if len(w) > 2 and w not in ("and", "others")]

    cited, known = tokens(authors), tokens(" ".join(names))
    if not cited or not known or any(not w.isascii() for w in cited + known):
        return False
    return not any(a in b or b in a for a in cited for b in known)


def report(n, problems, severity="major", impact="localized_fixable"):
    if problems:
        findings.append(dict(category="citation", severity=severity, impact=impact, line_refs=[n],
                             claim=lines[n-1], evidence="; ".join(problems), status="verified"))


for n, line in enumerate(lines, 1):
    problems = []
    for key in re.findall(r"\\cite\w*\{([^}]+)\}", line):
        missing = set(map(str.strip, key.split(","))) - keys
        if keys and missing:
            problems.append("Undefined bibliography keys " + ", ".join(sorted(missing)))
    report(n, problems)
    for match in re.finditer(r"(?:doi\s*:|doi\.org/)\s*([^\s}]*)", line, re.I):
        doi = match[1]
        # PDF extraction can split the prefix, separator, or suffix at a line end.
        if match.end() == len(line.rstrip()) and n < len(lines):
            continuation = lines[n].split()
            if continuation and ("/" not in doi or doi.endswith("/")):
                doi += continuation[0]
        doi = doi.rstrip(".,;")
        if not re.fullmatch(r"10\.\d{4,9}/\S+", doi):
            report(n, ["Missing or malformed DOI at " + match[0]], "minor")

for ref in doc.get("bibliography") or []:
    title = words(ref["title"])
    matches = [r for r in records if ref.get("doi") and r["id"].lower() == ref["doi"].lower()]
    by_id = bool(matches)
    if not by_id and len(title) >= 4:
        matches = [r for r in records if words(r["title"]) == title]
    if not matches:
        continue
    # Titles can be reused across distinct works or repository editions.
    # Do not infer a metadata error from a single title-only collision.
    if not by_id and len({r.get("provider") for r in matches}) < 2:
        continue
    problems = []
    if any(r.get("retracted") for r in matches):
        problems.append("Cited work marked retracted")
    if by_id and len(title) >= 4 and all(set(title).isdisjoint(words(r["title"])) for r in matches):
        problems.append("DOI resolves to a different title")
    if ref["year"].isdigit() and all(abs(int(ref["year"]) - int(r["pub_date"][:4])) > 1 for r in matches):
        problems.append("Publication year differs from " + matches[0]["pub_date"])
    if all(author_conflict(ref["authors"], r.get("authors") or []) for r in matches):
        problems.append("No matching author in provider record")
    if problems:
        impact = "substantive" if any(r.get("retracted") for r in matches) else "localized_fixable"
        report(ref["line_ref"], problems + [r["source_url"] + " " + r["title"] for r in matches], impact=impact)

json.dump(dict(triggered=True, findings=findings, error=""), sys.stdout)
