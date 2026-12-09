package subscriptions

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/BROadmin/broray/areas/servers"
)

var happMuxFields = []struct{ directive, field string }{
	{"mux-enable", "enabled"},
	{"mux-tcp-connections", "concurrency"},
	{"mux-xudp-connections", "xudpConcurrency"},
	{"mux-quic", "xudpProxyUDP443"},
}

func isHappMuxDirective(name string) bool {
	for _, field := range happMuxFields {
		if field.directive == name {
			return true
		}
	}
	return false
}

type happMuxValue struct {
	value   any
	invalid bool
}

type happMuxLayer map[string]happMuxValue

func (l happMuxLayer) collect(name, raw string) {
	value := parseHappMuxValue(name, raw)
	previous, found := l[name]
	l[name] = happMuxValue{value, value == nil || found && (previous.invalid || previous.value != value)}
}

func parseHappMuxValue(name, raw string) any {
	value := strings.ToLower(metaTrim(raw))
	switch name {
	case "mux-enable":
		switch value {
		case "1", "true":
			return true
		case "0", "false":
			return false
		}
	case "mux-tcp-connections", "mux-xudp-connections":
		if n, err := strconv.ParseInt(value, 10, 16); err == nil && n >= -1 && n <= 1024 {
			return json.Number(strconv.FormatInt(n, 10))
		}
	case "mux-quic":
		switch value {
		case "reject", "allow", "skip":
			return value
		}
	}
	return nil
}

type happMuxSettings struct {
	values   map[string]any
	origins  map[string]string
	warnings []string
}

func (md *metadata) happMuxSettings() happMuxSettings {
	result := happMuxSettings{values: map[string]any{}, origins: map[string]string{}}
	for _, field := range happMuxFields {
		header, body := md.muxHeader[field.directive], md.muxBody[field.directive]
		if header.invalid || body.invalid {
			result.warnings = append(result.warnings, fmt.Sprintf("Happ: некорректное или неоднозначное значение %s.", field.directive))
		}
		if header.value != nil && !header.invalid {
			result.values[field.field], result.origins[field.field] = header.value, "happ-header"
		}
		if body.value != nil && !body.invalid {
			if previous, ok := result.values[field.field]; ok && previous != body.value {
				result.warnings = append(result.warnings, fmt.Sprintf("Happ: %s различается в заголовке и тексте. Использовано значение из текста.", field.directive))
			}
			result.values[field.field], result.origins[field.field] = body.value, "happ-body"
		}
	}
	return result
}

func applyHappMux(rec servers.Record, settings happMuxSettings) (servers.Record, map[string]any, []string) {
	mux, _ := rec["mux"].(map[string]any)
	combined := make(map[string]any, len(happMuxFields))
	origins := make(map[string]any, len(happMuxFields))
	var added []string
	var warnings []string
	for _, field := range happMuxFields {
		value, hasDefault := settings.values[field.field]
		if explicit, ok := mux[field.field]; ok {
			combined[field.field], origins[field.field] = explicit, "profile"
			if hasDefault && canonicalHash(explicit) != canonicalHash(value) {
				warnings = append(warnings, fmt.Sprintf("Happ: %s конфликтует с настройкой узла. Использовано значение узла.", field.directive))
			}
		} else if hasDefault {
			combined[field.field], origins[field.field] = value, settings.origins[field.field]
			added = append(added, field.directive)
		}
	}
	network, _ := rec["network"].(string)
	flow, _ := rec["flow"].(string)
	if (network == "xhttp" || (rec["protocol"] == "vless" && (flow == "xtls-rprx-vision" || flow == "xtls-rprx-vision-udp443"))) &&
		combined["enabled"] == true {
		tcp, _ := strconv.ParseInt(fmt.Sprint(combined["concurrency"]), 10, 16)
		if tcp >= 0 {
			switch {
			case origins["concurrency"] != "profile" && len(added) != 0:
				combined["concurrency"], origins["concurrency"] = json.Number("-1"), "happ-transport-guard"
				warnings = append(warnings, "Happ: TCP Mux отключён для этого транспорта. Настройки XUDP сохранены (mux-tcp-connections).")
			case mux["enabled"] != true && origins["enabled"] != "profile":
				delete(combined, "enabled")
				delete(origins, "enabled")
				warnings = append(warnings, "Happ: mux-enable пропущен. Явное значение mux-tcp-connections несовместимо с этим транспортом.")
			default:
				warnings = append(warnings, "Настройка узла mux.concurrency включает TCP Mux, который не поддерживается этим транспортом.")
			}
		}
	}
	if len(added) == 0 {
		return rec, origins, warnings
	}
	// A conventional HTTP or SOCKS peer has no negotiated Mux.Cool support.
	// Keep any native node setting, but never inject the subscription default.
	if rec["importProfile"] == nil && rec["protocol"] != "http" && rec["protocol"] != "socks" {
		if updated, err := servers.ApplyClientFields(rec, map[string]any{"mux": combined}); err == nil {
			return updated, origins, warnings
		}
	}
	for _, field := range happMuxFields {
		if origins[field.field] != "profile" {
			delete(origins, field.field)
		}
	}
	warnings = append(warnings, fmt.Sprintf("Happ: для этого узла неприменимы %s.", strings.Join(added, ", ")))
	return rec, origins, warnings
}
