package xrayimport

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidServerDescription accepts presentation text under the same character
// budget as other imported client text fields.
func ValidServerDescription(value any) bool {
	s, ok := value.(string)
	return ok && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 4096 &&
		strings.IndexFunc(s, unicode.IsControl) < 0
}

func profileServerDescription(profile map[string]any) string {
	meta, _ := profile["meta"].(map[string]any)
	value, present := meta["serverDescription"]
	if !present {
		return ""
	}
	if !ValidServerDescription(value) {
		panic(jqFail{field: "meta.serverDescription"})
	}
	return value.(string)
}
