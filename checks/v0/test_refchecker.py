import json
from pathlib import Path
import subprocess
import sys
import unittest


class RefcheckerTest(unittest.TestCase):
    def test_multiline_definitions(self):
        lines = [
            r"\citep{first, second, third}",
            r"\cite{missing}",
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
        self.assertEqual([(f["line_refs"], f["evidence"]) for f in findings],
                         [([2], "Undefined bibliography keys missing")])
