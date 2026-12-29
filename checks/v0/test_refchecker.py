import json
from pathlib import Path
import subprocess
import sys
import unittest


class RefcheckerTest(unittest.TestCase):
    def test_ignore_formatting(self):
        lines = [
            r"\citep{first, second, third}",
            r"\cite{missing}", r"\citestyle{plain} \citetext{note}", "doi:broken",
            r"\bibitem[Author and",
            r"  Coauthor (2024)]",
            r"  {first}",
            r"\bibitem {second}",
            "@article{",
            " third, title={Title}}",
        ]
        result = subprocess.run(
            [sys.executable, Path(__file__).parent / "refchecker" / "run.py"],
            input=json.dumps({"paper_lines": lines}), text=True, capture_output=True, check=True,
        )
        findings = json.loads(result.stdout)["findings"]
        self.assertEqual(findings, [])

    def test_bibliography_impact_tiers(self):
        payload = {
            "paper_lines": ["References", "Old Book (1997)", "Retracted Paper (2020)"],
            "bibliography": [
                {"line_ref": 2, "doi": "10.1201/example", "title": "Original Book Chapter Title", "authors": "Boas", "year": "1997"},
                {"line_ref": 3, "doi": "10.1000/retracted", "title": "Retracted Study Title Words", "authors": "Smith", "year": "2020"},
            ],
            "references": [
                {"id": "10.1201/example", "title": "Reprint Edition Collection", "authors": ["Editor"], "pub_date": "2019-05-07", "source_url": "https://doi.org/10.1201/example"},
                {"id": "10.1000/retracted", "title": "Retracted Study Title Words", "authors": ["Smith"], "pub_date": "2020-01-01", "retracted": True, "source_url": "https://doi.org/10.1000/retracted"},
            ],
        }
        result = subprocess.run(
            [sys.executable, Path(__file__).parent / "refchecker" / "run.py"],
            input=json.dumps(payload), text=True, capture_output=True, check=True,
        )
        findings = json.loads(result.stdout)["findings"]
        self.assertEqual([(f["line_refs"], f["impact"]) for f in findings],
                         [([3], "substantive")])

    def test_redaction_and_citation_anchor(self):
        payload = {
            "paper_lines": [r"\citestyle{a}\citetext{a}", r"\parencite[cf.][p. 3]{a}", r"\bibitem{a} Author."],
            "bibliography": [{"line_ref": 3, "doi": "10.1000/x", "title": "One Two Three Four", "authors": "[redacted]"}],
            "references": [{"id": "10.1000/x", "provider": p, "title": "Different Work",
                            "authors": ["Smith"], "source_url": "example"} for p in ("crossref", "openalex")],
        }
        for retracted in (False, True):
            if retracted:
                payload["references"][0].update(retracted=True, title="One Two Three Four")
            result = subprocess.run(
                [sys.executable, Path(__file__).parent / "refchecker" / "run.py"],
                input=json.dumps(payload), text=True, capture_output=True, check=True,
            )
            findings = json.loads(result.stdout)["findings"]
            self.assertEqual([f["line_refs"] for f in findings], [[2]] if retracted else [])
