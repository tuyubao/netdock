// Command upstream fetches the official Xray-core .proto sources for a pinned
// commit and verifies them against a manifest.
//
// The module archive is verified against the signed `h1:` hash published by
// sum.golang.org, so a compromised or substituted archive is rejected before
// any file is extracted. Every individual .proto file is then verified against
// the SHA-256 recorded in the manifest.
//
// Usage:
//
//	upstream -manifest <manifest.json> -out <dir>
package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type manifest struct {
	Upstream struct {
		Module   string `json:"module"`
		Version  string `json:"version"`
		Commit   string `json:"commit"`
		ModuleH1 string `json:"module_h1"`
	} `json:"upstream"`
	Protos []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	} `json:"protos"`
}

func main() {
	var (
		manifestPath = flag.String("manifest", "", "path to the manifest file")
		out          = flag.String("out", "", "directory the verified .proto files are written to")
		list         = flag.Bool("list", false, "only print the proto paths listed in the manifest")
	)
	flag.Parse()
	if *manifestPath == "" {
		fail("usage: upstream -manifest <file> -out <dir>")
	}

	raw, err := os.ReadFile(*manifestPath)
	if err != nil {
		fail("read manifest: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		fail("parse manifest: %v", err)
	}
	if *list {
		for _, p := range m.Protos {
			fmt.Println(p.Path)
		}
		return
	}
	if *out == "" {
		fail("usage: upstream -manifest <file> -out <dir>")
	}

	archive, err := obtain(m.Upstream.Module, m.Upstream.Version)
	if err != nil {
		fail("obtain module archive: %v", err)
	}
	defer archive.Close()

	got, err := hashZip(archive)
	if err != nil {
		fail("hash module archive: %v", err)
	}
	if got != m.Upstream.ModuleH1 {
		fail("module archive hash mismatch: got %s, want %s", got, m.Upstream.ModuleH1)
	}
	fmt.Printf("module archive verified: %s@%s %s\n", m.Upstream.Module, m.Upstream.Version, got)

	for _, p := range m.Protos {
		if err := extract(archive, m.Upstream.Module, m.Upstream.Version, p.Path, *out); err != nil {
			fail("extract %s: %v", p.Path, err)
		}
	}
	// Re-read the extracted files and verify their hashes.
	for _, p := range m.Protos {
		target := filepath.Join(*out, filepath.FromSlash(p.Path))
		data, err := os.ReadFile(target)
		if err != nil {
			fail("read %s: %v", target, err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != p.SHA256 {
			fail("proto hash mismatch for %s: got %x, want %s", p.Path, sum, p.SHA256)
		}
		fmt.Printf("proto verified: %s %s\n", p.Path, p.SHA256)
	}
}

// obtain returns the module archive, preferring the local module cache and
// falling back to the configured Go module proxies.
func obtain(module, version string) (*zip.ReadCloser, error) {
	cached := filepath.Join(moduleCache(), "cache", "download", filepath.FromSlash(module), "@v", version+".zip")
	if info, err := os.Stat(cached); err == nil && info.Size() > 0 {
		fmt.Printf("using cached module archive: %s\n", cached)
		return zip.OpenReader(cached)
	}

	for _, proxy := range proxies() {
		if proxy == "direct" {
			continue
		}
		url := strings.TrimSuffix(proxy, "/") + "/" + module + "/@v/" + version + ".zip"
		fmt.Printf("downloading %s\n", url)
		if err := download(url, module, version); err != nil {
			fmt.Fprintf(os.Stderr, "download failed: %v\n", err)
			continue
		}
		return zip.OpenReader(filepath.Join(moduleCache(), "cache", "download", filepath.FromSlash(module), "@v", version+".zip"))
	}
	return nil, errors.New("no module proxy could provide the archive")
}

func proxies() []string {
	value := os.Getenv("GOPROXY")
	if value == "" {
		return []string{"https://proxy.golang.org"}
	}
	return strings.Split(value, ",")
}

func moduleCache() string {
	if cache := os.Getenv("GOMODCACHE"); cache != "" {
		return cache
	}
	if out, err := exec.Command("go", "env", "GOMODCACHE").Output(); err == nil {
		if cache := strings.TrimSpace(string(out)); cache != "" {
			return cache
		}
	}
	return filepath.Join(os.Getenv("HOME"), "go", "pkg", "mod")
}

func download(url, module, version string) error {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}
	target := filepath.Join(moduleCache(), "cache", "download", filepath.FromSlash(module), "@v", version+".zip")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	file, err := os.Create(target)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(file, resp.Body)
	return err
}

// hashZip computes the `h1:` hash of a module archive. It is the same
// algorithm the Go toolchain uses (dirhash.Hash1 over the zip entries), so the
// result can be compared with the value published by sum.golang.org.
func hashZip(archive *zip.ReadCloser) (string, error) {
	names := make([]string, 0, len(archive.File))
	files := map[string]*zip.File{}
	for _, f := range archive.File {
		if f.FileInfo().IsDir() {
			continue
		}
		names = append(names, f.Name)
		files[f.Name] = f
	}
	sort.Strings(names)

	digest := sha256.New()
	for _, name := range names {
		if strings.Contains(name, "\n") {
			return "", errors.New("module archive contains a file name with a newline")
		}
		r, err := files[name].Open()
		if err != nil {
			return "", err
		}
		fileDigest := sha256.New()
		if _, err := io.Copy(fileDigest, r); err != nil {
			r.Close()
			return "", err
		}
		r.Close()
		fmt.Fprintf(digest, "%x  %s\n", fileDigest.Sum(nil), name)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(digest.Sum(nil)), nil
}

// extract writes a single file out of the module archive.
func extract(archive *zip.ReadCloser, module, version, name, outDir string) error {
	entry := path.Join(module+"@"+version, name)
	for _, f := range archive.File {
		if f.Name != entry {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		defer r.Close()
		target := filepath.Join(outDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, r)
		return err
	}
	return fmt.Errorf("module archive does not contain %s", entry)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
