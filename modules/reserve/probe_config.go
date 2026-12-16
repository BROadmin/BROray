package reserve

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/routepolicy"
)

const HealthInboundTag = "broray-reserve-health"
const healthDenyTag = "broray-reserve-health-deny"

// AttachHealthInbound renders a local, control-only diagnostic path in an
// existing Xray configuration. It does not apply or persist the result.
func AttachHealthInbound(config []byte, endpoint netip.AddrPort) ([]byte, error) {
	fail := errors.New("RESERVE_HEALTH_CONFIG_UNCONFIRMED")
	if !endpoint.IsValid() || !endpoint.Addr().IsLoopback() || endpoint.Addr().Zone() != "" || endpoint.Addr().Is4In6() || endpoint.Port() == 0 {
		return nil, fail
	}
	value, err := strictjson.Decode(config)
	if err != nil {
		return nil, fail
	}
	cfg, ok := value.(map[string]any)
	if !ok || cfg == nil {
		return nil, fail
	}
	for key := range cfg {
		for _, owned := range []string{"inbounds", "outbounds", "routing"} {
			if strings.EqualFold(key, owned) && key != owned {
				return nil, fail
			}
		}
	}
	inbounds, ok := cfg["inbounds"].([]any)
	if !ok || len(inbounds) == 0 {
		return nil, fail
	}
	seen := map[string]bool{}
	for _, raw := range inbounds {
		in, ok := raw.(map[string]any)
		if !ok {
			return nil, fail
		}
		tag, ok := in["tag"].(string)
		if !ok || tag == "" || tag == HealthInboundTag || seen[tag] {
			return nil, fail
		}
		seen[tag] = true
		port, ok := in["port"].(json.Number)
		if !ok {
			return nil, fail
		}
		n, err := port.Int64()
		if err != nil || n < 1 || n > 65535 || n == int64(endpoint.Port()) {
			return nil, fail
		}
	}
	outbounds, ok := cfg["outbounds"].([]any)
	if !ok || len(outbounds) == 0 {
		return nil, fail
	}
	members := make(map[string]map[string]any, len(outbounds))
	for i, raw := range outbounds {
		out, ok := raw.(map[string]any)
		if !ok {
			return nil, fail
		}
		tag, ok := out["tag"].(string)
		if !ok || tag == "" || tag == healthDenyTag || members[tag] != nil {
			return nil, fail
		}
		members[tag] = out
		if i == 0 && tag != "proxy" {
			return nil, fail
		}
	}
	routing := map[string]any{"domainStrategy": "AsIs"}
	rules := []any{}
	if raw, present := cfg["routing"]; present {
		routing, ok = raw.(map[string]any)
		if !ok || routing == nil {
			return nil, fail
		}
		rules, ok = routing["rules"].([]any)
		if !ok {
			return nil, fail
		}
		for _, raw := range rules {
			rule, ok := raw.(map[string]any)
			if !ok {
				return nil, fail
			}
			if rule["outboundTag"] == healthDenyTag {
				return nil, fail
			}
			if scope, ok := rule["inboundTag"].([]any); ok {
				for _, tag := range scope {
					if tag == HealthInboundTag {
						return nil, fail
					}
				}
			}
		}
	}
	inbound := map[string]any{"tag": HealthInboundTag, "listen": endpoint.Addr().String(), "port": endpoint.Port(), "protocol": "socks", "settings": map[string]any{"auth": "noauth", "udp": false}}
	groups, valid := healthProfileGroups(cfg, routing, members)
	if !valid {
		return nil, fail
	}
	var ownedRules []any
	switch len(groups) {
	case 0:
		if !healthVPNOutbound(members["proxy"]) {
			return nil, fail
		}
		ownedRules = []any{healthControlRule("outboundTag", "proxy")}
	case 1:
		ownedRules = []any{healthControlRule("balancerTag", groups[0]["tag"].(string))}
	default:
		var settings map[string]any
		settings, ownedRules, err = multiGroupHealthRules(cfg, endpoint, groups, members, rules, seen)
		if err != nil {
			return nil, fail
		}
		inbound["settings"] = settings
	}
	deny := map[string]any{"type": "field", "inboundTag": []string{HealthInboundTag}, "outboundTag": healthDenyTag}
	cfg["inbounds"] = append(inbounds, inbound)
	cfg["outbounds"] = append(outbounds, map[string]any{"tag": healthDenyTag, "protocol": "blackhole"})
	routing["rules"] = append(append(ownedRules, deny), rules...)
	cfg["routing"] = routing
	return json.Marshal(cfg)
}

func healthControlRule(targetType, tag string) map[string]any {
	return map[string]any{"type": "field", "inboundTag": []string{HealthInboundTag}, "network": "tcp", "port": "443",
		"domain": []string{"full:cp.cloudflare.com", "full:www.gstatic.com"}, targetType: tag}
}

func healthVPNOutbound(out map[string]any) bool {
	switch out["protocol"] {
	case "vless", "vmess", "trojan", "shadowsocks", "socks", "http", "wireguard", "hysteria", "hysteria2", "masque":
	default:
		return false
	}
	_, chained := out["proxySettings"]
	stream, _ := out["streamSettings"].(map[string]any)
	opts, _ := stream["sockopt"].(map[string]any)
	_, dialer := opts["dialerProxy"]
	return !chained && !dialer
}

// Only exact generated groups and VPN exits qualify as diagnostic targets.
func healthProfileGroups(config, routing map[string]any, members map[string]map[string]any) ([]map[string]any, bool) {
	groups, _ := routing["balancers"].([]any)
	var owned []map[string]any
	for i, value := range groups {
		group, _ := value.(map[string]any)
		name, _ := group["tag"].(string)
		if !strings.HasPrefix(name, routepolicy.ProfileBalancerPrefix) {
			continue
		}
		strategy, _ := group["strategy"].(map[string]any)
		selectors, _ := group["selector"].([]any)
		if len(groups) > 16 || name != fmt.Sprintf("%s%02d", routepolicy.ProfileBalancerPrefix, i) || len(selectors) == 0 {
			return nil, false
		}
		least := strategy["type"] == "leastPing" || strategy["type"] == "leastLoad"
		if len(strategy) != 1 {
			settings, known := strategy["settings"].(map[string]any)
			if strategy["type"] != "leastLoad" || len(strategy) != 2 || !known || !healthLeastLoadSettings(settings) {
				return nil, false
			}
		}
		if !least && strategy["type"] != "roundRobin" && strategy["type"] != "random" {
			return nil, false
		}
		fallback, hasFallback := group["fallbackTag"].(string)
		_, standardObserver := config["observatory"].(map[string]any)
		_, burstObserver := config["burstObservatory"].(map[string]any)
		if (least || hasFallback) && standardObserver == burstObserver ||
			hasFallback && (len(group) != 4 || fallback == "" || !healthProfileFallback(members[fallback])) ||
			!hasFallback && (len(group) != 3 || least && members["proxy"]["protocol"] != "blackhole") {
			return nil, false
		}
		seen := map[string]bool{}
		for _, value := range selectors {
			selector, _ := value.(string)
			if selector == "" || seen[selector] || !healthVPNOutbound(members[selector]) {
				return nil, false
			}
			for other := range members {
				if other != selector && strings.HasPrefix(other, selector) {
					return nil, false
				}
			}
			seen[selector] = true
		}
		owned = append(owned, group)
	}
	return owned, len(owned) == 0 || len(owned) == len(groups)
}

func healthLeastLoadSettings(settings map[string]any) bool {
	for key := range settings {
		switch key {
		case "expected", "maxRTT", "baselines", "tolerance", "costs":
		default:
			return false
		}
	}
	return true
}

func healthProfileFallback(out map[string]any) bool {
	return out["protocol"] == "blackhole" && len(out) == 2 || healthVPNOutbound(out)
}
