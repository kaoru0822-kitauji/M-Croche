"""Compare parsed references with temporally eligible bibliographic records."""
import json
import re
import sys
import unicodedata

doc = json.load(sys.stdin)
lines = doc["paper_lines"]
records = doc.get("references") or []
findings = []
# Link integrity findings to the actual citation, never diagnose key syntax.
citation = re.compile(
    r"\\(?:cite(?:p|t|alp|alt|author|year)?|autocite|textcite|parencite)\*?"
    r"\s*(?:\[[^\]]*\]\s*)*\{([^}]+)\}"
)
uses = {}
for n, line in enumerate(lines, 1):
    for match in citation.finditer(line):
        for key in match[1].split(","):
            uses.setdefault(key.strip(), n)


def words(s):
    return re.findall(r"\w+", s.casefold())


def author_conflict(authors, names):
    if "[redacted]" in authors:
        return False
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
    same_work = [r for r in matches if words(r["title"]) == title]
    if any(r.get("retracted") for r in same_work):
        problem = "Cited work marked retracted"
        status = "verified"
    elif (by_id and len(title) >= 4 and len({r.get("provider") for r in matches}) >= 2
          and all(set(title).isdisjoint(words(r["title"]))
                  and author_conflict(ref["authors"], r.get("authors") or []) for r in matches)):
        problem = "Check whether the cited work exists. DOI records contradict both title and authors"
        status = "unresolved"
    else:
        continue
    n = ref["line_ref"]
    entry = re.match(r"\s*(?:\\bibitem(?:\[[^]]*\])?\{|@\w+\{)([^,}]+)", lines[n-1])
    if entry:
        n = uses.get(entry[1].strip(), n)
    evidence = [problem] + [r["source_url"] + " " + r["title"] for r in matches]
    findings.append(dict(category="citation", severity="major", impact="substantive", line_refs=[n],
                         claim=lines[n-1], evidence="; ".join(evidence), status=status))

json.dump(dict(triggered=True, findings=findings, error=""), sys.stdout)
