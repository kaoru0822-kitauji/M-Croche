#!/usr/bin/env python3
"""Score M-Croche runs against isolated FLAWS ground truth using FLAWS official matching."""

from __future__ import annotations

import argparse
import http.client
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
from concurrent.futures import Future, ThreadPoolExecutor
from pathlib import Path


def levenshtein_similarity(s1: str, s2: str) -> float:
    """Word-level Levenshtein subspan similarity matching xasayi/FLAWS."""
    t1 = s1.lower().split()
    t2 = s2.lower().split()
    m, n = len(t1), len(t2)
    if m == 0 and n == 0:
        return 1.0
    if m == 0 or n == 0:
        return 0.0
    prev = list(range(n + 1))
    best = 0.0
    for i in range(1, m + 1):
        curr = [i] + [0] * n
        w1 = t1[i - 1]
        for j in range(1, n + 1):
            cost = 0 if w1 == t2[j - 1] else 1
            curr[j] = min(prev[j] + 1, curr[j - 1] + 1, prev[j - 1] + cost)
            if i == m:
                score = 1.0 - curr[j] / max(i, j)
                if score > best:
                    best = score
        prev = curr
    return best


def best_subspan_similarity(pred: str, truth_spans: list[str], thres: float) -> float:
    pred = pred.strip().lower()
    if not pred:
        return 0.0
    best_score = 0.0
    for truth in truth_spans:
        truth = truth.strip()
        if not truth:
            continue
        sentences = re.split(r"(?<=[.!?])\s+", truth)
        for i in range(len(sentences)):
            subspan = " ".join(sentences[i:])
            sim = levenshtein_similarity(pred, subspan)
            if sim > best_score:
                best_score = sim
                if best_score >= thres:
                    return best_score
    return best_score


def levenshtein_hit(
    true_spans: list[str], pred_spans: list[str], threshold: float, top_k: int
) -> tuple[bool, float]:
    preds = [p.strip() for p in pred_spans[:top_k] if p and p.strip()]
    truths = [t.strip() for t in true_spans if t and t.strip()]
    if not preds or not truths:
        return False, 0.0
    s1 = max(best_subspan_similarity(p, truths, threshold) for p in preds)
    if s1 >= threshold:
        return True, s1
    s2 = max(best_subspan_similarity(g, preds, threshold) for g in truths)
    best = max(s1, s2)
    return best >= threshold, best


def load_endpoint(name: str) -> tuple[str, str, str]:
    for app in ("m-croche", "soft2mcp"):
        cfg = Path.home() / ".config" / app / "endpoints.json"
        if not cfg.exists():
            continue
        data = json.loads(cfg.read_text(encoding="utf-8"))
        if name not in data:
            continue
        ep = data[name]
        base = ep["endpoint"].rstrip("/")
        if not base.endswith("/v1"):
            base += "/v1"
        model = ep.get("model") or name
        key = os.environ.get(ep.get("key_env", ""), "").strip()
        if not key and ep.get("key_file"):
            key = Path(os.path.expanduser(ep["key_file"])).read_text(encoding="utf-8").strip()
        return base, model, key
    raise RuntimeError(f"endpoint {name!r} not found in ~/.config/m-croche or ~/.config/soft2mcp")


def judge_prompt(true_spans: list[str], pred_spans: list[str]) -> str:
    return (
        "I have created a machine learning model to identify errors in a research paper. "
        "It identifies the error by pointing to a specific excerpt of the research paper. "
        "The output of the model I am going to provide you with is the list of identified errors.\n\n"
        "I also have some ground truth errors. These are the actual errors in the research paper. "
        "For this, I am going to provide you with a list of ground truth errors which are again excerpts from the research paper.\n\n"
        "Note that the model need not output errors in the same order as the ground truth errors. "
        "Your job is to check each of the identified errors, and see if there is a corresponding ground truth error. "
        "For an accurate identified error, at least one ground truth error must be from the same excerpt as the identified error.\n\n"
        "Criteria for a match:\n"
        "The excerpts of the identified and ground truth errors should be evident that they are the same excerpt from the paper. "
        "It is possible that one may be in LaTeX source code and one is plain text, etc. "
        "Either the identified error must be a subset of at least one of the ground truth errors OR at least one of the ground truth errors must be a subset of the identified error.\n\n"
        'For each identified error, output the identified error followed by "CORRECTLY IDENTIFIED" if it matches at least one ground truth error, '
        'or "INCORRECTLY IDENTIFIED" otherwise.\n\n'
        "DO NOT EVALUATE the correctness of the error on your own. The correctness is purely determined based on the given ground truth errors.\n\n"
        f"IDENTIFIED ERRORS:\n{pred_spans}\n\n"
        f"ACTUAL ERRORS:\n{true_spans}"
    )


def parse_judge_hits(text: str, k: int) -> bool:
    matches = re.findall(r"\b(INCORRECTLY IDENTIFIED|CORRECTLY IDENTIFIED)\b", text)
    return any(m == "CORRECTLY IDENTIFIED" for m in matches[:k])


def llm_judge_hit(
    cache_path: Path,
    endpoint: tuple[str, str, str],
    true_spans: list[str],
    pred_spans: list[str],
    top_k: int,
) -> bool:
    preds = [p.strip() for p in pred_spans[:top_k] if p and p.strip()]
    if not preds:
        return False
    if cache_path.exists():
        text = cache_path.read_text(encoding="utf-8")
        return parse_judge_hits(text, top_k)
    base, model, key = endpoint
    body = json.dumps(
        {
            "model": model,
            "temperature": 0,
            "messages": [{"role": "user", "content": judge_prompt(true_spans, preds)}],
        }
    ).encode("utf-8")
    req = urllib.request.Request(
        f"{base}/chat/completions",
        data=body,
        headers={"Authorization": f"Bearer {key}", "Content-Type": "application/json"},
    )
    for attempt in range(3):
        try:
            with urllib.request.urlopen(req, timeout=120) as resp:
                payload = json.load(resp)
            break
        except (urllib.error.URLError, TimeoutError, ConnectionError, http.client.IncompleteRead) as exc:
            cause = getattr(exc, "reason", exc)
            if isinstance(exc, urllib.error.HTTPError):
                transient = exc.code in (408, 429) or 500 <= exc.code < 600
            else:
                transient = isinstance(cause, (TimeoutError, ConnectionError, http.client.IncompleteRead))
            if not transient or attempt == 2:
                raise
            print(f"{cache_path.name}: transient judge failure, retry {attempt + 1}/2", file=sys.stderr)
            time.sleep(2**attempt)
    text = payload["choices"][0]["message"]["content"]
    cache_path.parent.mkdir(parents=True, exist_ok=True)
    cache_path.write_text(text, encoding="utf-8")
    return parse_judge_hits(text, top_k)


def extract_claims(review: dict, include_unresolved: bool, with_anchors: bool = False) -> list[str]:
    allowed = {"verified", "unresolved"} if include_unresolved else {"verified"}
    findings = [f for f in review["findings"] if f["status"] in allowed]
    anchors = review.get("anchors") or {}
    claim_count = len(review.get("claim_map") or [])

    # Mirror review.Artifact.Impact for frozen reviews predating impact-ordered IDs.
    def impact(f: dict) -> int:
        if f["status"] == "unresolved":
            return 2
        critique = f.get("track") == "l2_critique"
        if f.get("severity") == "major" and (not critique or 0 < f.get("claim_id", 0) <= claim_count):
            return 0
        return 1 if critique else 3

    claims = []
    seen = set()
    for f in sorted(findings, key=impact):
        claim = f["claim"].strip()
        if not claim or claim.casefold() in seen:
            continue
        seen.add(claim.casefold())
        parts = [claim]
        if with_anchors:
            for line in f.get("line_refs", []):
                text = anchors.get(str(line), {}).get("text", "").strip()
                if text and text not in claim and text not in parts:
                    parts.append(text)
        claims.append("\n".join(parts))
    return claims


def score_run(
    run_dir: Path,
    manifest: dict,
    threshold: float,
    judge_endpoint: tuple[str, str, str] | None,
    workers: int = 8,
) -> dict:
    state_path = run_dir / "state.json"
    if not state_path.exists():
        return {"run": run_dir.name, "completed": 0, "error": "missing state.json"}
    state = json.loads(state_path.read_text(encoding="utf-8"))
    completed: list[str] = state.get("completed_papers") or []
    entries = {e["id"]: e for e in manifest["papers"]}

    per_paper = []
    with ThreadPoolExecutor(max_workers=workers) as pool:
        infra_errors = 0
        for idx, pid in enumerate(completed):
            if pid not in entries:
                continue
            review_path = run_dir / "reviews" / f"{idx + 1:03d}-{pid}" / "review.json"
            if not review_path.exists():
                continue
            review = json.loads(review_path.read_text(encoding="utf-8"))
            for st in (review.get("checks") or {}).values():
                infra_errors += int(st.get("errors", 0))
            truth = entries[pid]["true_error_list"]

            row = {
                "index": idx + 1,
                "id": pid,
                "source": entries[pid]["insertion_model"],
                "version": review.get("version", "v0"),
            }
            for mode, inc_unres in (("verified", False), ("all", True)):
                plain = extract_claims(review, inc_unres)
                anchored = extract_claims(review, inc_unres, with_anchors=True)
                row[f"{mode}_count"] = len(plain)
                for prefix, claims in (("", plain), ("anchored_", anchored)):
                    for k in (3, 10):
                        key = f"{prefix}{mode}_hit_at_{k}"
                        lev = f"{prefix}{mode}_lev_at_{k}"
                        if prefix and claims[:k] == plain[:k]:
                            # Identical predictions share both the score and the judge request.
                            row[lev] = row[f"{mode}_lev_at_{k}"]
                            row[key] = row[f"{mode}_hit_at_{k}"]
                            continue
                        ok, similarity = levenshtein_hit(truth, claims, threshold, k)
                        row[lev] = round(similarity, 4)
                        row[key] = ok
                        if not ok and judge_endpoint is not None and claims:
                            cache = run_dir / "eval" / "flaws_judge" / f"{pid}_{prefix}{mode}_k{k}.txt"
                            row[key] = pool.submit(llm_judge_hit, cache, judge_endpoint, truth, claims, k)
            per_paper.append(row)

        for row in per_paper:
            for key, value in row.items():
                if isinstance(value, Future):
                    row[key] = value.result()

    def metrics(rows: list[dict]) -> dict:
        scores = {}
        for prefix in ("", "anchored_"):
            for mode in ("verified", "all"):
                for k in (3, 10):
                    hits = sum(row[f"{prefix}{mode}_hit_at_{k}"] for row in rows)
                    scores[f"{prefix}{mode}_at_{k}"] = round(hits / len(rows), 4) if rows else 0.0
        return scores

    n = len(per_paper)
    by_source = {}
    for src in sorted({r["source"] for r in per_paper}):
        sub = [r for r in per_paper if r["source"] == src]
        by_source[src] = {"n": len(sub), **metrics(sub)}

    blocks = []
    for start in range(0, n, 20):
        sub = per_paper[start : start + 20]
        blocks.append({"range": f"{start + 1}-{start + len(sub)}", "n": len(sub), **metrics(sub)})

    online = state.get("total_online_cost") or {}
    offline = state.get("total_offline_cost") or {}
    summary = {
        "run": run_dir.name,
        "completed": n,
        "active_version": state.get("active_version", "v0"),
        "versions": state.get("versions", ["v0"]),
        **metrics(per_paper),
        "avg_verified_findings": round(sum(r["verified_count"] for r in per_paper) / n, 2) if n else 0.0,
        "avg_all_findings": round(sum(r["all_count"] for r in per_paper) / n, 2) if n else 0.0,
        "online_tokens": int(online.get("prompt_tokens", 0)) + int(online.get("completion_tokens", 0)),
        "online_usd": round(float(online.get("estimated_usd", 0.0)), 4),
        "offline_tokens": int(offline.get("prompt_tokens", 0)) + int(offline.get("completion_tokens", 0)),
        "offline_usd": round(float(offline.get("estimated_usd", 0.0)), 4),
        "infra_errors": infra_errors,
        "by_source": by_source,
        "blocks_20": blocks,
        "papers": per_paper,
    }
    eval_dir = run_dir / "eval"
    eval_dir.mkdir(parents=True, exist_ok=True)
    (eval_dir / "flaws_scores.json").write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    return summary


def main() -> int:
    ap = argparse.ArgumentParser(description="Score M-Croche runs on FLAWS")
    ap.add_argument("--manifest", required=True, help="Isolated FLAWS ground-truth manifest JSON")
    ap.add_argument("--runs", required=True, help="Comma-separated run directories")
    ap.add_argument("--threshold", type=float, default=0.5, help="Levenshtein similarity threshold")
    ap.add_argument("--judge-model", default="", help="Optional frozen endpoint name for FLAWS LLM judge")
    ap.add_argument("--workers", type=int, default=8, help="Concurrent judge requests")
    args = ap.parse_args()
    if args.workers < 1:
        ap.error("--workers must be positive")

    manifest = json.loads(Path(args.manifest).read_text(encoding="utf-8"))
    judge = load_endpoint(args.judge_model) if args.judge_model else None

    def rates(r, prefix):
        return " ".join(f"{r[f'{prefix}{mode}_at_{k}']*100:6.1f}%" for mode in ("verified", "all") for k in (3, 10))

    labels = "    V@3    V@10   All@3  All@10"
    print(f"{'':28} {'claim':^31} | {'claim+anchors':^31}")
    header = f"{'Run':<18} Done  Ver {labels} | {labels}  AvgV  AvgA      On$    Off$ Inf"
    print(header)
    print("-" * len(header))
    for raw in args.runs.split(","):
        r = score_run(Path(raw.strip()).expanduser(), manifest, args.threshold, judge, args.workers)
        if "error" in r:
            print(f"{r['run']:<18} ERROR: {r['error']}")
            continue
        print(
            f"{r['run']:<18} {r['completed']:>4} {r['active_version']:>4} "
            f"{rates(r, '')} | {rates(r, 'anchored_')} "
            f"{r['avg_verified_findings']:>5.2f} {r['avg_all_findings']:>5.2f} "
            f"{r['online_usd']:>8.3f} {r['offline_usd']:>7.3f} {r['infra_errors']:>3}"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
