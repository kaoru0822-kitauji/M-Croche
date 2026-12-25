package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProcessLimits(t *testing.T) {
	run := func(script string, timeout time.Duration) error {
		_, err := Run(t.Context(), []string{"python3", "run.py"}, map[string]string{"run.py": script}, nil, timeout)
		return err
	}
	if err := run("import time; time.sleep(15)", 200*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	if err := run("print('x' * 300000)", 3*time.Second); err == nil {
		t.Fatal("accepted oversized output")
	}
	err := run("import sys; print('x'*800, file=sys.stderr); raise TypeError('bad input')", 3*time.Second)
	if err == nil || !strings.HasSuffix(err.Error(), "TypeError: bad input") || len(err.Error()) > len("exit status 1: ")+400 {
		t.Fatalf("expected bounded traceback ending with exception: %v", err)
	}
}

func TestInspectSkipsNonSources(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{".git/config", "src/__pycache__/cache", "big", "src/main.py", "image"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		body := "source"
		if name == "image" {
			body = "binary\x00"
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(root, "big"), (8<<20)+1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("src/main.py", filepath.Join(root, "linked.py")); err != nil {
		t.Fatal(err)
	}
	files, err := Inspect(root)
	if err != nil || len(files) != 1 || files["src/main.py"] != "source" {
		t.Fatalf("inspected %d files: %v", len(files), err)
	}
}

func TestReadOnlyNetworkAndTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	path := filepath.Join(t.TempDir(), "marker")
	// Return early if a forbidden action succeeds. A timeout then proves
	// that the script passed both probes and reached its final loop.
	script := fmt.Sprintf(`import os,socket,sys
for name in ['run.py',%q]:
    try:
        open(name,'w').write('changed')
        sys.exit(2)
    except OSError:
        pass
try:
    socket.create_connection(('127.0.0.1',%d),0.2).close()
    sys.exit(3)
except OSError:
    pass
print(os.getpid(),flush=True)
while True: pass`, path, listener.Addr().(*net.TCPAddr).Port)
	out, err := Run(t.Context(), []string{"python3", "run.py"}, map[string]string{"run.py": script}, nil, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("isolation failed: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("write escaped sandbox")
	}
	var pid int
	if _, err := fmt.Sscan(string(out), &pid); err != nil || pid < 1 {
		t.Fatal("probe did not reach loop")
	}
	if runtime.GOOS == "darwin" && syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Fatal("sandbox process survived")
	}
}
