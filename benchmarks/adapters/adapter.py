"""Small benchmark converters yield normalized records to write_suite."""
import json
from pathlib import Path


def write_suite(records, destination, label_path):
    """Emit only agent-readable inputs below destination. Keep truth separate."""
    root = Path(destination).resolve()
    labels = Path(label_path).resolve()
    if root in labels.parents:
        raise ValueError("labels belong outside the bundle tree")
    truth = {}
    for row in records:
        meta = {k: row[k] for k in ("id", "title", "submission_date", "venue")}
        key = meta["id"]
        if not key.isalnum() or key in truth:
            raise ValueError("invalid or duplicate id")
        folder = root / key
        folder.mkdir(parents=True, exist_ok=False)
        (folder / "paper.json").write_text(json.dumps(meta, indent=2) + "\n")
        (folder / "manuscript.md").write_text(row["manuscript"].strip() + "\n")
        for name, text in row.get("files", {}).items():
            path = folder / name
            if folder not in path.resolve().parents or path.suffix not in {".py", ".csv"}:
                raise ValueError(name)
            path.parent.mkdir(exist_ok=True, parents=True)
            path.write_text(text)
        truth[key] = row["labels"]
    labels.write_text(json.dumps(truth, indent=2) + "\n")


def citation_records(source, selections):
    """Adapt a local citation-verification JSONL using caller-supplied cutoffs.

    selections maps ref_id to (bundle_id, date, title). The upstream class and
    reference identifier are scorer/provenance data only.
    """
    remaining = dict(selections)
    for line in source:
        for ref in json.loads(line)["refs"]:
            if ref["ref_id"] not in remaining:
                continue
            key, date, title = remaining.pop(ref["ref_id"])
            labels = []
            if ref["class"] in {"FABRICATED", "EXISTS_CORRUPTED"}:
                labels.append(dict(category="citation", start_line=1, end_line=2, family="reference"))
            elif ref["class"] != "EXISTS_CORRECT":
                raise ValueError("unexpected reference class")
            yield dict(id=key, title=title, venue="Research notes", submission_date=date,
                       manuscript="Reference\n" + ref["text"].strip(), labels=labels)
        if not remaining:
            return
    raise ValueError("missing reference records")
