package keenetic

import (
	"regexp"
	"strings"
)

var componentName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// InstalledComponents accepts the observed show/version ndw.components CSV schema.
func InstalledComponents(version map[string]any) (map[string]bool, bool) {
	ndw, ok := version["ndw"].(map[string]any)
	if !ok {
		return nil, false
	}
	csv, ok := ndw["components"].(string)
	if !ok || len(csv) == 0 || len(csv) > 16384 {
		return nil, false
	}
	parts := strings.Split(csv, ",")
	if len(parts) > 512 {
		return nil, false
	}
	found := make(map[string]bool, len(parts))
	for _, part := range parts {
		if !componentName.MatchString(part) || found[part] {
			return nil, false
		}
		found[part] = true
	}
	return found, found["base"]
}
