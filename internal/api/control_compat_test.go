package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestControlModeRejectsV1NodeMutations(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(rejectControlV1NodeMutations())
	engine.Any("/*path", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/api/v1/inbounds", http.StatusGone},
		{http.MethodPatch, "/api/v1/inbounds/id", http.StatusGone},
		{http.MethodPost, "/api/v1/users/id/suspend", http.StatusGone},
		{http.MethodPost, "/api/v1/config/deploy", http.StatusGone},
		{http.MethodGet, "/api/v1/inbounds", http.StatusNoContent},
		{http.MethodPatch, "/api/v1/users/id/policy", http.StatusNoContent},
		{http.MethodPatch, "/api/v1/users/id/account", http.StatusNoContent},
		{http.MethodPost, "/api/v1/users/id/reset-password", http.StatusNoContent},
		{http.MethodDelete, "/api/v1/users/id", http.StatusNoContent},
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(tc.method, tc.path, nil)
		engine.ServeHTTP(recorder, request)
		if recorder.Code != tc.want {
			t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, recorder.Code, tc.want)
		}
	}
}
