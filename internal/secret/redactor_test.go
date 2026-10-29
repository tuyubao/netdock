package secret_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"netdock/internal/secret"
)

const placeholder = "[REDACTED]"

func redactedJSON(t *testing.T, value any) string {
	t.Helper()
	out, err := secret.NewRedactor().RedactJSON(value)
	if err != nil {
		t.Fatalf("RedactJSON: %v", err)
	}
	return out
}

func assertNoPlaintext(t *testing.T, out string, plaintexts ...string) {
	t.Helper()
	for _, p := range plaintexts {
		if p == "" {
			continue
		}
		if strings.Contains(out, p) {
			t.Errorf("redacted output still contains plaintext %q: %s", p, out)
		}
	}
}

func TestRedactor_RedactsSensitiveMapFields(t *testing.T) {
	input := map[string]any{
		"action":        "login",
		"username":      "admin",
		"password":      "hunter2",
		"secret":        "trojan-secret",
		"token":         "subscription-token",
		"authorization": "Bearer abc123",
		"api_key":       "key-material",
		"private_key":   "private-material",
		"cookie":        "session=1",
		"passphrase":    "phrase-secret",
		"credential":    "credential-material",
		"uuid":          "11111111-2222-3333-4444-555555555555",
	}
	out := redactedJSON(t, input)

	for _, plaintext := range []string{
		"hunter2", "trojan-secret", "subscription-token", "Bearer abc123",
		"key-material", "private-material", "session=1", "phrase-secret",
		"credential-material", "11111111-2222-3333-4444-555555555555",
	} {
		assertNoPlaintext(t, out, plaintext)
	}
	if !strings.Contains(out, placeholder) {
		t.Errorf("output has no redaction marker: %s", out)
	}
	if !strings.Contains(out, "login") || !strings.Contains(out, "admin") {
		t.Errorf("non-sensitive fields were dropped: %s", out)
	}
}

func TestRedactor_PreservesNonSensitiveMetadata(t *testing.T) {
	input := map[string]any{
		"key_version":     3,
		"runtime_key":     "nd:01HXYZ",
		"idempotency_key": "idem-123",
		"traffic_limit":   1024,
		"listen_port":     443,
		"generation":      7,
		"desired_present": true,
	}
	out := redactedJSON(t, input)
	for _, keep := range []string{"3", "nd:01HXYZ", "idem-123", "1024", "443", "7", "true"} {
		if !strings.Contains(out, keep) {
			t.Errorf("non-sensitive value %q was removed: %s", keep, out)
		}
	}
}

func TestRedactor_RedactsNestedMaps(t *testing.T) {
	input := map[string]any{
		"user": map[string]any{
			"id":       "u1",
			"password": "nested-secret",
			"profile": map[string]any{
				"token": "deep-token",
				"name":  "keep-me",
			},
		},
	}
	out := redactedJSON(t, input)
	assertNoPlaintext(t, out, "nested-secret", "deep-token")
	if !strings.Contains(out, "keep-me") {
		t.Errorf("unrelated nested value was removed: %s", out)
	}
}

func TestRedactor_RedactsSlicesOfMaps(t *testing.T) {
	input := map[string]any{
		"users": []any{
			map[string]any{"password": "p1", "name": "one"},
			map[string]any{"password": "p2", "name": "two"},
		},
	}
	out := redactedJSON(t, input)
	assertNoPlaintext(t, out, "p1", "p2")
	if !strings.Contains(out, "one") || !strings.Contains(out, "two") {
		t.Errorf("unrelated slice values were removed: %s", out)
	}
}

func TestRedactor_RedactsStructFields(t *testing.T) {
	type inbound struct {
		Tag      string `json:"tag"`
		Password string `json:"password"`
		Port     int    `json:"port"`
	}
	type payload struct {
		Name   string    `json:"name"`
		Secret string    `json:"client_secret"`
		Users  []inbound `json:"users"`
	}
	out := redactedJSON(t, payload{
		Name:   "keep",
		Secret: "struct-secret",
		Users:  []inbound{{Tag: "t1", Password: "struct-password", Port: 443}},
	})
	assertNoPlaintext(t, out, "struct-secret", "struct-password")
	if !strings.Contains(out, "keep") || !strings.Contains(out, "t1") {
		t.Errorf("unrelated struct values were removed: %s", out)
	}
}

func TestRedactor_RedactsProtobufLikePayload(t *testing.T) {
	// A protobuf user carries its credential in an "id" field; the redactor
	// must catch the value even though the key name is not sensitive.
	input := map[string]any{
		"user": map[string]any{
			"id":    "9f8e7d6c-5b4a-3928-1706-fedcba987654",
			"email": "nd:01HXYZ",
			"level": 0,
		},
	}
	out := redactedJSON(t, input)
	assertNoPlaintext(t, out, "9f8e7d6c-5b4a-3928-1706-fedcba987654")
}

func TestRedactor_RedactsUUIDValuesAnywhere(t *testing.T) {
	input := map[string]any{
		"identifier": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"list":       []any{"ffffffff-1111-2222-3333-444444444444"},
	}
	out := redactedJSON(t, input)
	assertNoPlaintext(t, out, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "ffffffff-1111-2222-3333-444444444444")
}

func TestRedactor_RedactsJSONEmbeddedInStrings(t *testing.T) {
	raw := `{"password":"embedded-secret","user":"admin"}`
	out := redactedJSON(t, map[string]any{"payload": raw})
	assertNoPlaintext(t, out, "embedded-secret")
	if !strings.Contains(out, "admin") {
		t.Errorf("unrelated field was removed: %s", out)
	}
}

func TestRedactor_RedactsJSONArraysEmbeddedInStrings(t *testing.T) {
	raw := `[{"secret":"array-secret"},{"token":"array-token"}]`
	out := redactedJSON(t, map[string]any{"payload": raw})
	assertNoPlaintext(t, out, "array-secret", "array-token")
}

func TestRedactor_RedactsErrorStrings(t *testing.T) {
	err := errors.New("dial failed: password=hunter2 endpoint=127.0.0.1:10085")
	out := redactedJSON(t, map[string]any{"error": err})
	assertNoPlaintext(t, out, "hunter2")
	if !strings.Contains(out, "127.0.0.1:10085") {
		t.Errorf("unrelated error detail was removed: %s", out)
	}
}

func TestRedactor_RedactsPlainErrorValue(t *testing.T) {
	r := secret.NewRedactor()
	out := r.Redact(errors.New("token=abc123"))
	s, ok := out.(string)
	if !ok {
		t.Fatalf("Redact(error) = %T, want string", out)
	}
	if strings.Contains(s, "abc123") {
		t.Errorf("error message still contains the token: %s", s)
	}
}

func TestRedactor_RedactsAuthorizationHeader(t *testing.T) {
	out := redactedJSON(t, map[string]any{
		"headers": "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.signature",
	})
	assertNoPlaintext(t, out, "eyJhbGciOiJIUzI1NiJ9.payload.signature")
}

func TestRedactor_RedactsURLCredentials(t *testing.T) {
	out := redactedJSON(t, map[string]any{
		"url": "postgres://netdock:sup3rs3cret@127.0.0.1:5432/netdock",
	})
	assertNoPlaintext(t, out, "sup3rs3cret")
}

func TestRedactor_RedactsSensitiveAssignmentInStrings(t *testing.T) {
	cases := []struct {
		in   string
		leak string
	}{
		{"password=hunter2", "hunter2"},
		{"password: hunter2", "hunter2"},
		{`"secret":"abc"`, "abc"},
		{"api_key=abcdef123456", "abcdef123456"},
		{"client_secret=zzz", "zzz"},
		{"subscription_token=ttt", "ttt"},
	}
	for _, tc := range cases {
		out := redactedJSON(t, map[string]any{"detail": tc.in})
		assertNoPlaintext(t, out, tc.leak)
	}
}

func TestRedactor_DoesNotMutateTheInput(t *testing.T) {
	input := map[string]any{"password": "hunter2"}
	secret.NewRedactor().Redact(input)
	if input["password"] != "hunter2" {
		t.Fatal("Redact mutated its input")
	}
}

func TestRedactor_HandlesNilAndEmptyValues(t *testing.T) {
	r := secret.NewRedactor()
	if got := r.Redact(nil); got != nil {
		t.Errorf("Redact(nil) = %v, want nil", got)
	}
	out, err := r.RedactJSON(nil)
	if err != nil {
		t.Fatalf("RedactJSON(nil): %v", err)
	}
	if out != "null" {
		t.Errorf("RedactJSON(nil) = %q, want null", out)
	}
}

func TestRedactor_PlaintextNeverSurvivesSerialization(t *testing.T) {
	input := map[string]any{
		"level1": map[string]any{
			"level2": []any{
				map[string]any{
					"level3": map[string]any{
						"password": "deep-secret-value",
						"token":    "deep-token-value",
						"uuid":     "12345678-1234-1234-1234-123456789012",
					},
				},
			},
		},
	}
	out := redactedJSON(t, input)
	assertNoPlaintext(t, out, "deep-secret-value", "deep-token-value", "12345678-1234-1234-1234-123456789012")

	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("redacted output is not valid JSON: %v", err)
	}
}

func TestRedactor_HandlesMapWithNonStringKeys(t *testing.T) {
	input := map[any]any{1: "one", "password": "hunter2"}
	out := redactedJSON(t, input)
	assertNoPlaintext(t, out, "hunter2")
}

func TestRedactor_HandlesSliceOfStrings(t *testing.T) {
	input := map[string]any{
		"values": []string{"public", "9f8e7d6c-5b4a-3928-1706-fedcba987654"},
	}
	out := redactedJSON(t, input)
	assertNoPlaintext(t, out, "9f8e7d6c-5b4a-3928-1706-fedcba987654")
	if !strings.Contains(out, "public") {
		t.Errorf("public value was removed: %s", out)
	}
}
