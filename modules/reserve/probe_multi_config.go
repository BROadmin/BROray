package reserve

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

const healthWitnessPrefix = "witness-exit-"

// IsolatedProbeInboundTag is the local placeholder used when a private core
// replays the generated profile without opening its normal SOCKS listener.
const IsolatedProbeInboundTag = "broray-reserve-probe"

func multiGroupHealthRules(cfg map[string]any, endpoint netip.AddrPort, groups []map[string]any, members map[string]map[string]any, rules []any, inboundTags map[string]bool) (map[string]any, []any, error) {
	canonical, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, err
	}
	// The loopback account selects an owned route. The fixed host/port rules
	// and final deny enforce its scope even if a local process knows the account.
	seed := sha256.Sum256(canonical)
	var accounts, added []any
	add := func(user, targetType, tag string) {
		password := sha256.Sum256(fmt.Appendf(nil, "%x/%s/%s", seed, endpoint, user))
		accounts = append(accounts, map[string]any{"user": user, "pass": fmt.Sprintf("%x", password)})
		rule := healthControlRule(targetType, tag)
		rule["user"] = []string{user}
		added = append(added, rule)
	}
	requiredGroups, required, err := multiGroupRequiredPaths(rules, inboundTags, members)
	if err != nil {
		return nil, nil, err
	}
	candidates := map[string]bool{}
	for i, group := range groups {
		tag := group["tag"].(string)
		if !requiredGroups[tag] {
			continue
		}
		add(fmt.Sprintf("required-group-%02d", i), "balancerTag", tag)
		delete(requiredGroups, tag)
		for _, raw := range group["selector"].([]any) {
			candidates[raw.(string)] = true
		}
		if fallback, ok := group["fallbackTag"].(string); ok && healthVPNOutbound(members[fallback]) {
			candidates[fallback] = true
		}
	}
	if len(requiredGroups) != 0 {
		return nil, nil, errors.New("unknown diagnostic group")
	}
	for tag := range required {
		candidates[tag] = true
	}
	if len(candidates) > 32 {
		return nil, nil, errors.New("too many diagnostic VPN exits")
	}
	if len(candidates) == 0 {
		return nil, nil, errors.New("no reachable diagnostic VPN exit")
	}
	exits := make([]string, 0, len(candidates))
	for tag := range candidates {
		exits = append(exits, tag)
	}
	slices.Sort(exits)
	for i, tag := range exits {
		prefix := healthWitnessPrefix
		if required[tag] {
			prefix = "required-exit-"
		}
		add(fmt.Sprintf("%s%02d", prefix, i), "outboundTag", tag)
	}
	return map[string]any{"auth": "password", "accounts": accounts, "udp": false}, added, nil
}

func multiGroupRequiredPaths(rules []any, inboundTags map[string]bool, members map[string]map[string]any) (groups, exits map[string]bool, err error) {
	groups, exits = map[string]bool{}, map[string]bool{}
	if len(inboundTags) == 1 && inboundTags[IsolatedProbeInboundTag] {
		inboundTags = map[string]bool{"socks": true}
	}
	unmatched := len(inboundTags)
	covered := make(map[string]bool, unmatched)
	for _, raw := range rules {
		rule := raw.(map[string]any)
		inbounds, _ := rule["inboundTag"].([]any)
		reachable := len(inbounds) == 0 && unmatched > 0
		for _, raw := range inbounds {
			inbound, _ := raw.(string)
			reachable = reachable || inboundTags[inbound] && !covered[inbound]
		}
		if !reachable {
			continue
		}
		if group, ok := rule["balancerTag"].(string); ok {
			groups[group] = true
		}
		tag, _ := rule["outboundTag"].(string)
		if tag == "proxy" || strings.HasPrefix(tag, "broray-profile-out-") || strings.HasPrefix(tag, "xray-profile-out-") {
			if members[tag]["protocol"] != "blackhole" {
				if !healthVPNOutbound(members[tag]) {
					return nil, nil, errors.New("invalid explicit diagnostic VPN exit")
				}
				exits[tag] = true
			}
		}
		// A generated rule with only a type, inbound scope and target matches
		// all traffic from those inputs. Other conditions can leave the default reachable.
		if len(rule) == 3 && rule["type"] == "field" && (tag != "" || rule["balancerTag"] != nil) {
			for _, raw := range inbounds {
				inbound, _ := raw.(string)
				if _, present := inboundTags[inbound]; present && !covered[inbound] {
					covered[inbound] = true
					unmatched--
				}
			}
		}
	}
	if unmatched > 0 && members["proxy"]["protocol"] != "blackhole" {
		if !healthVPNOutbound(members["proxy"]) {
			return nil, nil, errors.New("invalid default diagnostic VPN exit")
		}
		exits["proxy"] = true
	}
	return groups, exits, nil
}
