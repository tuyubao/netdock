package xraypb_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	// The generated stubs register their descriptors in the global
	// registry; importing them is what makes the comparison possible.
	_ "netdock/internal/xraypb/app/proxyman"
	_ "netdock/internal/xraypb/app/proxyman/command"
	_ "netdock/internal/xraypb/app/stats/command"
	_ "netdock/internal/xraypb/common/geodata"
	_ "netdock/internal/xraypb/common/net"
	_ "netdock/internal/xraypb/common/protocol"
	_ "netdock/internal/xraypb/common/serial"
	_ "netdock/internal/xraypb/core"
	_ "netdock/internal/xraypb/proxy/trojan"
	_ "netdock/internal/xraypb/proxy/vless"
	_ "netdock/internal/xraypb/transport/internet"
)

type manifest struct {
	Upstream struct {
		Module   string `json:"module"`
		Version  string `json:"version"`
		Commit   string `json:"commit"`
		Release  string `json:"release"`
		ModuleH1 string `json:"module_h1"`
	} `json:"upstream"`
	Descriptors []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"descriptors"`
}

func loadManifest(t *testing.T) manifest {
	t.Helper()

	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	return m
}

// TestDescriptorsMatchTheUpstreamSources proves that the generated stubs
// describe the same wire format as the official Xray-core sources.
//
// The digest is taken over the normalized FileDescriptorProto: the Go package
// option is dropped, because the NetDock import path is the only intentional
// difference, and the source code info is absent in both sides.
func TestDescriptorsMatchTheUpstreamSources(t *testing.T) {
	m := loadManifest(t)
	if len(m.Descriptors) == 0 {
		t.Fatal("the manifest records no descriptors")
	}

	for _, entry := range m.Descriptors {
		entry := entry
		t.Run(entry.Path, func(t *testing.T) {
			file, err := protoregistry.GlobalFiles.FindFileByPath(entry.Path)
			if err != nil {
				t.Fatalf("the descriptor is not registered: %v", err)
			}
			descriptor := protodesc.ToFileDescriptorProto(file)
			if descriptor.Options != nil {
				descriptor.Options.GoPackage = nil
			}
			payload, err := proto.MarshalOptions{Deterministic: true}.Marshal(descriptor)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			sum := sha256.Sum256(payload)
			if got := hex.EncodeToString(sum[:]); got != entry.SHA256 {
				t.Fatalf("descriptor digest = %s, want %s", got, entry.SHA256)
			}
		})
	}
}

// TestServiceSurfaceMatchesTheUpstreamAPI pins the RPC surface NetDock
// depends on. A change of the upstream API has to be reviewed explicitly.
func TestServiceSurfaceMatchesTheUpstreamAPI(t *testing.T) {
	cases := []struct {
		file    string
		service string
		full    string
		methods []string
	}{
		{
			file:    "app/proxyman/command/command.proto",
			service: "HandlerService",
			full:    "xray.app.proxyman.command.HandlerService",
			methods: []string{
				"AddInbound",
				"AddOutbound",
				"AlterInbound",
				"AlterOutbound",
				"GetInboundUsers",
				"GetInboundUsersCount",
				"ListInbounds",
				"ListOutbounds",
				"RemoveInbound",
				"RemoveOutbound",
			},
		},
		{
			file:    "app/stats/command/command.proto",
			service: "StatsService",
			full:    "xray.app.stats.command.StatsService",
			methods: []string{
				"GetAllOnlineUsers",
				"GetStats",
				"GetStatsOnline",
				"GetStatsOnlineIpList",
				"GetSysStats",
				"GetUsersStats",
				"QueryStats",
			},
		},
	}

	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.full, func(t *testing.T) {
			file, err := protoregistry.GlobalFiles.FindFileByPath(testCase.file)
			if err != nil {
				t.Fatalf("the descriptor is not registered: %v", err)
			}
			service := file.Services().ByName(protoreflect.Name(testCase.service))
			if service == nil {
				t.Fatalf("the service %s is not defined", testCase.full)
			}
			if got := string(service.FullName()); got != testCase.full {
				t.Fatalf("service name = %q, want %q", got, testCase.full)
			}
			var methods []string
			for i := 0; i < service.Methods().Len(); i++ {
				methods = append(methods, string(service.Methods().Get(i).Name()))
			}
			sort.Strings(methods)

			want := append([]string(nil), testCase.methods...)
			sort.Strings(want)
			if len(methods) != len(want) {
				t.Fatalf("the service has %d methods, want %d: %v", len(methods), len(want), methods)
			}
			for i := range want {
				if methods[i] != want[i] {
					t.Fatalf("method %d = %q, want %q", i, methods[i], want[i])
				}
			}
		})
	}
}

// TestMessageNamesMatchTheUpstreamAPI pins the message names that the
// TypedMessage type field refers to. The core resolves them in the global
// protobuf type registry, so a wrong name means an operation the core does
// not understand.
func TestMessageNamesMatchTheUpstreamAPI(t *testing.T) {
	want := []string{
		"xray.app.proxyman.command.AddUserOperation",
		"xray.app.proxyman.command.AlterInboundRequest",
		"xray.app.proxyman.command.AlterInboundResponse",
		"xray.app.proxyman.command.GetInboundUserRequest",
		"xray.app.proxyman.command.GetInboundUserResponse",
		"xray.app.proxyman.command.RemoveUserOperation",
		"xray.app.stats.command.QueryStatsRequest",
		"xray.app.stats.command.QueryStatsResponse",
		"xray.app.stats.command.Stat",
		"xray.common.protocol.User",
		"xray.common.serial.TypedMessage",
		"xray.proxy.trojan.Account",
		"xray.proxy.vless.Account",
	}
	for _, name := range want {
		messageType, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(name))
		if err != nil {
			t.Fatalf("the message %s is not registered: %v", name, err)
		}
		if got := string(messageType.Descriptor().FullName()); got != name {
			t.Fatalf("message name = %q, want %q", got, name)
		}
	}
}
