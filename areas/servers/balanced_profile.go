package servers

import (
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BROadmin/broray/internal/xrayimport"
	"github.com/BROadmin/broray/modules/routepolicy"
)

const BalancedProfileProtocol = "xray-profile"
const balancedProfileCore = "26.11.9"
const balancedProfileWarning = "Применяются выходы и правила профиля Xray. Системный DNS, вход SOCKS и служебные настройки задаёт BROray."

var profileTag = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

type balancedProfileConfig struct {
	outbounds    []any
	routing      map[string]any
	observerName string
	observer     map[string]any
	policy       map[string]any
	dnsStrategy  string
	udp          bool
}

func ParseBalancedProfile(input map[string]any, id string, source map[string]any) (Record, error) {
	record, err := parseBalancedProfile(input, id, source)
	if err != nil {
		return nil, err
	}
	return record, nil
}

func parseBalancedProfile(input map[string]any, id string, source map[string]any) (Record, *ParseError) {
	if err := nativeKeys(input, "profile", "remarks", "meta", "log", "inbounds", "outbounds", "routing", "observatory", "burstObservatory", "policy", "dns"); err != nil {
		return nil, err
	}
	name := asString(input["remarks"])
	if has(input, "remarks") && (strings.TrimSpace(name) != name || name == "" || len(name) > 160 || !textValue(name)) {
		return nil, nativeError("profile.remarks")
	}
	stored := Record{"outbounds": input["outbounds"], "routing": input["routing"]}
	for _, key := range []string{"inbounds", "observatory", "burstObservatory", "policy", "dns"} {
		if has(input, key) {
			stored[key] = input[key]
		}
	}
	if name != "" {
		stored["remarks"] = name
	}
	if source == nil {
		source = map[string]any{"type": "manual"}
	}
	recordName := name
	if recordName == "" {
		recordName = "Профиль Xray"
	}
	record := Record{"schemaVersion": 2, "id": id, "name": recordName, "source": cloneSource(source),
		"protocol": BalancedProfileProtocol, "network": "balanced", "security": "none",
		"sourceFormat": "xray-balanced-json", "balancedProfile": normalize(stored)}
	addNativeImportWarning(record, balancedProfileWarning)
	if raw, present := input["meta"]; present {
		meta, err := nativeObject(raw, "profile.meta", "serverDescription")
		if err != nil {
			return nil, err
		}
		if value, exists := meta["serverDescription"]; exists {
			if !xrayimport.ValidServerDescription(value) {
				return nil, nativeError("profile.meta.serverDescription")
			}
			record["serverDescription"] = value
		}
	}
	compiled, err := validateBalancedProfile(record)
	if err != nil {
		return nil, err
	}
	if compiled.policy != nil {
		addNativeImportWarning(record, "Тайм-аут бездействия применяется к указанным уровням учётных записей VLESS в этом профиле.")
	}
	if compiled.dnsStrategy != "" && compiled.dnsStrategy != "UseIP" {
		addNativeImportWarning(record, "Профиль ограничивает семейства адресов при запросах DNS из Xray. Применение недоступно при действующих правилах BROray для прямого выхода или отбора по IP.")
	}
	groups, _ := get(compiled.routing, "balancers").([]any)
	if strategy := balancedProfileStrategies(groups); in(strategy, "roundRobin", "random", "leastPing", "leastLoad") {
		record["network"] = strategy
		if name == "" {
			record["name"] = recordName + " " + strategy
		}
	}
	return record, nil
}

func validateBalancedProfile(record Record) (balancedProfileConfig, *ParseError) {
	if err := validateID(asString(record["id"])); err != nil {
		return balancedProfileConfig{}, err
	}
	if record["protocol"] != BalancedProfileProtocol || !in(asString(record["network"]), "roundRobin", "random", "leastPing", "leastLoad", "balanced") || record["security"] != "none" ||
		!textValue(record["name"]) || asString(record["name"]) == "" || asString(get(record, "source", "type")) == "" {
		return balancedProfileConfig{}, nativeError("balancedProfile")
	}
	profile, err := nativeObject(record["balancedProfile"], "balancedProfile", "remarks", "inbounds", "outbounds", "routing", "observatory", "burstObservatory", "policy", "dns")
	if err != nil {
		return balancedProfileConfig{}, err
	}
	return compileBalancedProfile(profile)
}

func balancedProfileInbound(profile Record) (string, bool, *ParseError) {
	if !has(profile, "inbounds") {
		return "socks", true, nil
	}
	list, ok := profile["inbounds"].([]any)
	if !ok || len(list) != 1 {
		return "", false, nativeError("inbounds")
	}
	input, err := nativeObject(list[0], "inbounds.0", "tag", "protocol", "listen", "port", "settings")
	if err != nil {
		return "", false, err
	}
	tag := asString(input["tag"])
	if input["protocol"] != "socks" || !profileTag.MatchString(tag) {
		return "", false, nativeError("inbounds.0.protocol_or_tag")
	}
	udp := false // Xray's SOCKS inbound defaults to TCP when UDP is absent.
	if has(input, "settings") {
		settings, err := nativeObject(input["settings"], "inbounds.0.settings", "auth", "udp")
		if err != nil {
			return "", false, err
		}
		if has(settings, "auth") && settings["auth"] != "noauth" {
			return "", false, nativeError("inbounds.0.settings.auth")
		}
		if has(settings, "udp") {
			var ok bool
			udp, ok = settings["udp"].(bool)
			if !ok {
				return "", false, nativeError("inbounds.0.settings.udp")
			}
		}
	}
	return tag, udp, nil
}

func balancedProfileOutbound(value any, path string) (map[string]any, Record, *ParseError) {
	input, ok := value.(map[string]any)
	if !ok || !profileTag.MatchString(asString(input["tag"])) {
		return nil, nil, nativeError(path + ".tag")
	}
	if input["protocol"] == "blackhole" {
		if err := nativeKeys(input, path, "tag", "protocol"); err != nil {
			return nil, nil, err
		}
		return map[string]any{"protocol": "blackhole"}, nil, nil
	}
	parsed, err := xrayimport.ConvertOutbound(nil, input, 1, false, serverImportChecks())
	if field, ok := err.(*xrayimport.FieldError); ok && field.Field != "" {
		return nil, nil, nativeError(path + "." + field.Field)
	}
	if err != nil || len(parsed) != 1 || parsed[0].UnavailableSource != nil {
		return nil, nil, nativeError(path + ".endpoint")
	}
	node := parsed[0]
	var child Record
	if node.NativeOutbound != nil {
		child, err = ParseNativeOutbound(node.NativeOutbound, node.Name, "manual-profile-member", nil)
	} else {
		child, err = ParseLink(node.Link, "manual-profile-member", nil)
	}
	if err == nil && len(node.ClientFields) != 0 {
		child, err = ApplyClientFields(child, node.ClientFields)
	}
	if err != nil || requireConnectionSupport(child) != nil || !in(asString(child["protocol"]), "vless", "vmess", "trojan", "shadowsocks", "socks", "http", "wireguard", "hysteria", "hysteria2") || child["network"] == "xdrive" {
		return nil, nil, nativeError(path + ".endpoint")
	}
	out, err := Outbound(child)
	if err != nil {
		return nil, nil, nativeError(path + ".endpoint")
	}
	return out, child, nil
}

func balancedAccountPolicySupported(child Record, out map[string]any) bool {
	if get(child, "mux", "enabled") == true {
		return false
	}
	if child["protocol"] == "vless" {
		return true
	}
	if child["protocol"] == "vmess" {
		return balancedVMessPolicyTransport(out["streamSettings"])
	}
	if child["protocol"] == "trojan" {
		switch child["network"] {
		case "raw", "grpc":
			return in(asString(child["security"]), "tls", "reality")
		case "ws", "httpupgrade":
			return child["security"] == "tls"
		default:
			return false
		}
	}
	if child["protocol"] == "shadowsocks" {
		if child["network"] == "raw" && child["security"] == "none" {
			return !clientSS2022MetadataIgnored(child)
		}
		method := strings.ToLower(asString(child["method"]))
		if !in(method, "aes-128-gcm", "aead_aes_128_gcm", "aes-256-gcm", "aead_aes_256_gcm",
			"chacha20-poly1305", "aead_chacha20_poly1305", "chacha20-ietf-poly1305",
			"xchacha20-poly1305", "aead_xchacha20_poly1305", "xchacha20-ietf-poly1305") {
			return false
		}
		switch child["network"] {
		case "raw":
			return child["security"] == "tls"
		case "ws", "httpupgrade":
			return in(asString(child["security"]), "none", "tls")
		default:
			return false
		}
	}
	if child["network"] != "raw" {
		return false
	}
	switch child["protocol"] {
	case "socks", "http":
		// With no proxy user, Xray uses level 0 even if settings carry level metadata.
		if asString(child["username"]) == "" && child["proxyAccount"] != true {
			return false
		}
		if child["security"] == "none" {
			return true
		}
		if child["security"] != "tls" {
			return false
		}
		alpn := get(out, "streamSettings", "tlsSettings", "alpn")
		if child["protocol"] == "socks" {
			return alpn == nil
		}
		return balancedHTTPPolicyALPN(alpn)
	default:
		return false
	}
}

func balancedHTTPPolicyALPN(value any) bool {
	if value == nil {
		return true
	}
	protocols, ok := clientStringList(value)
	if !ok {
		return false
	}
	switch len(protocols) {
	case 1:
		return in(protocols[0], "http/1.1", "h2")
	case 2:
		return protocols[0] == "h2" && protocols[1] == "http/1.1"
	default:
		return false
	}
}

func balancedVMessPolicyTransport(stream any) bool {
	security := asString(get(stream, "security"))
	switch get(stream, "network") {
	case "raw", "grpc":
		return in(security, "none", "tls", "reality")
	case "ws", "httpupgrade", "kcp":
		return in(security, "none", "tls")
	case "xhttp":
		return balancedVMessXHTTPPolicyTransport(stream)
	default:
		return false
	}
}

func balancedVMessXHTTPPolicyTransport(stream any) bool {
	xhttp := get(stream, "xhttpSettings")
	mode := asString(get(xhttp, "mode"))
	if !in(mode, "auto", "packet-up", "stream-up", "stream-one") || !balancedVMessXHTTPPolicyAllowsLeg(stream) {
		return false
	}
	download := get(xhttp, "extra", "downloadSettings")
	if download == nil {
		return true
	}
	return mode != "stream-one" && balancedVMessXHTTPPolicyAllowsLeg(download)
}

func balancedVMessXHTTPPolicyAllowsLeg(stream any) bool {
	switch alt(get(stream, "security"), "none") {
	case "none":
		return true
	case "reality":
		fingerprint := asString(get(stream, "realitySettings", "fingerprint"))
		return in(fingerprint, "", "chrome", "hellochrome_133", "hellochrome_155")
	case "tls":
		return balancedVMessXHTTPPolicyAllowsALPN(get(stream, "tlsSettings", "alpn"))
	}
	return false
}

func balancedVMessXHTTPPolicyAllowsALPN(value any) bool {
	if value == nil {
		return true
	}
	alpn, ok := clientStringList(value)
	if !ok {
		return false
	}
	switch len(alpn) {
	case 0:
		return true
	case 1:
		return in(alpn[0], "http/1.1", "h2", "h3")
	default:
		seen := make(map[string]bool, len(alpn))
		for _, protocol := range alpn {
			if seen[protocol] || !in(protocol, "http/1.1", "h2", "h3") {
				return false
			}
			seen[protocol] = true
		}
		return seen["h2"]
	}
}

func compileBalancedProfile(profile Record) (result balancedProfileConfig, failure *ParseError) {
	inbound, udp, err := balancedProfileInbound(profile)
	if err != nil {
		return result, err
	}
	result.udp = udp
	if has(profile, "dns") {
		result.dnsStrategy, err = balancedDNSStrategy(profile["dns"])
		if err != nil {
			return result, err
		}
	}
	entries, ok := profile["outbounds"].([]any)
	if !ok || len(entries) < 2 || len(entries) > 32 {
		return result, nativeError("outbounds")
	}
	sorted := make([]string, len(entries))
	for i, entry := range entries {
		sorted[i] = asString(get(entry, "tag"))
	}
	sort.Strings(sorted)
	defaultTag := asString(get(entries[0], "tag"))
	defaultIsBlock := get(entries[0], "protocol") == "blackhole"
	tags := make(map[string]string, len(entries))
	accountLevels := map[uint64]bool{}
	levelsWithoutUplink := map[uint64]bool{}
	for i, entry := range entries {
		path := fmt.Sprintf("outbounds.%d", i)
		out, child, err := balancedProfileOutbound(entry, path)
		if err != nil {
			return result, err
		}
		level, _ := freshUnsigned(child["accountLevel"], 32)
		if level != 0 {
			allowed, seen := accountLevels[level]
			accountLevels[level] = (!seen || allowed) && balancedAccountPolicySupported(child, out)
			// A WebSocket Close ends both directions. Trojan gRPC still lacks a verified half-close.
			switch child["protocol"] {
			case "trojan":
				if in(asString(child["network"]), "ws", "grpc") {
					levelsWithoutUplink[level] = true
				}
			case "shadowsocks":
				if child["network"] == "ws" {
					levelsWithoutUplink[level] = true
				}
			}
		}
		original := asString(get(entry, "tag"))
		if tags[original] != "" {
			return result, nativeError(path + ".tag")
		}
		// Xray's selector sorts matching tags before applying roundRobin. The
		// generated names preserve that order around the required default tag.
		prefix := "broray-profile-out-"
		if !defaultIsBlock && original > defaultTag {
			prefix = "xray-profile-out-"
		}
		tag := fmt.Sprintf("%s%02d", prefix, sort.SearchStrings(sorted, original))
		if i == 0 {
			tag = "proxy"
		}
		tags[original], out["tag"] = tag, tag
		result.outbounds = append(result.outbounds, out)
	}
	if has(profile, "policy") {
		result.policy, err = balancedAccountPolicy(profile["policy"], accountLevels, levelsWithoutUplink)
		if err != nil {
			return result, err
		}
	}
	routing, err := nativeObject(profile["routing"], "routing", "domainStrategy", "rules", "balancers")
	if err != nil {
		return result, err
	}
	strategy := "AsIs"
	if has(routing, "domainStrategy") {
		strategy = asString(routing["domainStrategy"])
		if !in(strategy, "AsIs", "IPIfNonMatch", "IPOnDemand") {
			return result, nativeError("routing.domainStrategy")
		}
	}
	result.observerName, result.observer, err = balancedProfileObserver(profile, entries, result.outbounds, tags)
	if err != nil {
		return result, err
	}
	groups, names, err := balancedProfileGroups(routing["balancers"], entries, result.outbounds, tags, result.observer != nil)
	if err != nil {
		return result, err
	}
	rules, err := balancedProfileRules(routing["rules"], inbound, tags, names)
	if err != nil {
		return result, err
	}
	result.routing = map[string]any{"domainStrategy": strategy, "rules": rules, "balancers": groups}
	return result, nil
}

func balancedProfileStrategy(raw any, path string) (string, map[string]any, *ParseError) {
	if raw == nil {
		return "random", nil, nil
	}
	config, err := nativeObject(raw, path, "type", "settings")
	if err != nil {
		return "", nil, err
	}
	settings, settingsObject := config["settings"].(map[string]any)
	if config["settings"] != nil && !settingsObject {
		return "", nil, nativeError(path + ".settings")
	}
	typ, ok := config["type"].(string)
	if config["type"] != nil && !ok {
		return "", nil, nativeError(path + ".type")
	}
	switch strings.ToLower(typ) {
	case "", "random":
		typ = "random"
	case "roundrobin":
		typ = "roundRobin"
	case "leastping":
		typ = "leastPing"
	case "leastload":
		typ = "leastLoad"
	default:
		return "", nil, nativeError(path + ".type")
	}
	if typ != "leastLoad" && len(settings) != 0 {
		return "", nil, nativeError(path + ".settings")
	}
	return typ, settings, nil
}

func balancedProfileGroups(value any, entries, outbounds []any, tags map[string]string, observed bool) ([]any, map[string]string, *ParseError) {
	list, ok := value.([]any)
	if !ok || len(list) == 0 || len(list) > 16 {
		return nil, nil, nativeError("routing.balancers")
	}
	groups := make([]any, 0, len(list))
	names := make(map[string]string, len(list))
	for i, raw := range list {
		path := fmt.Sprintf("routing.balancers.%d", i)
		group, err := nativeObject(raw, path, "tag", "selector", "strategy", "fallbackTag")
		if err != nil {
			return nil, nil, err
		}
		original := asString(group["tag"])
		if !profileTag.MatchString(original) || names[original] != "" || tags[original] != "" {
			return nil, nil, nativeError(path + ".tag")
		}
		strategy, settings, err := balancedProfileStrategy(group["strategy"], path+".strategy")
		if err != nil {
			return nil, nil, err
		}
		measured := in(strategy, "leastPing", "leastLoad")
		if measured && !observed {
			return nil, nil, nativeError(path + ".strategy.observatory")
		}
		selectors, err := balancedProfileSelectors(group["selector"], path+".selector", entries, outbounds, tags)
		if err != nil {
			return nil, nil, err
		}
		fallback := tags[asString(group["fallbackTag"])]
		if has(group, "fallbackTag") && group["fallbackTag"] != "" && (fallback == "" || !observed) ||
			measured && fallback == "" && get(outbounds[0], "protocol") != "blackhole" {
			return nil, nil, nativeError(path + ".fallbackTag")
		}
		tag := fmt.Sprintf("%s%02d", routepolicy.ProfileBalancerPrefix, i)
		names[original] = tag
		compiledStrategy := map[string]any{"type": strategy}
		if len(settings) != 0 {
			compiledSettings, err := balancedLeastLoadSettings(settings, path+".strategy.settings", entries, tags)
			if err != nil {
				return nil, nil, err
			}
			compiledStrategy["settings"] = compiledSettings
		}
		rendered := map[string]any{"tag": tag, "selector": selectors, "strategy": compiledStrategy}
		if fallback != "" {
			rendered["fallbackTag"] = fallback
		}
		groups = append(groups, rendered)
	}
	return groups, names, nil
}

func balancedProfileSelectors(value any, path string, entries, outbounds []any, tags map[string]string) ([]string, *ParseError) {
	prefixes, ok := value.([]any)
	if !ok || len(prefixes) == 0 || len(prefixes) > len(entries) {
		return nil, nativeError(path)
	}
	selected := make(map[string]bool)
	for j, value := range prefixes {
		prefix := asString(value)
		matched := false
		if !profileTag.MatchString(prefix) {
			return nil, nativeError(fmt.Sprintf("%s.%d", path, j))
		}
		for i, entry := range entries {
			tag := asString(get(entry, "tag"))
			if strings.HasPrefix(tag, prefix) {
				if get(outbounds[i], "protocol") == "blackhole" {
					return nil, nativeError(fmt.Sprintf("%s.%d", path, j))
				}
				selected[tag], matched = true, true
			}
		}
		if !matched {
			return nil, nativeError(fmt.Sprintf("%s.%d", path, j))
		}
	}
	selectors := make([]string, 0, len(selected))
	for _, entry := range entries {
		tag := asString(get(entry, "tag"))
		if selected[tag] {
			selectors = append(selectors, tags[tag])
		}
	}
	return selectors, nil
}

func balancedProfileRules(value any, inbound string, tags, groups map[string]string) ([]any, *ParseError) {
	list, ok := value.([]any)
	if !ok || len(list) == 0 || len(list) > 128 {
		return nil, nativeError("routing.rules")
	}
	usedGroup := false
	rules := make([]any, 0, len(list))
	for i, raw := range list {
		path := fmt.Sprintf("routing.rules.%d", i)
		rule, err := nativeObject(raw, path, "type", "inboundTag", "outboundTag", "balancerTag", "network", "port", "ip", "domain")
		if err != nil {
			return nil, err
		}
		if has(rule, "type") && rule["type"] != "field" {
			return nil, nativeError(path + ".type")
		}
		if !has(rule, "inboundTag") && !has(rule, "network") && !has(rule, "port") && !has(rule, "ip") && !has(rule, "domain") {
			return nil, nativeError(path + ".condition")
		}
		if has(rule, "inboundTag") {
			scopes, ok := rule["inboundTag"].([]any)
			if !ok || len(scopes) != 1 || scopes[0] != inbound {
				return nil, nativeError(path + ".inboundTag")
			}
		}
		rendered := map[string]any{"type": "field", "inboundTag": []string{"socks"}}
		if has(rule, "balancerTag") {
			if has(rule, "outboundTag") {
				return nil, nativeError(path + ".outboundTag")
			}
			if tag := groups[asString(rule["balancerTag"])]; tag != "" {
				rendered["balancerTag"], usedGroup = tag, true
			} else {
				return nil, nativeError(path + ".balancerTag")
			}
		} else if tag := tags[asString(rule["outboundTag"])]; tag != "" {
			rendered["outboundTag"] = tag
		} else {
			return nil, nativeError(path + ".outboundTag")
		}
		for _, key := range []string{"network", "port", "ip", "domain"} {
			if value, ok := rule[key]; ok {
				if !validBalancedProfileMatcher(key, value) {
					return nil, nativeError(path + "." + key)
				}
				rendered[key] = value
			}
		}
		rules = append(rules, rendered)
	}
	if !usedGroup {
		return nil, nativeError("routing.rules.balancerTag")
	}
	return rules, nil
}

func validBalancedProfileMatcher(key string, value any) bool {
	switch key {
	case "network":
		return in(asString(value), "tcp", "udp", "tcp,udp", "udp,tcp")
	case "port":
		if n, ok := isInt(value); ok {
			return n > 0 && n <= 65535
		}
		ports := strings.Split(asString(value), ",")
		if len(ports) > 64 {
			return false
		}
		for _, port := range ports {
			lo, hi, ranged := strings.Cut(port, "-")
			first, err := strconv.ParseUint(lo, 10, 16)
			if err != nil || first == 0 {
				return false
			}
			if ranged {
				last, err := strconv.ParseUint(hi, 10, 16)
				if err != nil || last < first {
					return false
				}
			}
		}
		return true
	}
	list, ok := value.([]any)
	if !ok || len(list) == 0 || len(list) > 256 {
		return false
	}
	for _, entry := range list {
		s := asString(entry)
		if s == "" || len(s) > 256 || !textValue(s) || strings.TrimSpace(s) != s {
			return false
		}
		if key == "ip" {
			if address, err := netip.ParseAddr(s); err == nil && address.Zone() == "" {
				continue
			}
			if _, err := netip.ParsePrefix(s); err != nil {
				return false
			}
		} else if kind, content, found := strings.Cut(s, ":"); found {
			if content == "" || !in(kind, "domain", "full", "keyword", "regexp") {
				return false
			}
			if kind == "regexp" {
				if _, err := regexp.Compile(content); err != nil {
					return false
				}
			}
		}
	}
	return true
}

func balancedProfileStrategies(groups []any) string {
	var names []string
	seen := make(map[string]bool)
	for _, group := range groups {
		name, _, err := balancedProfileStrategy(get(group, "strategy"), "strategy")
		if err == nil && !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	return strings.Join(names, " + ")
}

func balancedProfileSummary(record Record) map[string]any {
	if record["protocol"] != BalancedProfileProtocol {
		return nil
	}
	ends, _ := get(record, "balancedProfile", "outbounds").([]any)
	rules, _ := get(record, "balancedProfile", "routing", "rules").([]any)
	groups, _ := get(record, "balancedProfile", "routing", "balancers").([]any)
	count := 0
	for _, out := range ends {
		if get(out, "protocol") != "blackhole" {
			count++
		}
	}
	summary := map[string]any{"strategy": balancedProfileStrategies(groups), "outboundCount": count, "balancerCount": len(groups), "ruleCount": len(rules)}
	for _, name := range []string{"observatory", "burstObservatory"} {
		if has(record["balancedProfile"], name) {
			summary["observer"] = name
		}
	}
	return summary
}

func balancedProfileDetails(record Record) map[string]any {
	summary := balancedProfileSummary(record)
	if summary == nil {
		return nil
	}
	config, err := validateBalancedProfile(record)
	if err != nil {
		return summary
	}
	observed, _ := config.observer["subjectSelector"].([]string)
	observedTargets := make(map[string]bool, len(observed))
	for _, target := range observed {
		observedTargets[target] = true
	}
	outboundProtocols := make(map[string]string, len(config.outbounds))
	for _, out := range config.outbounds {
		outboundProtocols[asString(get(out, "tag"))] = asString(get(out, "protocol"))
	}
	groups, _ := config.routing["balancers"].([]any)
	rows := make([]map[string]any, 0, len(groups))
	for i, group := range groups {
		candidates, _ := get(group, "selector").([]string)
		observedCount := 0
		for _, candidate := range candidates {
			if observedTargets[candidate] {
				observedCount++
			}
		}
		fallback := "none"
		if tag := asString(get(group, "fallbackTag")); tag != "" {
			fallback = "vpn"
			if outboundProtocols[tag] == "blackhole" {
				fallback = "blocked"
			}
		}
		rows = append(rows, map[string]any{
			"number": i + 1, "strategy": get(group, "strategy", "type"), "candidateCount": len(candidates),
			"observedCount": observedCount, "fallback": fallback,
		})
	}
	summary["groups"] = rows
	return summary
}
