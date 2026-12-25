package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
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
