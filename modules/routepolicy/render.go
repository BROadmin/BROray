package routepolicy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/BROadmin/broray/modules/geodata"
)

var directInterfacePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)

const ProfileBalancerPrefix = "broray-profile-balancer-"

func Render(config []byte, rules []Rule, snapshot geodata.Snapshot, assetPrefix string, tags OutboundTags, inboundTags []string, directInterface string) ([]byte, error) {
	compiled, err := Compile(rules, snapshot, tags, inboundTags)
	if err != nil {
		return nil, err
	}
	if len(compiled) == 0 {
		return config, nil
	}
	if assetPrefix != geodata.AssetDirectory {
		return nil, fmt.Errorf("invalid managed asset prefix")
	}
	decoder := json.NewDecoder(bytes.NewReader(config))
	decoder.UseNumber()
	var cfg map[string]any
	if err := decoder.Decode(&cfg); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("configuration must be object")
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return nil, fmt.Errorf("trailing configuration data")
	}
	profileRouting, profileRules, err := managedProfileRouting(cfg["routing"])
	if err != nil {
		return nil, err
	}
	dns, _ := cfg["dns"].(map[string]any)
	queryStrategy, _ := dns["queryStrategy"].(string)
	profileDNSRestrictsFamily := profileRouting != nil && queryStrategy != "" && queryStrategy != "UseIP"
	outbounds, ok := cfg["outbounds"].([]any)
	if !ok || len(outbounds) == 0 {
		return nil, fmt.Errorf("VPN outbound required")
	}
	first, _ := outbounds[0].(map[string]any)
	if first["tag"] != tags.VPN {
		return nil, fmt.Errorf("default outbound must remain VPN")
	}
	existing := map[string]bool{}
	for _, out := range outbounds {
		m, ok := out.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid outbound")
		}
		tag, _ := m["tag"].(string)
		existing[tag] = true
	}
	used := map[string]bool{}
	var protected, vpn []any
	for i, raw := range compiled {
		var rule map[string]any
		if err := json.Unmarshal(raw, &rule); err != nil {
			return nil, err
		}
		outbound, _ := rule["outboundTag"].(string)
		used[outbound] = true
		if profileDNSRestrictsFamily && (outbound == tags.Direct || rule["ip"] != nil) {
			return nil, fmt.Errorf("PROFILE_DNS_QUERY_STRATEGY_CONFLICT")
		}
		if profileRouting != nil && rule["ip"] != nil && profileRouting["domainStrategy"] != DomainStrategy {
			return nil, fmt.Errorf("PROFILE_ROUTING_DOMAIN_STRATEGY_CONFLICT")
		}
		for _, field := range []string{"ip", "domain"} {
			values, _ := rule[field].([]any)
			for j, value := range values {
				reference, ok := value.(string)
				if !ok {
					return nil, fmt.Errorf("invalid compiled matcher")
				}
				if strings.HasPrefix(reference, "ext:") {
					values[j] = "ext:" + assetPrefix + "/" + strings.TrimPrefix(reference, "ext:")
				}
			}
		}
		compiled[i], err = json.Marshal(rule)
		if err != nil {
			return nil, err
		}
		if outbound == tags.VPN {
			vpn = append(vpn, rule)
		} else {
			protected = append(protected, rule)
		}
	}
	for _, out := range []struct{ tag, protocol string }{{tags.Direct, "freedom"}, {tags.Deny, "blackhole"}} {
		if !used[out.tag] {
			continue
		}
		if existing[out.tag] {
			return nil, fmt.Errorf("policy outbound tag already occupied")
		}
		entry := map[string]any{"tag": out.tag, "protocol": out.protocol}
		if out.tag == tags.Direct {
			// Kernel ProxyN routes must not capture this outbound again.
			if !directInterfacePattern.MatchString(directInterface) {
				return nil, fmt.Errorf("DIRECT_EGRESS_INTERFACE_REQUIRED")
			}
			// A single unreachable A/AAAA address must not hide a working peer.
			entry["streamSettings"] = map[string]any{"sockopt": map[string]any{
				"domainStrategy": "UseIP",
				"interface":      directInterface,
				"happyEyeballs":  map[string]any{"tryDelayMs": 250, "prioritizeIPv6": false, "interleave": 1, "maxConcurrentTry": 4},
			}}
		}
		outbounds = append(outbounds, entry)
	}
	scope := map[string]bool{}
	for _, tag := range inboundTags {
		scope[tag] = false
	}
	domainRules := false
	for _, rule := range rules {
		if rule.Enabled && (len(rule.Domains) > 0 || len(rule.GeoSiteTags) > 0) {
			domainRules = true
		}
	}
	inbounds, ok := cfg["inbounds"].([]any)
	if !ok {
		return nil, fmt.Errorf("inbound scope unavailable")
	}
	for _, item := range inbounds {
		inbound, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid inbound")
		}
		tag, _ := inbound["tag"].(string)
		if _, owned := scope[tag]; !owned {
			continue
		}
		if scope[tag] || inbound["protocol"] != "socks" {
			return nil, fmt.Errorf("policy scope must be a unique SOCKS inbound")
		}
		scope[tag] = true
		if domainRules && inbound["sniffing"] == nil {
			inbound["sniffing"] = map[string]any{"enabled": true, "destOverride": []string{"http", "tls", "quic"}, "routeOnly": true}
		}
	}
	for _, found := range scope {
		if !found {
			return nil, fmt.Errorf("policy inbound does not exist")
		}
	}
	cfg["outbounds"] = outbounds
	if profileRouting == nil {
		cfg["routing"] = map[string]any{"domainStrategy": DomainStrategy, "rules": compiled}
	} else {
		// Managed block/direct policy retains precedence. Imported rules only
		// dispatch to VPN or blackhole and can select among the profile exits.
		profileRouting["rules"] = append(append(protected, profileRules...), vpn...)
		cfg["routing"] = profileRouting
	}
	return json.Marshal(cfg)
}

func managedProfileRouting(value any) (map[string]any, []any, error) {
	if value == nil {
		return nil, nil, nil
	}
	fail := fmt.Errorf("existing routing cannot be replaced")
	routing, ok := value.(map[string]any)
	if !ok || len(routing) != 3 {
		return nil, nil, fail
	}
	groups, ok := routing["balancers"].([]any)
	if !ok || len(groups) == 0 {
		return nil, nil, fail
	}
	for i, raw := range groups {
		group, ok := raw.(map[string]any)
		if !ok || group["tag"] != fmt.Sprintf("%s%02d", ProfileBalancerPrefix, i) {
			return nil, nil, fail
		}
	}
	rules, ok := routing["rules"].([]any)
	if !ok || len(rules) == 0 {
		return nil, nil, fail
	}
	return routing, rules, nil
}
