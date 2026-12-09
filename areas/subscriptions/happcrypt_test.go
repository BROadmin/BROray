package subscriptions

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/BROadmin/broray/internal/happcrypt"
)

func TestHappOwnerDecoderThroughSubscription(t *testing.T) {
	e := newEnv(t)
	requests := make(chan string, 1)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.RequestURI:
		default:
		}
		_, _ = w.Write([]byte(linkA + "\n"))
	}))
	t.Cleanup(fixture.Close)

	const wantRequest = "/sub/%2F?repeat=1&repeat=2&space=+&plus=%2B"
	rawURL := fixture.URL + wantRequest + "#fixture"
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := rsa.EncryptPKCS1v15(rand.Reader, &key.PublicKey, []byte(rawURL))
	if err != nil {
		t.Fatal(err)
	}
	link := "happ://crypt4/" + base64.RawURLEncoding.EncodeToString(ciphertext)
	decoded, err := happcrypt.Decode(link, happcrypt.Keys{Crypt4: key})
	if err != nil || decoded != rawURL {
		t.Fatalf("owned subscription was not decoded byte-for-byte: %v", err)
	}
	id := e.create(t, decoded, "")
	if err := e.refreshSync(t, id); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-requests:
		if got != wantRequest {
			t.Fatal("subscription fetch changed the escaped request target")
		}
	default:
		t.Fatal("subscription refresh did not reach the local fixture")
	}
	rec := e.record(t, id)
	if rec["lastUpdateStatus"] != "success" || !numIs(rec["serversReceived"], 1) {
		t.Fatal("subscription refresh did not update the catalog from the decoded URL")
	}
}
