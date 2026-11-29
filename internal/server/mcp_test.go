package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

const (
	mcpInitializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`
	mcpAccept         = "application/json, text/event-stream"
	mcpChallengeWant  = `Bearer resource_metadata="https://gymbro.example/.well-known/oauth-protected-resource"`
)

func mcpRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	v, err := newValidator()
	if err != nil {
		t.Fatal(err)
	}
	f := &mobileStoreFake{}
	return newRouter("bot-secret", f, &handlers{store: f, validate: v}, func(c *gin.Context) { c.Status(http.StatusOK) })
}

func postMCP(r http.Handler, auth, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpInitializeBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", mcpAccept)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "gymbro.example")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestMCPEndpointAuth(t *testing.T) {
	r := mcpRouter(t)
	for _, tc := range []struct {
		name, auth, cookie string
		status             int
	}{
		{"no token", "", "", http.StatusUnauthorized},
		{"cookie session only", "", "cookie", http.StatusUnauthorized},
		{"unknown bearer", "Bearer unknown", "", http.StatusUnauthorized},
		{"bot secret", "Bearer bot-secret", "", http.StatusUnauthorized},
		{"bearer session", "Bearer native", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := postMCP(r, tc.auth, tc.cookie)
			if w.Code != tc.status {
				t.Fatalf("status = %d %s, want %d", w.Code, w.Body, tc.status)
			}
			if tc.status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") != mcpChallengeWant {
				t.Fatalf("WWW-Authenticate = %q, want %q", w.Header().Get("WWW-Authenticate"), mcpChallengeWant)
			}
			if tc.status == http.StatusOK && !strings.Contains(w.Body.String(), `"serverInfo"`) {
				t.Fatalf("initialize body = %s", w.Body)
			}
		})
	}
}
