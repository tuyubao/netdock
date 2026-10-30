package xray

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"netdock/internal/core"
	proxymancmd "netdock/internal/xraypb/app/proxyman/command"
	protocolpb "netdock/internal/xraypb/common/protocol"
	serialpb "netdock/internal/xraypb/common/serial"
	trojanpb "netdock/internal/xraypb/proxy/trojan"
	vlesspb "netdock/internal/xraypb/proxy/vless"
)

const (
	// trojanAccountType is the full protobuf name of the Trojan account.
	trojanAccountType = "xray.proxy.trojan.Account"
	// vlessAccountType is the full protobuf name of the VLESS account.
	vlessAccountType = "xray.proxy.vless.Account"
	// defaultVLESSEncryption is the encryption VLESS uses when the
	// credential does not name one.
	defaultVLESSEncryption = "none"
)

// ListRuntimeUsers lists the users of an inbound.
//
// The list is authoritative: when the core cannot return a complete view the
// call fails with core.ErrIncompleteRuntimeView instead of returning a
// partial list, so that a partial list is never mistaken for an empty set.
func (a *Adapter) ListRuntimeUsers(ctx context.Context, inboundTag string) ([]core.RuntimeUser, error) {
	if inboundTag == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "ListRuntimeUsers", "empty inbound tag")
	}

	var response *proxymancmd.GetInboundUserResponse
	err := a.call(ctx, "ListRuntimeUsers", func(callCtx context.Context) error {
		var callErr error
		response, callErr = a.handler.GetInboundUsers(callCtx, &proxymancmd.GetInboundUserRequest{
			Tag: inboundTag,
		})
		return callErr
	})
	if err != nil {
		return nil, err
	}

	users := make([]core.RuntimeUser, 0, len(response.GetUsers()))
	for _, protoUser := range response.GetUsers() {
		// A user without a runtime key cannot be matched against the
		// desired state. The core produces such an entry when it is asked
		// for a user it does not know, so the view is not authoritative.
		if protoUser == nil || protoUser.GetEmail() == "" {
			return nil, core.NewError(core.ErrIncompleteRuntimeView, "ListRuntimeUsers",
				"the core returned a user without a runtime key")
		}
		users = append(users, toRuntimeUser(protoUser))
	}
	return users, nil
}

// AddRuntimeUser adds a user to an inbound.
//
// The core applies the operation through HandlerService.AlterInbound, exactly
// like the official Xray command line does.
func (a *Adapter) AddRuntimeUser(ctx context.Context, inboundTag string, user core.RuntimeUser) error {
	if inboundTag == "" {
		return core.NewError(core.ErrInvalidArgument, "AddRuntimeUser", "empty inbound tag")
	}
	if user.RuntimeKey == "" {
		return core.NewError(core.ErrInvalidArgument, "AddRuntimeUser", "empty runtime key")
	}

	account, err := buildAccount(user)
	if err != nil {
		return err
	}
	operation, err := toTypedMessage(&proxymancmd.AddUserOperation{
		User: &protocolpb.User{
			Level:   user.Level,
			Email:   user.RuntimeKey,
			Account: account,
		},
	})
	if err != nil {
		return core.NewError(core.ErrInvalidArgument, "AddRuntimeUser", "the operation could not be encoded")
	}

	return a.call(ctx, "AddRuntimeUser", func(callCtx context.Context) error {
		_, callErr := a.handler.AlterInbound(callCtx, &proxymancmd.AlterInboundRequest{
			Tag:       inboundTag,
			Operation: operation,
		})
		return callErr
	})
}

// RemoveRuntimeUser removes a user from an inbound.
//
// The core applies the operation through HandlerService.AlterInbound. Users
// that are already authenticated keep their connections: the core has no
// selective disconnect.
func (a *Adapter) RemoveRuntimeUser(ctx context.Context, inboundTag, runtimeKey string) error {
	if inboundTag == "" {
		return core.NewError(core.ErrInvalidArgument, "RemoveRuntimeUser", "empty inbound tag")
	}
	if runtimeKey == "" {
		return core.NewError(core.ErrInvalidArgument, "RemoveRuntimeUser", "empty runtime key")
	}

	operation, err := toTypedMessage(&proxymancmd.RemoveUserOperation{Email: runtimeKey})
	if err != nil {
		return core.NewError(core.ErrInvalidArgument, "RemoveRuntimeUser", "the operation could not be encoded")
	}

	return a.call(ctx, "RemoveRuntimeUser", func(callCtx context.Context) error {
		_, callErr := a.handler.AlterInbound(callCtx, &proxymancmd.AlterInboundRequest{
			Tag:       inboundTag,
			Operation: operation,
		})
		return callErr
	})
}

// toRuntimeUser converts a protobuf user into a runtime user.
//
// The credential of the runtime user is redacted on purpose: the core hands
// the plaintext account back, and NetDock has no reason to keep a second copy
// of it in memory.
func toRuntimeUser(user *protocolpb.User) core.RuntimeUser {
	protocol := protocolFromAccountType(user.GetAccount().GetType())
	return core.RuntimeUser{
		RuntimeKey: user.GetEmail(),
		Protocol:   protocol,
		Level:      user.GetLevel(),
		Credential: core.CredentialMaterial{Protocol: protocol},
	}
}

// protocolFromAccountType maps the account type of a runtime user onto a
// NetDock protocol.
func protocolFromAccountType(accountType string) core.Protocol {
	switch accountType {
	case trojanAccountType:
		return core.ProtocolTrojan
	case vlessAccountType:
		return core.ProtocolVLESS
	default:
		return core.ProtocolUnknown
	}
}

// buildAccount turns the credential of a user into the protocol account the
// core expects.
func buildAccount(user core.RuntimeUser) (*serialpb.TypedMessage, error) {
	credential := user.Credential
	if credential.Protocol == "" || credential.Protocol == core.ProtocolUnknown {
		credential.Protocol = user.Protocol
	}
	if credential.Protocol != user.Protocol {
		return nil, core.NewError(core.ErrInvalidArgument, "AddRuntimeUser",
			"the credential does not match the protocol of the user")
	}

	switch credential.Protocol {
	case core.ProtocolTrojan:
		if credential.Secret == "" {
			return nil, core.NewError(core.ErrInvalidArgument, "AddRuntimeUser", "the user has no password")
		}
		account, err := toTypedMessage(&trojanpb.Account{Password: credential.Secret})
		if err != nil {
			return nil, core.NewError(core.ErrInvalidArgument, "AddRuntimeUser", "the account could not be encoded")
		}
		return account, nil
	case core.ProtocolVLESS:
		if credential.Secret == "" {
			return nil, core.NewError(core.ErrInvalidArgument, "AddRuntimeUser", "the user has no id")
		}
		encryption := credential.Encryption
		if encryption == "" {
			encryption = defaultVLESSEncryption
		}
		account, err := toTypedMessage(&vlesspb.Account{
			Id:         credential.Secret,
			Flow:       credential.Flow,
			Encryption: encryption,
		})
		if err != nil {
			return nil, core.NewError(core.ErrInvalidArgument, "AddRuntimeUser", "the account could not be encoded")
		}
		return account, nil
	default:
		return nil, core.NewError(core.ErrUnsupported, "AddRuntimeUser",
			fmt.Sprintf("protocol %q cannot be mutated dynamically", user.Protocol))
	}
}

// toTypedMessage packs a message the way Xray does.
//
// The type field holds the bare full protobuf message name and the value
// holds the serialized message. It is not an Any type URL: the core resolves
// the name in the global protobuf type registry and rejects a message that
// carries a "type.googleapis.com/..." prefix.
func toTypedMessage(message proto.Message) (*serialpb.TypedMessage, error) {
	if message == nil {
		return nil, errors.New("nil message")
	}
	payload, err := proto.Marshal(message)
	if err != nil {
		return nil, err
	}
	return &serialpb.TypedMessage{
		Type:  messageTypeName(message),
		Value: payload,
	}, nil
}

// messageTypeName returns the full protobuf name of a message.
func messageTypeName(message proto.Message) string {
	return string(message.ProtoReflect().Descriptor().FullName())
}
