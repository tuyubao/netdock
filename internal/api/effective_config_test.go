package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	"netdock/internal/config"
	"netdock/internal/configapply"
)

type apiEffectiveConfig struct {
	doc *config.EffectiveDocument
	err error
}

func (f *apiEffectiveConfig) Get(context.Context, string) (*config.EffectiveDocument, error) {
	return f.doc, f.err
}

type apiConfigApply struct {
	mu       sync.Mutex
	ops      map[string]*configapply.Operation
	applyErr error
	request  configapply.Request
}

func newAPIConfigApply() *apiConfigApply {
	return &apiConfigApply{ops: map[string]*configapply.Operation{}}
}
func (f *apiConfigApply) Apply(_ context.Context, req configapply.Request) (*configapply.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.request = req
	if f.applyErr != nil {
		return nil, f.applyErr
	}
	op := &configapply.Operation{ID: "apply-1", NodeID: req.NodeID, State: configapply.StateValidating, CandidateSHA256: "candidate"}
	f.ops[op.ID] = op
	return op, nil
}
func (f *apiConfigApply) Get(_ context.Context, id string) (*configapply.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	op := f.ops[id]
	if op == nil {
		return nil, errors.New("missing")
	}
	copy := *op
	return &copy, nil
}
func (f *apiConfigApply) Run(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if op := f.ops[id]; op != nil {
		op.State = configapply.StateSucceeded
	}
	return nil
}

func TestEffectiveConfigReadAndApplyContract(t *testing.T) {
	e := newAPIEnv(t)
	login := e.login(t)
	read := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/config/effective", nil, login.cookie, "")
	if read.Code != http.StatusOK {
		t.Fatalf("read=%d %s", read.Code, read.Body.String())
	}
	if read.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache=%q", read.Header().Get("Cache-Control"))
	}
	var body struct {
		DesiredSHA string                  `json:"desired_sha256"`
		Protected  []config.ProtectedRange `json:"protected"`
		Content    json.RawMessage         `json:"content"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.DesiredSHA != "desired-sha" || len(body.Protected) != 2 || len(body.Content) == 0 {
		t.Fatalf("body=%+v", body)
	}

	applyBody := []byte(`{"editable":{"dns":{"servers":["1.1.1.1"]}},"expected_desired_sha256":"desired-sha","expected_applied_sha256":"applied-sha"}`)
	created := e.do(t, http.MethodPost, "/api/v2/nodes/node-1/config/apply", applyBody, login.cookie, login.csrf)
	if created.Code != http.StatusAccepted {
		t.Fatalf("apply=%d %s", created.Code, created.Body.String())
	}
	if e.configApply.request.ExpectedDesiredSHA256 != "desired-sha" || e.configApply.request.NodeID != "node-1" {
		t.Fatalf("request=%+v", e.configApply.request)
	}
	poll := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/config/applies/apply-1", nil, login.cookie, "")
	if poll.Code != http.StatusOK || !json.Valid(poll.Body.Bytes()) {
		t.Fatalf("poll=%d %s", poll.Code, poll.Body.String())
	}
}

func TestEffectiveConfigRejectsUserAndStaleOrProtectedApply(t *testing.T) {
	e := newAPIEnv(t)
	if _, err := e.adminRepo.CreateWithRole(context.Background(), "plain-user", "correct horse battery staple", "USER"); err != nil {
		t.Fatal(err)
	}
	user := e.loginAs(t, "plain-user", "correct horse battery staple")
	if response := e.do(t, http.MethodGet, "/api/v2/nodes/node-1/config/effective", nil, user.cookie, ""); response.Code != http.StatusForbidden {
		t.Fatalf("user read=%d", response.Code)
	}
	owner := e.login(t)
	e.configApply.applyErr = config.ErrEffectiveConflict
	response := e.do(t, http.MethodPost, "/api/v2/nodes/node-1/config/apply", []byte(`{"editable":{"api":{}}}`), owner.cookie, owner.csrf)
	if response.Code != http.StatusConflict || jsonContains(response.Body.Bytes(), "proxy-secret") {
		t.Fatalf("conflict=%d %s", response.Code, response.Body.String())
	}
}

func jsonContains(body []byte, value string) bool {
	return string(body) != "" && contains(string(body), value)
}
func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
