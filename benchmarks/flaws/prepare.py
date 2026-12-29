#!/usr/bin/env python3
"""Prepare a stratified, chronologically ordered FLAWS paper stream for M-Croche."""

from __future__ import annotations

import argparse
import json
import random
import re
import shutil
import subprocess
from collections import defaultdict
from pathlib import Path


def parse_arxiv_date(arxiv_id: str) -> str:
    m = re.match(r"^(\d{2})(\d{2})\.", arxiv_id)
    if not m:
        return "2025-01-01"
    yy, mm = int(m.group(1)), int(m.group(2))
    year = 2000 + yy if yy < 90 else 1900 + yy
    month = max(1, min(12, mm))
    return f"{year:04d}-{month:02d}-01"


def format_generated_error(path: Path) -> tuple[list[str], list[str], list[str]]:
    text = path.read_text(encoding="utf-8", errors="replace")
    pattern = r":(explanation|claim|modified_text|original_text):\s*(.*?)(?=\n:\w+:|$)"
    sections: dict[str, list[str]] = defaultdict(list)
    for keyword, content in re.findall(pattern, text, re.DOTALL):
        val = content.strip()
        if val:
            sections[keyword].append(val)
    return (
        sections.get("modified_text", []),
        sections.get("explanation", []),
        sections.get("claim", []),
    )


def format_localized_error(path: Path) -> tuple[str, list[str]]:
    text = path.read_text(encoding="utf-8", errors="replace")
    parts = text.split("error:")
    category = parts[0].strip().splitlines()[0].strip() if parts and parts[0].strip() else ""
    spans = [p.strip() for p in parts[1:] if p.strip()]
    return category, spans


def pdf_has_text(pdf_path: Path) -> bool:
    try:
        out = subprocess.run(
            ["pdftotext", "-enc", "UTF-8", "-f", "1", "-l", "2", str(pdf_path), "-"],
            capture_output=True,
            text=True,
            timeout=15,
            check=False,
        )
        return out.returncode == 0 and len(out.stdout.strip()) >= 100
    except Exception:
        return False


def extract_title(pdf_path: Path, fallback: str) -> str:
    try:
        out = subprocess.run(
            ["pdftotext", "-enc", "UTF-8", "-f", "1", "-l", "1", str(pdf_path), "-"],
            capture_output=True,
            text=True,
            timeout=15,
            check=False,
        )
        if out.returncode == 0:
            for line in out.stdout.splitlines():
                line = " ".join(line.split())
                if 15 <= len(line) <= 180 and not line.lower().startswith("arxiv:"):
                    return line
    except Exception:
        pass
    return f"arXiv:{fallback}"


def collect_source(
    flaws_root: Path, folder: str, index_json: str, model_name: str, prefix: str
) -> list[dict]:
    src_dir = flaws_root / folder
    index_path = src_dir / index_json
    if not index_path.exists():
        raise FileNotFoundError(f"missing {index_path}")
    mapping = json.loads(index_path.read_text(encoding="utf-8"))
    items = []
    for arxiv_id, claim_idx in sorted(mapping.items()):
        c = str(claim_idx)
        paper_dir = src_dir / "altered_papers" / arxiv_id
        pdf_path = paper_dir / f"altered_{c}.pdf"
        if not pdf_path.exists() or pdf_path.stat().st_size == 0:
            pdf_path = paper_dir / f"altered_{c}_small.pdf"
        err_file = src_dir / "inserted_error" / f"{arxiv_id}_{c}_{model_name}.txt"
        loc_file = src_dir / "location_error" / f"{arxiv_id}_{c}_{model_name}.txt"
        if not (pdf_path.exists() and err_file.exists() and loc_file.exists()):
            continue
        mod_text, explanation, claims = format_generated_error(err_file)
        category, loc_spans = format_localized_error(loc_file)
        true_spans = [s for s in (mod_text + loc_spans) if s.strip()]
        if not true_spans:
            continue
        base_arxiv = re.sub(r"v\d+$", "", arxiv_id)
        safe_id = f"{prefix}_{re.sub(r'[^a-zA-Z0-9_-]', '_', arxiv_id)}"
        items.append(
            {
                "id": safe_id,
                "arxiv_id": arxiv_id,
                "base_arxiv": base_arxiv,
                "claim_index": c,
                "insertion_model": model_name,
                "submission_date": parse_arxiv_date(arxiv_id),
                "pdf_path": str(pdf_path),
                "error_category": category,
                "modified_text": mod_text,
                "localized_error": loc_spans,
                "true_error_list": true_spans,
                "explanation": explanation,
                "claims": claims,
            }
        )
    return items


def main() -> int:
    ap = argparse.ArgumentParser(description="Prepare FLAWS subset for M-Croche")
    ap.add_argument("--flaws-root", required=True, help="Directory containing ALL_OPENAI and ALL_GEMINI")
    ap.add_argument("--out-papers", required=True, help="Output directory for M-Croche paper bundles")
    ap.add_argument("--out-manifest", required=True, help="Isolated output JSON for FLAWS ground truth")
    ap.add_argument("--per-source", type=int, default=50, help="Papers to sample per insertion model")
    ap.add_argument("--seed", type=int, default=42, help="Deterministic sampling seed")
    args = ap.parse_args()

    flaws_root = Path(args.flaws_root).resolve()
    out_papers = Path(args.out_papers).resolve()
    out_manifest = Path(args.out_manifest).resolve()
    if out_papers in out_manifest.parents:
        raise ValueError("--out-manifest must be outside --out-papers to preserve evaluation isolation")

    openai_pool = collect_source(flaws_root, "ALL_OPENAI", "openai_all.json", "gpt-5-2025-08-07", "o")
    gemini_pool = collect_source(flaws_root, "ALL_GEMINI", "gemini_all.json", "gemini-2.5-pro", "g")
    rng = random.Random(args.seed)
    rng.shuffle(openai_pool)
    rng.shuffle(gemini_pool)

    used_arxiv: set[str] = set()
    selected: list[dict] = []
    for name, pool in (("openai", openai_pool), ("gemini", gemini_pool)):
        picked = 0
        for item in pool:
            if picked >= args.per_source:
                break
            if item["base_arxiv"] in used_arxiv:
                continue
            if not pdf_has_text(Path(item["pdf_path"])):
                continue
            used_arxiv.add(item["base_arxiv"])
            selected.append(item)
            picked += 1
        if picked < args.per_source:
            raise RuntimeError(f"only found {picked}/{args.per_source} valid papers for {name}")

    # Match loop.ReadPapers chronological ordering: (submission_date, id)
    selected.sort(key=lambda x: (x["submission_date"], x["id"]))

    if out_papers.exists():
        shutil.rmtree(out_papers)
    out_papers.mkdir(parents=True, exist_ok=True)

    manifest_papers = []
    for item in selected:
        pdir = out_papers / item["id"]
        pdir.mkdir(parents=True, exist_ok=True)
        src_pdf = Path(item["pdf_path"])
        dst_pdf = pdir / "manuscript.pdf"
        shutil.copy2(src_pdf, dst_pdf)
        title = extract_title(dst_pdf, item["arxiv_id"])
        meta = {
            "id": item["id"],
            "title": title,
            "submission_date": item["submission_date"],
            "venue": "ML",
        }
        (pdir / "paper.json").write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
        manifest_entry = {k: v for k, v in item.items() if k != "pdf_path"}
        manifest_entry["title"] = title
        manifest_papers.append(manifest_entry)

    out_manifest.parent.mkdir(parents=True, exist_ok=True)
    manifest = {
        "benchmark": "FLAWS",
        "seed": args.seed,
        "per_source": args.per_source,
        "total": len(manifest_papers),
        "papers": manifest_papers,
    }
    out_manifest.write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    print(f"Prepared {len(manifest_papers)} FLAWS papers in {out_papers} and manifest {out_manifest}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
