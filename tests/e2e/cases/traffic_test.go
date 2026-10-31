//go:build e2e

package cases

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"netdock/internal/core/xray"
	"netdock/internal/process"
	e2esupervisor "netdock/tests/e2e/supervisor"
	e2etrojan "netdock/tests/e2e/trojan"
)

const (
	stage3FrameSize          = 64 * 1024
	stage3TrafficFrames      = 1024 // 64 MiB
	stage3DowntimeFrames     = 32   // 2 MiB while NetDock is down
	stage3TakeoverFrames     = 48   // 3 MiB accumulated before the new core is adopted
	stage3PostTakeoverFrames = 32   // 2 MiB after the takeover baseline
)

// TestStage3TrafficLedgerAndEpochLifecycle is the isolated E2E-3 acceptance:
// real 64 MiB Trojan traffic, NetDock-only restart with a continuous cursor,
// an Xray restart while NetDock is down (UNKNOWN_TAKEOVER plus gaps), and
// idempotent repeated sampling. It never resets StatsService counters and
// never writes cursors, ledger rows, epochs or gaps directly.
func TestStage3TrafficLedgerAndEpochLifecycle(t *testing.T) {
	e := newStage1Env(t)
	certPath, keyPath := writeStage1Certificate(t, e.workdir)
	e.seedDatabase(certPath, keyPath)
	echo := startEchoServer(t)
	runtimeConfig := e.writeRuntimeConfig(certPath, keyPath)
	allowTestEchoTarget(t, runtimeConfig, echo.addr)
	e.bootstrapAdmin()

	xraySupervisor := startExternalXray(t, e, runtimeConfig)
	t.Cleanup(e.cleanupProcesses)
	e.startNetDockAdopting(t, xraySupervisor.PID(), runtimeConfig)
	e.waitForLiveAndReady(t)
	session := e.adminLogin(t)

	const aliceSecret = "stage3-alice-trojan-secret"
	alice := e.createTrojanUser(t, session, "alice", aliceSecret, "stage3-alice")
	e.waitForUserState(t, session, "alice", "ACTIVE", "IN_SYNC", true)
	if len(alice.Credentials) == 0 {
		t.Fatal("alice has no credential")
	}
	runtimeKey := alice.Credentials[0].RuntimeKey
	db := openStage3DB(t, filepath.Join(e.dataDir, "netdock.db"))

	initialEpoch := waitForOpenEpoch(t, db, 30*time.Second)
	assertEpochIdentity(t, initialEpoch, e.xrayIdentity)
	if initialEpoch.Reason != "DISCOVERED" {
		t.Fatalf("initial epoch reason = %s, want DISCOVERED", initialEpoch.Reason)
	}
	t.Logf("initial epoch id=%s pid=%v ticks=%v reason=%s integrity=%s",
		initialEpoch.ID, nullableInt(initialEpoch.PID), nullableInt(initialEpoch.StartTicks),
		initialEpoch.Reason, initialEpoch.Integrity)

	// A. Exactly 64 MiB of application payload through real Trojan+TLS. The
	// same connection is kept for the NetDock-only restart below.
	conn := dialStage3Trojan(t, e, certPath, aliceSecret, echo.addr)
	connClosed := false
	defer func() {
		if !connClosed {
			_ = conn.Close()
		}
	}()
	sent, received := transferEchoFrames(t, conn, stage3TrafficFrames, 15*time.Second)
	wantDirection := uint64(stage3TrafficFrames) * stage3FrameSize
	if uint64(sent) != wantDirection || uint64(received) != wantDirection {
		t.Fatalf("bulk transfer sent=%d received=%d, want %d each direction", sent, received, wantDirection)
	}
	t.Logf("64 MiB transfer: sent=%d received=%d bytes each direction", sent, received)

	statsA := waitForStats(t, e.binary, runtimeKey, wantDirection, wantDirection, 30*time.Second)
	t.Logf("StatsService A: uplink=%d downlink=%d", statsA.Up, statsA.Down)
	if statsA.Up != wantDirection || statsA.Down != wantDirection {
		t.Fatalf("StatsService A = %d/%d, want %d/%d", statsA.Up, statsA.Down, wantDirection, wantDirection)
	}
	totalsA := waitForLedgerTotals(t, db, alice.ID, wantDirection, wantDirection, 30*time.Second)
	assertLedgerMatchesStats(t, "A", totalsA, statsA)
	waitForCursor(t, db, initialEpoch.ID, runtimeKey, "UPLINK", wantDirection, "KNOWN_ZERO_NEW_USER", 30*time.Second)
	waitForCursor(t, db, initialEpoch.ID, runtimeKey, "DOWNLINK", wantDirection, "KNOWN_ZERO_NEW_USER", 30*time.Second)
	gapsA := listGaps(t, db)
	if len(gapsA) != 0 {
		t.Fatalf("unexpected gaps after the 64 MiB transfer: %+v", gapsA)
	}
	logLedgerRows(t, db, alice.ID)

	// D (part 1): repeated identical samples must not append ledger rows.
	ledgerRowsA := countLedgerRows(t, db, alice.ID)
	waitForSampleAdvances(t, db, initialEpoch.ID, 2, 30*time.Second)
	totalsIdle := ledgerTotals(t, db, alice.ID)
	if totalsIdle.Up != totalsA.Up || totalsIdle.Down != totalsA.Down || countLedgerRows(t, db, alice.ID) != ledgerRowsA {
		t.Fatalf("idle sampling changed the ledger: before=%+v after=%+v rows=%d/%d",
			totalsA, totalsIdle, ledgerRowsA, countLedgerRows(t, db, alice.ID))
	}
	t.Log("idempotency: two further samples with unchanged counters appended nothing")

	// B. Graceful NetDock-only restart with the Xray identity unchanged.
	oldXrayIdentity := *e.xrayIdentity
	oldEpochID := initialEpoch.ID
	used := e.stopNetDockGracefully(t, 30*time.Second)
	if used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("NetDock shutdown used %s, want SIGTERM", used)
	}
	if !e.xrayIdentity.Alive() {
		t.Fatal("the adopted Xray died with NetDock; the keep-adopted-core seam is missing")
	}
	if e.xrayIdentity.PID != oldXrayIdentity.PID {
		t.Fatalf("Xray PID changed across a NetDock-only restart: %d -> %d", oldXrayIdentity.PID, e.xrayIdentity.PID)
	}
	closedEpoch := waitForEpochState(t, db, oldEpochID, "COMPLETE", true, 30*time.Second)
	if !closedEpoch.ClosedAt.Valid {
		t.Fatal("the epoch did not record a close time")
	}
	t.Logf("NetDock-only stop: same Xray pid=%d ticks=%d epoch=%s closed=%v",
		e.xrayIdentity.PID, e.xrayIdentity.StartTicks, oldEpochID, closedEpoch.ClosedAt.Int64)

	// Traffic accrued while NetDock is down goes through the still-running
	// core and must be ledgered only once after the restart.
	downtimeSent, downtimeReceived := transferEchoFrames(t, conn, stage3DowntimeFrames, 30*time.Second)
	if downtimeSent != downtimeReceived || downtimeSent != stage3DowntimeFrames*stage3FrameSize {
		t.Fatalf("downtime transfer sent=%d received=%d", downtimeSent, downtimeReceived)
	}
	t.Logf("NetDock downtime transfer: sent=%d received=%d bytes each direction", downtimeSent, downtimeReceived)

	e.startNetDockAdopting(t, xraySupervisor.PID(), runtimeConfig)
	e.waitForLiveAndReady(t)
	session = e.adminLogin(t)
	if !e.xrayIdentity.SameProcess(&oldXrayIdentity) {
		t.Fatal("the Xray identity changed across the NetDock-only restart")
	}
	reopened := waitForEpochState(t, db, oldEpochID, "OPEN", false, 30*time.Second)
	t.Logf("NetDock-only restart reopened epoch=%s reason=%s integrity=%s", reopened.ID, reopened.Reason, reopened.Integrity)

	wantAfterDowntime := wantDirection + uint64(stage3DowntimeFrames)*stage3FrameSize
	statsB := waitForStats(t, e.binary, runtimeKey, wantAfterDowntime, wantAfterDowntime, 30*time.Second)
	totalsB := waitForLedgerTotals(t, db, alice.ID, wantAfterDowntime, wantAfterDowntime, 30*time.Second)
	assertLedgerMatchesStats(t, "B", totalsB, statsB)
	if totalsB.Up-totalsA.Up != uint64(stage3DowntimeFrames)*stage3FrameSize ||
		totalsB.Down-totalsA.Down != uint64(stage3DowntimeFrames)*stage3FrameSize {
		t.Fatalf("downtime delta = %d/%d, want %d each direction",
			totalsB.Up-totalsA.Up, totalsB.Down-totalsA.Down, uint64(stage3DowntimeFrames)*stage3FrameSize)
	}
	waitForCursor(t, db, oldEpochID, runtimeKey, "UPLINK", wantAfterDowntime, "KNOWN_ZERO_NEW_USER", 30*time.Second)
	waitForCursor(t, db, oldEpochID, runtimeKey, "DOWNLINK", wantAfterDowntime, "KNOWN_ZERO_NEW_USER", 30*time.Second)
	if gaps := listGaps(t, db); len(gaps) != 0 {
		t.Fatalf("same-identity restart created gaps: %+v", gaps)
	}
	t.Logf("NetDock-only restart: cursor continued to %d/%d with no gap", totalsB.Up, totalsB.Down)

	// C. Xray restart while NetDock is down.
	oldEpochC := reopened
	oldIdentityC := *e.xrayIdentity
	used = e.stopNetDockGracefully(t, 30*time.Second)
	if used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("NetDock shutdown before the Xray restart used %s", used)
	}
	closedC := waitForEpochState(t, db, oldEpochC.ID, "COMPLETE", true, 30*time.Second)
	_ = conn.Close()
	connClosed = true

	newXrayIdentity := restartExternalXray(t, e, xraySupervisor, runtimeConfig, echo.addr, runtimeKey, &oldIdentityC)
	t.Logf("Xray restart while NetDock down: pid/ticks %d/%d -> %d/%d",
		oldIdentityC.PID, oldIdentityC.StartTicks, newXrayIdentity.PID, newXrayIdentity.StartTicks)

	// Accumulate B bytes in the new process before NetDock observes it.
	newConn := dialStage3Trojan(t, e, certPath, aliceSecret, echo.addr)
	newConnClosed := false
	defer func() {
		if !newConnClosed {
			_ = newConn.Close()
		}
	}()
	takeoverSent, takeoverReceived := transferEchoFrames(t, newConn, stage3TakeoverFrames, 30*time.Second)
	if takeoverSent != takeoverReceived || takeoverSent != stage3TakeoverFrames*stage3FrameSize {
		t.Fatalf("takeover transfer sent=%d received=%d", takeoverSent, takeoverReceived)
	}
	wantTakeover := uint64(stage3TakeoverFrames) * stage3FrameSize
	statsTakeover := waitForStats(t, e.binary, runtimeKey, wantTakeover, wantTakeover, 30*time.Second)
	if statsTakeover.Up != wantTakeover || statsTakeover.Down != wantTakeover {
		t.Fatalf("new core first counters = %d/%d, want %d/%d", statsTakeover.Up, statsTakeover.Down, wantTakeover, wantTakeover)
	}
	t.Logf("new core accumulated before adoption: uplink=%d downlink=%d", statsTakeover.Up, statsTakeover.Down)

	e.startNetDockAdopting(t, xraySupervisor.PID(), runtimeConfig)
	e.waitForLiveAndReady(t)
	session = e.adminLogin(t)
	newEpoch := waitForNewEpoch(t, db, oldEpochC.ID, newXrayIdentity, 30*time.Second)
	assertEpochIdentity(t, newEpoch, e.xrayIdentity)
	if newEpoch.Reason != "DISCOVERED" {
		t.Fatalf("new epoch reason = %s, want DISCOVERED", newEpoch.Reason)
	}
	if newEpoch.ID == oldEpochC.ID {
		t.Fatal("the new core reused the old epoch id")
	}
	oldAfterC := findEpoch(t, db, oldEpochC.ID)
	if oldAfterC.Integrity != "COMPLETE" {
		t.Fatalf("old epoch integrity = %s, want COMPLETE", oldAfterC.Integrity)
	}
	assertEpochIdentity(t, oldAfterC, &oldIdentityC)
	waitForCursor(t, db, newEpoch.ID, runtimeKey, "UPLINK", wantTakeover, "UNKNOWN_TAKEOVER", 30*time.Second)
	waitForCursor(t, db, newEpoch.ID, runtimeKey, "DOWNLINK", wantTakeover, "UNKNOWN_TAKEOVER", 30*time.Second)
	totalsAtTakeover := ledgerTotals(t, db, alice.ID)
	if totalsAtTakeover.Up != totalsB.Up || totalsAtTakeover.Down != totalsB.Down {
		t.Fatalf("the UNKNOWN_TAKEOVER baseline was ledgered: before=%+v after=%+v", totalsB, totalsAtTakeover)
	}
	if rows := ledgerRowsForEpoch(t, db, alice.ID, newEpoch.ID); len(rows) != 0 {
		t.Fatalf("the new epoch has ledger rows before any post-takeover traffic: %+v", rows)
	}
	gapsC := waitForTakeoverGaps(t, db, oldEpochC.ID, newEpoch.ID, 30*time.Second)
	logGaps(t, gapsC)
	var pausedGap *stage3GapRow
	for i := range gapsC {
		if gapsC[i].Reason == "COLLECTOR_PAUSED" && gapsC[i].EpochID == oldEpochC.ID {
			pausedGap = &gapsC[i]
		}
	}
	if pausedGap == nil {
		t.Fatal("the downtime COLLECTOR_PAUSED gap is missing")
	}
	if closedC.LastSampled.Valid && pausedGap.StartedAt != closedC.LastSampled.Int64 {
		t.Fatalf("downtime gap start = %d, want the old epoch last sample %d", pausedGap.StartedAt, closedC.LastSampled.Int64)
	}
	if !pausedGap.EndedAt.Valid || pausedGap.EndedAt.Int64 != newEpoch.OpenedAt {
		t.Fatalf("downtime gap end = %v, want new epoch open %d", pausedGap.EndedAt, newEpoch.OpenedAt)
	}
	t.Logf("gap timing: COLLECTOR_PAUSED start=%d (old last sample) end=%d (new epoch open)", pausedGap.StartedAt, pausedGap.EndedAt.Int64)
	oldCursors := listCursors(t, db, oldEpochC.ID, runtimeKey)
	if len(oldCursors) != 2 {
		t.Fatalf("old epoch cursors = %+v, want two directions", oldCursors)
	}
	for _, cursor := range oldCursors {
		if cursor.Last != wantAfterDowntime {
			t.Fatalf("old epoch %s cursor = %d, want %d", cursor.Direction, cursor.Last, wantAfterDowntime)
		}
	}
	t.Logf("takeover baseline: new epoch=%s cursor=%d/%d, ledger unchanged at %d/%d",
		newEpoch.ID, wantTakeover, wantTakeover, totalsB.Up, totalsB.Down)

	// Only C-B is ledgered after the baseline.
	postSent, postReceived := transferEchoFrames(t, newConn, stage3PostTakeoverFrames, 30*time.Second)
	if postSent != postReceived || postSent != stage3PostTakeoverFrames*stage3FrameSize {
		t.Fatalf("post-takeover transfer sent=%d received=%d", postSent, postReceived)
	}
	wantPost := wantTakeover + uint64(stage3PostTakeoverFrames)*stage3FrameSize
	statsC := waitForStats(t, e.binary, runtimeKey, wantPost, wantPost, 30*time.Second)
	totalsC := waitForLedgerTotals(t, db, alice.ID, totalsB.Up+uint64(stage3PostTakeoverFrames)*stage3FrameSize,
		totalsB.Down+uint64(stage3PostTakeoverFrames)*stage3FrameSize, 30*time.Second)
	increment := uint64(stage3PostTakeoverFrames) * stage3FrameSize
	if totalsC.Up-totalsB.Up != increment || totalsC.Down-totalsB.Down != increment {
		t.Fatalf("post-takeover ledger increment = %d/%d, want %d",
			totalsC.Up-totalsB.Up, totalsC.Down-totalsB.Down, increment)
	}
	newEpochRows := ledgerRowsForEpoch(t, db, alice.ID, newEpoch.ID)
	var newEpochUp, newEpochDown uint64
	for _, row := range newEpochRows {
		if row.Delta <= 0 {
			t.Fatalf("new epoch %s has a non-positive ledger delta: %+v", row.Direction, row)
		}
		switch row.Direction {
		case "UPLINK":
			newEpochUp += uint64(row.Delta)
		case "DOWNLINK":
			newEpochDown += uint64(row.Delta)
		}
	}
	if newEpochUp != increment || newEpochDown != increment {
		t.Fatalf("new epoch ledger sums = %d/%d, want %d each direction (rows=%+v)",
			newEpochUp, newEpochDown, increment, newEpochRows)
	}
	// The new process counter includes the unledgered takeover baseline:
	// StatsService = new-epoch ledger + UNKNOWN_TAKEOVER baseline.
	if statsC.Up-newEpochUp != wantTakeover || statsC.Down-newEpochDown != wantTakeover {
		t.Fatalf("takeover reconciliation failed: stats=%d/%d ledger=%d/%d baseline=%d",
			statsC.Up, statsC.Down, newEpochUp, newEpochDown, wantTakeover)
	}
	t.Logf("post-takeover: cursor=%d/%d ledger=%d/%d; StatsService=%d/%d = ledger + unledgered baseline %d",
		wantPost, wantPost, totalsC.Up, totalsC.Down, statsC.Up, statsC.Down, wantTakeover)

	// D (part 2): two more samples with no new traffic append nothing.
	rowsBeforeIdle := countLedgerRows(t, db, alice.ID)
	waitForSampleAdvances(t, db, newEpoch.ID, 2, 30*time.Second)
	totalsIdleC := ledgerTotals(t, db, alice.ID)
	if totalsIdleC.Up != totalsC.Up || totalsIdleC.Down != totalsC.Down || countLedgerRows(t, db, alice.ID) != rowsBeforeIdle {
		t.Fatalf("post-takeover idle sampling changed the ledger: before=%+v after=%+v rows=%d/%d",
			totalsC, totalsIdleC, rowsBeforeIdle, countLedgerRows(t, db, alice.ID))
	}
	t.Log("idempotency after takeover: further samples appended nothing")
	// A fresh session is used after the restart; the runtime endpoint must
	// expose the epoch integrity and the gaps without implying continuity.
	code, body := e.apiDo(t, "GET", "/api/v1/runtime?node_id=node-1", nil, session, "")
	if code != 200 {
		t.Fatalf("runtime = %d %s", code, string(body))
	}
	if !strings.Contains(string(body), newEpoch.ID) || !strings.Contains(string(body), "COLLECTOR_PAUSED") ||
		!strings.Contains(string(body), "UNKNOWN_TAKEOVER_BASELINE") {
		t.Fatalf("runtime output lacks the epoch/gap evidence: %s", string(body))
	}
	t.Log("runtime API exposes the new epoch and both gap reasons")
	t.Logf("usage_cycles rows=%d (no production reset surface was invoked)", usageCycleCount(t, db))

	// Clean shutdown and port/process proof.
	used = e.stopNetDockGracefully(t, 30*time.Second)
	if used != e2esupervisor.TerminationSIGTERM {
		t.Fatalf("final NetDock shutdown used %s", used)
	}
	termination, err := e.registry.Terminate(e.xrayPID, 10*time.Second)
	if err != nil {
		t.Fatalf("terminate test Xray: %v", err)
	}
	t.Logf("final cleanup: netdock=SIGTERM xray=%s", termination)
	if e.netdockIdentity.Alive() || e.xrayIdentity.Alive() {
		t.Fatal("a test process survived cleanup")
	}
	if !portFree(10085) || !portFree(e.httpPort) || !portFree(e.business) {
		t.Fatal("a test port is still bound after cleanup")
	}
	_ = newConn.Close()
	newConnClosed = true
	t.Log("cleanup: ports 10085, HTTP and business released; identities gone")
}

// startExternalXray starts the real Xray through the verified supervisor and
// registers its full identity with the test Registry. NetDock will adopt this
// process so a NetDock-only restart can keep it alive.
func startExternalXray(t *testing.T, e *stage1Env, runtimeConfig string) *e2esupervisor.Xray {
	t.Helper()
	supervisor := e2esupervisor.New(e.binary, runtimeConfig, e.xrayLog, filepath.Join(e.workdir, "xray.pid"), e.workdir)
	if err := supervisor.Start(); err != nil {
		t.Fatalf("start external xray: %v", err)
	}
	identity, err := e.registry.Register(supervisor.PID(), e.workdir)
	if err != nil {
		_ = supervisor.Stop()
		t.Fatalf("register external xray: %v", err)
	}
	e.xrayPID = supervisor.PID()
	e.xrayIdentity = identity
	waitForTCP(t, "127.0.0.1:10085", 15*time.Second)
	waitForTCP(t, "127.0.0.1:"+strconv.Itoa(e.business), 15*time.Second)
	t.Logf("external xray pid=%d ticks=%d", identity.PID, identity.StartTicks)
	return supervisor
}

// restartExternalXray restarts the core while NetDock is stopped. The runtime
// configuration is re-patched with the test-only loopback allowance before the
// new process loads it, and the new full identity is registered and compared.
func restartExternalXray(t *testing.T, e *stage1Env, supervisor *e2esupervisor.Xray, runtimeConfig, echoAddr, runtimeKey string, previous *e2esupervisor.ProcessIdentity) *e2esupervisor.ProcessIdentity {
	t.Helper()
	content, err := os.ReadFile(runtimeConfig)
	if err != nil {
		t.Fatalf("read runtime config before xray restart: %v", err)
	}
	if !strings.Contains(string(content), runtimeKey) {
		t.Fatalf("runtime config does not contain the active runtime key %q", runtimeKey)
	}
	allowTestEchoTarget(t, runtimeConfig, echoAddr)
	if err := supervisor.Restart(context.Background()); err != nil {
		t.Fatalf("restart external xray: %v", err)
	}
	identity, err := e.registry.Register(supervisor.PID(), e.workdir)
	if err != nil {
		t.Fatalf("register restarted xray: %v", err)
	}
	if previous != nil {
		if previous.PID == identity.PID || previous.StartTicks == identity.StartTicks || previous.SameProcess(identity) {
			t.Fatalf("xray restart kept the old identity: %+v -> %+v", previous, identity)
		}
		if previous.Exe != identity.Exe || previous.BootID != identity.BootID || previous.Workdir != identity.Workdir {
			t.Fatalf("xray restart changed pinned identity fields: %+v -> %+v", previous, identity)
		}
		if previous.Alive() {
			t.Fatal("the old xray identity is still alive after the restart")
		}
	}
	e.xrayPID = identity.PID
	e.xrayIdentity = identity
	waitForTCP(t, "127.0.0.1:10085", 15*time.Second)
	waitForTCP(t, "127.0.0.1:"+strconv.Itoa(e.business), 15*time.Second)
	return identity
}

// startNetDockAdopting starts netdock-e2e against an already-running core.
// NETDOCK_E2E_KEEP_ADOPTED_CORE asks the wrapper to leave the adopted core
// alive on exit; before that seam existed, this is the expected failure in
// the NetDock-only restart scenario.
func (e *stage1Env) startNetDockAdopting(t *testing.T, xrayPID int, runtimeConfig string) {
	t.Helper()
	pidPath := filepath.Join(e.workdir, "netdock.pid")
	_ = os.Remove(pidPath)
	cmd := exec.Command(e.e2eBin)
	env := make([]string, 0, len(os.Environ())+10)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "NETDOCK_E2E_ADOPT_PID=") ||
			strings.HasPrefix(entry, "NETDOCK_E2E_KEEP_ADOPTED_CORE=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env,
		"NETDOCK_CONFIG="+e.configPath,
		"NETDOCK_XRAY_BINARY="+e.binary,
		"NETDOCK_E2E_XRAY_CONFIG="+runtimeConfig,
		"NETDOCK_E2E_XRAY_LOG="+e.xrayLog,
		"NETDOCK_E2E_XRAY_PID_FILE="+filepath.Join(e.workdir, "xray.pid"),
		"NETDOCK_E2E_NETDOCK_PID_FILE="+pidPath,
		"NETDOCK_E2E_WORKDIR="+e.workdir,
		"NETDOCK_E2E_ADOPT_PID="+strconv.Itoa(xrayPID),
		"NETDOCK_E2E_KEEP_ADOPTED_CORE=1",
	)
	cmd.Env = env
	logFile, err := os.OpenFile(e.netdockLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open netdock log: %v", err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("start netdock-e2e in adopt mode: %v", err)
	}
	e.netdockCmd = cmd
	e.netdockPID = cmd.Process.Pid
	e.netdockDone = make(chan struct{})
	go func() {
		e.netdockWaitErr = cmd.Wait()
		close(e.netdockDone)
	}()
	t.Cleanup(func() { _ = logFile.Close() })
	identity, err := e.registry.Register(e.netdockPID, e.workdir)
	if err != nil {
		t.Fatalf("register adopted netdock: %v", err)
	}
	e.netdockIdentity = identity
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pidPath); err == nil {
			got := readPID(t, pidPath)
			if got != e.netdockPID {
				t.Fatalf("netdock pid file = %d, process = %d", got, e.netdockPID)
			}
			return
		}
		select {
		case <-e.netdockDone:
			t.Fatalf("netdock exited before writing its pid file:\n%s", tail(e.netdockLog))
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for the adopted netdock pid file:\n%s", tail(e.netdockLog))
}

func (e *stage1Env) waitForLiveAndReady(t *testing.T) {
	t.Helper()
	if code, body := e.waitForStatus("/health/live", 200, 30*time.Second); code != 200 {
		t.Fatalf("live = %d %s\n%s", code, body, tail(e.netdockLog))
	}
	if code, body := e.waitForStatus("/health/ready", 200, 60*time.Second); code != 200 {
		t.Fatalf("ready = %d %s\nnetdock:\n%s\nxray:\n%s", code, body, tail(e.netdockLog), tail(e.xrayLog))
	}
}

func waitForTCP(t *testing.T, address string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		lastErr = err
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("tcp %s did not become ready: %v", address, lastErr)
}

// dialStage3Trojan performs one TLS+Trojan handshake. It is called only after
// readiness and user state are established, so no probe payload is added to
// the measured 64 MiB window.
func dialStage3Trojan(t *testing.T, e *stage1Env, certPath, secret, target string) net.Conn {
	t.Helper()
	roots := e.certPool(t, certPath)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := e2etrojan.Dial(ctx, fmt.Sprintf("127.0.0.1:%d", e.business), "example.com", secret, target, roots)
	if err != nil {
		t.Fatalf("Trojan dial: %v", err)
	}
	return conn
}

// transferEchoFrames sends frames of application payload and requires the
// exact same bytes back. The first frame uses a short deadline so a missing
// test-only loopback allowance (Xray's private-IP block) fails fast instead of
// waiting for the blackhole timer.
func transferEchoFrames(t *testing.T, conn net.Conn, frames int, firstTimeout time.Duration) (sent, received int) {
	t.Helper()
	frame := make([]byte, stage3FrameSize)
	for i := range frame {
		frame[i] = byte(i % 251)
	}
	buffer := make([]byte, len(frame))
	for i := 0; i < frames; i++ {
		timeout := 30 * time.Second
		if i == 0 {
			timeout = firstTimeout
		}
		if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatalf("set transfer deadline: %v", err)
		}
		if err := writeAll(conn, frame); err != nil {
			t.Fatalf("frame %d write failed (check the test-only loopback finalRules allowance): %v", i, err)
		}
		if _, err := io.ReadFull(conn, buffer); err != nil {
			t.Fatalf("frame %d echo read failed: %v", i, err)
		}
		if !bytes.Equal(buffer, frame) {
			t.Fatalf("frame %d echo mismatch", i)
		}
		sent += len(frame)
		received += len(buffer)
	}
	_ = conn.SetDeadline(time.Time{})
	return sent, received
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

type stage3Stats struct {
	Up, Down    uint64
	UpPresent   bool
	DownPresent bool
}

func readStatsOnce(t *testing.T, binaryPath, runtimeKey string) stage3Stats {
	t.Helper()
	probe, err := process.NewBinaryVersionProbe(process.VersionProbeConfig{BinaryPath: binaryPath})
	if err != nil {
		t.Fatalf("version probe: %v", err)
	}
	adapter, err := xray.New(xray.Config{
		APIAddress:   "127.0.0.1:10085",
		VersionProbe: probe,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("xray adapter: %v", err)
	}
	defer adapter.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snapshot, err := adapter.ReadUserCounters(ctx)
	if err != nil {
		t.Fatalf("ReadUserCounters: %v", err)
	}
	var stats stage3Stats
	for _, counter := range snapshot.Counters {
		if counter.RuntimeKey != runtimeKey {
			continue
		}
		switch counter.Direction {
		case "UPLINK":
			stats.Up, stats.UpPresent = counter.Bytes, true
		case "DOWNLINK":
			stats.Down, stats.DownPresent = counter.Bytes, true
		}
	}
	return stats
}

func waitForStats(t *testing.T, binaryPath, runtimeKey string, up, down uint64, timeout time.Duration) stage3Stats {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last stage3Stats
	for time.Now().Before(deadline) {
		last = readStatsOnce(t, binaryPath, runtimeKey)
		if last.UpPresent && last.DownPresent && last.Up == up && last.Down == down {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("StatsService did not reach %d/%d; last=%+v", up, down, last)
	return last
}

type stage3EpochRow struct {
	ID          string
	PID         sql.NullInt64
	BootID      sql.NullString
	StartTicks  sql.NullInt64
	Reason      string
	Integrity   string
	Anomaly     sql.NullString
	OpenedAt    int64
	LastSampled sql.NullInt64
	ClosedAt    sql.NullInt64
}

func listEpochs(t *testing.T, db *sql.DB) []stage3EpochRow {
	t.Helper()
	rows, err := db.Query(`
		SELECT id, pid, boot_id, process_start_ticks, reason, integrity_status,
		       anomaly_reason, opened_at_ms, last_sampled_at_ms, closed_at_ms
		FROM core_epochs WHERE node_id = 'node-1'
		ORDER BY opened_at_ms, id`)
	if err != nil {
		t.Fatalf("list epochs: %v", err)
	}
	defer rows.Close()
	var epochs []stage3EpochRow
	for rows.Next() {
		var epoch stage3EpochRow
		if err := rows.Scan(&epoch.ID, &epoch.PID, &epoch.BootID, &epoch.StartTicks,
			&epoch.Reason, &epoch.Integrity, &epoch.Anomaly, &epoch.OpenedAt,
			&epoch.LastSampled, &epoch.ClosedAt); err != nil {
			t.Fatalf("scan epoch: %v", err)
		}
		epochs = append(epochs, epoch)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list epochs: %v", err)
	}
	return epochs
}

func findEpoch(t *testing.T, db *sql.DB, id string) stage3EpochRow {
	t.Helper()
	for _, epoch := range listEpochs(t, db) {
		if epoch.ID == id {
			return epoch
		}
	}
	t.Fatalf("epoch %s not found", id)
	return stage3EpochRow{}
}

func waitForOpenEpoch(t *testing.T, db *sql.DB, timeout time.Duration) stage3EpochRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, epoch := range listEpochs(t, db) {
			if epoch.Integrity == "OPEN" {
				return epoch
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no OPEN epoch appeared")
	return stage3EpochRow{}
}

func waitForEpochState(t *testing.T, db *sql.DB, id, integrity string, closed bool, timeout time.Duration) stage3EpochRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last stage3EpochRow
	for time.Now().Before(deadline) {
		last = findEpoch(t, db, id)
		if last.Integrity == integrity && last.ClosedAt.Valid == closed {
			return last
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("epoch %s did not reach %s closed=%v; last=%+v", id, integrity, closed, last)
	return last
}

func waitForNewEpoch(t *testing.T, db *sql.DB, oldID string, identity *e2esupervisor.ProcessIdentity, timeout time.Duration) stage3EpochRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, epoch := range listEpochs(t, db) {
			if epoch.ID == oldID || !epoch.PID.Valid || uint64(epoch.PID.Int64) != uint64(identity.PID) {
				continue
			}
			if epoch.StartTicks.Valid && uint64(epoch.StartTicks.Int64) == identity.StartTicks {
				return epoch
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no epoch with the new xray identity (pid=%d ticks=%d) appeared", identity.PID, identity.StartTicks)
	return stage3EpochRow{}
}

func assertEpochIdentity(t *testing.T, epoch stage3EpochRow, identity *e2esupervisor.ProcessIdentity) {
	t.Helper()
	if identity == nil || !epoch.PID.Valid || epoch.PID.Int64 != int64(identity.PID) {
		t.Fatalf("epoch pid = %v, want %d", epoch.PID, identity.PID)
	}
	if !epoch.StartTicks.Valid || uint64(epoch.StartTicks.Int64) != identity.StartTicks {
		t.Fatalf("epoch ticks = %v, want %d", epoch.StartTicks, identity.StartTicks)
	}
	if !epoch.BootID.Valid || epoch.BootID.String != identity.BootID {
		t.Fatalf("epoch boot id = %v, want %s", epoch.BootID, identity.BootID)
	}
}

type stage3CursorRow struct {
	EpochID   string
	Direction string
	Last      uint64
	Baseline  string
}

func listCursors(t *testing.T, db *sql.DB, epochID, runtimeKey string) []stage3CursorRow {
	t.Helper()
	rows, err := db.Query(`
		SELECT core_epoch_id, direction, last_counter_bytes, baseline_kind
		FROM traffic_cursors
		WHERE node_id = 'node-1' AND core_epoch_id = ? AND runtime_key = ?
		ORDER BY direction`, epochID, runtimeKey)
	if err != nil {
		t.Fatalf("list cursors: %v", err)
	}
	defer rows.Close()
	var cursors []stage3CursorRow
	for rows.Next() {
		var cursor stage3CursorRow
		var last int64
		if err := rows.Scan(&cursor.EpochID, &cursor.Direction, &last, &cursor.Baseline); err != nil {
			t.Fatalf("scan cursor: %v", err)
		}
		cursor.Last = uint64(last)
		cursors = append(cursors, cursor)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list cursors: %v", err)
	}
	return cursors
}

func waitForCursor(t *testing.T, db *sql.DB, epochID, runtimeKey, direction string, want uint64, baseline string, timeout time.Duration) stage3CursorRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []stage3CursorRow
	for time.Now().Before(deadline) {
		last = listCursors(t, db, epochID, runtimeKey)
		for _, cursor := range last {
			if cursor.Direction != direction {
				continue
			}
			if cursor.Last > want {
				t.Fatalf("cursor %s/%s advanced to %d, want %d", epochID, direction, cursor.Last, want)
			}
			if cursor.Last == want && cursor.Baseline == baseline {
				return cursor
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("cursor %s/%s did not reach %d/%s; last=%+v", epochID, direction, want, baseline, last)
	return stage3CursorRow{}
}

type stage3LedgerTotals struct {
	Up, Down   uint64
	UpRows     int
	DownRows   int
	Rows       int
	UniqueKeys int
}

func ledgerTotals(t *testing.T, db *sql.DB, userID string) stage3LedgerTotals {
	t.Helper()
	totals := stage3LedgerTotals{}
	rows, err := db.Query(`
		SELECT direction, COALESCE(SUM(delta_bytes), 0), COUNT(*)
		FROM usage_ledger WHERE user_id = ?
		GROUP BY direction`, userID)
	if err != nil {
		t.Fatalf("ledger totals: %v", err)
	}
	for rows.Next() {
		var direction string
		var sum int64
		var count int
		if err := rows.Scan(&direction, &sum, &count); err != nil {
			rows.Close()
			t.Fatalf("scan ledger totals: %v", err)
		}
		switch direction {
		case "UPLINK":
			totals.Up, totals.UpRows = uint64(sum), count
		case "DOWNLINK":
			totals.Down, totals.DownRows = uint64(sum), count
		}
		totals.Rows += count
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("ledger totals: %v", err)
	}
	rows.Close()
	if err := db.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT idempotency_key) FROM usage_ledger WHERE user_id = ?`, userID).
		Scan(&totals.Rows, &totals.UniqueKeys); err != nil {
		t.Fatalf("ledger key counts: %v", err)
	}
	return totals
}

func countLedgerRows(t *testing.T, db *sql.DB, userID string) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_ledger WHERE user_id = ?`, userID).Scan(&count); err != nil {
		t.Fatalf("count ledger rows: %v", err)
	}
	return count
}

func waitForLedgerTotals(t *testing.T, db *sql.DB, userID string, up, down uint64, timeout time.Duration) stage3LedgerTotals {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last stage3LedgerTotals
	for time.Now().Before(deadline) {
		last = ledgerTotals(t, db, userID)
		if last.Up > up || last.Down > down {
			t.Fatalf("ledger overshot: got %d/%d want %d/%d", last.Up, last.Down, up, down)
		}
		if last.Up == up && last.Down == down {
			if last.Rows != last.UniqueKeys {
				t.Fatalf("ledger idempotency keys are not unique: rows=%d unique=%d", last.Rows, last.UniqueKeys)
			}
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("ledger did not reach %d/%d; last=%+v", up, down, last)
	return last
}

func assertLedgerMatchesStats(t *testing.T, phase string, totals stage3LedgerTotals, stats stage3Stats) {
	t.Helper()
	if totals.Up != stats.Up || totals.Down != stats.Down {
		t.Fatalf("%s ledger %d/%d != StatsService %d/%d", phase, totals.Up, totals.Down, stats.Up, stats.Down)
	}
	if totals.UpRows == 0 || totals.DownRows == 0 {
		t.Fatalf("%s ledger has no rows in one direction: %+v", phase, totals)
	}
}

type stage3LedgerRow struct {
	EpochID    string
	Direction  string
	Delta      int64
	Before     int64
	After      int64
	ObservedAt int64
}

func ledgerRowsForEpoch(t *testing.T, db *sql.DB, userID, epochID string) []stage3LedgerRow {
	t.Helper()
	rows, err := db.Query(`
		SELECT core_epoch_id, direction, delta_bytes, counter_before, counter_after, observed_at_ms
		FROM usage_ledger WHERE user_id = ? AND core_epoch_id = ?
		ORDER BY observed_at_ms, direction`, userID, epochID)
	if err != nil {
		t.Fatalf("ledger rows: %v", err)
	}
	defer rows.Close()
	var ledger []stage3LedgerRow
	for rows.Next() {
		var row stage3LedgerRow
		if err := rows.Scan(&row.EpochID, &row.Direction, &row.Delta, &row.Before, &row.After, &row.ObservedAt); err != nil {
			t.Fatalf("scan ledger row: %v", err)
		}
		ledger = append(ledger, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("ledger rows: %v", err)
	}
	return ledger
}

func logLedgerRows(t *testing.T, db *sql.DB, userID string) {
	t.Helper()
	rows, err := db.Query(`
		SELECT core_epoch_id, direction, delta_bytes, counter_before, counter_after
		FROM usage_ledger WHERE user_id = ? ORDER BY observed_at_ms, direction`, userID)
	if err != nil {
		t.Fatalf("log ledger rows: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var epochID, direction string
		var delta, before, after int64
		if err := rows.Scan(&epochID, &direction, &delta, &before, &after); err != nil {
			t.Fatalf("scan ledger row: %v", err)
		}
		t.Logf("ledger epoch=%s direction=%s delta=%d before=%d after=%d", epochID, direction, delta, before, after)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("log ledger rows: %v", err)
	}
}

type stage3GapRow struct {
	EpochID     string
	RuntimeKey  string
	Reason      string
	StartedAt   int64
	EndedAt     sql.NullInt64
	LastKnown   sql.NullInt64
	DetailsJSON string
}

func listGaps(t *testing.T, db *sql.DB) []stage3GapRow {
	t.Helper()
	rows, err := db.Query(`
		SELECT core_epoch_id, COALESCE(runtime_key, ''), reason, started_at_ms,
		       ended_at_ms, last_known_counter, details_json
		FROM traffic_gaps WHERE node_id = 'node-1'
		ORDER BY started_at_ms, id`)
	if err != nil {
		t.Fatalf("list gaps: %v", err)
	}
	defer rows.Close()
	var gaps []stage3GapRow
	for rows.Next() {
		var gap stage3GapRow
		if err := rows.Scan(&gap.EpochID, &gap.RuntimeKey, &gap.Reason, &gap.StartedAt,
			&gap.EndedAt, &gap.LastKnown, &gap.DetailsJSON); err != nil {
			t.Fatalf("scan gap: %v", err)
		}
		gaps = append(gaps, gap)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list gaps: %v", err)
	}
	return gaps
}

func waitForTakeoverGaps(t *testing.T, db *sql.DB, oldEpochID, newEpochID string, timeout time.Duration) []stage3GapRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var gaps []stage3GapRow
	for time.Now().Before(deadline) {
		gaps = listGaps(t, db)
		var paused, takeover bool
		for _, gap := range gaps {
			if gap.Reason == "COLLECTOR_PAUSED" && gap.EpochID == oldEpochID && gap.EndedAt.Valid {
				paused = true
			}
			if gap.Reason == "UNKNOWN_TAKEOVER_BASELINE" && gap.EpochID == newEpochID {
				takeover = true
			}
			if gap.Reason == "UNGRACEFUL_EXIT" {
				t.Fatalf("unexpected UNGRACEFUL_EXIT gap after an orderly NetDock stop: %+v", gap)
			}
		}
		if paused && takeover {
			return gaps
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("takeover gaps did not appear: %+v", gaps)
	return gaps
}

func logGaps(t *testing.T, gaps []stage3GapRow) {
	t.Helper()
	for _, gap := range gaps {
		end := "open"
		if gap.EndedAt.Valid {
			end = strconv.FormatInt(gap.EndedAt.Int64, 10)
		}
		t.Logf("gap epoch=%s reason=%s runtime_key=%s start=%d end=%s details=%s",
			gap.EpochID, gap.Reason, gap.RuntimeKey, gap.StartedAt, end, gap.DetailsJSON)
	}
}

func waitForSampleAdvances(t *testing.T, db *sql.DB, epochID string, advances int, timeout time.Duration) int64 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last int64
	var seen int
	for time.Now().Before(deadline) {
		epoch := findEpoch(t, db, epochID)
		if epoch.LastSampled.Valid {
			if last == 0 {
				last = epoch.LastSampled.Int64
			} else if epoch.LastSampled.Int64 > last {
				last = epoch.LastSampled.Int64
				seen++
				if seen >= advances {
					return last
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("epoch %s saw %d sample advances, want %d", epochID, seen, advances)
	return last
}

func usageCycleCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM usage_cycles`).Scan(&count); err != nil {
		t.Fatalf("count usage cycles: %v", err)
	}
	return count
}

func openStage3DB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open read-only traffic db: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		t.Fatalf("ping read-only traffic db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func nullableInt(value sql.NullInt64) any {
	if value.Valid {
		return value.Int64
	}
	return "NULL"
}
