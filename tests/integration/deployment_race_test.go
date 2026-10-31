package integration

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"netdock/internal/config"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/deployment"
	"netdock/internal/health"
	"netdock/internal/traffic"
	"netdock/internal/user"
)

type deployHealth struct{}

func (deployHealth) Check(context.Context, health.DeploymentContext) health.HealthReport {
	return health.HealthReport{Healthy: true, Results: []health.CheckResult{{Name: "process", Passed: true}}}
}

type deployController struct {
	mu       sync.Mutex
	restarts int
}

func (c *deployController) Status(context.Context) (core.ProcessStatus, error) {
	return core.ProcessStatus{Running: true, PID: 4242}, nil
}

func (c *deployController) Restart(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restarts++
	return nil
}

type deployIdentity struct{}

func (deployIdentity) Probe(context.Context) (core.CoreProcessIdentity, error) {
	return core.CoreProcessIdentity{PID: 4242, BootID: "boot", StartTicks: 1, StartedAt: time.Unix(1, 0)}, nil
}

type deployEpochs struct{}

func (deployEpochs) Observe(context.Context, string, core.CoreProcessIdentity, bool, bool) (*traffic.Epoch, error) {
	return &traffic.Epoch{ID: "epoch"}, nil
}

func newDeploymentService(t *testing.T, e *trafficEnv) *deployment.Service {
	t.Helper()
	checkpointer, err := config.NewCheckpointer(config.CheckpointerConfig{
		Store: e.store, Renderer: fixedRenderer{}, Validator: acceptingValidator{},
		Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("NewCheckpointer: %v", err)
	}
	_ = checkpointer
	service, err := deployment.NewService(deployment.ServiceConfig{
		DB: e.db, Store: e.store, Renderer: fixedRenderer{}, Validator: acceptingValidator{},
		Coordinator: e.coord, Users: e.userRepo, Health: deployHealth{},
		Controller: &deployController{}, Identity: deployIdentity{}, Epochs: deployEpochs{},
		Logger: slog.New(discardHandler{}),
	})
	if err != nil {
		t.Fatalf("deployment.NewService: %v", err)
	}
	return service
}

// TestPublishWaitsBehindAnExistingNodeLease proves the serialization
// contract: while another owner holds the node lease, a deployment cannot
// start.
func TestPublishWaitsBehindAnExistingNodeLease(t *testing.T) {
	e := newTrafficEnv(t)
	service := newDeploymentService(t, e)

	lease, err := e.coord.Acquire(context.Background(), "node-1", coordination.OwnerUserOperation, "holder", time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if _, err := service.Publish(context.Background(), deployment.Request{NodeID: "node-1"}); !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("Publish error = %v, want %v while the lease is held", err, coordination.ErrLeaseHeld)
	}
	if err := lease.Release(context.Background()); err != nil {
		t.Fatalf("Release: %v", err)
	}
	dep, err := service.Publish(context.Background(), deployment.Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("Publish after release: %v", err)
	}
	if dep.State != deployment.StateActive {
		t.Fatalf("state = %s, want ACTIVE", dep.State)
	}
}

// TestConcurrentUserWriteAndPublishConverge races a desired user write with
// a configuration publish. The single node lease gives one deterministic
// order; whichever loses either waits (user writes retry) or reports the
// conflict (publish), and a follow-up publish converges.
func TestConcurrentUserWriteAndPublishConverge(t *testing.T) {
	e := newTrafficEnv(t)
	service := newDeploymentService(t, e)

	var wg sync.WaitGroup
	userErr := make(chan error, 1)
	publishErr := make(chan error, 1)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := e.service.Create(context.Background(), user.CreateRequest{
			NodeID: "node-1", InboundID: "ib-1", DisplayName: "racer",
			Protocol: core.ProtocolTrojan, Secret: "race-secret", IdempotencyKey: "race-1",
		})
		userErr <- err
	}()
	go func() {
		defer wg.Done()
		_, err := service.Publish(context.Background(), deployment.Request{NodeID: "node-1"})
		publishErr <- err
	}()
	wg.Wait()
	if err := <-userErr; err != nil {
		t.Fatalf("concurrent Create: %v", err)
	}
	if err := <-publishErr; err != nil && !errors.Is(err, coordination.ErrLeaseHeld) {
		t.Fatalf("concurrent Publish: %v", err)
	}

	// A follow-up publish must converge regardless of who won the race.
	dep, err := service.Publish(context.Background(), deployment.Request{NodeID: "node-1"})
	if err != nil {
		t.Fatalf("follow-up Publish: %v", err)
	}
	if dep.State != deployment.StateActive {
		t.Fatalf("state = %s, want ACTIVE", dep.State)
	}
	var users int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM user_credentials`).Scan(&users); err != nil {
		t.Fatalf("count credentials: %v", err)
	}
	if users != 1 {
		t.Fatalf("%d credentials, want the raced user", users)
	}
}
