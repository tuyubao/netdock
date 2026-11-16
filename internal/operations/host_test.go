package operations

import (
	"math"
	"testing"
)

func TestCPUUsageUsesTheDifferenceBetweenSamples(t *testing.T) {
	before, err := parseCPUSample("cpu  100 20 30 850 10 0 0 0 0 0\n")
	if err != nil {
		t.Fatalf("before: %v", err)
	}
	after, err := parseCPUSample("cpu  150 20 40 890 10 0 0 0 0 0\n")
	if err != nil {
		t.Fatalf("after: %v", err)
	}
	got := cpuUsage(before, after)
	if math.Abs(got-60) > 0.001 {
		t.Fatalf("usage = %v, want 60", got)
	}
}

func TestMeminfoReportsUsedMemoryAndSwap(t *testing.T) {
	state, err := parseMeminfo([]byte("MemTotal: 1000 kB\nMemAvailable: 250 kB\nSwapTotal: 400 kB\nSwapFree: 100 kB\n"))
	if err != nil {
		t.Fatalf("parseMeminfo: %v", err)
	}
	if state.MemoryTotalBytes != 1024000 || state.MemoryUsedBytes != 768000 {
		t.Fatalf("memory = %+v", state)
	}
	if state.SwapTotalBytes != 409600 || state.SwapUsedBytes != 307200 {
		t.Fatalf("swap = %+v", state)
	}
}

func TestParseNetworkCountersSkipsLoopbackAndSumsInterfaces(t *testing.T) {
	received, transmitted, err := parseNetworkCounters([]byte("Inter-| Receive | Transmit\n face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed\n lo: 100 1 0 0 0 0 0 0 200 1 0 0 0 0 0 0\n eth0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0\n wg0: 3000 1 0 0 0 0 0 0 4000 1 0 0 0 0 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if received != 4000 || transmitted != 6000 {
		t.Fatalf("unexpected counters rx=%d tx=%d", received, transmitted)
	}
}

func TestNetworkRateNeverGoesNegativeOnCounterReset(t *testing.T) {
	down, up := networkRate(2000, 3000, 1000, 1000, 2)
	if down != 0 || up != 0 {
		t.Fatalf("counter reset produced rates down=%d up=%d", down, up)
	}
}
