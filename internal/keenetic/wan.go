package keenetic

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

var ErrWANUnverified = errors.New("no unique verified WAN interface")

var wanInterfaceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,40}$`)

type WANInterface struct {
	ID         string
	SystemName string
}

// ActiveWANInterface uses the Keenetic interface inventory and the native
// system-name command. A kernel snapshot still verifies the default route.
func (n *NDMC) ActiveWANInterface(ctx context.Context, transport Transport) (WANInterface, error) {
	var rows map[string]any
	if err := transport.Show(ctx, "show/interface", &rows); err != nil {
		return WANInterface{}, err
	}
	var selected string
	for key, value := range rows {
		row, _ := value.(map[string]any)
		id, _ := row["id"].(string)
		kind, _ := row["type"].(string)
		if id != key || !wanInterfaceName.MatchString(id) || kind == "" || lanSegment(id) ||
			tunnelInterface(id) || tunnelInterface(kind) || row["global"] != true || row["defaultgw"] != true ||
			(row["connected"] != "yes" && row["connected"] != true) || row["link"] != "up" || row["state"] != "up" {
			continue
		}
		if selected != "" {
			return WANInterface{}, ErrWANUnverified
		}
		selected = id
	}
	if selected == "" {
		return WANInterface{}, ErrWANUnverified
	}
	data, err := n.run(ctx, "-c", "show interface "+selected+" system-name")
	if err != nil {
		return WANInterface{}, err
	}
	name := wanSystemName(data)
	if name == "" {
		return WANInterface{}, ErrWANUnverified
	}
	return WANInterface{ID: selected, SystemName: name}, nil
}

func wanSystemName(raw []byte) string {
	if len(raw) > 4096 {
		return ""
	}
	var name string
	for line := range strings.SplitSeq(string(raw), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		if key != "system-name" {
			continue
		}
		value = strings.TrimSpace(value)
		if name != "" || len(value) > 15 || value == "lo" || !wanInterfaceName.MatchString(value) {
			return ""
		}
		name = value
	}
	return name
}

// IsPublicUplink checks an explicit ProxyN selection. Unlike default route
// discovery, an ISP may use a tunnel as the selected public Internet link.
// Follow only declared underlays. They need not be default or global (e.g.
// a private transport for an ISP tunnel). Never route back into a proxy.
func IsPublicUplink(rows map[string]any, id string) bool {
	row, _ := rows[id].(map[string]any)
	if row["global"] != true || row["security-level"] != "public" {
		return false
	}
	seen := make(map[string]bool)
	for {
		row, _ = rows[id].(map[string]any)
		kind, _ := row["type"].(string)
		if seen[id] || id == "" || row["id"] != id || kind == "" || nonUplink(id) || nonUplink(kind) ||
			row["state"] != "up" || row["link"] != "up" {
			return false
		}
		// An unnumbered, non-global carrier may have no IP session field.
		// Never ignore an explicit disconnection or a missing WAN session.
		if _, reported := row["connected"]; (reported || row["global"] == true) && !uplinkConnected(row) {
			return false
		}
		seen[id] = true
		via, exists := row["via"]
		if !exists || via == "" {
			return true
		}
		next, ok := via.(string)
		if !ok {
			return false
		}
		id = next
	}
}

func uplinkConnected(row map[string]any) bool {
	return row["connected"] == "yes" || row["connected"] == true
}

func nonUplink(name string) bool {
	lower := strings.ToLower(name)
	return lower == "home" || strings.HasPrefix(lower, "bridge") ||
		strings.HasPrefix(lower, "proxy") || strings.HasPrefix(lower, "loopback") || strings.HasPrefix(lower, "t2s")
}

var bridgeDevice = regexp.MustCompile(`(?i)^br([0-9]+([._-].*)?|[-_.].*)$`)

// UplinkSystemName validates the single system-name reported by ndmc.
func UplinkSystemName(raw string) string {
	name := wanSystemName([]byte(raw))
	if nonUplink(name) || bridgeDevice.MatchString(name) || strings.Contains(name, "..") {
		return ""
	}
	return name
}
