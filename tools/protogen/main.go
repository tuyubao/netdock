// Command protogen compiles a set of .proto files with the pure-Go
// bufbuild/protocompile compiler and drives the protoc plugins, so that no
// protoc binary and no pre-compiled descriptor set is required.
//
// The driver reproduces what `protoc --go_out=... --go-grpc_out=...` would
// do, with two deliberate differences:
//
//   - the Go import path of every generated file is rewritten to the NetDock
//     tree (`M<proto path>=<prefix>/<proto dir>`), so that no upstream module
//     path leaks into the repository;
//   - the output layout mirrors the source layout (`paths=source_relative`).
//
// Usage:
//
//	protogen -root <proto-root> -out <out-dir> -prefix <go-prefix> \
//	          -plugin <path> [-param <param>]... -file <proto>...
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bufbuild/protocompile"
	"github.com/bufbuild/protocompile/protoutil"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	var (
		root    = flag.String("root", "", "directory that holds the .proto sources")
		out     = flag.String("out", "", "directory the generated files are written to")
		prefix  = flag.String("prefix", "", "Go import path prefix, e.g. netdock/internal/xraypb")
		plugins stringList
		params  stringList
		files   stringList
	)
	flag.Var(&plugins, "plugin", "path of a protoc plugin binary (repeatable)")
	flag.Var(&params, "param", "parameter passed to the plugin, in plugin order (repeatable)")
	flag.Var(&files, "file", "proto file to generate, relative to -root (repeatable)")
	flag.Parse()

	if *root == "" || *out == "" || *prefix == "" || len(plugins) == 0 || len(files) == 0 {
		fail("usage: protogen -root <dir> -out <dir> -prefix <go/prefix> -plugin <bin> [-param <p>]... -file <proto>...")
	}
	if len(params) > len(plugins) {
		fail("more -param flags than -plugin flags")
	}

	descs, err := compile(*root, files)
	if err != nil {
		fail("compile: %v", err)
	}

	overrides := importOverrides(*prefix, files, descs)
	for i, plugin := range plugins {
		param := ""
		if i < len(params) {
			param = params[i]
		}
		if err := runPlugin(plugin, param, overrides, files, descs, *out); err != nil {
			fail("plugin %s: %v", plugin, err)
		}
	}
}

// compile resolves the requested files and returns every descriptor they
// depend on, in dependency order, exactly like protoc would hand them to a
// plugin.
func compile(root string, files []string) ([]*descriptorpb.FileDescriptorProto, error) {
	compiler := protocompile.Compiler{
		Resolver: protocompile.WithStandardImports(&protocompile.SourceResolver{
			ImportPaths: []string{root},
		}),
		SourceInfoMode: protocompile.SourceInfoStandard,
	}
	compiled, err := compiler.Compile(context.Background(), files...)
	if err != nil {
		return nil, err
	}

	seen := map[string]bool{}
	var out []*descriptorpb.FileDescriptorProto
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
		out = append(out, protoutil.ProtoFromFileDescriptor(fd))
	}
	for _, fd := range compiled {
		collect(fd)
	}
	return out, nil
}

// runPlugin feeds a CodeGeneratorRequest to one plugin and writes the files it
// produces.
func runPlugin(plugin, param string, overrides []string, files []string, descs []*descriptorpb.FileDescriptorProto, outDir string) error {
	// `paths=source_relative` keeps the generated tree aligned with the source
	// tree; the M parameters rewrite every Go import path into the NetDock
	// tree so that no upstream module path survives in the repository.
	parts := []string{"paths=source_relative"}
	if param != "" {
		parts = append([]string{param}, parts...)
	}
	parts = append(parts, overrides...)

	request := &pluginpb.CodeGeneratorRequest{
		FileToGenerate: files,
		Parameter:      proto.String(strings.Join(parts, ",")),
		ProtoFile:      descs,
	}
	// CompilerVersion is intentionally left unset: NetDock does not use protoc,
	// and claiming a protoc version it never ran would make the generated
	// header misleading.
	payload, err := proto.Marshal(request)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}

	cmd := exec.Command(plugin)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.Output()
	if err != nil {
		return err
	}
	response := &pluginpb.CodeGeneratorResponse{}
	if err := proto.Unmarshal(stdout, response); err != nil {
		return fmt.Errorf("unmarshal response: %w", err)
	}
	if response.GetError() != "" {
		return fmt.Errorf("%s", response.GetError())
	}
	for _, file := range response.GetFile() {
		target := filepath.Join(outDir, filepath.FromSlash(file.GetName()))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("create directory: %w", err)
		}
		if err := os.WriteFile(target, []byte(file.GetContent()), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", target, err)
		}
		fmt.Println(target)
	}
	return nil
}

// importOverrides returns the `M` parameters that pin every proto to its
// NetDock import path.
func importOverrides(prefix string, files []string, descs []*descriptorpb.FileDescriptorProto) []string {
	byPath := map[string]*descriptorpb.FileDescriptorProto{}
	for _, d := range descs {
		byPath[d.GetName()] = d
	}
	var out []string
	for _, file := range files {
		d := byPath[file]
		if d == nil {
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(file))
		importPath := prefix
		if dir != "." && dir != "" {
			importPath = prefix + "/" + dir
		}
		out = append(out, fmt.Sprintf("M%s=%s", file, importPath))
	}
	return out
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
