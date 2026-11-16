package operations

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// HostState is a point-in-time observation of the management host.
type HostState struct {
	Available         bool    `json:"available"`
	CPUUsagePercent   float64 `json:"cpu_usage_percent"`
	MemoryUsedBytes   uint64  `json:"memory_used_bytes"`
	MemoryTotalBytes  uint64  `json:"memory_total_bytes"`
	StorageUsedBytes  uint64  `json:"storage_used_bytes"`
	StorageTotalBytes uint64  `json:"storage_total_bytes"`
	SwapUsedBytes     uint64  `json:"swap_used_bytes"`
	SwapTotalBytes    uint64  `json:"swap_total_bytes"`
	UptimeSeconds     uint64  `json:"uptime_seconds"`
	ObservedAtMs      int64   `json:"observed_at_ms"`
	NetworkUpBps      uint64  `json:"network_up_bps"`
	NetworkDownBps    uint64  `json:"network_down_bps"`
}

type cpuSample struct{ total, idle uint64 }

func parseCPUSample(content string) (cpuSample, error) {
	fields := strings.Fields(strings.SplitN(content, "\n", 2)[0])
	if len(fields) < 6 || fields[0] != "cpu" {
		return cpuSample{}, fmt.Errorf("invalid aggregate cpu line")
	}
	var values []uint64
	for _, raw := range fields[1:] {
		value, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return cpuSample{}, err
		}
		values = append(values, value)
	}
	var total uint64
	for _, value := range values {
		total += value
	}
	return cpuSample{total: total, idle: values[3] + values[4]}, nil
}

func cpuUsage(before, after cpuSample) float64 {
	if after.total <= before.total || after.idle < before.idle {
		return 0
	}
	total := after.total - before.total
	idle := after.idle - before.idle
	if idle >= total {
		return 0
	}
	return float64(total-idle) * 100 / float64(total)
}

func parseMeminfo(content []byte) (HostState, error) {
	values := map[string]uint64{}
	for _, line := range strings.Split(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		values[strings.TrimSuffix(fields[0], ":")] = value * 1024
	}
	if values["MemTotal"] == 0 {
		return HostState{}, fmt.Errorf("MemTotal is unavailable")
	}
	state := HostState{MemoryTotalBytes: values["MemTotal"], SwapTotalBytes: values["SwapTotal"]}
	state.MemoryUsedBytes = state.MemoryTotalBytes - min(state.MemoryTotalBytes, values["MemAvailable"])
	state.SwapUsedBytes = state.SwapTotalBytes - min(state.SwapTotalBytes, values["SwapFree"])
	return state, nil
}

func parseNetworkCounters(content []byte) (uint64, uint64, error) {
	var received, transmitted uint64
	found := false
	for _, line := range strings.Split(string(content), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "lo" {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(fields[0], 10, 64)
		tx, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		received += rx
		transmitted += tx
		found = true
	}
	if !found {
		return 0, 0, fmt.Errorf("network counters are unavailable")
	}
	return received, transmitted, nil
}

func networkRate(beforeRX, beforeTX, afterRX, afterTX uint64, elapsedSeconds float64) (uint64, uint64) {
	if elapsedSeconds <= 0 || afterRX < beforeRX || afterTX < beforeTX {
		return 0, 0
	}
	return uint64(float64(afterRX-beforeRX) / elapsedSeconds), uint64(float64(afterTX-beforeTX) / elapsedSeconds)
}

// ObserveHost samples Linux procfs and the root filesystem. Failure leaves
// Available false rather than fabricating partial resource values.
func ObserveHost(ctx context.Context) HostState {
	started := time.Now()
	networkBeforeRaw, _ := os.ReadFile("/proc/net/dev")
	networkBeforeRX, networkBeforeTX, _ := parseNetworkCounters(networkBeforeRaw)
	firstRaw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return HostState{}
	}
	first, err := parseCPUSample(string(firstRaw))
	if err != nil {
		return HostState{}
	}
	timer := time.NewTimer(120 * time.Millisecond)
	select {
	case <-ctx.Done():
		timer.Stop()
		return HostState{}
	case <-timer.C:
	}
	secondRaw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return HostState{}
	}
	second, err := parseCPUSample(string(secondRaw))
	if err != nil {
		return HostState{}
	}
	state, err := func() (HostState, error) {
		raw, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return HostState{}, err
		}
		return parseMeminfo(raw)
	}()
	if err != nil {
		return HostState{}
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs("/", &fs); err != nil {
		return HostState{}
	}
	state.StorageTotalBytes = fs.Blocks * uint64(fs.Bsize)
	state.StorageUsedBytes = (fs.Blocks - fs.Bavail) * uint64(fs.Bsize)
	uptimeRaw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return HostState{}
	}
	uptime, err := strconv.ParseFloat(strings.Fields(string(uptimeRaw))[0], 64)
	if err != nil {
		return HostState{}
	}
	state.CPUUsagePercent = cpuUsage(first, second)
	state.UptimeSeconds = uint64(uptime)
	if networkAfterRaw, readErr := os.ReadFile("/proc/net/dev"); readErr == nil {
		if rx, tx, parseErr := parseNetworkCounters(networkAfterRaw); parseErr == nil {
			state.NetworkDownBps, state.NetworkUpBps = networkRate(networkBeforeRX, networkBeforeTX, rx, tx, time.Since(started).Seconds())
		}
	}
	state.ObservedAtMs = time.Now().UnixMilli()
	state.Available = true
	return state
}
