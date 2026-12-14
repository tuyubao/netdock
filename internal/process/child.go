package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"netdock/internal/core"
)

// Child runs the fixed local core inside the Agent's isolated network namespace.
// No Docker socket, shell or host process namespace is required.
type Child struct {
	mu             sync.Mutex
	binary, config string
	cmd            *exec.Cmd
	done           chan struct{}
	closed         bool
}

func NewChild(binary, config string) *Child { return &Child{binary: binary, config: config} }

func (c *Child) running() bool {
	if c.cmd == nil {
		return false
	}
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

func (c *Child) stop() {
	if !c.running() {
		return
	}
	_ = c.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-c.done:
	case <-time.After(4 * time.Second):
		_ = c.cmd.Process.Kill()
		<-c.done
	}
}

func (c *Child) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.stop()
}

func (c *Child) start(ctx context.Context) error {
	if c.closed {
		return errors.New("core supervisor closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Stat(c.config); err != nil {
		return err
	}
	cmd := exec.Command(c.binary, "run", "-c", c.config)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	c.cmd, c.done = cmd, done
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
		return errors.New("core exited during startup")
	case <-ctx.Done():
		c.stop()
		return ctx.Err()
	case <-time.After(250 * time.Millisecond):
		return nil
	}
}

func (c *Child) Restart(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c.stop()
	return c.start(ctx)
}

func (c *Child) Supervise(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.mu.Lock()
			if !c.closed && !c.running() {
				_ = c.start(ctx)
			}
			c.mu.Unlock()
		}
	}
}

func (c *Child) Probe(ctx context.Context) (core.CoreProcessIdentity, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return core.CoreProcessIdentity{}, err
	}
	if !c.running() {
		return core.CoreProcessIdentity{}, nil
	}
	reader := SystemdIdentityReader{files: osFileReader{}, now: time.Now}
	return reader.probePID(c.cmd.Process.Pid)
}

func (c *Child) Status(ctx context.Context) (core.ProcessStatus, error) {
	id, err := c.Probe(ctx)
	return core.ProcessStatus{Running: id.PID > 0, PID: id.PID, StartedAt: id.StartedAt}, err
}
