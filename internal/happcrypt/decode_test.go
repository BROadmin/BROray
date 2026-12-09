package happcrypt

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/chacha20poly1305"
)

func TestDecodeOwnerFixtures(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "BRTYcase"
	const target = "https://example.invalid/sub/%2F?repeat=1&repeat=2&space=+&plus=%2B#tag"
	longTarget := target + strings.Repeat("x", 510)
	keys := Keys{Crypt4: key, Crypt5: map[string]*rsa.PrivateKey{marker: key}}
	cases := []struct {
		name, link, target string
	}{
		{"crypt4 standard", issueCrypt4(t, &key.PublicKey, target, base64.StdEncoding), target},
		{"crypt4 multiblock unpadded URL Base64", issueCrypt4(t, &key.PublicKey, longTarget, base64.RawURLEncoding), longTarget},
		{"crypt5 legacy", issueCrypt5(t, &key.PublicKey, marker, "", target, false), target},
		{"crypt5 salted", issueCrypt5(t, &key.PublicKey, marker, "Vq23456789", longTarget, false), longTarget},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Decode(c.link, keys)
			if err != nil || got != c.target {
				t.Fatalf("URL bytes differ or could not be decoded: %v", err)
			}
		})
	}

	for _, c := range []struct {
		name, link string
		want       error
	}{
		{"unknown key", issueCrypt5(t, &key.PublicKey, "nonehere", "", target, false), ErrKeyUnavailable},
		{"changed ciphertext", issueCrypt5(t, &key.PublicKey, marker, "Vq23456789", target, true), ErrInvalidCiphertext},
		{"encrypted credentials in authority", issueCrypt5(t, &key.PublicKey, marker, "", "https://user@example.invalid/sub", false), ErrInvalidURL},
		{"encrypted non-HTTP URL", issueCrypt4(t, &key.PublicKey, "file:///tmp/fixture", base64.StdEncoding), ErrInvalidURL},
		{"invalid encoding", "happ://crypt4/Cg%0A", ErrMalformed},
		{"truncated RSA", "happ://crypt4/" + strings.Repeat("A", 680), ErrMalformed},
		{"oversized", "happ://crypt5/" + strings.Repeat("A", 8192), ErrMalformed},
		{"empty payload", "happ://crypt5/", ErrMalformed},
		{"other scheme", "happ://crypt3/AAAA", ErrUnsupported},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := Decode(c.link, keys)
			if got != "" || !errors.Is(err, c.want) {
				t.Fatalf("decode returned an unexpected result: %v", err)
			}
		})
	}
	if got, err := Decode(cases[0].link, Keys{}); got != "" || !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("crypt4 without key: %v", err)
	}
}

func TestPublicCrypt5Frames(t *testing.T) {
	path := os.Getenv("BRORAY_HAPP_CRYPT5_FIXTURES")
	if path == "" {
		t.Skip("public synthetic fixture file is not configured")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data struct{ Links []string }
	if err := json.Unmarshal(raw, &data); err != nil || len(data.Links) != 3 {
		t.Fatalf("invalid public synthetic fixture: %v", err)
	}
	for i, link := range data.Links {
		payload := strings.TrimPrefix(link, "happ://crypt5/")
		frame, err := parseCrypt5Frame(payload)
		if err != nil || frame.marker != "vdfzfoff" || frame.salt == "" ||
			len(frame.ciphertext) != 48 || len(frame.wrappedKey) != 512 {
			t.Fatalf("public frame %d was not recognized: %v", i+1, err)
		}
		if got, err := Decode(link, Keys{}); got != "" || !errors.Is(err, ErrKeyUnavailable) {
			t.Fatalf("public frame %d unexpectedly usable without a matching key: %v", i+1, err)
		}
	}
}

func TestCrypt5FrameBounds(t *testing.T) {
	const prefix = "BRTYABCD12345678"
	for _, body := range []string{
		"9999999999999999999999999:A", // Decimal overflow.
		"12:AAA",                      // Segment extends beyond the body.
		"12",                          // Missing separator.
		"Vq12345678",                  // No fields after salted metadata.
		"1:AB",                        // Complete length fields, invalid ciphertext blocks.
	} {
		if _, err := parseCrypt5Frame(encodeCrypt5Frame(prefix + body + "case")); !errors.Is(err, ErrMalformed) {
			t.Fatalf("malformed frame did not return ErrMalformed: %v", err)
		}
	}
}

// The issuers in this test build owned vectors independently of the parser.
func issueCrypt4(t *testing.T, pub *rsa.PublicKey, target string, alphabet *base64.Encoding) string {
	t.Helper()
	var ciphertext []byte
	for remaining := []byte(target); len(remaining) > 0; {
		n := min(len(remaining), pub.Size()-11)
		block, err := rsa.EncryptPKCS1v15(rand.Reader, pub, remaining[:n])
		if err != nil {
			t.Fatal(err)
		}
		ciphertext = append(ciphertext, block...)
		remaining = remaining[n:]
	}
	return "happ://crypt4/" + alphabet.EncodeToString(ciphertext)
}

func issueCrypt5(t *testing.T, pub *rsa.PublicKey, marker, metadata, target string, tamper bool) string {
	t.Helper()
	const nonce = "ABCD12345678"
	seed := make([]byte, chacha20poly1305.KeySize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	box, err := chacha20poly1305.New(seed)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := box.Seal(nil, []byte(nonce), pairEncoded([]byte(target)), nil)
	if tamper {
		ciphertext[len(ciphertext)-1] ^= 0x80
	}
	ciphertextText := base64.StdEncoding.EncodeToString(ciphertext)

	if metadata != "" {
		salt := metadata[2:]
		for i := range seed {
			seed[i] ^= salt[i%len(salt)]
		}
	}
	keyBlock, err := rsa.EncryptPKCS1v15(rand.Reader, pub, pairEncoded(seed))
	if err != nil {
		t.Fatal(err)
	}
	frame := marker[:4] + nonce + metadata + strconv.Itoa(len(ciphertextText)) + ":" +
		ciphertextText + base64.StdEncoding.EncodeToString(keyBlock) + marker[4:]
	return "happ://crypt5/" + encodeCrypt5Frame(frame)
}

func encodeCrypt5Frame(frame string) string {
	var link strings.Builder
	for len(frame) >= 4 {
		link.WriteString(frame[2:4])
		link.WriteString(frame[:2])
		frame = frame[4:]
	}
	link.WriteString(frame)
	return link.String()
}

func pairEncoded(input []byte) []byte {
	encoded := base64.StdEncoding.EncodeToString(input)
	out := make([]byte, len(encoded))
	for i := range out {
		out[i] = encoded[i^1]
	}
	return out
}
