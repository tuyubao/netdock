package agent

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/core"
)

type trafficProbe struct {
	identity core.CoreProcessIdentity
	err      error
}

func (p trafficProbe) Probe(context.Context) (core.CoreProcessIdentity, error) {
	return p.identity, p.err
}

type trafficCounters struct {
	counters []core.UserCounter
	err      error
}

func (c trafficCounters) ReadUserCounters(context.Context) (core.CounterSnapshot, error) {
	return core.CounterSnapshot{Counters: c.counters}, c.err
}

func TestTrafficSamplerBuildsBatchesAndBoundedOverflowGap(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "agent"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.UnixMilli(1_000_000)
	probe := trafficProbe{identity: core.CoreProcessIdentity{
		PID: 42, BootID: "boot", StartTicks: 7, StartedAt: time.UnixMilli(900_000), UptimeSeconds: 100,
	}}
	counters := trafficCounters{counters: []core.UserCounter{
		{RuntimeKey: "nd:cred-1", Direction: core.DirectionUplink, Bytes: 100},
		{RuntimeKey: "nd:cred-1", Direction: core.DirectionDownlink, Bytes: 200},
		{RuntimeKey: "external", Direction: core.DirectionUplink, Bytes: 999},
	}}
	sampler, err := NewTrafficSampler(store, counters, probe, "node-1", 2, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	first, err := sampler.Sample(context.Background())
	if err != nil || first == nil || first.Sequence != 1 || len(first.Counters) != 1 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if first.Counters[0].Uplink != 100 || first.Counters[0].Downlink != 200 {
		t.Fatalf("counters = %+v", first.Counters)
	}
	if agentproto.TrafficBatchDigest(*first) != first.SHA256 {
		t.Fatal("batch digest does not verify")
	}
	now = now.Add(5 * time.Second)
	counters.counters = []core.UserCounter{{RuntimeKey: "nd:cred-1", Direction: core.DirectionUplink, Bytes: 150}}
	second, err := sampler.Sample(context.Background())
	if err != nil || second.Sequence != 2 {
		t.Fatalf("second = %+v, %v", second, err)
	}
	now = now.Add(5 * time.Second)
	counters.counters = []core.UserCounter{{RuntimeKey: "nd:cred-1", Direction: core.DirectionUplink, Bytes: 180}}
	third, err := sampler.Sample(context.Background())
	if err != nil || third.Sequence != 3 {
		t.Fatalf("third = %+v, %v", third, err)
	}
	pending, err := store.PendingTrafficBatches(context.Background(), 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = %d, %v", len(pending), err)
	}
	foundOverflow := false
	for _, batch := range pending {
		if batch.Gap != nil && batch.Gap.Reason == "AGENT_CACHE_OVERFLOW" {
			foundOverflow = true
		}
	}
	if !foundOverflow {
		t.Fatalf("no overflow gap marker in %+v", pending)
	}
}

func TestTrafficSamplerRecordsGapWhenCoreUnavailable(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "agent"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.UnixMilli(1_000_000)
	probe := trafficProbe{err: errors.New("down")}
	sampler, err := NewTrafficSampler(store, trafficCounters{}, probe, "node-1", 100, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	batch, err := sampler.Sample(context.Background())
	if err != nil || batch.Gap == nil || batch.Gap.Reason != "AGENT_EPOCH_LOST" {
		t.Fatalf("gap batch = %+v, %v", batch, err)
	}
	counters := trafficCounters{err: errors.New("api down")}
	probe.identity = core.CoreProcessIdentity{PID: 1, BootID: "b", StartTicks: 2, StartedAt: time.UnixMilli(900_000)}
	probe.err = nil
	sampler.counters = counters
	sampler.probe = probe
	batch, err = sampler.Sample(context.Background())
	if err != nil || batch.Gap == nil || batch.Gap.Reason != "COLLECTOR_PAUSED" {
		t.Fatalf("collector gap = %+v, %v", batch, err)
	}
}
