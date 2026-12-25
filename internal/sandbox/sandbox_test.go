package sandbox

import (
	"context"
	"errors"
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
