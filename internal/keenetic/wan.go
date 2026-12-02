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
