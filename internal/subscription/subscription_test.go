package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/deployment"
	"netdock/internal/secret"
	"netdock/internal/user"
)

type fixture struct {
	db     *sql.DB
	users  *user.Repository
	tokens *TokenService
	svc    *Service
	userID string
	now    time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, err := database.Open(database.Config{
		Path: filepath.Join(t.TempDir(), "netdock.db"), MaxOpenConns: 4, MaxIdleConns: 4, BusyTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO nodes
		(id,name,core_type,grpc_endpoint,status,created_at_ms,updated_at_ms,advertised_host)
		VALUES ('node-1','node-1','xray','127.0.0.1:10085','ACTIVE',0,0,'edge.example.com')`); err != nil {
		t.Fatalf("insert node: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO inbounds
		(id,node_id,tag,protocol,enabled,listen_address,listen_port,advertised_port,transport_json,tls_json,created_at_ms,updated_at_ms)
		VALUES ('ib-1','node-1','trojan-tls','trojan',1,'0.0.0.0',8443,443,
		'{"network":"tcp","security":"tls"}',
		'{"enabled":true,"serverName":"edge.example.com","certificateRef":"cert.pem","keyRef":"key.pem","certificateFile":"/tmp/cert.pem","keyFile":"/tmp/key.pem","alpn":["h2","http/1.1"]}',0,0)`); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	key := make([]byte, 32)
	cipher, err := secret.NewCipher(key, 1)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	repo := user.NewRepository(db, cipher, user.HMACFingerprinter{MasterKey: key})
	svc, err := user.NewService(user.ServiceConfig{
		DB: db, Repo: repo, Coordinator: coordination.NewCoordinator(db),
		Gate: deployment.NewRepository(db),
	})
	if err != nil {
		t.Fatalf("user service: %v", err)
	}
	if _, err := svc.Create(context.Background(), user.CreateRequest{
		NodeID: "node-1", InboundID: "ib-1", DisplayName: "alice",
		Protocol: core.ProtocolTrojan, Secret: "p@ss word/with?special", IdempotencyKey: "test-1",
	}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	var userID string
	if err := db.QueryRow(`SELECT id FROM users LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("read user id: %v", err)
	}
	f := &fixture{db: db, users: repo, userID: userID,
		now: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	tokens, err := NewTokenService(db, key, func() time.Time { return f.now })
	if err != nil {
		t.Fatalf("token service: %v", err)
	}
	configs, err := NewConfigStore(db)
	if err != nil {
		t.Fatalf("config store: %v", err)
	}
	service, err := NewService(ServiceConfig{
		Tokens: tokens, Users: repo, Configs: configs, PublicBaseURL: "https://panel.example.com",
		Now: func() time.Time { return f.now },
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	f.tokens, f.svc = tokens, service
	return f
}

func TestTokenLifecycleStoresOnlyHMACAndRotates(t *testing.T) {
	f := newFixture(t)
	expires := f.now.Add(time.Hour).UnixMilli()
	created, plaintext, err := f.tokens.Create(context.Background(), f.userID, "laptop", &expires, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(plaintext) < 40 || created.ID == "" {
		t.Fatalf("created = %+v plaintext len=%d", created, len(plaintext))
	}
	var stored, plaintextColumn string
	if err := f.db.QueryRow(`SELECT token_hmac, COALESCE(token_hmac,'') FROM subscription_tokens WHERE id=?`, created.ID).Scan(&stored, &plaintextColumn); err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	if stored == plaintext || strings.Contains(stored, plaintext) {
		t.Fatal("the token plaintext was stored")
	}
	resolved, err := f.tokens.Resolve(context.Background(), plaintext)
	if err != nil || resolved.ID != created.ID {
		t.Fatalf("resolve = %+v, %v", resolved, err)
	}
	rotated, newPlaintext, err := f.tokens.Rotate(context.Background(), created.ID, "")
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if newPlaintext == plaintext || rotated.ID == created.ID {
		t.Fatal("rotation did not issue a new token")
	}
	if _, err := f.tokens.Resolve(context.Background(), plaintext); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("old token resolve = %v, want ErrTokenNotFound", err)
	}
	if _, err := f.tokens.Resolve(context.Background(), newPlaintext); err != nil {
		t.Fatalf("new token resolve: %v", err)
	}
	if err := f.tokens.Revoke(context.Background(), rotated.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := f.tokens.Revoke(context.Background(), rotated.ID); err != nil {
		t.Fatalf("second revoke is not idempotent: %v", err)
	}
	if _, err := f.tokens.Resolve(context.Background(), newPlaintext); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("revoked token resolve = %v", err)
	}
}

func TestCurrentTokenIsEncryptedAndRecoverableForOwner(t *testing.T) {
	f := newFixture(t)
	created, plaintext, err := f.tokens.Create(context.Background(), f.userID, "default", nil, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	var ciphertext, nonce []byte
	if err := f.db.QueryRow(`SELECT token_ciphertext,token_nonce FROM subscription_tokens WHERE id=?`, created.ID).Scan(&ciphertext, &nonce); err != nil {
		t.Fatal(err)
	}
	if len(ciphertext) == 0 || len(nonce) == 0 || strings.Contains(string(ciphertext), plaintext) {
		t.Fatal("token was not encrypted at rest")
	}
	current, recovered, err := f.tokens.Current(context.Background(), f.userID, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	if current.ID != created.ID || recovered != plaintext {
		t.Fatalf("current=%+v recovered_match=%v", current, recovered == plaintext)
	}
}

func TestCurrentTokenUpgradesLegacyActiveToken(t *testing.T) {
	f := newFixture(t)
	legacy, plaintext, err := f.tokens.Create(context.Background(), f.userID, "default", nil, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE subscription_tokens SET token_ciphertext=NULL,token_nonce=NULL,token_key_version=NULL WHERE id=?`, legacy.ID); err != nil {
		t.Fatal(err)
	}
	current, recovered, err := f.tokens.Current(context.Background(), f.userID, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	if current.ID == legacy.ID || recovered == "" || recovered == plaintext {
		t.Fatalf("legacy token was not replaced: current=%s", current.ID)
	}
	if _, err := f.tokens.Resolve(context.Background(), plaintext); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("legacy token still resolves: %v", err)
	}
}

func TestOrdinaryUserCanCreateOwnSubscription(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.Exec(`UPDATE users SET username='alice',role='USER',login_enabled=1 WHERE id=?`, f.userID); err != nil {
		t.Fatalf("enable ordinary user login: %v", err)
	}
	created, plaintext, err := f.tokens.Create(context.Background(), f.userID, "default", nil, f.userID)
	if err != nil {
		t.Fatalf("ordinary user create subscription: %v", err)
	}
	if created.ID == "" || plaintext == "" {
		t.Fatalf("created=%+v plaintext length=%d", created, len(plaintext))
	}
}

func TestTokenExpiryAndUnknownCollapseToOneError(t *testing.T) {
	f := newFixture(t)
	expires := f.now.Add(time.Minute).UnixMilli()
	_, plaintext, err := f.tokens.Create(context.Background(), f.userID, "", &expires, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	f.now = f.now.Add(2 * time.Minute)
	if _, err := f.tokens.Resolve(context.Background(), plaintext); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("expired resolve = %v", err)
	}
	if _, err := f.tokens.Resolve(context.Background(), "not-a-token"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("unknown resolve = %v", err)
	}
	if _, _, err := f.tokens.Create(context.Background(), f.userID, "", ptr(f.now.Add(-time.Second).UnixMilli()), ""); err == nil {
		t.Fatal("an expiry in the past was accepted")
	}
}

func ptr[T any](value T) *T { return &value }

func TestPublicServiceBuildsAllFormatsWithoutBindAddress(t *testing.T) {
	f := newFixture(t)
	created, err := f.svc.Create(context.Background(), f.userID, "", nil, "")
	if err != nil {
		t.Fatalf("service create: %v", err)
	}
	if !created.URLComplete || !strings.HasPrefix(created.URL, "https://panel.example.com/s/") {
		t.Fatalf("url = %q complete=%v", created.URL, created.URLComplete)
	}
	formats := []Format{FormatLinks, FormatNetDock, FormatSingBox, FormatClash, FormatSurge}
	for _, format := range formats {
		rendered, err := f.svc.Public(context.Background(), created.Plaintext, format, "client/1", "203.0.113.9")
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		body := string(rendered.Content)
		if !strings.Contains(body, "edge.example.com") || !strings.Contains(body, "443") {
			t.Fatalf("%s does not carry the advertised endpoint: %s", format, body)
		}
		if strings.Contains(body, "0.0.0.0") || strings.Contains(body, "8443") {
			t.Fatalf("%s leaked the bind address: %s", format, body)
		}
		if strings.Contains(body, f.userID) || strings.Contains(body, "node-1") || strings.Contains(body, "ib-1") {
			t.Fatalf("%s leaked internal identifiers: %s", format, body)
		}
		switch format {
		case FormatLinks:
			line := strings.TrimSpace(body)
			if !strings.HasPrefix(line, "trojan://") || !strings.Contains(line, "security=tls") {
				t.Fatalf("link = %s", line)
			}
		case FormatNetDock, FormatSingBox:
			var parsed map[string]any
			if err := json.Unmarshal(rendered.Content, &parsed); err != nil {
				t.Fatalf("%s is not JSON: %v", format, err)
			}
		case FormatClash:
			var parsed map[string]any
			if err := yaml.Unmarshal(rendered.Content, &parsed); err != nil {
				t.Fatalf("clash is not YAML: %v", err)
			}
		case FormatSurge:
			if !strings.Contains(body, "[Proxy]") || !strings.Contains(body, "[Rule]") {
				t.Fatalf("surge config is incomplete: %s", body)
			}
		}
	}
	var used sql.NullInt64
	if err := f.db.QueryRow(`SELECT last_used_at_ms FROM subscription_tokens`).Scan(&used); err != nil {
		t.Fatalf("read last used: %v", err)
	}
	if !used.Valid {
		t.Fatal("a successful public read did not record last_used")
	}
}

func TestPublicHidesInactiveUserAndMissingEndpoint(t *testing.T) {
	f := newFixture(t)
	created, err := f.svc.Create(context.Background(), f.userID, "", nil, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := f.db.Exec(`UPDATE nodes SET advertised_host=NULL`); err != nil {
		t.Fatalf("clear host: %v", err)
	}
	rendered, err := f.svc.Public(context.Background(), created.Plaintext, FormatLinks, "", "")
	if err != nil {
		t.Fatalf("public with missing host: %v", err)
	}
	if len(rendered.Content) != 0 || len(rendered.Warnings) == 0 {
		t.Fatalf("missing host rendered content=%q warnings=%v", rendered.Content, rendered.Warnings)
	}
	if _, err := f.db.Exec(`UPDATE users SET status='SUSPENDED'`); err != nil {
		t.Fatalf("suspend user: %v", err)
	}
	if _, err := f.svc.Public(context.Background(), created.Plaintext, FormatLinks, "", ""); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("suspended public = %v, want ErrTokenNotFound", err)
	}
	if _, err := f.svc.Preview(context.Background(), created.Token.ID, FormatLinks); !errors.Is(err, ErrUserInactive) {
		t.Fatalf("suspended preview = %v, want ErrUserInactive", err)
	}
}

func TestLinkEncodingHandlesSpecialCharactersAndIPv6(t *testing.T) {
	profile := &Profile{DisplayName: "a&b", GeneratedAt: time.Unix(0, 0), Proxies: []Proxy{
		{Name: "tag with space/#", Protocol: core.ProtocolTrojan, Host: "2001:db8::1", Port: 443,
			ServerName: "edge.example.com", ALPN: []string{"h2", "http/1.1"}, Secret: "p@ss:word/?&"},
		{Name: "vless", Protocol: core.ProtocolVLESS, Host: "edge.example.com", Port: 8443,
			Secret: "b831381d-6324-4d53-ad4f-8cda48b30811"},
	}}
	content, err := Render(profile, FormatLinks)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %v", lines)
	}
	if !strings.Contains(lines[0], "[2001:db8::1]:443") || !strings.Contains(lines[0], "sni=edge.example.com") {
		t.Fatalf("trojan link = %s", lines[0])
	}
	if !strings.Contains(lines[0], "p%40ss") {
		t.Fatalf("credential was not encoded: %s", lines[0])
	}
	if !strings.Contains(lines[1], "encryption=none") || !strings.Contains(lines[1], "edge.example.com:8443") {
		t.Fatalf("vless link = %s", lines[1])
	}
}

func TestRateLimiterBoundsKeysAndWindow(t *testing.T) {
	now := time.Unix(0, 0)
	limiter := NewRateLimiter(2, time.Minute, 2)
	limiter.now = func() time.Time { return now }
	if !limiter.Allow("a") || !limiter.Allow("a") || limiter.Allow("a") {
		t.Fatal("the limiter did not enforce the maximum")
	}
	if !limiter.Allow("b") || !limiter.Allow("c") {
		t.Fatal("keys were not independent")
	}
	if len(limiter.buckets) > 2 {
		t.Fatalf("buckets = %d, want bounded keys", len(limiter.buckets))
	}
	now = now.Add(2 * time.Minute)
	if !limiter.Allow("a") {
		t.Fatal("the window did not reset")
	}
}
