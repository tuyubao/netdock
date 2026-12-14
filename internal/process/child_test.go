package process

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestChildLifecycle(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "child")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	child := NewChild(bin, bin)
	defer child.Close()
	ctx := context.Background()
	var previous int
	for i := 0; i < 2; i++ {
		if err := child.Restart(ctx); err != nil {
			t.Fatal(err)
		}
		id, err := child.Probe(ctx)
		if err != nil || id.PID == previous || id.StartTicks == 0 {
			t.Fatalf("identity %+v: %v", id, err)
		}
		previous = id.PID
	}
	child.Close()
	if s, err := child.Status(ctx); err != nil || s.Running {
		t.Fatalf("child still running %+v: %v", s, err)
	}
}
