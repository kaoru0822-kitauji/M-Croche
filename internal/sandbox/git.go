package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var validGitCommit = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.limit - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			c.buf.Write(p[:rem])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

// HasGit reports whether codeDir contains a readable git repository and git is installed.
func HasGit(codeDir string) bool {
	if codeDir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(codeDir, ".git"))
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return false
	}
	_, err = exec.LookPath("git")
	return err == nil
}

// GitHistory executes a bounded, read-only, offline git history inspection inside codeDir.
func GitHistory(ctx context.Context, codeDir, action, commit, path string) (string, error) {
	if !HasGit(codeDir) {
		return "", errors.New("git repository unavailable")
	}
	var args []string
	switch action {
	case "log":
		args = []string{"-C", codeDir, "log", "--stat", "-n", "30", "--no-color"}
	case "deleted":
		args = []string{"-C", codeDir, "log", "--diff-filter=D", "--summary", "-n", "30", "--no-color"}
	case "show":
		if !validGitCommit.MatchString(commit) {
			return "", errors.New("commit must be a 7-40 hex SHA")
		}
		if path != "" {
			if !fs.ValidPath(path) || strings.HasPrefix(path, "-") || strings.ContainsAny(path, ":\x00") {
				return "", errors.New("invalid repository path")
			}
			args = []string{"-C", codeDir, "show", "--no-color", commit + ":" + path}
		} else {
			args = []string{"-C", codeDir, "show", "--stat", "--no-color", commit}
		}
	default:
		return "", errors.New("action must be log, deleted, or show")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gitBin, args...)
	cmd.WaitDelay = time.Second
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"LC_ALL=C",
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	stdout := &cappedBuffer{limit: 64 << 10}
	stderr := &cappedBuffer{limit: 4 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if msg := strings.TrimSpace(stderr.buf.String()); msg != "" {
			return "", fmt.Errorf("git %s: %s", action, msg)
		}
		return "", fmt.Errorf("git %s: %w", action, err)
	}
	out := string(bytes.ToValidUTF8(stdout.buf.Bytes(), []byte("?")))
	if stdout.truncated {
		out += "\n[clipped]"
	}
	return out, nil
}
