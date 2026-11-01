package config

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"netdock/internal/core"
	"netdock/internal/secret"
)

type fakeDraftValidator struct {
	valid      bool
	calls      int
	secrets    []string
	content    string
	reportText string
}

func (v *fakeDraftValidator) Validate(_ context.Context, path string, secrets []string) (core.ValidationReport, error) {
	v.calls++
	v.secrets = append([]string(nil), secrets...)
	content, err := readAll(path)
	if err != nil {
		return core.ValidationReport{}, err
	}
	v.content = string(content)
	return core.ValidationReport{
		Valid: v.valid, Validator: "fake-xray", BinarySHA256: "binary-sha",
		Errors: []string{v.reportText},
	}, nil
}

type fakeTLSPair struct {
	cert, key string
	err       error
}

func (f *fakeTLSPair) ValidatePair(cert, key string) error {
	f.cert, f.key = cert, key
	return f.err
}

const validDraft = `{
  "api": {"tag": "api", "services": ["HandlerService", "StatsService"]},
  "stats": {},
  "inbounds": [
    {"tag": "api", "listen": "127.0.0.1", "port": 10085, "protocol": "dokodemo-door", "settings": {}},
    {"tag": "trojan-tls", "listen": "0.0.0.0", "port": 8443, "protocol": "trojan",
     "settings": {"clients": [{"email": "nd:a", "password": "draft-secret-value"}]},
     "streamSettings": {"security": "tls", "tlsSettings": {"certificates": [
        {"certificateFile": "/tls/example.com.crt", "keyFile": "/tls/example.com.key"}]}}}
  ]
}`

func newDraftService(t *testing.T, validator Validator) (*DraftService, *fakeTLSPair) {
	t.Helper()
	db := testDB(t)
	insertNode(t, db, "node-1")
	pair := &fakeTLSPair{}
	cipher, err := secret.NewCipher(make([]byte, secret.MasterKeySize), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	keyring, err := secret.NewKeyring(1, cipher)
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	service, err := NewDraftService(DraftServiceConfig{
		DB: db, Validator: validator, TLS: pair, Keyring: keyring,
	})
	if err != nil {
		t.Fatalf("NewDraftService: %v", err)
	}
	return service, pair
}

func TestDraftSaveEncryptsCredentialBearingContentAtRest(t *testing.T) {
	service, _ := newDraftService(t, &fakeDraftValidator{valid: true})
	if _, err := service.Save(context.Background(), "node-1", []byte(validDraft), ""); err != nil {
		t.Fatalf("Save: %v", err)
	}
	var plaintext *string
	var ciphertext, nonce []byte
	var keyVersion int
	if err := service.db.QueryRow(`SELECT content, content_ciphertext, content_nonce, key_version FROM config_drafts WHERE node_id='node-1'`).Scan(
		&plaintext, &ciphertext, &nonce, &keyVersion); err != nil {
		t.Fatalf("read stored draft: %v", err)
	}
	if plaintext != nil {
		t.Fatal("draft plaintext remains stored")
	}
	if len(ciphertext) == 0 || len(nonce) != secret.NonceSize || keyVersion != 1 {
		t.Fatalf("encrypted fields = ciphertext:%d nonce:%d version:%d", len(ciphertext), len(nonce), keyVersion)
	}
}

func TestDraftSaveRequiresStrictBoundedJSON(t *testing.T) {
	service, _ := newDraftService(t, &fakeDraftValidator{valid: true})
	ctx := context.Background()
	saved, err := service.Save(ctx, "node-1", []byte(validDraft), "")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if saved.SHA256 == "" || len(saved.Content) != len(validDraft) {
		t.Fatalf("saved = %+v", saved)
	}
	loaded, found, err := service.Get(ctx, "node-1")
	if err != nil || !found {
		t.Fatalf("Get = %v, found %v", err, found)
	}
	if string(loaded.Content) != validDraft {
		t.Fatal("the draft content changed between save and read")
	}

	cases := map[string]string{
		"invalid json":   `{"inbounds":`,
		"trailing data":  `{"inbounds":[]}{"inbounds":[]}`,
		"duplicate key":  `{"inbounds":[],"inbounds":[]}`,
		"nested dup key": `{"inbounds":[{"tag":"a","tag":"b"}]}`,
		"scalar":         `"not-an-object"`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := service.Save(ctx, "node-1", []byte(content), ""); !errors.Is(err, core.ErrInvalidArgument) {
				t.Fatalf("Save error = %v, want ErrInvalidArgument", err)
			}
		})
	}
	oversized := make([]byte, MaxDraftBytes+1)
	for i := range oversized {
		oversized[i] = ' '
	}
	if _, err := service.Save(ctx, "node-1", oversized, ""); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("oversized Save error = %v, want ErrInvalidArgument", err)
	}
	if _, err := service.Save(ctx, "missing", []byte(validDraft), ""); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown node Save error = %v, want ErrNotFound", err)
	}
}

func TestDraftValidateRunsSemanticAndPinnedChecks(t *testing.T) {
	validator := &fakeDraftValidator{valid: true}
	service, pair := newDraftService(t, validator)
	ctx := context.Background()
	if _, err := service.Save(ctx, "node-1", []byte(validDraft), ""); err != nil {
		t.Fatalf("Save: %v", err)
	}
	report, err := service.Validate(ctx, "node-1")
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid || report.Validator != "fake-xray" || report.BinarySHA256 != "binary-sha" {
		t.Fatalf("report = %+v", report)
	}
	if validator.calls != 1 || pair.cert != "/tls/example.com.crt" || pair.key != "/tls/example.com.key" {
		t.Fatalf("validator calls = %d, TLS pair = %s/%s", validator.calls, pair.cert, pair.key)
	}
	if validator.content != validDraft {
		t.Fatal("the pinned validator did not receive the saved draft")
	}
	if len(validator.secrets) != 1 || validator.secrets[0] != "draft-secret-value" {
		t.Fatalf("validator secrets = %v, want the draft credential", validator.secrets)
	}
	if strings.Contains(strings.Join(report.Errors, ";"), "draft-secret-value") {
		t.Fatal("the validation report leaks the credential")
	}
}

func TestDraftValidateRejectsUnsafeSemantics(t *testing.T) {
	cases := []struct {
		name    string
		content string
		tlsErr  error
		want    string
	}{
		{
			name:    "missing management api",
			content: `{"stats":{},"inbounds":[]}`,
			want:    "api",
		},
		{
			name: "api on a public address",
			content: `{"api":{"tag":"api","services":["HandlerService","StatsService"]},"stats":{},
				"inbounds":[{"tag":"api","listen":"0.0.0.0","port":10085,"protocol":"dokodemo-door","settings":{}}]}`,
			want: "127.0.0.1",
		},
		{
			name: "non TLS security",
			content: `{"api":{"tag":"api","services":["HandlerService","StatsService"]},"stats":{},
				"inbounds":[{"tag":"api","listen":"127.0.0.1","port":10085,"protocol":"dokodemo-door","settings":{}},
				{"tag":"vless","listen":"0.0.0.0","port":8443,"protocol":"vless",
				 "settings":{"clients":[{"email":"nd:a","id":"credential"}]},
				 "streamSettings":{"security":"none"}}]}`,
			want: "TLS",
		},
		{
			name: "duplicate runtime key",
			content: `{"api":{"tag":"api","services":["HandlerService","StatsService"]},"stats":{},
				"inbounds":[{"tag":"api","listen":"127.0.0.1","port":10085,"protocol":"dokodemo-door","settings":{}},
				{"tag":"a","listen":"0.0.0.0","port":8443,"protocol":"trojan",
				 "settings":{"clients":[{"email":"nd:a","password":"x"}]},
				 "streamSettings":{"security":"tls","tlsSettings":{"certificates":[{"certificateFile":"/tls/c.pem","keyFile":"/tls/k.pem"}]}}},
				{"tag":"b","listen":"0.0.0.0","port":8444,"protocol":"trojan",
				 "settings":{"clients":[{"email":"nd:a","password":"x"}]},
				 "streamSettings":{"security":"tls","tlsSettings":{"certificates":[{"certificateFile":"/tls/c.pem","keyFile":"/tls/k.pem"}]}}}]}`,
			want: "nd:a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			validator := &fakeDraftValidator{valid: true}
			service, pair := newDraftService(t, validator)
			pair.err = tc.tlsErr
			if _, err := service.Save(context.Background(), "node-1", []byte(tc.content), ""); err != nil {
				t.Fatalf("Save: %v", err)
			}
			report, err := service.Validate(context.Background(), "node-1")
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if report.Valid {
				t.Fatalf("report is valid for %s", tc.name)
			}
			joined := strings.Join(report.Errors, "; ")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("errors = %q, want %q", joined, tc.want)
			}
			if validator.calls != 0 {
				t.Fatal("the pinned validator ran for a semantically invalid draft")
			}
		})
	}
}

func TestDraftValidateRefusesAnUnwiredValidator(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	cipher, err := secret.NewCipher(make([]byte, secret.MasterKeySize), 1)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	keyring, err := secret.NewKeyring(1, cipher)
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	service, err := NewDraftService(DraftServiceConfig{DB: db, TLS: &fakeTLSPair{}, Keyring: keyring})
	if err != nil {
		t.Fatalf("NewDraftService: %v", err)
	}
	if _, err := service.Save(context.Background(), "node-1", []byte(validDraft), ""); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := service.Validate(context.Background(), "node-1"); !errors.Is(err, core.ErrUnavailable) {
		t.Fatalf("Validate error = %v, want ErrUnavailable", err)
	}
}

func TestDraftValidateReportsAPinnedRejection(t *testing.T) {
	validator := &fakeDraftValidator{valid: false, reportText: "simulated xray failure"}
	service, _ := newDraftService(t, validator)
	ctx := context.Background()
	if _, err := service.Save(ctx, "node-1", []byte(validDraft), ""); err != nil {
		t.Fatalf("Save: %v", err)
	}
	report, err := service.Validate(ctx, "node-1")
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if report.Valid || !strings.Contains(strings.Join(report.Errors, "; "), "simulated xray failure") {
		t.Fatalf("report = %+v", report)
	}
}

func TestDraftTLSPairErrorsAreReported(t *testing.T) {
	validator := &fakeDraftValidator{valid: true}
	service, pair := newDraftService(t, validator)
	pair.err = core.NewError(core.ErrInvalidArgument, "test", "TLS pair is invalid")
	if _, err := service.Save(context.Background(), "node-1", []byte(validDraft), ""); err != nil {
		t.Fatalf("Save: %v", err)
	}
	report, err := service.Validate(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if report.Valid || !strings.Contains(strings.Join(report.Errors, "; "), "TLS pair is invalid") {
		t.Fatalf("report = %+v", report)
	}
}

func TestRevisionSummaryNeverCarriesCredentialsOrPaths(t *testing.T) {
	db := testDB(t)
	insertNode(t, db, "node-1")
	store := newStore(t, db)
	lease := newLease(t, db, "node-1")
	defer func() { _ = lease.Release(context.Background()) }()
	prepared, err := store.Prepare(context.Background(), PrepareRequest{
		NodeID: "node-1", Generation: 0, Kind: KindRelease, Content: []byte(validDraft),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	revision, err := store.Activate(context.Background(), lease, prepared)
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	summary, err := store.SummarizeRevision(context.Background(), revision)
	if err != nil {
		t.Fatalf("SummarizeRevision: %v", err)
	}
	if len(summary.Inbounds) != 2 || summary.TotalUsers != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	for _, inbound := range summary.Inbounds {
		if inbound.Tag == "trojan-tls" && (inbound.Port != 8443 || inbound.Protocol != "trojan" || inbound.Users != 1) {
			t.Fatalf("inbound summary = %+v", inbound)
		}
	}
	text := summary.String()
	if strings.Contains(text, "draft-secret-value") || strings.Contains(text, "/tls/") || strings.Contains(text, revision.ContentPath) {
		t.Fatalf("the summary leaks sensitive content: %s", text)
	}
}

func readAll(path string) ([]byte, error) { return os.ReadFile(path) }
