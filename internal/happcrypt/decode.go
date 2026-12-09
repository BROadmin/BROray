// Package happcrypt opens compatible subscription envelopes with owner-supplied keys.
// It is for local use. In particular, legacy RSA padding is unsuitable for a network oracle.
package happcrypt

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	rsaBlockBytes = 512
	maxLinkBytes  = 8192
)

var (
	ErrUnsupported       = errors.New("unsupported Happ link format")
	ErrMalformed         = errors.New("malformed Happ link")
	ErrKeyUnavailable    = errors.New("Happ link key unavailable")
	ErrInvalidCiphertext = errors.New("Happ link could not be opened")
	ErrInvalidURL        = errors.New("Happ link does not contain a valid subscription URL")
)

// Keys selects an explicitly configured RSA-4096 key for each supported envelope.
// Crypt5 keys are indexed by the eight-byte marker. Keys must be validated before use.
type Keys struct {
	Crypt4 *rsa.PrivateKey
	Crypt5 map[string]*rsa.PrivateKey
}

// Decode returns the exact URL bytes, without normalizing escapes or query parameters.
// The caller must enforce subscription access and network policy before using the URL.
func Decode(link string, keys Keys) (string, error) {
	return decode(link, keys.Crypt4, func(marker string) *rsa.PrivateKey { return keys.Crypt5[marker] })
}

// DecodeApproved opens a link whose exact ciphertext has already been approved
// by its owner. The supplied key is selected by that approval, independent of
// any marker carried by the untrusted envelope.
func DecodeApproved(link string, key *rsa.PrivateKey) (string, error) {
	return decode(link, key, func(string) *rsa.PrivateKey { return key })
}

func decode(link string, crypt4 *rsa.PrivateKey, crypt5 func(string) *rsa.PrivateKey) (string, error) {
	if len(link) > maxLinkBytes {
		return "", ErrMalformed
	}
	scheme, found := strings.CutPrefix(link, "happ://")
	if !found {
		return "", ErrUnsupported
	}
	version, payload, _ := strings.Cut(scheme, "/")
	if version != "crypt4" && version != "crypt5" {
		return "", ErrUnsupported
	}
	if payload == "" || strings.IndexFunc(payload, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return "", ErrMalformed
	}

	var plaintext []byte
	var err error
	if version == "crypt4" {
		plaintext, err = openCrypt4(payload, crypt4)
	} else {
		plaintext, err = openCrypt5(payload, crypt5)
	}
	if err != nil {
		return "", err
	}
	defer clear(plaintext)
	if !utf8.Valid(plaintext) || bytes.ContainsAny(plaintext, " \t\r\n") {
		return "", ErrInvalidURL
	}
	raw := string(plaintext)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return "", ErrInvalidURL
	}
	return raw, nil
}

func isRSA4096(key *rsa.PrivateKey) bool {
	return key != nil && key.N != nil && key.N.BitLen() == rsaBlockBytes*8
}

func openCrypt4(payload string, key *rsa.PrivateKey) ([]byte, error) {
	blocks, err := decodeBase64([]byte(payload))
	if err != nil || len(blocks) == 0 || len(blocks)%rsaBlockBytes != 0 {
		return nil, ErrMalformed
	}
	if !isRSA4096(key) {
		return nil, ErrKeyUnavailable
	}
	plain := make([]byte, 0, len(blocks))
	for len(blocks) > 0 {
		block, err := rsa.DecryptPKCS1v15(nil, key, blocks[:rsaBlockBytes])
		if err != nil {
			clear(plain)
			return nil, ErrInvalidCiphertext
		}
		plain = append(plain, block...)
		clear(block)
		blocks = blocks[rsaBlockBytes:]
	}
	return plain, nil
}

type crypt5Frame struct {
	marker, nonce, salt    string
	ciphertext, wrappedKey []byte
}

func parseCrypt5Frame(payload string) (crypt5Frame, error) {
	const markerHalf = 4
	const metadataSize = 10
	var frame crypt5Frame
	if len(payload) < 2*markerHalf+chacha20poly1305.NonceSize+2 || len(payload) > maxLinkBytes {
		return frame, ErrMalformed
	}
	raw := []byte(payload)
	for i := 0; i+3 < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+2], raw[i+3], raw[i], raw[i+1]
	}

	frame.marker = string(raw[:markerHalf]) + string(raw[len(raw)-markerHalf:])
	body := string(raw[markerHalf : len(raw)-markerHalf])
	frame.nonce, body = body[:chacha20poly1305.NonceSize], body[chacha20poly1305.NonceSize:]
	if !decimalDigit(body[0]) {
		if len(body) <= metadataSize ||
			!asciiLetter(body[0]) || !asciiLetter(body[1]) {
			return frame, ErrMalformed
		}
		frame.salt, body = body[2:metadataSize], body[metadataSize:]
	}
	n := 0
	for n < len(body) && decimalDigit(body[n]) {
		n++
	}
	if n == 0 || n >= len(body) {
		return frame, ErrMalformed
	}
	segmentSize, err := strconv.Atoi(body[:n])
	fields := body[n+1:] // Published frames use a single separator byte.
	if err != nil || segmentSize <= 0 || segmentSize >= len(fields) {
		return frame, ErrMalformed
	}
	ciphertext, cipherErr := decodeBase64([]byte(fields[:segmentSize]))
	wrapped, wrappedErr := decodeBase64([]byte(fields[segmentSize:]))
	if cipherErr != nil || len(ciphertext) < chacha20poly1305.Overhead ||
		wrappedErr != nil || len(wrapped) != rsaBlockBytes {
		return frame, ErrMalformed
	}
	frame.ciphertext, frame.wrappedKey = ciphertext, wrapped
	return frame, nil
}

func openCrypt5(payload string, lookup func(string) *rsa.PrivateKey) ([]byte, error) {
	frame, err := parseCrypt5Frame(payload)
	if err != nil {
		return nil, err
	}
	key := lookup(frame.marker)
	if !isRSA4096(key) {
		return nil, ErrKeyUnavailable
	}

	// On invalid RSA padding the standard library retains this random key package.
	// Both valid and invalid padding proceed to authentication with a full-width key.
	fallback := make([]byte, chacha20poly1305.KeySize)
	defer clear(fallback)
	if _, err := rand.Read(fallback); err != nil {
		return nil, ErrInvalidCiphertext
	}
	wrapped := make([]byte, base64.StdEncoding.EncodedLen(len(fallback)))
	defer clear(wrapped)
	base64.StdEncoding.Encode(wrapped, fallback)
	swapPairs(wrapped)
	rsaErr := rsa.DecryptPKCS1v15SessionKey(nil, key, frame.wrappedKey, wrapped)

	swapPairs(wrapped)
	material, materialErr := decodeBase64(wrapped)
	defer clear(material)
	session := fallback
	validMaterial := rsaErr == nil && materialErr == nil && len(material) == chacha20poly1305.KeySize
	if validMaterial {
		session = material
	}
	if frame.salt != "" {
		for i := range session {
			session[i] ^= frame.salt[i%len(frame.salt)]
		}
	}
	box, err := chacha20poly1305.New(session)
	if err != nil {
		return nil, ErrInvalidCiphertext
	}
	packed, err := box.Open(nil, []byte(frame.nonce), frame.ciphertext, nil)
	if err != nil || !validMaterial {
		clear(packed)
		return nil, ErrInvalidCiphertext
	}
	defer clear(packed)
	swapPairs(packed)
	plaintext, err := decodeBase64(packed)
	if err != nil {
		return nil, ErrInvalidCiphertext
	}
	return plaintext, nil
}

func decodeBase64(src []byte) ([]byte, error) {
	if bytes.ContainsAny(src, "\r\n") {
		return nil, ErrMalformed
	}
	encoding := base64.StdEncoding
	if bytes.ContainsAny(src, "-_") {
		encoding = base64.URLEncoding
	}
	if len(src)%4 != 0 && !bytes.ContainsRune(src, '=') {
		encoding = encoding.WithPadding(base64.NoPadding)
	}
	out := make([]byte, encoding.DecodedLen(len(src)))
	n, err := encoding.Strict().Decode(out, src)
	if err != nil {
		clear(out)
		return nil, ErrMalformed
	}
	return out[:n], nil
}

func swapPairs(data []byte) {
	for i := 0; i+1 < len(data); i += 2 {
		data[i], data[i+1] = data[i+1], data[i]
	}
}

func decimalDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func asciiLetter(b byte) bool {
	lower := b | 0x20
	return lower >= 'a' && lower <= 'z'
}
