package servers

import (
	"errors"
	"maps"
	"regexp"
	"strings"
)

var vpnDeviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)
var errVPNBinding = errors.New("VPN_EGRESS_INVALID: Невозможно применить выбранное подключение к исходящему соединению VPN.")

// Bind only the server transports. Route policy inserts its own direct
// and deny outbounds later. Never write router-specific data to a record.
func bindVPNOutbound(ob map[string]any, device string) error {
	if device == "" {
		return nil
	}
	if !vpnDeviceName.MatchString(device) || device == "lo" || strings.HasPrefix(device, "t2s") || strings.Contains(device, "..") {
		return errVPNBinding
	}
	switch ob["protocol"] {
	case "freedom", "blackhole", "dns":
		return nil
	}
	st, err := withVPNDevice(ob["streamSettings"], device)
	if err != nil {
		return err
	}
	// XHTTP can use a separate download transport. These maps may still
	// share storage with an imported subscription, so copy the entire path.
	if raw := get(st, "xhttpSettings", "extra", "downloadSettings"); raw != nil {
		down, err := withVPNDevice(raw, device)
		if err != nil {
			return err
		}
		x := maps.Clone(st["xhttpSettings"].(map[string]any))
		extra := maps.Clone(x["extra"].(map[string]any))
		extra["downloadSettings"] = down
		x["extra"] = extra
		st["xhttpSettings"] = x
	}
	ob["streamSettings"] = st
	return nil
}

func withVPNDevice(value any, device string) (map[string]any, error) {
	st := map[string]any{}
	if value != nil {
		raw, ok := value.(map[string]any)
		if !ok {
			return nil, errVPNBinding
		}
		st = maps.Clone(raw)
	}
	sock := map[string]any{}
	if st["sockopt"] != nil {
		old, ok := st["sockopt"].(map[string]any)
		if !ok {
			return nil, errVPNBinding
		}
		sock = maps.Clone(old)
	}
	if v := sock["interface"]; v != nil && v != "" && v != device {
		return nil, errVPNBinding
	}
	sock["interface"] = device
	st["sockopt"] = sock
	return st, nil
}
