package subscriptions

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	"golang.org/x/crypto/chacha20poly1305"
)

func TestHappRuntimeImportAndRefresh(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"crypt4", "crypt5"} {
		t.Run(version, func(t *testing.T) {
			e := newEnv(t)
			const target = "/sub/%2F?repeat=1&repeat=2&space=+"
			var mode atomic.Int32
			var requests atomic.Int32
			fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.RequestURI != target {
					t.Error("provider received an unexpected request target")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch mode.Load() {
				case 1:
					w.Header().Set("x-hwid-max-devices-reached", "true")
				case 2:
					http.Redirect(w, r, "/denied#title?%69nstallid=fixture", http.StatusFound)
					return
				case 3:
					w.Header().Set("x-hwid-max-devices-reached", "true")
					http.Redirect(w, r, "/denied", http.StatusFound)
					return
				}
				_, _ = w.Write([]byte(linkA + "\n"))
			}))
			t.Cleanup(fixture.Close)
			oldTLS := tlsConfig
			tlsConfig = fixture.Client().Transport.(*http.Transport).TLSClientConfig
			t.Cleanup(func() { tlsConfig = oldTLS })

			plain := fixture.URL + target
			wrapped := issueHappRuntimeLink(t, version, plain, key)
			keyPath := approveHappRuntimeLink(t, e, wrapped, key)
			r := call(t, "POST", "/api/subscriptions/create.cgi", fmt.Sprintf(`{"name":"Fixture","url":%q,"updateImmediately":true}`, wrapped), nil)
			if r.Status != 202 || r.data()["accepted"] != true {
				t.Fatalf("approved encrypted import rejected: status=%d code=%s", r.Status, r.errCode())
			}
			id := r.data()["id"].(string)
			waitFor(t, "Happ runtime initial success", func() bool { return e.record(t, id)["lastUpdateStatus"] == "success" })
			waitFor(t, "Happ runtime fence", func() bool { return !e.d.Lock.Busy() })
			if r := e.record(t, id); r["url"] != wrapped || !numIs(r["serversReceived"], 1) {
				t.Fatal("encrypted record or catalog differs from the fixture")
			}
			details := call(t, "GET", "/api/subscriptions/details.cgi?id="+id, "", nil)
			if details.Status != 200 || strings.Contains(details.Raw, fixture.URL) {
				t.Fatal("subscription details leaked the decrypted address")
			}
			exported, err := json.Marshal(e.s.backupExport())
			if err != nil || strings.Contains(string(exported), fixture.URL) || strings.Contains(string(exported), "PRIVATE KEY") {
				t.Fatal("backup contains plaintext source credentials or key material")
			}
			ids := fmt.Sprint(liveIDs(t, e))
			assertFailedRefresh := func(code string, expectedRequests int32) {
				t.Helper()
				if err := e.refreshSync(t, id); err == nil {
					t.Fatal("invalid source unexpectedly refreshed")
				}
				rec := e.record(t, id)
				res := rec["lastUpdateResult"].(map[string]any)
				if res["errorCode"] != code || rec["url"] != wrapped || fmt.Sprint(liveIDs(t, e)) != ids || requests.Load() != expectedRequests {
					t.Fatalf("failed refresh differed from contract: code=%v requests=%d", res["errorCode"], requests.Load())
				}
			}
			mode.Store(1)
			assertFailedRefresh("SUBSCRIPTION_DEVICE_LIMIT_REACHED", 2)
			mode.Store(2)
			assertFailedRefresh("HAPP_INSTALL_LIMIT_UNSUPPORTED", 3)
			mode.Store(3)
			assertFailedRefresh("SUBSCRIPTION_DEVICE_LIMIT_REACHED", 4)
			if err := os.Chmod(keyPath, 0o644); err != nil {
				t.Fatal(err)
			}
			assertFailedRefresh("HAPP_KEY_FILE_INVALID", 4)
			if err := os.Chmod(keyPath, 0o600); err != nil {
				t.Fatal(err)
			}
			movedKey := keyPath + ".moved"
			if err := os.Rename(keyPath, movedKey); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(movedKey, keyPath); err != nil {
				t.Fatal(err)
			}
			assertFailedRefresh("HAPP_KEY_FILE_INVALID", 4)
			if err := os.Remove(keyPath); err != nil {
				t.Fatal(err)
			}
			st, err := compat.NewBackupStage(e.d, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.s.backupStage(e.d.Ctx, exported, st); err != nil {
				t.Fatalf("encrypted backup could not be staged without the key: %v", err)
			}
			if restored, _, err := newSvc(st.St).readRecord(id); err != nil || restored["url"] != wrapped {
				t.Fatal("backup staging dropped the encrypted subscription source")
			}
			r = call(t, "POST", "/api/subscriptions/update.cgi?id="+id, `{"name":"Renamed fixture"}`, nil)
			if r.Status != 200 {
				t.Fatalf("a missing key blocked a metadata-only edit: %d %s", r.Status, r.errCode())
			}
			assertFailedRefresh("HAPP_ENCRYPTED_UNSUPPORTED", 4)
			mode.Store(0)
			nextLink := issueHappRuntimeLink(t, version, plain, key)
			approveHappRuntimeLink(t, e, nextLink, key)
			r = call(t, "POST", "/api/subscriptions/update.cgi?id="+id, fmt.Sprintf(`{"url":%q}`, nextLink), nil)
			if r.Status != 200 {
				t.Fatalf("approved source edit rejected: %d %s", r.Status, r.errCode())
			}
			if err := e.refreshSync(t, id); err != nil {
				t.Fatalf("approved source refresh rejected: %v", err)
			}
			rec := e.record(t, id)
			if rec["lastUpdateStatus"] != "success" || rec["url"] != nextLink || fmt.Sprint(liveIDs(t, e)) != ids || requests.Load() != 5 {
				t.Fatal("refresh did not preserve the provider URL bytes and catalog identity")
			}
		})
	}
}

func approveHappRuntimeLink(t *testing.T, e *env, link string, key *rsa.PrivateKey) string {
	t.Helper()
	dir := filepath.Join(e.d.Root.Config(), "happ-keys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%x.pem", sha256.Sum256([]byte(link))))
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func issueHappRuntimeLink(t *testing.T, version, target string, key *rsa.PrivateKey) string {
	t.Helper()
	rsaWrap := func(plain []byte) string {
		block, err := rsa.EncryptPKCS1v15(rand.Reader, &key.PublicKey, plain)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(block)
	}
	if version == "crypt4" {
		return "happ://crypt4/" + rsaWrap([]byte(target))
	}
	const nonce, salt = "fixture12345", "testSalt"
	seed := make([]byte, chacha20poly1305.KeySize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	box, err := chacha20poly1305.New(seed)
	if err != nil {
		t.Fatal(err)
	}
	encodePairs := func(data []byte) []byte {
		b := []byte(base64.StdEncoding.EncodeToString(data))
		for i := 0; i < len(b); i += 2 {
			b[i], b[i+1] = b[i+1], b[i]
		}
		return b
	}
	ct := base64.StdEncoding.EncodeToString(box.Seal(nil, []byte(nonce), encodePairs([]byte(target)), nil))
	for i := range seed {
		seed[i] ^= salt[i%len(salt)]
	}
	frame := []byte("TEST" + nonce + "ZZ" + salt + strconv.Itoa(len(ct)) + ":" + ct + rsaWrap(encodePairs(seed)) + "case")
	for i := 0; i+3 < len(frame); i += 4 {
		frame[i], frame[i+1], frame[i+2], frame[i+3] = frame[i+2], frame[i+3], frame[i], frame[i+1]
	}
	return "happ://crypt5/" + string(frame)
}
