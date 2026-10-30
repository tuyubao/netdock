package core_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const repositoryRoot = "../.."

// Protobuf types may only cross the adapter boundary inside the Xray adapter.
// The application packages have to work with the domain types of this
// package, so that a change of the wire format cannot ripple through the
// codebase and a second core implementation never has to fake Xray protobufs.
func TestProtobufTypesStayInsideTheAdapter(t *testing.T) {
	allowed := []string{
		// The adapter itself.
		"internal/core/xray",
		// The generated stubs.
		"internal/xraypb",
	}

	violations := scanImports(t, func(importPath string) bool {
		return importPath == "netdock/internal/xraypb" || strings.HasPrefix(importPath, "netdock/internal/xraypb/")
	}, allowed)
	for _, violation := range violations {
		t.Errorf("%s imports the Xray protobufs outside the adapter boundary", violation)
	}
}

// The upstream module must never be a dependency: the stubs are generated
// from its .proto files, and a direct import would drag the whole core, and
// with it a much newer Go toolchain, into the build.
func TestUpstreamModuleIsNotImported(t *testing.T) {
	violations := scanImports(t, func(importPath string) bool {
		return importPath == "github.com/xtls/xray-core" ||
			strings.HasPrefix(importPath, "github.com/xtls/xray-core/")
	}, nil)
	for _, violation := range violations {
		t.Errorf("%s imports the upstream Xray-core module", violation)
	}
}

// scanImports walks every non-test Go file of the repository that is not part
// of an allowed package and returns the ones whose imports match matches.
func scanImports(t *testing.T, matches func(string) bool, allowed []string) []string {
	t.Helper()

	var violations []string
	err := filepath.WalkDir(repositoryRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == ".git" || name == "tools" || name == "vendor" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		relative, err := filepath.Rel(repositoryRoot, path)
		if err != nil {
			return err
		}
		directory := filepath.ToSlash(filepath.Dir(relative))
		for _, prefix := range allowed {
			if directory == prefix || strings.HasPrefix(directory, prefix+"/") {
				return nil
			}
		}

		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imported := range file.Imports {
			value, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				return err
			}
			if matches(value) {
				violations = append(violations, filepath.ToSlash(relative))
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the repository: %v", err)
	}
	return violations
}
