//go:build e2e

package cases

import "testing"

func TestDeploymentRollbackAgainstRealXray(t *testing.T) {
	t.Skip("deferred: requires an isolated authorized host with systemd-controlled Xray")
}
