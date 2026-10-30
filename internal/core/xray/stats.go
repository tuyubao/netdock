package xray

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"netdock/internal/core"
	statscmd "netdock/internal/xraypb/app/stats/command"
)

// userCounterPattern selects the counters that belong to a user.
//
// Xray matches the pattern of QueryStats as a plain substring, not as a
// regular expression, so the pattern has to be a literal part of the counter
// name. Every user counter starts with "user>>>"; the inbound, outbound and
// online counters do not.
const userCounterPattern = "user>>>"

// userCounterExpression is the strict shape of a user traffic counter name:
// "user>>><runtime key>>>traffic>>>uplink" or "...>>>downlink".
var userCounterExpression = regexp.MustCompile(`^user>>>([^>]+)>>>traffic>>>(uplink|downlink)$`)

// ReadUserCounters reads the per user, per direction traffic counters.
//
// The counters are cumulative since the core started; the adapter never asks
// the core to reset them. A (runtime key, direction) pair that the core does
// not report is absent from the snapshot, which means "not observed" and not
// "zero".
func (a *Adapter) ReadUserCounters(ctx context.Context) (core.CounterSnapshot, error) {
	var response *statscmd.QueryStatsResponse
	err := a.call(ctx, "ReadUserCounters", func(callCtx context.Context) error {
		var callErr error
		response, callErr = a.stats.QueryStats(callCtx, &statscmd.QueryStatsRequest{
			Pattern: userCounterPattern,
			Reset_:  false,
		})
		return callErr
	})
	if err != nil {
		return core.CounterSnapshot{}, err
	}

	snapshot := core.CounterSnapshot{ObservedAt: time.Now().UTC()}
	seen := make(map[string]struct{}, len(response.GetStat()))
	for _, stat := range response.GetStat() {
		name := stat.GetName()
		match := userCounterExpression.FindStringSubmatch(name)
		if match == nil {
			if strings.HasPrefix(name, userCounterPattern) {
				return core.CounterSnapshot{}, core.NewError(core.ErrAbnormalResponse, "ReadUserCounters",
					fmt.Sprintf("the core reported an unexpected user counter %q", name))
			}
			continue
		}
		if stat.GetValue() < 0 {
			return core.CounterSnapshot{}, core.NewError(core.ErrAbnormalResponse, "ReadUserCounters",
				fmt.Sprintf("the core reported a negative value for %q", name))
		}
		key := match[1] + "/" + match[2]
		if _, duplicate := seen[key]; duplicate {
			return core.CounterSnapshot{}, core.NewError(core.ErrAbnormalResponse, "ReadUserCounters",
				fmt.Sprintf("the core reported %q twice", name))
		}
		seen[key] = struct{}{}

		direction := core.DirectionUplink
		if match[2] == "downlink" {
			direction = core.DirectionDownlink
		}
		snapshot.Counters = append(snapshot.Counters, core.UserCounter{
			RuntimeKey: match[1],
			Direction:  direction,
			Bytes:      uint64(stat.GetValue()),
		})
	}
	return snapshot, nil
}
