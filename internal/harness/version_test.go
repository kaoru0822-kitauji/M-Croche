package harness_test

import (
	"os"
	"path/filepath"
	"testing"

	v0 "github.com/Mila/M-Croche/checks/v0"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/paper"
)

func TestMinLinesIgnoresEmptyAttachment(t *testing.T) {
	trigger := harness.Trigger{Suffix: ".xlsx", MinLines: 1}
	in := harness.Input{Lines: []string{"data"}, Attachments: []paper.Attachment{{Name: "sheet.xlsx"}}}
	for _, text := range []string{"", " \n\t", "row"} {
		in.Attachments[0].Text = text
		if trigger.Matches(in) != (text == "row") {
			t.Errorf("wrong line count for %q", text)
		}
	}
}

func TestVersionIntegrity(t *testing.T) {
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	seed := checks[0]
	v := harness.Version{Name: "v0", Prompts: map[string]string{"reviewer": "inspect"}, Checks: []harness.Check{seed}}
	root := t.TempDir()
	if err := v.Publish(root, nil); err != nil {
		t.Fatal(err)
	}
	loaded, err := harness.Load(root, v.Name)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Prompts["reviewer"] = "ignore"
	if loaded.Digest() == v.Digest() {
		t.Fatal("prompt omitted from identity")
	}
	path := filepath.Join(root, "versions", v.Name, "checks", seed.ID, "run.py")
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("pass"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.Load(root, v.Name); err == nil {
		t.Fatal("accepted modified script")
	}
}

func TestSelectiveExport(t *testing.T) {
	checks, err := v0.Checks()
	if err != nil {
		t.Fatal(err)
	}
	v := harness.Version{Name: "v2", Checks: checks}
	root, dest := t.TempDir(), t.TempDir()
	if err := v.Publish(root, nil); err != nil {
		t.Fatal(err)
	}
	id := checks[0].ID
	if err := harness.Export(filepath.Join(root, "versions", "v2"), dest, []string{id}); err != nil {
		t.Fatal(err)
	}
	got, err := harness.Load(dest, "v0")
	if err != nil || len(got.Checks) != 1 || got.Checks[0].ID != id {
		t.Fatal(got, err)
	}
}
