// Package sandbox runs each check in a fresh process group and working directory.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

type limited struct{ buf bytes.Buffer }

func (b *limited) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > 256<<10 {
		return 0, errors.New("check output exceeds 256 KiB")
	}
	return b.buf.Write(p)
}

func Run(ctx context.Context, entry []string, files map[string]string, input []byte, timeout time.Duration) ([]byte, error) {
	dir, err := os.MkdirTemp("", "holmes-check-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for name, body := range files {
		if !filepath.IsLocal(name) || filepath.Base(name) != name {
			return nil, errors.New("invalid plugin path")
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0500); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if runtime.GOOS == "darwin" {
		// Protect local credentials and workspace from generated scripts on macOS.
		entry = append([]string{"/usr/bin/sandbox-exec", "-p", `(version 1)(allow default)(deny network*)(deny file-read* (subpath "/Users"))(deny file-write*)`}, entry...)
	}
	args := []string{"-c", `ulimit -t 10 && ulimit -n 64 && ulimit -f 0 && exec "$@"`, "sh"}
	cmd := exec.CommandContext(ctx, "/bin/sh", append(args, entry...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/local/bin", "HOME=" + dir, "TMPDIR=" + dir, "PYTHONDONTWRITEBYTECODE=1", "PYTHONNOUSERSITE=1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var out, stderr limited
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return out.buf.Bytes(), nil
}
