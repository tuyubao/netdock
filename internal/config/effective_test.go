package config

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"netdock/internal/core"
	"netdock/internal/core/xray"
	"netdock/internal/secret"
)

type fixedDesiredProvider struct{ state DesiredState }

func (p fixedDesiredProvider) Desired(context.Context, string) (DesiredState, error) {
	return p.state, nil
}

func newEffectiveService(t *testing.T) *EffectiveService {
	t.Helper()
	db := testDB(t)
	insertNode(t, db, "node-1")
	cipher, err := secret.NewCipher(bytes.Repeat([]byte{7}, secret.MasterKeySize), 1)
	if err != nil {
		t.Fatal(err)
	}
	keyring, err := secret.NewKeyring(1, cipher)
	if err != nil {
		t.Fatal(err)
	}
	provider := fixedDesiredProvider{state: DesiredState{Generation: 4, Config: core.DesiredConfig{
		Revision: "generation-4",
		Inbounds: []core.DesiredInbound{{
			Tag: "trojan-main", Protocol: core.ProtocolTrojan,
			ListenAddress: "0.0.0.0", Port: 8443, Enabled: true,
			TLS:   core.TLSConfig{Enabled: true, ServerName: "example.com", CertificatePath: "/tls/example.crt", KeyPath: "/tls/example.key"},
			Users: []core.DesiredUser{{RuntimeKey: "nd:user-1", Enabled: true, Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "proxy-secret"}, Level: 0}},
		}},
	}}}
	service, err := NewEffectiveService(EffectiveServiceConfig{DB: db, Keyring: keyring, Renderer: xray.NewRenderer(), Desired: provider})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestEffectivePrepareComposesManagedSectionsAndRoundTripsEditableSections(t *testing.T) {
	service := newEffectiveService(t)
	editable := []byte(`{"dns":{"servers":["1.1.1.1"]},"outbounds":[{"protocol":"blackhole","tag":"blocked"}],"routing":{"domainStrategy":"AsIs","rules":[]},"log":{"loglevel":"warning"}}`)
	prepared, err := service.Prepare(context.Background(), ApplyInput{NodeID: "node-1", Editable: editable})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if prepared.Generation != 5 || prepared.SHA256 == "" {
		t.Fatalf("prepared = %+v", prepared)
	}
	var doc map[string]any
	if err := json.Unmarshal(prepared.Effective, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["api"]; !ok {
		t.Fatal("managed api missing")
	}
	inbounds, ok := doc["inbounds"].([]any)
	if !ok || len(inbounds) != 2 {
		t.Fatalf("inbounds = %#v", doc["inbounds"])
	}
	managed := inbounds[1].(map[string]any)
	clients := managed["settings"].(map[string]any)["clients"].([]any)
	if clients[0].(map[string]any)["email"] != "nd:user-1" {
		t.Fatalf("clients = %#v", clients)
	}
	if doc["dns"].(map[string]any)["servers"].([]any)[0] != "1.1.1.1" {
		t.Fatalf("dns = %#v", doc["dns"])
	}
	if bytes.Contains(prepared.Effective, []byte("node-1")) {
		t.Fatal("node metadata leaked into Xray JSON")
	}

	loaded, err := service.Get(context.Background(), "node-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(loaded.EditableContent, editable) || loaded.DesiredSHA256 != prepared.SHA256 {
		t.Fatalf("loaded = %+v", loaded)
	}
	if len(loaded.Protected) < 2 {
		t.Fatalf("protected ranges = %#v", loaded.Protected)
	}
}

func TestEffectivePreviewProducesTransportStableJSON(t *testing.T) {
	service := newEffectiveService(t)
	prepared, err := service.Preview(context.Background(), ApplyInput{NodeID: "node-1", Editable: []byte(`{}`)})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	envelope, err := json.Marshal(struct {
		Config json.RawMessage `json:"config"`
	}{Config: prepared.Effective})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	var received struct {
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(envelope, &received); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if !bytes.Equal(received.Config, prepared.Effective) {
		t.Fatalf("effective JSON changed in transport\nbefore: %s\nafter:  %s", prepared.Effective, received.Config)
	}
}

func TestEffectivePrepareRejectsManagedSectionTampering(t *testing.T) {
	service := newEffectiveService(t)
	for _, body := range []string{
		`{"api":{"tag":"evil"}}`,
		`{"inbounds":[]}`,
		`{"stats":{}}`,
	} {
		if _, err := service.Prepare(context.Background(), ApplyInput{NodeID: "node-1", Editable: []byte(body)}); err == nil {
			t.Fatalf("Prepare(%s) succeeded", body)
		}
	}
}

func TestEffectivePrepareEncryptsEditableContentAtRest(t *testing.T) {
	service := newEffectiveService(t)
	editable := []byte(`{"dns":{"servers":["secret.internal"]}}`)
	if _, err := service.Prepare(context.Background(), ApplyInput{NodeID: "node-1", Editable: editable}); err != nil {
		t.Fatal(err)
	}
	var ciphertext, nonce []byte
	var keyVersion int
	var plaintext []byte
	if err := service.db.QueryRow(`SELECT editable_content, editable_ciphertext, editable_nonce, key_version FROM effective_configs WHERE node_id='node-1'`).Scan(&plaintext, &ciphertext, &nonce, &keyVersion); err != nil {
		t.Fatal(err)
	}
	if len(plaintext) != 0 || bytes.Contains(ciphertext, []byte("secret.internal")) {
		t.Fatal("editable content stored in plaintext")
	}
	if len(ciphertext) == 0 || len(nonce) != secret.NonceSize || keyVersion != 1 {
		t.Fatalf("encrypted fields = %d/%d/%d", len(ciphertext), len(nonce), keyVersion)
	}
}
