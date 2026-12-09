package subscriptions

import (
	"bytes"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/BROadmin/broray/internal/happcrypt"
	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
)

const happKeyMaxBytes = 8192

func happEncryptedVersion(raw string) string {
	input, ok := strings.CutPrefix(raw, "happ://")
	if !ok {
		return ""
	}
	version, payload, _ := strings.Cut(input, "/")
	if (version == "crypt4" || version == "crypt5") && payload != "" {
		return version
	}
	return ""
}

func validateStoredSubscriptionURL(raw string) *subErr {
	if happEncryptedVersion(raw) == "" {
		_, err := parseURL(raw)
		return err
	}
	// A backup preserves the opaque source even on a router with no local keys.
	if _, err := happcrypt.Decode(raw, happcrypt.Keys{}); !errors.Is(err, happcrypt.ErrKeyUnavailable) {
		return invalidHappURL()
	}
	return nil
}

func invalidHappURL() *subErr {
	return fail("HAPP_ENCRYPTED_INVALID", "Не удалось открыть зашифрованную ссылку Happ. Проверьте ссылку и соответствие локального ключа.")
}

func (s *svc) resolveHappURL(raw, version string) (string, *subErr) {
	if len(raw) > 4096 {
		return "", invalidHappURL()
	}
	// Enrollment of the exact ciphertext prevents the WebUI from acting as
	// a chosen-ciphertext endpoint for the owner's legacy RSA key.
	digest := sha256.Sum256([]byte(raw))
	filename := hex.EncodeToString(digest[:]) + ".pem"
	key, err := readHappKey(filepath.Join(s.d.Root.Config(), "happ-keys"), filename)
	if errors.Is(err, os.ErrNotExist) {
		return "", fail("HAPP_ENCRYPTED_UNSUPPORTED", "Для ссылки Happ "+version+" не настроен локальный ключ. Запросите у провайдера ссылку подписки HTTP(S) для BROray.")
	}
	if err != nil {
		return "", fail("HAPP_KEY_FILE_INVALID", "Локальный ключ Happ недоступен. Проверьте формат файла и права доступа на роутере.")
	}
	destination, err := happcrypt.DecodeApproved(raw, key)
	if err != nil {
		return "", invalidHappURL()
	}
	if _, err := parseURL(destination); err != nil {
		return "", err
	}
	if err := checkHappAccessPolicy(destination); err != nil {
		return "", err
	}
	return destination, nil
}

func readHappKey(directory, name string) (*rsa.PrivateKey, error) {
	dir, err := platform.OpenDirNoFollow(directory)
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	var st unix.Stat_t
	uid := uint32(os.Geteuid())
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil {
		return nil, err
	}
	if st.Uid != uid || st.Mode&0o077 != 0 {
		return nil, errors.New("Happ key directory is not private")
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uid || st.Nlink != 1 ||
		(st.Mode&0o777 != 0o400 && st.Mode&0o777 != 0o600) || st.Size < 1 || st.Size > happKeyMaxBytes {
		return nil, errors.New("Happ key file is not a private bounded regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, happKeyMaxBytes+1))
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	if len(raw) > happKeyMaxBytes || !bytes.HasPrefix(raw, []byte("-----BEGIN PRIVATE KEY-----")) {
		return nil, errors.New("invalid Happ key PEM")
	}
	block, rest := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("missing Happ key PEM block")
	}
	defer clear(block.Bytes)
	if block.Type != "PRIVATE KEY" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("invalid Happ key PEM block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	if key, ok := parsed.(*rsa.PrivateKey); ok && key.N.BitLen() == 4096 {
		return key, nil
	}
	return nil, errors.New("Happ key must be RSA-4096")
}

func checkHappAccessPolicy(raw string) *subErr {
	u, err := url.Parse(raw)
	if err != nil {
		return invalidHappURL()
	}
	fragment := u.Fragment
	if _, query, found := strings.Cut(fragment, "?"); found {
		fragment = query
	}
	for _, parameters := range []string{u.RawQuery, fragment} {
		for _, field := range strings.FieldsFunc(parameters, func(r rune) bool { return r == '&' || r == ';' }) {
			name, _, _ := strings.Cut(field, "=")
			name, err := url.QueryUnescape(name)
			if err == nil && strings.EqualFold(name, "installid") {
				return fail("HAPP_INSTALL_LIMIT_UNSUPPORTED", "Эта подписка требует проверки лимита установок Happ. Обновление не применено.")
			}
		}
	}
	return nil
}
