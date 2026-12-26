#!/usr/bin/env python3
"""Score Holmes runs against isolated FLAWS ground truth using FLAWS official matching."""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import urllib.request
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
    for app in ("holmes", "soft2mcp"):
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
    raise RuntimeError(f"endpoint {name!r} not found in ~/.config/holmes or ~/.config/soft2mcp")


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
    with urllib.request.urlopen(req, timeout=120) as resp:
        payload = json.loads(resp.read().decode("utf-8"))
    text = payload["choices"][0]["message"]["content"]
    cache_path.parent.mkdir(parents=True, exist_ok=True)
    cache_path.write_text(text, encoding="utf-8")
    return parse_judge_hits(text, top_k)


def extract_claims(review: dict, include_unresolved: bool) -> list[str]:
    allowed = {"verified", "unresolved"} if include_unresolved else {"verified"}
    findings = [f for f in review.get("findings", []) if f.get("status") in allowed]
    findings.sort(
        key=lambda f: (
            0 if f.get("status") == "verified" else 1,
            0 if f.get("severity") == "major" else 1,
        )
    )
    claims: list[str] = []
    seen: set[str] = set()
    for f in findings:
        claim = (f.get("claim") or "").strip()
        if claim and claim.lower() not in seen:
            seen.add(claim.lower())
            claims.append(claim)
    return claims


def score_run(
    run_dir: Path,
    manifest: dict,
    threshold: float,
    judge_endpoint: tuple[str, str, str] | None,
) -> dict:
    state_path = run_dir / "state.json"
    if not state_path.exists():
        return {"run": run_dir.name, "completed": 0, "error": "missing state.json"}
    state = json.loads(state_path.read_text(encoding="utf-8"))
    completed: list[str] = state.get("completed_papers") or []
    entries = {e["id"]: e for e in manifest["papers"]}

    per_paper = []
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
            claims = extract_claims(review, inc_unres)
            row[f"{mode}_count"] = len(claims)
            for k in (3, 10):
                lev_ok, lev_score = levenshtein_hit(truth, claims, threshold, k)
                ok = lev_ok
                if not ok and judge_endpoint is not None and claims:
                    cache = run_dir / "eval" / "flaws_judge" / f"{pid}_{mode}_k{k}.txt"
                    ok = llm_judge_hit(cache, judge_endpoint, truth, claims, k)
                row[f"{mode}_hit_at_{k}"] = ok
                row[f"{mode}_lev_at_{k}"] = round(lev_score, 4)
        per_paper.append(row)

    def summarize(rows: list[dict], key: str) -> float:
        return sum(1 for r in rows if r[key]) / len(rows) if rows else 0.0

    n = len(per_paper)
    by_source = {}
    for src in sorted({r["source"] for r in per_paper}):
        sub = [r for r in per_paper if r["source"] == src]
        by_source[src] = {
            "n": len(sub),
            "verified_at_3": round(summarize(sub, "verified_hit_at_3"), 4),
            "verified_at_10": round(summarize(sub, "verified_hit_at_10"), 4),
            "all_at_3": round(summarize(sub, "all_hit_at_3"), 4),
            "all_at_10": round(summarize(sub, "all_hit_at_10"), 4),
        }

    blocks = []
    for start in range(0, n, 20):
        sub = per_paper[start : start + 20]
        blocks.append(
            {
                "range": f"{start + 1}-{start + len(sub)}",
                "n": len(sub),
                "verified_at_3": round(summarize(sub, "verified_hit_at_3"), 4),
                "all_at_3": round(summarize(sub, "all_hit_at_3"), 4),
                "all_at_10": round(summarize(sub, "all_hit_at_10"), 4),
            }
        )

    online = state.get("total_online_cost") or {}
    offline = state.get("total_offline_cost") or {}
    summary = {
        "run": run_dir.name,
        "completed": n,
        "active_version": state.get("active_version", "v0"),
        "versions": state.get("versions", ["v0"]),
        "verified_at_3": round(summarize(per_paper, "verified_hit_at_3"), 4),
        "verified_at_10": round(summarize(per_paper, "verified_hit_at_10"), 4),
        "all_at_3": round(summarize(per_paper, "all_hit_at_3"), 4),
        "all_at_10": round(summarize(per_paper, "all_hit_at_10"), 4),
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
    ap = argparse.ArgumentParser(description="Score Holmes runs on FLAWS")
    ap.add_argument("--manifest", required=True, help="Isolated FLAWS ground-truth manifest JSON")
    ap.add_argument("--runs", required=True, help="Comma-separated run directories")
    ap.add_argument("--threshold", type=float, default=0.5, help="Levenshtein similarity threshold")
    ap.add_argument("--judge-model", default="", help="Optional frozen endpoint name for FLAWS LLM judge")
    args = ap.parse_args()

    manifest = json.loads(Path(args.manifest).read_text(encoding="utf-8"))
    judge = load_endpoint(args.judge_model) if args.judge_model else None

    header = (
        f"{'Run':<18} {'Done':>4} {'Ver':>4} {'V@3':>7} {'V@10':>7} "
        f"{'All@3':>7} {'All@10':>7} {'AvgV':>5} {'AvgA':>5} {'On$':>8} {'Off$':>7} {'Inf':>3}"
    )
    print(header)
    print("-" * len(header))
    for raw in args.runs.split(","):
        r = score_run(Path(raw.strip()), manifest, args.threshold, judge)
        if "error" in r:
            print(f"{r['run']:<18} ERROR: {r['error']}")
            continue
        print(
            f"{r['run']:<18} {r['completed']:>4} {r['active_version']:>4} "
            f"{r['verified_at_3']*100:>6.1f}% {r['verified_at_10']*100:>6.1f}% "
            f"{r['all_at_3']*100:>6.1f}% {r['all_at_10']*100:>6.1f}% "
            f"{r['avg_verified_findings']:>5.2f} {r['avg_all_findings']:>5.2f} "
            f"{r['online_usd']:>8.3f} {r['offline_usd']:>7.3f} {r['infra_errors']:>3}"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
