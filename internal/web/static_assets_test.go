package web

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/BROadmin/broray/internal/session"
)

func callAsset(s *Server, method, name string, headers map[string]string, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, name, nil)
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	if token != "" {
		r.AddCookie(&http.Cookie{Name: session.CookieName, Value: token})
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func fixtureEmbeddedAssets(data string) *Server {
	s := NewServer(nil, nil)
	s.assets = fstest.MapFS{
		"assets/probe.js": &fstest.MapFile{Data: []byte(data)},
		"home.html":       &fstest.MapFile{Data: []byte("<html>private fixture</html>")},
	}
	return s
}

func TestAssetProtocolBoundaries(t *testing.T) {
	first := fixtureEmbeddedAssets("abc123")
	next := fixtureEmbeddedAssets("abc456")
	const asset = "/assets/probe.js"
	initial := callAsset(first, http.MethodGet, asset, nil, "")
	etag := initial.Header().Get("ETag")
	if initial.Code != 200 || initial.Body.String() != "abc123" || etag == "" {
		t.Fatal("cold response or build validator missing")
	}
	weak := callAsset(first, http.MethodGet, asset, map[string]string{"If-None-Match": "W/" + etag}, "")
	if weak.Code != 304 || weak.Body.Len() != 0 {
		t.Fatalf("weak If-None-Match response %d, %d bytes", weak.Code, weak.Body.Len())
	}
	head := callAsset(first, http.MethodHead, asset, nil, "")
	if head.Code != 200 || head.Header().Get("Content-Length") != strconv.Itoa(len("abc123")) || head.Body.Len() != 0 {
		t.Fatalf("HEAD wrong metadata or body: %d %#v", head.Code, head.Header())
	}
	partial := callAsset(first, http.MethodGet, asset, map[string]string{"If-Range": etag, "Range": "bytes=1-3"}, "")
	if partial.Code != 206 || partial.Body.String() != "bc1" || partial.Header().Get("Content-Range") != "bytes 1-3/6" {
		t.Fatal("matching validator must return the exact partial bytes")
	}
	beyond := callAsset(first, http.MethodGet, asset, map[string]string{"Range": "bytes=50-60"}, "")
	if beyond.Code != 416 || beyond.Header().Get("Content-Range") != "bytes */6" {
		t.Fatalf("unsatisfiable range %d %#v", beyond.Code, beyond.Header())
	}
	stale := callAsset(next, http.MethodGet, asset, map[string]string{"If-None-Match": etag}, "")
	if stale.Code != 200 || stale.Body.String() != "abc456" || stale.Header().Get("ETag") == etag {
		t.Fatal("new build must not reuse the previous validator")
	}
	oldRange := callAsset(next, http.MethodGet, asset, map[string]string{"If-Range": etag, "Range": "bytes=0-2"}, "")
	if oldRange.Code != 200 || oldRange.Body.String() != "abc456" {
		t.Fatal("old build validator authorized mixing byte ranges")
	}
	missing := callAsset(next, http.MethodGet, "/assets/missing.js", map[string]string{"If-None-Match": "*"}, "")
	if missing.Code != 404 || missing.Header().Get("ETag") != "" || strings.Contains(missing.Header().Get("Cache-Control"), "public") {
		t.Fatalf("missing asset received a public validator: %d %#v", missing.Code, missing.Header())
	}
	token, _, err := first.Auth.sessions.Create("fixture")
	if err != nil {
		t.Fatal(err)
	}
	authorized := callAsset(first, http.MethodGet, "/home.html", map[string]string{"Range": "bytes=0-4", "If-None-Match": "*"}, token)
	if authorized.Code != 200 || authorized.Body.String() != "<html>private fixture</html>" ||
		authorized.Header().Get("ETag") != "" || authorized.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("asset validator/range policy escaped to authenticated HTML")
	}
	sessionReply := callAsset(first, http.MethodGet, "/api/session.cgi", map[string]string{"If-None-Match": "*"}, token)
	if sessionReply.Code != 200 || sessionReply.Header().Get("ETag") != "" ||
		!strings.Contains(sessionReply.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("asset cache policy escaped to authenticated API")
	}
}

type concurrentAssetFS struct {
	fs.FS
	opened    chan struct{}
	release   chan struct{}
	hashReads atomic.Int32
}

type concurrentAssetFile struct {
	fs.File
	io.Seeker
	owner   *concurrentAssetFS
	started bool
}

func (s *concurrentAssetFS) Open(name string) (fs.File, error) {
	f, err := s.FS.Open(name)
	if err != nil {
		return nil, err
	}
	seeker, ok := f.(io.Seeker)
	if !ok {
		f.Close()
		return nil, fmt.Errorf("fixture asset %s is not seekable", name)
	}
	s.opened <- struct{}{}
	return &concurrentAssetFile{File: f, Seeker: seeker, owner: s}, nil
}

func (f *concurrentAssetFile) Read(buffer []byte) (int, error) {
	if !f.started {
		f.started = true
		f.owner.hashReads.Add(1)
		<-f.owner.release
	}
	return f.File.Read(buffer)
}

func TestAssetColdConcurrentRevalidationHashesOnce(t *testing.T) {
	const clients = 16
	s := fixtureEmbeddedAssets("abc123")
	store := &concurrentAssetFS{FS: s.assets, opened: make(chan struct{}, clients), release: make(chan struct{})}
	s.assets = store
	tag := fmt.Sprintf("%q", fmt.Sprintf("%x", sha256.Sum256([]byte("abc123"))))
	responses := make(chan *httptest.ResponseRecorder, clients)
	for range clients {
		go func() {
			responses <- callAsset(s, http.MethodGet, "/assets/probe.js", map[string]string{"If-None-Match": tag}, "")
		}()
	}
	for range clients {
		select {
		case <-store.opened:
		case <-time.After(5 * time.Second):
			close(store.release)
			t.Fatal("a client did not reach cold asset open")
		}
	}
	time.Sleep(100 * time.Millisecond)
	close(store.release)
	for range clients {
		select {
		case response := <-responses:
			if response.Code != 304 || response.Body.Len() != 0 {
				t.Fatalf("identical cold revalidation sent %d with %d bytes", response.Code, response.Body.Len())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a client did not receive its conditional response")
		}
	}
	t.Logf("STATIC_COLD_BYTE_READERS clients=%d readers=%d", clients, store.hashReads.Load())
	if readers := store.hashReads.Load(); readers != 1 {
		t.Fatalf("want one digest calculation, got %d", readers)
	}
}
