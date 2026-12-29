// Package sandbox runs each check in a fresh process group and working directory.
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
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type limited struct{ buf bytes.Buffer }

func (b *limited) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > 256<<10 {
		return 0, errors.New("check output exceeds 256 KiB")
	}
	return b.buf.Write(p)
}

// Inspect returns the staged relative names and bounded text sources for review.
// Only ordinary files may enter the isolated tree.
func Inspect(root string) (map[string]string, error) {
	files := map[string]string{}
	total := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "__pycache__") {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > int64((8<<20)-total) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return nil
		}
		total += len(data)
		files[name] = string(data)
		return nil
	})
	return files, err
}

// RunPython stages only files supplied by the caller. The script and staged
// files share the same read-only sandbox and process-group limits as plugins.
func RunPython(ctx context.Context, files map[string]string, code string, seconds int) ([]byte, error) {
	if seconds == 0 {
		seconds = 5
	}
	if seconds < 1 || seconds > 10 || len(code) > 16384 || strings.TrimSpace(code) == "" {
		return nil, errors.New("invalid script or timeout (1-10 seconds)")
	}
	staged := make(map[string]string, len(files)+1)
	for name, text := range files {
		staged[name] = text
	}
	staged["verify.py"] = code
	python, err := exec.LookPath("python3")
	if err != nil {
		return nil, err
	}
	return Run(ctx, []string{python, "verify.py"}, staged, nil, time.Duration(seconds)*time.Second)
}

func RunLean(ctx context.Context, code string) ([]byte, error) {
	lean, err := exec.LookPath("lean")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(code) == "" || len(code) > 16384 {
		return nil, errors.New("invalid Lean source")
	}
	out, err := Run(ctx, []string{lean, "-DwarningAsError=true", "verify.lean"}, map[string]string{"verify.lean": code}, nil, 10*time.Second)
	if err != nil {
		return nil, err
	}
	return append([]byte("Lean completed. Verify the statement against the manuscript.\n"), out...), nil
}

func Run(ctx context.Context, entry []string, files map[string]string, input []byte, timeout time.Duration) ([]byte, error) {
	dir, err := os.MkdirTemp("", "m-croche-check-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for name, body := range files {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name {
			return nil, errors.New("invalid plugin path")
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0500); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	work := dir
	// Only host-resolved runtimes use absolute paths. Never expose a user's
	// home directory just because an executable lives in ~/bin.
	var toolchain string
	if exe := entry[0]; filepath.IsAbs(exe) && filepath.Dir(exe) != "/bin" && !strings.HasPrefix(exe, "/usr/") {
		bin, err := filepath.EvalSymlinks(filepath.Dir(exe))
		if err != nil {
			return nil, err
		}
		toolchain = bin
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		if prefix := filepath.Dir(bin); filepath.Base(bin) == "bin" && prefix != home {
			toolchain = prefix
		}
		if toolchain == "/" || toolchain == home {
			return nil, fmt.Errorf("unsafe toolchain directory %s", toolchain)
		}
	}
	switch runtime.GOOS {
	case "darwin":
		// Block forks altogether on macOS. Linux reaps descendants with its PID namespace.
		profile := `(version 1)(allow default)(deny network* process-fork file-write*)
 (deny file-read* (subpath "/Users")(subpath "/private/tmp")(subpath "/private/var/folders"))
 (allow file-read* (subpath (param "WORK")))`
		args := []string{"/usr/bin/sandbox-exec", "-D", "WORK=" + dir}
		if toolchain != "" {
			args = append(args, "-D", "TOOLCHAIN="+toolchain)
			profile += ` (allow file-read* (subpath (param "TOOLCHAIN")))`
		}
		entry = append(append(args, "-p", profile), entry...)
	case "linux":
		args := []string{"/usr/bin/bwrap", "--unshare-all", "--die-with-parent", "--new-session", "--cap-drop", "ALL", "--ro-bind", "/usr", "/usr"}
		for _, path := range []string{"/bin", "/lib", "/lib64"} {
			args = append(args, "--ro-bind-try", path, path)
		}
		work = "/work"
		if toolchain != "" {
			args = append(args, "--ro-bind", toolchain, toolchain)
		}
		args = append(args, "--dev", "/dev", "--proc", "/proc", "--ro-bind", dir, work, "--chdir", work, "--remount-ro", "/", "--")
		entry = append(args, entry...)
	default:
		return nil, errors.New("unsupported sandbox platform")
	}
	args := []string{"-c", `ulimit -t 10 && ulimit -n 256 && ulimit -f 0 && exec "$@"`, "sh"}
	cmd := exec.CommandContext(ctx, "/bin/sh", append(args, entry...)...)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/local/bin", "HOME=" + work, "TMPDIR=" + work, "OMP_NUM_THREADS=1", "OPENBLAS_NUM_THREADS=1", "MKL_NUM_THREADS=1", "PYTHONDONTWRITEBYTECODE=1", "PYTHONNOUSERSITE=1"}
	if filepath.Base(toolchain) == ".elan" {
		cmd.Env = append(cmd.Env, "ELAN_HOME="+toolchain)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var out, stderr limited
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return out.buf.Bytes(), ctx.Err()
		}
		// Python tracebacks put the exception type and message at the end.
		if detail := bytes.TrimSpace(stderr.buf.Bytes()); len(detail) > 0 {
			detail = bytes.ReplaceAll(detail, []byte(filepath.Dir(dir)+"/"), []byte("<tmp>/"))
			if len(detail) > 400 {
				detail = detail[len(detail)-400:]
			}
			return nil, fmt.Errorf("%w: %s", err, bytes.ToValidUTF8(detail, nil))
		}
		return nil, err
	}
	return out.buf.Bytes(), nil
}
