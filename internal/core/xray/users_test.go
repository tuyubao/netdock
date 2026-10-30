package xray

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"netdock/internal/core"
	proxymancmd "netdock/internal/xraypb/app/proxyman/command"
	protocolpb "netdock/internal/xraypb/common/protocol"
)

func TestAddRuntimeUserSendsAnAddUserOperation(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Level:      3,
		Credential: core.CredentialMaterial{
			Protocol: core.ProtocolTrojan,
			Secret:   "trojan-password",
		},
	})
	if err != nil {
		t.Fatalf("AddRuntimeUser: %v", err)
	}

	if got := fake.addedUsers(); len(got) != 1 || got[0] != "user@example.com" {
		t.Fatalf("the core received %v, want [user@example.com]", got)
	}
	if fake.alterCalls != 1 {
		t.Fatalf("AlterInbound was called %d times, want 1", fake.alterCalls)
	}

	added := fake.added[0]
	if added.GetLevel() != 3 {
		t.Fatalf("level = %d, want 3", added.GetLevel())
	}
	if added.GetAccount().GetType() != "xray.proxy.trojan.Account" {
		t.Fatalf("account type = %q, want %q", added.GetAccount().GetType(), "xray.proxy.trojan.Account")
	}
}

func TestAddRuntimeUserSupportsVLESS(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "vless@example.com",
		Protocol:   core.ProtocolVLESS,
		Credential: core.CredentialMaterial{
			Protocol:   core.ProtocolVLESS,
			Secret:     "11111111-2222-3333-4444-555555555555",
			Flow:       "xtls-rprx-vision",
			Encryption: "none",
		},
	})
	if err != nil {
		t.Fatalf("AddRuntimeUser: %v", err)
	}

	added := fake.added[0]
	if added.GetAccount().GetType() != "xray.proxy.vless.Account" {
		t.Fatalf("account type = %q, want %q", added.GetAccount().GetType(), "xray.proxy.vless.Account")
	}
}

func TestAddRuntimeUserRejectsAnUnknownProtocol(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolUnknown,
	})
	if !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("error = %v, want %v", err, core.ErrUnsupported)
	}
	if fake.alterCalls != 0 {
		t.Fatalf("the core was called %d times, want 0", fake.alterCalls)
	}
}

func TestAddRuntimeUserRejectsAnEmptyRuntimeKey(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "secret"},
	})
	if !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("error = %v, want %v", err, core.ErrInvalidArgument)
	}
}

func TestAddRuntimeUserMapsAlreadyExists(t *testing.T) {
	fake := newFakeXray()
	fake.alterErr = status.Error(codes.Unknown, "User user@example.com already exists.")
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "secret"},
	})
	if !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("error = %v, want %v", err, core.ErrAlreadyExists)
	}
}

func TestAddRuntimeUserMapsInvalidArgument(t *testing.T) {
	fake := newFakeXray()
	fake.alterErr = status.Error(codes.InvalidArgument, "invalid operation")
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "secret"},
	})
	if !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("error = %v, want %v", err, core.ErrInvalidArgument)
	}
}

func TestAddRuntimeUserTimesOut(t *testing.T) {
	fake := newFakeXray()
	fake.alterDelay = 2 * time.Second
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, func(cfg *Config) {
		cfg.CallTimeout = 100 * time.Millisecond
	})

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "secret"},
	})
	if !errors.Is(err, core.ErrDeadlineExceeded) {
		t.Fatalf("error = %v, want %v", err, core.ErrDeadlineExceeded)
	}
}

func TestAddRuntimeUserFailsWhenTheCoreIsGone(t *testing.T) {
	fake := newFakeXray()
	address, stop := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)
	stop()

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "secret"},
	})
	if !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("error = %v, want %v", err, core.ErrUnavailable)
	}
}

func TestRemoveRuntimeUserSendsARemoveUserOperation(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	if err := adapter.RemoveRuntimeUser(context.Background(), "inbound-1", "user@example.com"); err != nil {
		t.Fatalf("RemoveRuntimeUser: %v", err)
	}
	if len(fake.removed) != 1 || fake.removed[0] != "user@example.com" {
		t.Fatalf("the core received %v, want [user@example.com]", fake.removed)
	}
}

func TestRemoveRuntimeUserMapsNotFound(t *testing.T) {
	fake := newFakeXray()
	fake.alterErr = status.Error(codes.NotFound, "user not found")
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.RemoveRuntimeUser(context.Background(), "inbound-1", "user@example.com")
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("error = %v, want %v", err, core.ErrNotFound)
	}
}

func TestListRuntimeUsersMapsAnInboundWithoutUserSupportToUnsupported(t *testing.T) {
	fake := newFakeXray()
	fake.getUsersErr = status.Error(codes.Unknown, "proxy is not a UserManager")
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	_, err := adapter.ListRuntimeUsers(context.Background(), "inbound-1")
	if !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("error = %v, want %v", err, core.ErrUnsupported)
	}
}

func TestAddRuntimeUserMapsAnUnparsableUserToInvalidArgument(t *testing.T) {
	fake := newFakeXray()
	fake.alterErr = status.Error(codes.Unknown, "failed to parse user: unknown account type")
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "secret"},
	})
	if !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("error = %v, want %v", err, core.ErrInvalidArgument)
	}
}

func TestRemoveRuntimeUserRejectsAnEmptyRuntimeKey(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	err := adapter.RemoveRuntimeUser(context.Background(), "inbound-1", "")
	if !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("error = %v, want %v", err, core.ErrInvalidArgument)
	}
}

func TestListRuntimeUsersReturnsTheUsersOfAnInbound(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	for _, user := range []core.RuntimeUser{
		{
			RuntimeKey: "trojan@example.com",
			Protocol:   core.ProtocolTrojan,
			Level:      1,
			Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "trojan-secret"},
		},
		{
			RuntimeKey: "vless@example.com",
			Protocol:   core.ProtocolVLESS,
			Level:      2,
			Credential: core.CredentialMaterial{Protocol: core.ProtocolVLESS, Secret: "vless-secret"},
		},
	} {
		if err := adapter.AddRuntimeUser(context.Background(), "inbound-1", user); err != nil {
			t.Fatalf("AddRuntimeUser: %v", err)
		}
	}

	users, err := adapter.ListRuntimeUsers(context.Background(), "inbound-1")
	if err != nil {
		t.Fatalf("ListRuntimeUsers: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("got %d users, want 2", len(users))
	}
	if users[0].RuntimeKey != "trojan@example.com" || users[0].Protocol != core.ProtocolTrojan {
		t.Fatalf("unexpected first user: %+v", users[0])
	}
	if users[1].RuntimeKey != "vless@example.com" || users[1].Protocol != core.ProtocolVLESS {
		t.Fatalf("unexpected second user: %+v", users[1])
	}
}

func TestListRuntimeUsersNeverReturnsCredentials(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	const secret = "trojan-secret"
	if err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "trojan@example.com",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: secret},
	}); err != nil {
		t.Fatalf("AddRuntimeUser: %v", err)
	}

	users, err := adapter.ListRuntimeUsers(context.Background(), "inbound-1")
	if err != nil {
		t.Fatalf("ListRuntimeUsers: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("got %d users, want 1", len(users))
	}
	if users[0].Credential.HasSecret() {
		t.Fatal("the runtime view carries a credential")
	}
}

func TestListRuntimeUsersMapsAnUnknownInboundToNotFound(t *testing.T) {
	fake := newFakeXray()
	fake.getUsersErr = status.Error(codes.NotFound, "failed to get handler: inbound-1")
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	_, err := adapter.ListRuntimeUsers(context.Background(), "inbound-1")
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("error = %v, want %v", err, core.ErrNotFound)
	}
}

func TestListRuntimeUsersRejectsAnIncompleteResponse(t *testing.T) {
	fake := newFakeXray()
	fake.getUsersResp = []*protocolpb.User{nil}
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)

	_, err := adapter.ListRuntimeUsers(context.Background(), "inbound-1")
	if !errors.Is(err, core.ErrIncompleteRuntimeView) {
		t.Fatalf("error = %v, want %v", err, core.ErrIncompleteRuntimeView)
	}
}

func TestListRuntimeUsersTimesOut(t *testing.T) {
	fake := newFakeXray()
	fake.getUsersDelay = 2 * time.Second
	address, _ := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, func(cfg *Config) {
		cfg.CallTimeout = 100 * time.Millisecond
	})

	_, err := adapter.ListRuntimeUsers(context.Background(), "inbound-1")
	if !errors.Is(err, core.ErrDeadlineExceeded) {
		t.Fatalf("error = %v, want %v", err, core.ErrDeadlineExceeded)
	}
}

func TestListRuntimeUsersFailsWhenTheCoreIsGone(t *testing.T) {
	fake := newFakeXray()
	address, stop := startFakeXray(t, fake)
	adapter := newTestAdapter(t, address, nil)
	stop()

	_, err := adapter.ListRuntimeUsers(context.Background(), "inbound-1")
	if !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("error = %v, want %v", err, core.ErrUnavailable)
	}
}

// The TypedMessage type field carries the bare full protobuf message name,
// exactly like xray.common.serial.ToTypedMessage does. A type URL such as
// "type.googleapis.com/..." would be rejected by the core.
func TestTypedMessageUsesTheBareFullMessageName(t *testing.T) {
	message, err := toTypedMessage(&proxymancmd.AddUserOperation{
		User: &protocolpb.User{Email: "user@example.com"},
	})
	if err != nil {
		t.Fatalf("toTypedMessage: %v", err)
	}
	if message.GetType() != "xray.app.proxyman.command.AddUserOperation" {
		t.Fatalf("type = %q, want %q", message.GetType(), "xray.app.proxyman.command.AddUserOperation")
	}
	if _, err := resolveTypedMessage(message); err != nil {
		t.Fatalf("the core would not understand the message: %v", err)
	}
}
