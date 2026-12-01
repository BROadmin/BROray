package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR18RecoveryAPIRequiresSessionBeforeHandler(t *testing.T) {
	server := NewServer(nil, nil)
	calls := 0
	server.Recovery = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.Write([]byte("private diagnostic")) })
	for _, target := range []string{"/api/recovery/status.cgi", "/api/recovery/report.cgi", "/api/servers/reserve-mode.cgi"} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest("GET", target, nil))
		if response.Code != 401 || !strings.Contains(response.Body.String(), "AUTH_REQUIRED") || calls != 0 {
			t.Fatal("unauthenticated recovery response", target, response.Code, response.Body.String(), calls)
		}
	}
}
