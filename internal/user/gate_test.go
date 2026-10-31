package user

import (
	"context"

	"netdock/internal/core"
)

// permissiveGate allows every node. Tests that do not exercise the DEGRADED
// protection use it so they stay focused on their own concern.
type permissiveGate struct{}

func (permissiveGate) AssertNodeMutable(context.Context, string) error { return nil }

// blockingGate refuses every node with the production sentinel and records
// the calls that reached it.
type blockingGate struct {
	calls int
}

func (g *blockingGate) AssertNodeMutable(context.Context, string) error {
	g.calls++
	return core.NewErrorf(core.ErrDegraded, "user.test.blockingGate", "the node is DEGRADED")
}
