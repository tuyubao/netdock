package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"netdock/internal/config"
	"netdock/internal/core"
	"netdock/internal/deployment"
)

// TestMapErrorUsesConflictInsteadOfInternalServerError covers the new
// DEGRADED protection and the deployment/config sentinels that previously
// fell through to a generic 500.
func TestMapErrorUsesConflictInsteadOfInternalServerError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"degraded", core.NewErrorf(core.ErrDegraded, "test", "node is degraded"), http.StatusConflict, "DEGRADED"},
		{"deployment in progress", deployment.ErrDeploymentInProgress, http.StatusConflict, "DEPLOYMENT_IN_PROGRESS"},
		{"active hash mismatch", deployment.ErrActiveHashMismatch, http.StatusConflict, "ACTIVE_HASH_MISMATCH"},
		{"unknown active content", deployment.ErrUnknownActiveContent, http.StatusConflict, "DEPLOYMENT_CONFLICT"},
		{"validation failed", config.ErrValidationFailed, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"revision conflict", config.ErrRevisionConflict, http.StatusConflict, "REVISION_CONFLICT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			mapError(context, tc.err)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d (body=%s)", recorder.Code, tc.status, recorder.Body.String())
			}
			var parsed struct {
				Error apiError `json:"error"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &parsed); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if parsed.Error.Code != tc.code {
				t.Fatalf("code = %s, want %s", parsed.Error.Code, tc.code)
			}
			if parsed.Error.RequestID == "" {
				t.Fatal("error envelope lacks a request id")
			}
		})
	}
}
