package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestGitHistory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	plain := t.TempDir()
	if HasGit(plain) || HasGit("") {
		t.Fatal("non-repo reported HasGit=true")
	}
	repo := t.TempDir()
	runGit(t, repo, "init")
	if err := os.WriteFile(filepath.Join(repo, "keep.py"), []byte("x = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "plot.py"), []byte("def uplift(v): return v + 0.2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "initial commit")
	firstSHA := runGit(t, repo, "rev-parse", "HEAD")

	if err := os.Remove(filepath.Join(repo, "plot.py")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "cleanup")

	if !HasGit(repo) {
		t.Fatal("repo reported HasGit=false")
	}
	logOut, err := GitHistory(t.Context(), repo, "log", "", "")
	if err != nil || !strings.Contains(logOut, "cleanup") || !strings.Contains(logOut, "initial commit") {
		t.Fatalf("unexpected log: %v\n%s", err, logOut)
	}
	delOut, err := GitHistory(t.Context(), repo, "deleted", "", "")
	if err != nil || !strings.Contains(delOut, "plot.py") {
		t.Fatalf("unexpected deleted output: %v\n%s", err, delOut)
	}
	showOut, err := GitHistory(t.Context(), repo, "show", firstSHA, "plot.py")
	if err != nil || !strings.Contains(showOut, "def uplift(v)") {
		t.Fatalf("unexpected show output: %v\n%s", err, showOut)
	}
	for _, tc := range [][3]string{
		{"status", "", ""},
		{"show", "HEAD", ""},
		{"show", "not-a-hex-sha", ""},
		{"show", firstSHA, "../secret"},
		{"show", firstSHA, "-flag"},
		{"show", firstSHA, "a:b"},
	} {
		if _, err := GitHistory(t.Context(), repo, tc[0], tc[1], tc[2]); err == nil {
			t.Fatalf("expected rejection for %v", tc)
		}
	}
}
