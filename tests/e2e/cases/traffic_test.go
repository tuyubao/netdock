//go:build e2e

package cases

import "testing"

func TestTrafficAccuracyAgainstRealXray(t *testing.T) {
	t.Skip("deferred: requires an isolated authorized host with real traffic and restarts")
}
