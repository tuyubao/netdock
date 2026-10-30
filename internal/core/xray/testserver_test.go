package xray

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	proxymancmd "netdock/internal/xraypb/app/proxyman/command"
	statscmd "netdock/internal/xraypb/app/stats/command"
	protocolpb "netdock/internal/xraypb/common/protocol"
	serialpb "netdock/internal/xraypb/common/serial"
)

// fakeXray is an in-process stand-in for the Xray gRPC API.
//
// It resolves the TypedMessage the same way Xray does: the type field holds
// the bare full protobuf message name and the value is looked up in the
// global type registry. A message that Xray would not understand is therefore
// rejected here as well, which is what makes these tests a protocol
// compatibility check and not only a round trip check.
type fakeXray struct {
	proxymancmd.UnimplementedHandlerServiceServer
	statscmd.UnimplementedStatsServiceServer

	mu sync.Mutex

	// users holds the users of every inbound, keyed by inbound tag.
	users map[string][]*protocolpb.User
	// added and removed record the operations the server received.
	added   []*protocolpb.User
	removed []string
	// alterCalls counts the AlterInbound requests.
	alterCalls int

	// alterErr, if set, is returned instead of handling the request.
	alterErr error
	// alterDelay delays every AlterInbound response.
	alterDelay time.Duration
	// alterStatus, if set, replaces alterErr with a gRPC status error.
	alterStatus *status.Status

	// getUsersResp, if set, replaces the computed user list.
	getUsersResp []*protocolpb.User
	// getUsersErr, if set, is returned by GetInboundUsers.
	getUsersErr error
	// getUsersDelay delays every GetInboundUsers response.
	getUsersDelay time.Duration

	// stats holds the counters QueryStats reports.
	stats []*statscmd.Stat
	// statsErr, if set, is returned by QueryStats.
	statsErr error
	// statsDelay delays every QueryStats response.
	statsDelay time.Duration
	// statsPattern records the pattern of the last QueryStats request.
	statsPattern string
}

func newFakeXray() *fakeXray {
	return &fakeXray{users: map[string][]*protocolpb.User{}}
}

// resolveTypedMessage mirrors xray.common.serial.TypedMessage.GetInstance.
func resolveTypedMessage(message *serialpb.TypedMessage) (proto.Message, error) {
	name := protoreflect.FullName(message.GetType())
	messageType, err := protoregistry.GlobalTypes.FindMessageByName(name)
	if err != nil {
		return nil, err
	}
	instance := messageType.New().Interface()
	if err := proto.Unmarshal(message.GetValue(), instance); err != nil {
		return nil, err
	}
	return instance, nil
}

func (f *fakeXray) AlterInbound(ctx context.Context, request *proxymancmd.AlterInboundRequest) (*proxymancmd.AlterInboundResponse, error) {
	f.mu.Lock()
	f.alterCalls++
	delay := f.alterDelay
	err := f.alterErr
	st := f.alterStatus
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}
	if st != nil {
		return nil, st.Err()
	}
	if err != nil {
		return nil, err
	}

	operation, err := resolveTypedMessage(request.GetOperation())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "unknown operation: %v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	switch op := operation.(type) {
	case *proxymancmd.AddUserOperation:
		f.added = append(f.added, op.GetUser())
		f.users[request.GetTag()] = append(f.users[request.GetTag()], op.GetUser())
	case *proxymancmd.RemoveUserOperation:
		f.removed = append(f.removed, op.GetEmail())
		remaining := f.users[request.GetTag()][:0]
		for _, user := range f.users[request.GetTag()] {
			if user.GetEmail() != op.GetEmail() {
				remaining = append(remaining, user)
			}
		}
		f.users[request.GetTag()] = remaining
	default:
		return nil, status.Errorf(codes.InvalidArgument, "not an inbound operation")
	}
	return &proxymancmd.AlterInboundResponse{}, nil
}

func (f *fakeXray) GetInboundUsers(ctx context.Context, request *proxymancmd.GetInboundUserRequest) (*proxymancmd.GetInboundUserResponse, error) {
	f.mu.Lock()
	delay := f.getUsersDelay
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getUsersErr != nil {
		return nil, f.getUsersErr
	}
	if f.getUsersResp != nil {
		return &proxymancmd.GetInboundUserResponse{Users: f.getUsersResp}, nil
	}
	users := f.users[request.GetTag()]
	if request.GetEmail() != "" {
		for _, user := range users {
			if user.GetEmail() == request.GetEmail() {
				return &proxymancmd.GetInboundUserResponse{Users: []*protocolpb.User{user}}, nil
			}
		}
		return &proxymancmd.GetInboundUserResponse{}, nil
	}
	return &proxymancmd.GetInboundUserResponse{Users: users}, nil
}

func (f *fakeXray) QueryStats(ctx context.Context, request *statscmd.QueryStatsRequest) (*statscmd.QueryStatsResponse, error) {
	f.mu.Lock()
	f.statsPattern = request.GetPattern()
	delay := f.statsDelay
	err := f.statsErr
	stats := f.stats
	f.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}
	if err != nil {
		return nil, err
	}
	return &statscmd.QueryStatsResponse{Stat: stats}, nil
}

// addedUsers returns the emails of the users the server was asked to add.
func (f *fakeXray) addedUsers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.added))
	for _, user := range f.added {
		out = append(out, user.GetEmail())
	}
	return out
}

// startFakeXray starts the fake server on a loopback port and returns its
// address together with a stop function.
func startFakeXray(t *testing.T, fake *fakeXray) (string, func()) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := grpc.NewServer()
	proxymancmd.RegisterHandlerServiceServer(server, fake)
	statscmd.RegisterStatsServiceServer(server, fake)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()

	stop := func() {
		server.Stop()
		<-done
	}
	t.Cleanup(stop)
	return listener.Addr().String(), stop
}
