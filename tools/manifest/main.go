// Command manifest verifies or refreshes the generated-file section of the
// Xray protobuf manifest.
//
// The manifest is the contract between the upstream Xray-core sources and the
// code committed under internal/xraypb. Verification makes sure that the
// checked-in stubs are exactly what the pinned sources and the pinned
// generators produce.
//
// Usage:
//
//	manifest -file <manifest.json> -mode verify|update -dir <generated root> -prefix <path prefix>
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type manifest struct {
	Upstream struct {
		Module   string `json:"module"`
		Version  string `json:"version"`
		Commit   string `json:"commit"`
		Release  string `json:"release"`
		ModuleH1 string `json:"module_h1"`
	} `json:"upstream"`
	Tools struct {
		ProtocGenGo     string `json:"protoc_gen_go"`
		ProtocGenGoGrpc string `json:"protoc_gen_go_grpc"`
		Protocompile    string `json:"protocompile"`
		Protobuf        string `json:"protobuf"`
		Go              string `json:"go"`
	} `json:"tools"`
	Protos []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"protos"`
	Descriptors []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"descriptors"`
	Generated []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"generated"`
}

func main() {
	file := flag.String("file", "", "path to the manifest file")
	mode := flag.String("mode", "verify", "verify or update")
	dir := flag.String("dir", "", "directory that holds the generated files")
	prefix := flag.String("prefix", "", "path prefix recorded for the generated files")
	flag.Parse()
	if *file == "" {
		fail("usage: manifest -file <manifest.json> -mode verify|update -dir <dir> [-prefix <prefix>]")
	}

	raw, err := os.ReadFile(*file)
	if err != nil {
		fail("read manifest: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		fail("parse manifest: %v", err)
	}

	if *mode == "markdown" {
		fmt.Print(markdown(&m))
		return
	}
	if *dir == "" {
		fail("usage: manifest -file <manifest.json> -mode verify|update -dir <dir> [-prefix <prefix>]")
	}

	found, err := collect(*dir, *prefix)
	if err != nil {
		fail("collect generated files: %v", err)
	}

	switch *mode {
	case "update":
		m.Generated = m.Generated[:0]
		for _, path := range sortedKeys(found) {
			m.Generated = append(m.Generated, struct {
				Path   string `json:"path"`
				SHA256 string `json:"sha256"`
			}{Path: path, SHA256: found[path]})
		}
		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			fail("encode manifest: %v", err)
		}
		out = append(out, '\n')
		if err := os.WriteFile(*file, out, 0o644); err != nil {
			fail("write manifest: %v", err)
		}
		fmt.Printf("manifest updated with %d generated files\n", len(m.Generated))
	case "verify":
		if len(m.Generated) == 0 {
			fail("manifest lists no generated files; rerun with -mode update")
		}
		var problems []string
		for _, entry := range m.Generated {
			got, ok := found[entry.Path]
			if !ok {
				problems = append(problems, "missing generated file: "+entry.Path)
				continue
			}
			if got != entry.SHA256 {
				problems = append(problems, fmt.Sprintf("hash mismatch: %s\n  got  %s\n  want %s", entry.Path, got, entry.SHA256))
			}
		}
		for _, path := range sortedKeys(found) {
			known := false
			for _, entry := range m.Generated {
				if entry.Path == path {
					known = true
					break
				}
			}
			if !known {
				problems = append(problems, "unexpected generated file: "+path)
			}
		}
		if len(problems) > 0 {
			for _, problem := range problems {
				fmt.Fprintln(os.Stderr, problem)
			}
			os.Exit(1)
		}
		fmt.Printf("%d generated files verified\n", len(m.Generated))
	case "markdown":
		fmt.Print(markdown(&m))
	default:
		fail("unknown mode %q", *mode)
	}
}

// markdown renders the human-readable companion of the machine-readable
// manifest.
func markdown(m *manifest) string {
	var b strings.Builder
	b.WriteString("# Xray protobuf 生成清单\n\n")
	b.WriteString("本目录下的 Go 代码由官方 Xray-core `.proto` 源文件自动生成，禁止手工修改。\n")
	b.WriteString("重新生成请执行 `tools/scripts/generate.sh`，脚本会校验上游源码与生成文件的哈希。\n\n")
	b.WriteString("## 上游来源\n\n")
	b.WriteString("| 项目 | 值 |\n| --- | --- |\n")
	b.WriteString("| 模块 | `" + m.Upstream.Module + "` |\n")
	b.WriteString("| 版本 | `" + m.Upstream.Version + "` |\n")
	b.WriteString("| 发行版本 | `" + m.Upstream.Release + "` |\n")
	b.WriteString("| Git commit | `" + m.Upstream.Commit + "` |\n")
	b.WriteString("| 模块归档 h1 | `" + m.Upstream.ModuleH1 + "` |\n\n")
	b.WriteString("模块归档的 `h1:` 哈希由 sum.golang.org 签名发布，脚本在解压任何文件之前先校验该哈希。\n\n")
	b.WriteString("## 生成工具\n\n")
	b.WriteString("| 工具 | 版本 |\n| --- | --- |\n")
	b.WriteString("| protoc-gen-go | `" + m.Tools.ProtocGenGo + "` |\n")
	b.WriteString("| protoc-gen-go-grpc | `" + m.Tools.ProtocGenGoGrpc + "` |\n")
	b.WriteString("| bufbuild/protocompile | `" + m.Tools.Protocompile + "` |\n")
	b.WriteString("| google.golang.org/protobuf | `" + m.Tools.Protobuf + "` |\n")
	b.WriteString("| Go | `" + m.Tools.Go + "` |\n\n")
	b.WriteString("编译使用纯 Go 实现 `bufbuild/protocompile`，不依赖 `protoc` 可执行文件，也不使用任何来源不明的预编译描述符。\n\n")
	b.WriteString("## 上游 `.proto` 源文件\n\n")
	b.WriteString("| 文件 | SHA-256 |\n| --- | --- |\n")
	for _, p := range m.Protos {
		b.WriteString("| `" + p.Path + "` | `" + p.SHA256 + "` |\n")
	}
	b.WriteString("\n## 上游描述符摘要\n\n")
	b.WriteString("摘要是规范化 `FileDescriptorProto` 的 SHA-256（去掉 `go_package` 选项）。\n")
	b.WriteString("它证明生成的 stub 与官方 `.proto` 描述的是同一套线格式，`internal/xraypb` 的测试会重新校验该摘要。\n\n")
	b.WriteString("| 文件 | SHA-256 |\n| --- | --- |\n")
	for _, d := range m.Descriptors {
		b.WriteString("| `" + d.Path + "` | `" + d.SHA256 + "` |\n")
	}
	b.WriteString("\n## 生成的 Go 文件\n\n")
	b.WriteString("| 文件 | SHA-256 |\n| --- | --- |\n")
	for _, g := range m.Generated {
		b.WriteString("| `" + g.Path + "` | `" + g.SHA256 + "` |\n")
	}
	b.WriteString("\n生成文件的 Go import path 全部重写为 `netdock/internal/xraypb/...`，仓库中不保留任何上游模块路径。\n")
	return b.String()
}

// collect hashes every file below dir, keyed by its path relative to dir with
// the given prefix.
func collect(dir, prefix string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if prefix != "" {
			key = prefix + "/" + key
		}
		out[key] = hex.EncodeToString(sum[:])
		return nil
	})
	return out, err
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
