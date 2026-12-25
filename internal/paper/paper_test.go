package paper

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPaperBoundaries(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "code"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("paper.json", `{"id":"abc","submission_date":"2025-01-01"}`)
	write("manuscript.md", "Summary")
	write("code/labels.py", "")
	write("code/private.csv", "")
	if err := os.Symlink("../manuscript.md", filepath.Join(root, "code/link")); err != nil {
		t.Fatal(err)
	}
	write("class_labels.csv", "class\na")
	p, err := Load(root)
	if err != nil || p.CodeDir == "" || len(p.Attachments) != 1 || p.Attachments[0].Name != "class_labels.csv" {
		t.Fatalf("%+v %v", p, err)
	}
	for _, name := range []string{"labels.json", "ground_truth.json"} {
		write(name, "{}")
		if _, err := Load(root); err == nil {
			t.Fatalf("accepted %s", name)
		}
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
}
