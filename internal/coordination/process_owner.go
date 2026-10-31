package coordination

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const processOwnerPrefix = "proc:v1:"

type processOwner struct {
	bootID     string
	pid        int
	startTicks uint64
}

// NewProcessOwnerID binds a lease owner to this Linux process instance. The
// suffix identifies the individual operation and must not contain a colon.
func NewProcessOwnerID(suffix string) (string, error) {
	if strings.TrimSpace(suffix) == "" || strings.Contains(suffix, ":") {
		return "", newError(ErrInvalidArgument, "coordination.NewProcessOwnerID", "owner suffix is invalid")
	}
	owner, err := currentProcessOwner()
	if err != nil {
		return "", newError(ErrAbnormalState, "coordination.NewProcessOwnerID", "%v", err)
	}
	return fmt.Sprintf("%s%s:%d:%d:%s", processOwnerPrefix, owner.bootID, owner.pid, owner.startTicks, suffix), nil
}

// AcquireAfterProcessExit acquires normally, or replaces a live-TTL lease
// whose structured owner is provably a dead process. Legacy/unparseable
// owners and ambiguous /proc observations remain protected until TTL expiry.
func (c *Coordinator) AcquireAfterProcessExit(ctx context.Context, nodeID string, kind OwnerKind, ownerID string, ttl time.Duration) (*Lease, error) {
	lease, err := c.Acquire(ctx, nodeID, kind, ownerID, ttl)
	if err == nil || !errors.Is(err, ErrLeaseHeld) {
		return lease, err
	}
	if validateErr := validateAcquire(nodeID, kind, ownerID, ttl); validateErr != nil {
		return nil, newError(ErrInvalidArgument, "coordination.AcquireAfterProcessExit", "%v", validateErr)
	}

	const op = "coordination.AcquireAfterProcessExit"
	err = c.repo.withLeaseTx(ctx, func(tx *sql.Tx) error {
		row, readErr := c.repo.read(ctx, tx, nodeID)
		if readErr != nil {
			return readErr
		}
		if row.OwnerKind != string(kind) {
			return newError(ErrLeaseHeld, op, "held by a different owner kind")
		}
		dead, known := processOwnerDead(row.OwnerID)
		if !known || !dead {
			return newError(ErrLeaseHeld, op, "the current owner is alive or cannot be verified")
		}
		taken, takeErr := c.repo.replaceOwner(ctx, tx, row, kind, ownerID, ttl)
		if takeErr != nil {
			return takeErr
		}
		if !taken {
			return newError(ErrLeaseHeld, op, "the lease changed during takeover")
		}
		row, readErr = c.repo.read(ctx, tx, nodeID)
		if readErr != nil {
			return readErr
		}
		lease = &Lease{NodeID: row.NodeID, OwnerKind: OwnerKind(row.OwnerKind), OwnerID: row.OwnerID,
			FencingToken: row.Token, AcquiredAtMs: row.AcquiredMs, ExpiresAtMs: row.ExpiresMs, coord: c}
		return nil
	})
	return lease, err
}

func currentProcessOwner() (processOwner, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return processOwner{}, fmt.Errorf("read boot id: %w", err)
	}
	pid := os.Getpid()
	ticks, err := readProcessStartTicks(pid)
	if err != nil {
		return processOwner{}, err
	}
	return processOwner{bootID: strings.TrimSpace(string(boot)), pid: pid, startTicks: ticks}, nil
}

func parseProcessOwner(value string) (processOwner, bool) {
	parts := strings.Split(value, ":")
	if len(parts) != 6 || parts[0] != "proc" || parts[1] != "v1" || parts[5] == "" {
		return processOwner{}, false
	}
	pid, err := strconv.Atoi(parts[3])
	if err != nil || pid <= 0 {
		return processOwner{}, false
	}
	ticks, err := strconv.ParseUint(parts[4], 10, 64)
	if err != nil || ticks == 0 || parts[2] == "" {
		return processOwner{}, false
	}
	return processOwner{bootID: parts[2], pid: pid, startTicks: ticks}, true
}

func processOwnerDead(value string) (dead, known bool) {
	owner, ok := parseProcessOwner(value)
	if !ok {
		return false, false
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return false, false
	}
	if strings.TrimSpace(string(boot)) != owner.bootID {
		return true, true
	}
	ticks, err := readProcessStartTicks(owner.pid)
	if errors.Is(err, os.ErrNotExist) {
		return true, true
	}
	if err != nil {
		return false, false
	}
	return ticks != owner.startTicks, true
}

func readProcessStartTicks(pid int) (uint64, error) {
	content, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	closing := strings.LastIndex(string(content), ")")
	if closing < 0 {
		return 0, errors.New("process stat has no comm field")
	}
	fields := strings.Fields(string(content[closing+1:]))
	if len(fields) < 20 {
		return 0, errors.New("process stat is truncated")
	}
	return strconv.ParseUint(fields[19], 10, 64)
}
