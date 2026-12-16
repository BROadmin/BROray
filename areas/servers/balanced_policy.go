package servers

import (
	"strconv"
	"strings"
)

func balancedDNSStrategy(value any) (string, *ParseError) {
	dns, err := nativeObject(value, "dns", "queryStrategy")
	if err != nil {
		return "", err
	}
	switch strings.ToLower(asString(dns["queryStrategy"])) {
	case "useip", "use_ip", "use-ip":
		return "UseIP", nil
	case "useip4", "useipv4", "use_ip4", "use_ipv4", "use_ip_v4", "use-ip4", "use-ipv4", "use-ip-v4":
		return "UseIPv4", nil
	case "useip6", "useipv6", "use_ip6", "use_ipv6", "use_ip_v6", "use-ip6", "use-ipv6", "use-ip-v6":
		return "UseIPv6", nil
	case "usesys", "usesystem", "use_sys", "use_system", "use-sys", "use-system":
		return "UseSystem", nil
	default:
		return "", nativeError("dns.queryStrategy")
	}
}

func balancedAccountPolicy(value any, accounts, levelsWithoutUplink map[uint64]bool) (map[string]any, *ParseError) {
	const path = "policy.levels"
	policy, err := nativeObject(value, "policy", "levels")
	if err != nil {
		return nil, err
	}
	levels, ok := policy["levels"].(map[string]any)
	if !ok || len(levels) == 0 {
		return nil, nativeError(path)
	}
	for _, key := range sortedKeys(levels) {
		field := path + "." + key
		level, parseErr := strconv.ParseUint(key, 10, 32)
		if parseErr != nil || key != strconv.FormatUint(level, 10) || !accounts[level] {
			return nil, nativeError(field)
		}
		config, err := nativeObject(levels[key], field, "connIdle", "uplinkOnly", "downlinkOnly")
		if err != nil {
			return nil, err
		}
		if len(config) == 0 {
			return nil, nativeError(field + ".connIdle")
		}
		for _, timeout := range sortedKeys(config) {
			if timeout == "uplinkOnly" && levelsWithoutUplink[level] {
				return nil, nativeError(field + "." + timeout)
			}
			if _, ok := freshUnsigned(config[timeout], 32); !ok {
				return nil, nativeError(field + "." + timeout)
			}
		}
	}
	return policy, nil
}
