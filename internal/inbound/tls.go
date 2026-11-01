package inbound

import (
	"crypto/tls"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"netdock/internal/core"
)

// tlsRefPattern bounds a reference to a single safe file name. Separators,
// absolute paths, dot segments and NUL bytes cannot match.
var tlsRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// alpnPattern bounds one ALPN identifier.
var alpnPattern = regexp.MustCompile(`^[A-Za-z0-9./-]{1,32}$`)

// maxTLSFileBytes bounds a certificate/key file read.
const maxTLSFileBytes = 1 << 20

// maxALPNProtocols bounds the negotiated protocol list.
const maxALPNProtocols = 8

// maxServerNameLength bounds the rendered SNI value.
const maxServerNameLength = 253

// ResolvedTLS is the server-side mapping of a TLSRef. It never leaves the
// process or enters an API response/audit record.
type ResolvedTLS struct {
	// CertificateFile is the absolute path inside the TLS directory.
	CertificateFile string
	// KeyFile is the absolute path inside the TLS directory.
	KeyFile string
	// Ref is the validated reference.
	Ref TLSRef
}

// TLSProvider maps controlled TLS references. Control mode uses a
// reference-only provider; standalone and Agent mode use TLSResolver.
type TLSProvider interface {
	Resolve(ref TLSRef) (ResolvedTLS, error)
	ValidatePair(certificatePath, keyPath string) error
}

// ReferenceTLSResolver validates reference syntax without reading local TLS
// files. The Agent performs the file existence and key-pair checks.
type ReferenceTLSResolver struct{}

// NewReferenceTLSResolver returns a reference-only resolver.
func NewReferenceTLSResolver() *ReferenceTLSResolver { return &ReferenceTLSResolver{} }

// Resolve normalizes a reference and returns it without local paths.
func (*ReferenceTLSResolver) Resolve(ref TLSRef) (ResolvedTLS, error) {
	normalized, err := normalizeTLSRef(ref)
	if err != nil {
		return ResolvedTLS{}, err
	}
	return ResolvedTLS{Ref: normalized}, nil
}

// ValidatePair refuses raw absolute paths in control mode.
func (*ReferenceTLSResolver) ValidatePair(string, string) error {
	return core.NewError(core.ErrInvalidArgument, "inbound.ReferenceTLSResolver.ValidatePair",
		"raw TLS paths are not available on the Control server; use controlled TLS references")
}

// TLSResolver maps a controlled TLS reference to an existing certificate and
// private key inside one server-configured directory.
//
// The resolver is the only component that turns a reference into a path. It
// rejects separators, absolute paths, dot segments, symlinks that escape the
// directory, non-regular files, oversized files and a certificate that does
// not match its private key.
type TLSResolver struct {
	dir string
}

// NewTLSResolver returns a resolver rooted at dir. The directory is created
// with mode 0700 when it is missing.
func NewTLSResolver(dir string) (*TLSResolver, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.NewTLSResolver", "TLS directory is required")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, "inbound.NewTLSResolver", "resolve TLS directory: %v", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "inbound.NewTLSResolver", "create TLS directory: %v", err)
	}
	return &TLSResolver{dir: absolute}, nil
}

// Dir returns the configured TLS directory. It is for diagnostics only; API
// responses never expose it.
func (r *TLSResolver) Dir() string { return r.dir }

// Resolve validates a reference and its material.
func (r *TLSResolver) Resolve(ref TLSRef) (ResolvedTLS, error) {
	ref, err := normalizeTLSRef(ref)
	if err != nil {
		return ResolvedTLS{}, err
	}
	certPath, err := r.pathFor(ref.CertificateRef)
	if err != nil {
		return ResolvedTLS{}, err
	}
	keyPath, err := r.pathFor(ref.KeyRef)
	if err != nil {
		return ResolvedTLS{}, err
	}
	certPEM, err := readTLSFile(certPath)
	if err != nil {
		return ResolvedTLS{}, err
	}
	keyPEM, err := readTLSFile(keyPath)
	if err != nil {
		return ResolvedTLS{}, err
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return ResolvedTLS{}, core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.Resolve",
			"the TLS certificate and private key are not a valid matching pair")
	}
	return ResolvedTLS{CertificateFile: certPath, KeyFile: keyPath, Ref: ref}, nil
}

// ValidatePair proves that an absolute certificate/key pair is a readable,
// matching pair inside the configured TLS directory. Raw Xray JSON drafts use
// file paths rather than references; the draft validator uses this method so
// those paths remain inside the same controlled directory.
func (r *TLSResolver) ValidatePair(certificatePath, keyPath string) error {
	certPath, err := r.resolveAbsolute(certificatePath)
	if err != nil {
		return err
	}
	keyPath, err = r.resolveAbsolute(keyPath)
	if err != nil {
		return err
	}
	certPEM, err := readTLSFile(certPath)
	if err != nil {
		return err
	}
	keyPEM, err := readTLSFile(keyPath)
	if err != nil {
		return err
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.ValidatePair",
			"the TLS certificate and private key are not a valid matching pair")
	}
	return nil
}

func (r *TLSResolver) resolveAbsolute(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.resolveAbsolute",
			"a TLS file path must be absolute and inside the TLS directory")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Dir(resolved) != r.dir {
		return "", core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.resolveAbsolute",
			"a TLS file path resolves outside the TLS directory")
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.resolveAbsolute",
			"a TLS file path does not name a regular file")
	}
	return resolved, nil
}

// pathFor maps one reference name to a regular file inside the TLS directory.
func (r *TLSResolver) pathFor(name string) (string, error) {
	if !tlsRefPattern.MatchString(name) {
		return "", invalidTLSRef()
	}
	path := filepath.Join(r.dir, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.pathFor",
			"the TLS reference does not name a readable regular file")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Dir(resolved) != r.dir {
		return "", core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.pathFor",
			"the TLS reference resolves outside the TLS directory")
	}
	return resolved, nil
}

func readTLSFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || info.Size() <= 0 || info.Size() > maxTLSFileBytes {
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.readTLSFile",
			"the TLS file is missing, empty or too large")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.readTLSFile",
			"the TLS file could not be read")
	}
	return content, nil
}

func invalidTLSRef() error {
	return core.NewError(core.ErrInvalidArgument, "inbound.TLSResolver.Resolve",
		"a TLS reference must be a plain file name inside the TLS directory")
}

// normalizeTLSRef checks and canonicalizes a reference.
func normalizeTLSRef(ref TLSRef) (TLSRef, error) {
	if !tlsRefPattern.MatchString(ref.CertificateRef) || !tlsRefPattern.MatchString(ref.KeyRef) {
		return TLSRef{}, invalidTLSRef()
	}
	serverName := strings.TrimSpace(ref.ServerName)
	if len(serverName) > maxServerNameLength || strings.ContainsAny(serverName, " \t\r\n\x00") {
		return TLSRef{}, core.NewError(core.ErrInvalidArgument, "inbound.normalizeTLSRef",
			"the TLS server name is invalid")
	}
	if len(ref.ALPN) > maxALPNProtocols {
		return TLSRef{}, core.NewError(core.ErrInvalidArgument, "inbound.normalizeTLSRef",
			"too many ALPN protocols")
	}
	seen := map[string]bool{}
	alpn := make([]string, 0, len(ref.ALPN))
	for _, protocol := range ref.ALPN {
		if !alpnPattern.MatchString(protocol) {
			return TLSRef{}, core.NewError(core.ErrInvalidArgument, "inbound.normalizeTLSRef",
				"an ALPN protocol is invalid")
		}
		if seen[protocol] {
			continue
		}
		seen[protocol] = true
		alpn = append(alpn, protocol)
	}
	sort.Strings(alpn)
	return TLSRef{ServerName: serverName, CertificateRef: ref.CertificateRef, KeyRef: ref.KeyRef, ALPN: alpn}, nil
}

// storedTLS is the reviewed tls_json shape. It keeps the resolved path for
// the renderer and the reference for API reads; the path never leaves the
// process.
type storedTLS struct {
	Enabled         bool     `json:"enabled"`
	ServerName      string   `json:"serverName,omitempty"`
	CertificateRef  string   `json:"certificateRef,omitempty"`
	KeyRef          string   `json:"keyRef,omitempty"`
	CertificateFile string   `json:"certificateFile"`
	KeyFile         string   `json:"keyFile"`
	ALPN            []string `json:"alpn,omitempty"`
}

// encodeTLSJSON renders the reviewed tls_json column.
func encodeTLSJSON(resolved ResolvedTLS) ([]byte, error) {
	content, err := json.Marshal(storedTLS{
		Enabled: true, ServerName: resolved.Ref.ServerName,
		CertificateRef: resolved.Ref.CertificateRef, KeyRef: resolved.Ref.KeyRef,
		CertificateFile: resolved.CertificateFile, KeyFile: resolved.KeyFile,
		ALPN: resolved.Ref.ALPN,
	})
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, "inbound.encodeTLSJSON", "encode TLS configuration: %v", err)
	}
	return content, nil
}

// decodeTLSJSON returns the reference of a stored tls_json column. A legacy
// row without references yields empty refs rather than a path: the API never
// exposes paths even when the row was written before Phase 1.1.
func decodeTLSJSON(raw []byte) TLSRef {
	if len(raw) == 0 {
		return TLSRef{}
	}
	var stored storedTLS
	if err := json.Unmarshal(raw, &stored); err != nil {
		return TLSRef{}
	}
	return TLSRef{
		ServerName: stored.ServerName, CertificateRef: stored.CertificateRef,
		KeyRef: stored.KeyRef, ALPN: append([]string(nil), stored.ALPN...),
	}
}

// transportJSONPhase1 is the fixed transport of a reviewed Trojan/VLESS+TLS
// inbound. A caller cannot choose a transport.
var transportJSONPhase1 = []byte(`{"network":"tcp","security":"tls"}`)
