package servers

import (
	"encoding/base64"

	"github.com/BROadmin/broray/internal/xrayimport"
)

func splitHappURIFragment(link string) (string, string, *ParseError) {
	body, fragment, found := splitFirst(link, '#')
	if !found {
		return link, "", nil
	}
	name, raw, _ := splitFirst(fragment, '?')
	q := query(raw)
	if !q.has("serverDescription") {
		return link, "", nil
	}
	encoded, err := q.value("serverDescription")
	if err != nil {
		return "", "", err
	}
	// 4096 four-byte code points plus Base64 framing.
	if len(encoded) > base64.StdEncoding.EncodedLen(4096*4) {
		return "", "", die("неправильное поле URI: serverDescription")
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		decoded, err := enc.Strict().DecodeString(encoded)
		if err == nil && xrayimport.ValidServerDescription(string(decoded)) {
			return body + "#" + name, string(decoded), nil
		}
	}
	return "", "", die("неправильное поле URI: serverDescription")
}
