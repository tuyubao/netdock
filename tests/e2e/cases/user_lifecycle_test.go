//go:build e2e

package cases

import "testing"

// The real user-lifecycle cases require a running NetDock process, a real
// Xray service and isolated ports on an authorized acceptance host.
func TestUserLifecycleAgainstRealXray(t *testing.T) {
	t.Skip("deferred: requires an isolated authorized host with NetDock and Xray services")
}
