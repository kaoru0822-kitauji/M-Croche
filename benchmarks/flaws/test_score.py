import io
import json
import os
import shutil
import subprocess
import tempfile
import threading
import unittest
import urllib.error
from pathlib import Path
from unittest.mock import patch

import score


class ScoreTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.run_dir = self.root / "trial"
        review = self.run_dir / "reviews/001-study"
        review.mkdir(parents=True)
        (self.run_dir / "state.json").write_text('{"completed_papers":["study"]}')
        (review / "review.json").write_text(json.dumps({
            "findings": [{"status": "verified", "severity": "major", "claim": "imprecise",
                          "line_refs": [2], "evidence": "extra interpretation"}],
            "anchors": {"1": {"text": "unrelated"}, "2": {"text": "estimate is too large"}},
        }))
        self.manifest = {"papers": [{"id": "study", "insertion_model": "example",
                                     "true_error_list": ["estimate is too large"]}]}

    def test_impact_and_own_lines(self):
        review = {"claim_map": [{}], "anchors": {"1": {"text": "other"}, "2": {"text": "context"}},
                  "findings": [
                      {"claim": "minor", "severity": "minor", "status": "verified"},
                      {"claim": "question", "status": "unresolved"},
                      {"claim": "design", "track": "l2_critique", "status": "verified", "severity": "major"},
                      {"claim": "core", "track": "l2_critique", "claim_id": 1, "status": "verified",
                       "severity": "major", "line_refs": [2], "evidence": "unrelated"}]}
        self.assertEqual(score.extract_claims(review, True, True),
                         ["core\ncontext", "design", "question", "minor"])
        self.assertEqual(score.extract_claims(review, False), ["core", "design", "minor"])

    def test_cli_metrics(self):
        manifest = self.root / "manifest.json"
        manifest.write_text(json.dumps(self.manifest))
        args = ["score.py", "--manifest", str(manifest), "--runs", "~/trial", "--workers", "2"]
        with patch.dict(os.environ, HOME=str(self.root)), patch("sys.argv", args), patch("sys.stdout", io.StringIO()) as out:
            self.assertEqual(score.main(), 0)
            self.assertIn("claim+anchors", out.getvalue())
        result = json.loads((self.run_dir / "eval/flaws_scores.json").read_text())
        for group in (result, result["by_source"]["example"], result["blocks_20"][0]):
            self.assertEqual(group["verified_at_3"], 0)
            self.assertEqual(group["anchored_verified_at_3"], 1)

    def test_concurrent_judge_and_cache(self):
        barrier = threading.Barrier(2, timeout=5)
        self.manifest["papers"][0]["true_error_list"] = ["unrelated ground truth"]
        endpoint = ("https://example.invalid", "test", "test")

        def request(req, timeout):
            barrier.wait()
            prompt = json.loads(req.data)["messages"][0]["content"]
            verdict = "CORRECTLY IDENTIFIED" if "is too large" in prompt else "INCORRECTLY IDENTIFIED"
            return io.BytesIO(json.dumps({"choices": [{"message": {"content": verdict}}]}).encode())

        with patch("urllib.request.urlopen", side_effect=request) as call:
            result = score.score_run(self.run_dir, self.manifest, 1, endpoint, workers=2)
            self.assertEqual(result["verified_at_3"], 0)
            self.assertEqual(result["anchored_verified_at_3"], 1)
            self.assertTrue((self.run_dir / "eval/flaws_judge/study_verified_k3.txt").exists())
            call.reset_mock()
            self.assertEqual(score.score_run(self.run_dir, self.manifest, 1, endpoint), result)
            call.assert_not_called()

    def test_retry_only_transient_errors(self):
        args = (self.root / "reply.txt", ("https://example.invalid", "test", "test"), ["x"], ["y"], 3)
        transient = urllib.error.HTTPError("test", 429, "busy", {}, None)
        permanent = urllib.error.HTTPError("test", 403, "denied", {}, None)
        with patch("urllib.request.urlopen", side_effect=[transient, permanent]), patch("time.sleep") as wait:
            with self.assertRaises(urllib.error.HTTPError) as exc:
                score.llm_judge_hit(*args)
            self.assertEqual(exc.exception.code, 403)
            wait.assert_called_once()
        self.assertFalse(args[0].exists())

    def test_runner_flags(self):
        runner = self.root / "benchmarks/flaws/run_3arms.sh"
        runner.parent.mkdir(parents=True)
        shutil.copy(Path(__file__).with_name(runner.name), runner)
        bin_dir = self.root / ".local/bin"
        bin_dir.mkdir(parents=True)
        for name in ("tmux", "m-croche"):
            stub = bin_dir / name
            stub.write_text('#!/bin/bash\n[[ "$1" != has-session ]]\n')
            stub.chmod(0o755)
        for options, expected in [([], "high"), (["--offline", "--reasoning-effort", "low"], "low")]:
            output = self.root / expected
            subprocess.run(["bash", runner, "papers", output, *options], check=True, capture_output=True,
                           env=dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}"))
            for arm in ("gated", "ungated", "frozen"):
                script = (output / f"run_{arm}.sh").read_text()
                self.assertIn(f'--reasoning-effort "{expected}"', script)
                self.assertEqual("--offline" in script, bool(options))


if __name__ == "__main__":
    unittest.main()
