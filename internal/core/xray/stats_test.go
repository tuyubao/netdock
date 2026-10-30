package xray

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"netdock/internal/core"
	statscmd "netdock/internal/xraypb/app/stats/command"
)

func TestReadUserCountersParsesUplinkAndDownlink(t *testing.T) {
	fake := newFakeXray()
	fake.stats = []*statscmd.Stat{
		{Name: "user>>>user@example.com>>>traffic>>>uplink", Value: 1200},
		{Name: "user>>>user@example.com>>>traffic>>>downlink", Value: 3400},
	}
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	snapshot, err := adapter.ReadUserCounters(context.Background())
	if err != nil {
		t.Fatalf("ReadUserCounters: %v", err)
	}
	if len(snapshot.Counters) != 2 {
		t.Fatalf("got %d counters, want 2", len(snapshot.Counters))
	}

	byDirection := map[core.Direction]uint64{}
	for _, counter := range snapshot.Counters {
		if counter.RuntimeKey != "user@example.com" {
			t.Fatalf("unexpected runtime key %q", counter.RuntimeKey)
		}
		byDirection[counter.Direction] = counter.Bytes
	}
	if byDirection[core.DirectionUplink] != 1200 {
		t.Fatalf("uplink = %d, want 1200", byDirection[core.DirectionUplink])
	}
	if byDirection[core.DirectionDownlink] != 3400 {
		t.Fatalf("downlink = %d, want 3400", byDirection[core.DirectionDownlink])
	}
	if snapshot.ObservedAt.IsZero() {
		t.Fatal("the snapshot has no observation time")
	}
}

func TestReadUserCountersReportsOnlyTheCountersTheCoreKnows(t *testing.T) {
	fake := newFakeXray()
	fake.stats = []*statscmd.Stat{
		{Name: "user>>>user@example.com>>>traffic>>>uplink", Value: 10},
	}
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	snapshot, err := adapter.ReadUserCounters(context.Background())
	if err != nil {
		t.Fatalf("ReadUserCounters: %v", err)
	}
	if len(snapshot.Counters) != 1 {
		t.Fatalf("got %d counters, want 1", len(snapshot.Counters))
	}
	if snapshot.Counters[0].Direction != core.DirectionUplink {
		t.Fatalf("direction = %q, want %q", snapshot.Counters[0].Direction, core.DirectionUplink)
	}
}

func TestReadUserCountersIgnoresCountersOfOtherKinds(t *testing.T) {
	fake := newFakeXray()
	fake.stats = []*statscmd.Stat{
		{Name: "outbound>>>proxy>>>traffic>>>uplink", Value: 99},
		{Name: "inbound>>>inbound-1>>>traffic>>>downlink", Value: 99},
		{Name: "user>>>user@example.com>>>traffic>>>uplink", Value: 5},
	}
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	snapshot, err := adapter.ReadUserCounters(context.Background())
	if err != nil {
		t.Fatalf("ReadUserCounters: %v", err)
	}
	if len(snapshot.Counters) != 1 {
		t.Fatalf("got %d counters, want 1", len(snapshot.Counters))
	}
	if snapshot.Counters[0].RuntimeKey != "user@example.com" {
		t.Fatalf("unexpected runtime key %q", snapshot.Counters[0].RuntimeKey)
	}
}

func TestReadUserCountersRejectsAnAbnormalUserCounterName(t *testing.T) {
	fake := newFakeXray()
	fake.stats = []*statscmd.Stat{
		{Name: "user>>>user@example.com>>>online", Value: 1},
	}
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	_, err := adapter.ReadUserCounters(context.Background())
	if !errors.Is(err, core.ErrAbnormalResponse) {
		t.Fatalf("error = %v, want %v", err, core.ErrAbnormalResponse)
	}
}

func TestReadUserCountersRejectsANegativeValue(t *testing.T) {
	fake := newFakeXray()
	fake.stats = []*statscmd.Stat{
		{Name: "user>>>user@example.com>>>traffic>>>uplink", Value: -1},
	}
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	_, err := adapter.ReadUserCounters(context.Background())
	if !errors.Is(err, core.ErrAbnormalResponse) {
		t.Fatalf("error = %v, want %v", err, core.ErrAbnormalResponse)
	}
}

func TestReadUserCountersRejectsADuplicateCounter(t *testing.T) {
	fake := newFakeXray()
	fake.stats = []*statscmd.Stat{
		{Name: "user>>>user@example.com>>>traffic>>>uplink", Value: 1},
		{Name: "user>>>user@example.com>>>traffic>>>uplink", Value: 2},
	}
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	_, err := adapter.ReadUserCounters(context.Background())
	if !errors.Is(err, core.ErrAbnormalResponse) {
		t.Fatalf("error = %v, want %v", err, core.ErrAbnormalResponse)
	}
}

func TestReadUserCountersQueriesTheUserCounters(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	if _, err := adapter.ReadUserCounters(context.Background()); err != nil {
		t.Fatalf("ReadUserCounters: %v", err)
	}
	if fake.statsPattern != userCounterPattern {
		t.Fatalf("pattern = %q, want %q", fake.statsPattern, userCounterPattern)
	}
}

func TestReadUserCountersMapsUnavailable(t *testing.T) {
	fake := newFakeXray()
	fake.statsErr = status.Error(codes.Unavailable, "the core is restarting")
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	_, err := adapter.ReadUserCounters(context.Background())
	if !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("error = %v, want %v", err, core.ErrUnavailable)
	}
}

func TestReadUserCountersTimesOut(t *testing.T) {
	fake := newFakeXray()
	fake.statsDelay = 2 * time.Second
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, func(cfg *Config) {
		cfg.CallTimeout = 100 * time.Millisecond
	})

	_, err := adapter.ReadUserCounters(context.Background())
	if !errors.Is(err, core.ErrDeadlineExceeded) {
		t.Fatalf("error = %v, want %v", err, core.ErrDeadlineExceeded)
	}
}

func TestReadUserCountersFailsWhenTheCoreIsGone(t *testing.T) {
	fake := newFakeXray()
	address, stop := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)
	stop()

	_, err := adapter.ReadUserCounters(context.Background())
	if !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("error = %v, want %v", err, core.ErrUnavailable)
	}
}
