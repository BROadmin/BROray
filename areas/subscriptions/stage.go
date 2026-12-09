package subscriptions

import (
	"errors"
	"fmt"
	"strings"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/xrayimport"
)

// Node staging: broray_subscription_stage_nodes (svc:969-1106).

const jsonImportWarning = xrayimport.JSONWarning

// staged is the outcome of the parse step.
type staged struct {
	Received, Parsed, Accepted, Rejected int
	Warnings                             []string
	Records                              []servers.Record // accepted, in node order
}

// denialMarker is broray_subscription_provider_denial_marker.
func denialMarker(rec servers.Record) bool {
	port, ok := num(rec["port"])
	if rec["address"] != "0.0.0.0" || !ok || port != 1 {
		return false
	}
	name := ""
	if v := rec["name"]; truthy(v) {
		name = jqRaw(v)
	}
	if strings.Contains(name, "Приложение не поддерж") {
		return true
	}
	ascii := strings.NewReplacer(" ", "", "_", "", "-", "").Replace(asciiLower(name))
	return strings.Contains(ascii, "appnotsupported") || strings.Contains(ascii, "applicationnotsupported") || strings.Contains(ascii, "enablehwid")
}

// parseError text of a rejected node: last stderr line, ≤180 bytes.
func parseReason(err error) string {
	var pe *servers.ParseError
	reason := ""
	if errors.As(err, &pe) && len(pe.Lines) > 0 {
		reason = pe.Lines[len(pe.Lines)-1]
	}
	reason = cutBytes(reason, 180)
	if reason == "" {
		reason = "формат узла не поддерживается"
	}
	return reason
}

// stageNodes parses every node line into a subscription server record.
// progress(processed) is called before each node and at the end.
func stageNodes(subID string, ex *extracted, enabled bool, progress func(int, int)) (*staged, *subErr) {
	st := &staged{Received: len(ex.Lines)}
	st.Warnings = append(st.Warnings, ex.HappMux.warnings...)
	if ex.Clash {
		st.Warnings = append(st.Warnings, clashWarning)
	}
	if ex.JSONImport {
		st.Warnings = append(st.Warnings, jsonImportWarning)
	}
	denials := 0
	seen := map[string]bool{}
	reject := func(format string, args ...any) {
		st.Rejected++
		st.Warnings = append(st.Warnings, fmt.Sprintf(format, args...))
	}
	if progress != nil {
		progress(0, len(ex.Lines))
	}
	for i0, line := range ex.Lines {
		if progress != nil {
			progress(i0, len(ex.Lines))
		}
		i := i0 + 1
		st.Warnings = append(st.Warnings, ex.NodeWarnings[i0]...)
		if strings.HasPrefix(line, unsupportedMarker+"#") {
			format := "JSON"
			if ex.Clash {
				format = "Clash"
			}
			reject("Узел %d: неподдерживаемое поле %s: %s.", i, format, safeJSONField(strings.TrimPrefix(line, unsupportedMarker+"#")))
			continue
		}
		if line == unsupportedMarker {
			reject("Узел %d: параметры JSON-конфигурации не поддерживаются.", i)
			continue
		}
		rawID := fmt.Sprintf("subscription-%s-%04d", subID, i)
		source := map[string]any{"type": "subscription", "subscriptionId": subID, "nodeIndex": i}
		var rec servers.Record
		var err error
		if input, unavailable := ex.UnavailableClash[i0]; unavailable {
			rec, err = servers.ParseUnavailableClash(input, rawID, source)
		} else if input, native := ex.Amnezia[i0]; native {
			rec, err = servers.ParseAmneziaProfile(input, rawID, source)
		} else if input, native := ex.Native[i0]; native {
			var node importNode
			node, err = parseJSONNode(input.Outbound, input.Name, rawID, source)
			rec = node.Record
			st.Warnings = append(st.Warnings, node.Warnings...)
		} else {
			rec, err = servers.ParseLink(line, rawID, source)
		}
		if err == nil && len(ex.ClientFields[i0]) > 0 {
			rec, err = servers.ApplyClientFields(rec, ex.ClientFields[i0])
		}
		if err == nil && ex.UnavailableXray[i0] != nil {
			rec, err = servers.WrapUnavailableXray(rec, ex.UnavailableXray[i0])
		}
		if err != nil {
			reason := parseReason(err)
			// 3.x leaves the protocol name empty for unknown schemes; name it
			// (scheme only, never the link) so the owner sees what was refused.
			if strings.Contains(reason, "для протокола  отсутствует импортёр") {
				if sch := linkScheme(line); sch != "" {
					reason = strings.Replace(reason, "для протокола  отсутствует импортёр", "для протокола "+sch+" отсутствует импортёр", 1)
				}
			}
			reject("Узел %d: %s", i, reason)
			continue
		}
		if description := ex.ServerDescriptions[i0]; description != "" {
			rec["serverDescription"] = description
		}
		st.Parsed++
		if denialMarker(rec) {
			denials++
			reject("Узел %d: провайдер вернул служебный отказ вместо сервера.", i)
			continue
		}
		rec, muxOrigins, muxWarnings := applyHappMux(rec, ex.HappMux)
		for _, warning := range muxWarnings {
			st.Warnings = append(st.Warnings, fmt.Sprintf("Узел %d: %s", i, warning))
		}
		if len(muxOrigins) > 0 {
			source["muxFields"] = muxOrigins
			rec["source"] = source
		}
		key, err := servers.CanonicalKey(rec)
		if err != nil || key == "" {
			reject("Узел %d: не удалось вычислить importKey.", i)
			continue
		}
		stableID := "subscription-" + subID + "-" + key[:16]
		if seen[key] {
			st.Warnings = append(st.Warnings, fmt.Sprintf("Узел %d: дубликат уже полученного сервера.", i))
			continue
		}
		rec["id"] = stableID
		if ex.Clash {
			rec["sourceFormat"] = "clash-yaml"
		}
		source = map[string]any{"type": "subscription", "subscriptionId": subID, "importKey": key,
			"nodeIndex": i, "enabled": enabled, "updatedAt": compat.Stamp(now())}
		if len(muxOrigins) > 0 {
			source["muxFields"] = muxOrigins
		}
		rec["source"] = source
		if err := servers.Validate(rec, stableID+".json"); err != nil {
			reject("Узел %d: нормализованный сервер не прошёл проверку.", i)
			continue
		}
		seen[key] = true
		if rec["protocol"] == "amneziawg" {
			st.Warnings = append(st.Warnings, fmt.Sprintf("Узел %d: конфигурация AmneziaWG сохранена. Подключение пока не поддерживается BROray.", i))
		}
		if warnings, ok := rec["importWarnings"].([]any); ok {
			for _, w := range warnings {
				if text, ok := w.(string); ok {
					st.Warnings = append(st.Warnings, fmt.Sprintf("Узел %d: %s", i, text))
				}
			}
		}
		st.Accepted++
		st.Records = append(st.Records, rec)
	}
	if progress != nil {
		progress(len(ex.Lines), len(ex.Lines))
	}
	if st.Accepted == 0 {
		if denials > 0 {
			return st, fail("SUBSCRIPTION_ACCESS_DENIED", "Провайдер не выдал серверы: приложение или идентификатор устройства не поддержан.")
		}
		return st, fail("NO_VALID_NODES", "Подписка не содержит ни одного поддерживаемого и валидного узла.")
	}
	return st, nil
}

// linkScheme returns the URI scheme of a share link ("tuic", "hysteria", …)
// when it is a plain token, else "".
func linkScheme(line string) string {
	i := strings.Index(line, "://")
	if i <= 0 || i > 20 {
		return ""
	}
	sch := strings.ToLower(line[:i])
	for _, r := range sch {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.') {
			return ""
		}
	}
	return sch
}
