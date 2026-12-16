package servers

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var derivedCostNumber = regexp.MustCompile(`\d+(\.\d+)?`)

func balancedLeastLoadSettings(raw map[string]any, path string, entries []any, tags map[string]string) (map[string]any, *ParseError) {
	if err := nativeKeys(raw, path, "expected", "maxRTT", "baselines", "tolerance", "costs"); err != nil {
		return nil, err
	}
	output := make(map[string]any, len(raw))
	for key, value := range raw {
		field := path + "." + key
		switch key {
		case "expected":
			if n, ok := isInt(value); !ok || n < math.MinInt32 || n > math.MaxInt32 {
				return nil, nativeError(field)
			}
		case "maxRTT":
			if _, err := time.ParseDuration(asString(value)); err != nil {
				return nil, nativeError(field)
			}
		case "baselines":
			list, ok := value.([]any)
			if !ok {
				return nil, nativeError(field)
			}
			for i, item := range list {
				if _, err := time.ParseDuration(asString(item)); err != nil {
					return nil, nativeError(fmt.Sprintf("%s.%d", field, i))
				}
			}
		case "tolerance":
			if _, ok := balancedJSONFloat(value, 64); !ok {
				return nil, nativeError(field)
			}
		case "costs":
			rewritten, err := balancedLeastLoadCosts(value, field, entries, tags)
			if err != nil {
				return nil, err
			}
			value = rewritten
		}
		output[key] = value
	}
	return output, nil
}

func balancedJSONFloat(value any, bits int) (float64, bool) {
	switch value.(type) {
	case json.Number, float32, float64, int, int64, uint, uint64:
		n, err := strconv.ParseFloat(fmt.Sprint(value), bits)
		return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	default:
		return 0, false
	}
}

func balancedLeastLoadCosts(value any, path string, entries []any, tags map[string]string) ([]any, *ParseError) {
	list, ok := value.([]any)
	if !ok {
		return nil, nativeError(path)
	}
	seen := make(map[string]bool)
	output := make([]any, 0, len(entries))
	for i, item := range list {
		field := fmt.Sprintf("%s.%d", path, i)
		cost, err := nativeObject(item, field, "regexp", "match", "value")
		if err != nil {
			return nil, err
		}
		explicit := float64(0)
		if cost["value"] != nil {
			var ok bool
			explicit, ok = balancedJSONFloat(cost["value"], 32)
			if !ok {
				return nil, nativeError(field + ".value")
			}
		}
		pattern := asString(cost["match"])
		if pattern == "" {
			return nil, nativeError(field + ".match")
		}
		isRegexp, ok := cost["regexp"].(bool)
		if has(cost, "regexp") && !ok {
			return nil, nativeError(field + ".regexp")
		}
		var re *regexp.Regexp
		if isRegexp {
			var err error
			re, err = regexp.Compile(pattern)
			if err != nil {
				return nil, nativeError(field + ".match")
			}
		}
		for _, entry := range entries {
			original := asString(get(entry, "tag"))
			if seen[original] {
				continue
			}
			matched := ""
			if re != nil {
				matched = re.FindString(original)
			} else if strings.Contains(original, pattern) {
				matched = pattern
			}
			if matched == "" {
				continue
			}
			weight := cost["value"]
			if explicit <= 0 {
				// Xray reads the first number from the selected text and defaults
				// to 1 without a number. The emitted explicit field is float32.
				derived, parseErr := strconv.ParseFloat(derivedCostNumber.FindString(matched), 64)
				if parseErr != nil {
					derived = 1
				}
				if derived <= 0 || float64(float32(derived)) != derived {
					return nil, nativeError(field + ".value")
				}
				weight = derived
			}
			seen[original] = true
			output = append(output, map[string]any{"regexp": true,
				"match": "^" + regexp.QuoteMeta(tags[original]) + "$", "value": weight})
		}
	}
	return output, nil
}
