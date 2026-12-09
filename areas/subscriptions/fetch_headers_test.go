package subscriptions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSubscriptionFetchResolvesHeadersBeforeReadingBody(t *testing.T) {
	e := newEnv(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/complete", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, linkA)
	})
	tests := []struct {
		path   string
		status int
		header string
		value  string
		code   string
	}{
		{"/redirect", http.StatusFound, "Location", "/complete", ""},
		{"/denied", http.StatusForbidden, "x-hwid-limit", "true", "SUBSCRIPTION_DEVICE_LIMIT_REACHED"},
		{"/denied-with-ok", http.StatusOK, "x-hwid-limit", "true", "SUBSCRIPTION_DEVICE_LIMIT_REACHED"},
		{"/partial", http.StatusPartialContent, "Content-Range", "bytes 0-4095/8192", "HTTP_ERROR"},
		{"/unsupported", http.StatusOK, "Content-Encoding", "br", "UNSUPPORTED_CONTENT"},
	}
	for _, tc := range tests {
		mux.HandleFunc(tc.path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "4096")
			w.Header().Set(tc.header, tc.value)
			w.WriteHeader(tc.status)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
	}
	server := httptest.NewServer(mux)
	defer server.Close()
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			started := time.Now()
			body, err := e.s.fetch(ctx, fetchInput{URL: server.URL + tc.path}, newMetadata())
			t.Logf("response classification took %v", time.Since(started))
			if tc.code == "" {
				if err != nil || string(body) != linkA {
					t.Fatalf("redirect did not reach the complete response, received %d bytes: %v", len(body), err)
				}
				return
			}
			var classified *subErr
			if len(body) != 0 || !errors.As(err, &classified) || classified.Code != tc.code {
				t.Fatalf("received %d bytes and %v, want %s", len(body), err, tc.code)
			}
		})
	}
}
