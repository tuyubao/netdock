// Command descsum computes the digest of the protobuf descriptors of a set of
// .proto files.
//
// The digest is taken over the normalized FileDescriptorProto: the Go package
// option is removed, because it is the only intentional difference between
// the upstream sources and the NetDock stubs, and the source code info is
// left out, because protoc-gen-go drops it.
//
// Comparing the digest of the upstream sources with the digest of the
// generated stubs proves that both describe the same wire format.
//
// Usage:
//
//	descsum -root <proto-root> -file <proto>...
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"

	"github.com/bufbuild/protocompile"
	"github.com/bufbuild/protocompile/protoutil"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type entry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	Descriptors []entry `json:"descriptors"`
}

func main() {
	root := flag.String("root", "", "directory that holds the .proto sources")
	verify := flag.String("verify", "", "manifest whose descriptor digests are compared against the computed ones")
	var files fileList
	flag.Var(&files, "file", "proto file to inspect, relative to -root (repeatable)")
	flag.Parse()

	if *root == "" || len(files) == 0 {
		fail("usage: descsum -root <dir> -file <proto>... [-verify <manifest.json>]")
	}

	compiler := protocompile.Compiler{
		Resolver: protocompile.WithStandardImports(&protocompile.SourceResolver{
			ImportPaths: []string{*root},
		}),
		// protoc-gen-go drops the source code info from the descriptor it
		// embeds, so the digest has to be taken without it as well.
		SourceInfoMode: protocompile.SourceInfoNone,
	}
	compiled, err := compiler.Compile(context.Background(), files...)
	if err != nil {
		fail("compile: %v", err)
	}

	seen := map[string]bool{}
	var out []entry
	var collect func(fd protoreflect.FileDescriptor)
	collect = func(fd protoreflect.FileDescriptor) {
		if seen[fd.Path()] {
			return
		}
		seen[fd.Path()] = true
		imports := fd.Imports()
		for i := 0; i < imports.Len(); i++ {
			collect(imports.Get(i).FileDescriptor)
		}
		descriptor := protoutil.ProtoFromFileDescriptor(fd)
		if descriptor.Options != nil {
			// The Go import path is the only intentional difference
			// between the upstream sources and the NetDock stubs.
			descriptor.Options.GoPackage = nil
		}
		payload, err := proto.MarshalOptions{Deterministic: true}.Marshal(descriptor)
		if err != nil {
			fail("marshal %s: %v", fd.Path(), err)
		}
		sum := sha256.Sum256(payload)
		out = append(out, entry{Path: fd.Path(), SHA256: hex.EncodeToString(sum[:])})
	}
	for _, fd := range compiled {
		collect(fd)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })

	if *verify != "" {
		raw, err := os.ReadFile(*verify)
		if err != nil {
			fail("read manifest: %v", err)
		}
		var m manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			fail("parse manifest: %v", err)
		}
		expected := make(map[string]string, len(m.Descriptors))
		for _, item := range m.Descriptors {
			expected[item.Path] = item.SHA256
		}
		var problems []string
		for _, item := range out {
			want, ok := expected[item.Path]
			if !ok {
				problems = append(problems, "the manifest does not record "+item.Path)
				continue
			}
			if want != item.SHA256 {
				problems = append(problems, fmt.Sprintf("descriptor digest mismatch for %s: got %s, want %s", item.Path, item.SHA256, want))
			}
			delete(expected, item.Path)
		}
		for path := range expected {
			problems = append(problems, "the manifest records an unknown descriptor "+path)
		}
		if len(problems) > 0 {
			for _, problem := range problems {
				fmt.Fprintln(os.Stderr, problem)
			}
			os.Exit(1)
		}
		fmt.Printf("%d descriptor digests verified\n", len(out))
		return
	}

	encoded, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fail("encode: %v", err)
	}
	fmt.Println(string(encoded))
}

// fileList collects a repeatable string flag.
type fileList []string

func (l *fileList) String() string { return fmt.Sprint(*l) }

func (l *fileList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
