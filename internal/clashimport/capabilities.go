package clashimport

import (
	"encoding/base64"
	"net/netip"
	"net/url"
	"sort"
	"strings"

	"github.com/BROadmin/broray/internal/xrayimport"
)

func directFields(typ string) []string {
	keys := []string{"name", "type", "server", "port", "udp", "ip-version", "tfo", "mptcp", "interface-name", "routing-mark"}
	switch typ {
	case "vless":
		keys = append(keys, "uuid", "encryption", "flow", "packet-encoding", "xudp", "packet-addr")
	case "vmess":
		keys = append(keys, "uuid", "cipher", "alterId", "packet-encoding", "xudp", "packet-addr", "global-padding", "authenticated-length")
	case "trojan":
		keys = append(keys, "password")
	case "hysteria2":
		keys = append(keys, "password", "up", "down", "bbr-profile", "ports", "hop-interval", "obfs", "obfs-password",
			"obfs-min-packet-size", "obfs-max-packet-size", "initial-stream-receive-window", "max-stream-receive-window",
			"initial-connection-receive-window", "max-connection-receive-window", "handshake-timeout", "cwnd", "udp-mtu")
	case "ss":
		keys = append(keys, "cipher", "password", "udp-over-tcp", "udp-over-tcp-version")
	case "http":
		keys = append(keys, "username", "password", "headers")
	case "socks5":
		keys = append(keys, "username", "password")
	}
	return append(keys, "tls", "servername", "sni", "client-fingerprint", "fingerprint", "name-cert-verify", "certificate", "private-key", "alpn", "skip-cert-verify", "ech-opts", "reality-opts", "network", "ws-opts", "grpc-opts", "xhttp-opts", "http-upgrade-opts", "http-opts", "mkcp-opts")
}

// capabilityProjection is a validation projection, never an executable result.
// Every removed field has a named disposition; errors in the remaining direct
// mapping are propagated unchanged. The caller retains the complete source.
func capabilityProjection(typ string, source map[string]any, checks xrayimport.Checks) (map[string]any, *CapabilityError) {
	p := without(source)
	capability := &CapabilityError{Kind: "conversion-unimplemented"}
	add := func(path, kind string) {
		capability.Fields = append(capability.Fields, path)
		priority := map[string]int{"conversion-unimplemented": 0, "core-unsupported": 1, "core-removed": 2}
		if priority[kind] > priority[capability.Kind] {
			capability.Kind = kind
		}
	}
	validateCapabilityFields(typ, source, checks)
	if typ == "ss" {
		capability.PluginMuxMismatch = ssPluginWithUnsupportedMux(source, checks)
		method := stringField(source, "cipher", "")
		if !inList(method, "aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305", "2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305") {
			kind := "core-unsupported"
			add("cipher", kind)
			// Source credentials were checked above. These values exist only
			// to validate independent fields; the projection is never emitted.
			p["cipher"], p["password"] = "aes-128-gcm", "validation-only"
		}
	}
	fields := directFields(typ)
	vmessXUDP := compatibleVMessXUDP(typ, source)
	for key := range source {
		direct := inList(key, fields...)
		switch key {
		case "client-fingerprint":
			if typ == "ss" && source["plugin"] == "v2ray-plugin" {
				options := objectField(source, "plugin-opts")
				if options["tls"] == true && options["v2ray-http-upgrade"] == true {
					// Mihomo does not pass this root hint to the v2ray plugin.
					// Keep it in the source envelope, outside the validation-only projection.
					direct = false
				}
			}
		case "packet-encoding":
			direct = direct && (vmessXUDP || compatibleVLESSXUDP(typ, source) || compatibleVisionUDP443Family(typ, source))
		case "xudp", "packet-addr":
			direct = direct && (vmessXUDP || compatibleVisionUDP443Family(typ, source) || compatibleVLESSCarrierXUDP(typ, source) ||
				compatiblePlainVLESSDefaultXUDP(typ, source) || compatibleXHTTPDefaultEncoder(source) && compatibleVLESSXUDP(typ, source))
		case "global-padding", "authenticated-length":
			// Xray's VMess AEAD always enables global padding.
			direct = vmessXUDP && source["global-padding"] == true &&
				inList(stringField(source, "cipher", "auto"), "auto", "aes-128-gcm", "chacha20-poly1305")
		case "handshake-timeout", "cwnd":
			direct = direct && isInt(source[key], 0, 0)
		case "up", "down":
			if typ == "hysteria2" {
				_, exact := hysteriaBandwidth(stringField(source, key, ""))
				direct = direct && exact
			}
		case "udp-mtu":
			// Mihomo 1.19.35 normalizes a zero MTU to 1197. These
			// spellings select the same source behavior as omission.
			direct = direct && (isInt(source[key], 0, 0) || isInt(source[key], 1197, 1197))
		case "udp-over-tcp", "udp-over-tcp-version":
			// A valid version is inert in Mihomo unless UoT is enabled.
			// The kcptun plugin forces it on regardless of the user flag.
			direct = direct && source["udp-over-tcp"] != true && source["plugin"] != "kcptun"
		}
		if direct {
			continue
		}
		kind := "conversion-unimplemented"
		switch key {
		case "shadow-tls-opts", "restls-opts", "jls-opts", "mekya-opts", "tlsmirror-opts", "smux", "ss-opts":
			kind = "core-unsupported"
		case "up", "down":
			if typ == "hysteria2" {
				kind = "core-unsupported"
			}
		case "plugin", "plugin-opts":
			if inList(stringField(source, "plugin", ""), "obfs", "shadow-tls", "restls", "jls", "kcptun") {
				kind = "core-unsupported"
			}
		case "packet-addr":
			if source[key] == true {
				kind = "core-unsupported"
			}
		case "packet-encoding":
			if inList(stringField(source, key, ""), "packet", "packetaddr") {
				kind = "core-unsupported"
			}
		}
		add(key, kind)
		delete(p, key)
	}
	if typ == "vless" && p["network"] == "xhttp" && p["tls"] != true && has(p, "alpn") && !compatiblePlainHTTP1XHTTP(source) {
		add("alpn", "conversion-unimplemented")
		delete(p, "alpn")
	}
	version := stringField(p, "ip-version", "")
	literalPreference := false
	if typ == "hysteria2" || typ == "trojan" {
		address, _ := netip.ParseAddr(stringField(p, "server", ""))
		if address.Is4In6() && address.Zone() == "" {
			// Mihomo classifies IPv4-mapped addresses by their embedded IPv4 family.
			address = address.Unmap()
		}
		literal := literalMatchesIPVersion(address, "dual")
		literalPreference = literal && (typ == "hysteria2" ||
			p["udp"] == true && inList(stringField(p, "network", "tcp"), "tcp", "ws", "grpc"))
		if literal && inList(version, "ipv4", "ipv6") && !literalMatchesIPVersion(address, version) {
			// Xray's forced DNS policy does not reject an opposite-family literal.
			add("ip-version", "conversion-unimplemented")
			capability.AddressFamilyConflict = true
			delete(p, "ip-version")
		}
	}
	// The verified VMess REALITY XUDP profile accepts a named or literal endpoint.
	vmessRealityPreference := vmessXUDP && has(source, "reality-opts")
	if inList(version, "ipv4-prefer", "ipv6-prefer") &&
		!literalPreference && !vmessRealityPreference && !compatibleVLESSIPPreference(typ, p) {
		add("ip-version", "conversion-unimplemented")
		capability.AddressPreferenceMismatch = typ == "vless" && namedXHTTPH2BrowserPreference(source, version)
		delete(p, "ip-version")
	}
	xhttp := objectField(p, "xhttp-opts")
	if address := namedHTTP2LiteralHTTP3(p); literalMatchesIPVersion(address, "dual") {
		// Xray's forced DNS family does not cover the numeric QUIC destination.
		conflictingLiteral := inList(version, "ipv4", "ipv6") && !literalMatchesIPVersion(address, version)
		unverifiedECHPolicy := inList(version, "", "dual") && xhttpHasActiveECH(p, objectField(xhttp, "download-settings"))
		if conflictingLiteral || unverifiedECHPolicy {
			add("ip-version", "conversion-unimplemented")
			capability.AddressFamilyConflict = conflictingLiteral
			// Validate the other fields with the numeric destination's family.
			p["ip-version"] = "ipv6"
			if address.Is4() {
				p["ip-version"] = "ipv4"
			}
		}
	}
	if inList(version, "ipv4", "ipv6") {
		up, down := literalQUICXHTTPAddresses(p, xhttp)
		if up.IsValid() && (!literalMatchesIPVersion(up, version) || !literalMatchesIPVersion(down, version)) {
			// With numeric endpoints, Xray's DNS family policy cannot block an address of the other family.
			add("ip-version", "conversion-unimplemented")
			capability.AddressFamilyConflict = true
			delete(p, "ip-version")
		}
	}
	if p["skip-cert-verify"] == true {
		add("skip-cert-verify", "core-removed")
		delete(p, "skip-cert-verify")
	}
	if ech := objectField(p, "ech-opts"); ech["enable"] == true && stringField(ech, "config", "") == "" {
		add("ech-opts", "conversion-unimplemented")
		delete(p, "ech-opts")
	}
	if objectField(p, "ech-opts")["enable"] == true && has(p, "reality-opts") {
		add("ech-opts", "conversion-unimplemented")
		delete(p, "ech-opts")
	}
	cert, _ := p["certificate"].(string)
	key, _ := p["private-key"].(string)
	if cert != "" && key != "" && !strings.Contains(cert, "BEGIN") && !strings.Contains(key, "BEGIN") {
		add("certificate", "conversion-unimplemented")
		add("private-key", "conversion-unimplemented")
		delete(p, "certificate")
		delete(p, "private-key")
	}
	if network := stringField(p, "network", "tcp"); inList(network, "h2", "mekya", "tlsmirror") {
		need(inList(typ, "vless", "vmess"))
		add("network", "core-unsupported")
		p["network"] = "tcp"
	}
	for block, mapped := range map[string][]string{
		"grpc-opts": {"grpc-service-name", "grpc-user-agent"},
		"ws-opts":   {"path", "headers", "v2ray-http-upgrade"},
		"mkcp-opts": {"mtu", "tti", "uplink-capacity", "downlink-capacity", "seed", "header"},
	} {
		if !has(p, block) {
			continue
		}
		o := objectField(p, block)
		if block == "grpc-opts" && inList(typ, "vless", "vmess", "trojan") {
			if typ == "trojan" && p["network"] == "grpc" {
				if _, ok := mihomoGRPCService(p); !ok {
					mapped = []string{"grpc-user-agent"}
					capability.GRPCServicePathMismatch = true
				}
			}
			// Positive keepalive intervals differ when only the PING acknowledgement is lost.
			if stringFieldNumber(o, "ping-interval", -1) == 0 {
				mapped = append(mapped, "ping-interval")
			}
			// The Mihomo adapters share a pool that reuses its transport at a cap of one.
			// The all-zero tuple is normalized to the same pool.
			maxConnections := stringFieldNumber(o, "max-connections", 0)
			if maxConnections == 1 || maxConnections == 0 &&
				stringFieldNumber(o, "min-streams", 0) == 0 && stringFieldNumber(o, "max-streams", 0) == 0 {
				mapped = append(mapped, "max-connections", "min-streams", "max-streams")
			}
		}
		if block == "ws-opts" {
			earlyFields := []string{"max-early-data", "early-data-header-name", "v2ray-http-upgrade-fast-open"}
			if compatibleWSEarlyData(o) {
				mapped = append(mapped, earlyFields...)
			} else if !compatibleWSEarlyData(without(o, earlyFields...)) {
				mapped = []string{"headers", "v2ray-http-upgrade"}
			}
		}
		clean := without(o)
		for k := range o {
			if inList(k, mapped...) {
				continue
			}
			kind := "conversion-unimplemented"
			if block == "mkcp-opts" {
				kind = "core-unsupported"
			}
			add(block+"."+k, kind)
			delete(clean, k)
		}
		p[block] = clean
	}
	if x := objectField(p, "xhttp-opts"); x["download-settings"] != nil {
		converted, err := convertNode(downloadProxy(p), checks, true)
		need(err == nil)
		if converted.Unavailable != nil {
			add("xhttp-opts.download-settings", converted.Capability.Kind)
			p["xhttp-opts"] = without(x, "download-settings")
		}
	}
	if len(capability.Fields) == 0 {
		return p, nil
	}
	sort.Strings(capability.Fields)
	return p, capability
}

func compatibleVMessXUDP(typ string, p map[string]any) bool {
	if typ != "vmess" || p["udp"] != true {
		return false
	}
	encoding := stringField(p, "packet-encoding", "")
	if !inList(encoding, "", "xudp", "packet", "packetaddr") || (encoding != "xudp" && p["xudp"] != true) {
		return false
	}
	// An active Mihomo XUDP selector takes precedence over PacketAddr.
	network := stringField(p, "network", "tcp")
	tls := p["tls"] == true
	reality := has(p, "reality-opts")
	if !reality && ((network == "tcp" && !tls) || (network == "ws" && tls)) {
		return true
	}
	server := stringField(p, "server", "")
	address, err := netip.ParseAddr(server)
	family := stringField(p, "ip-version", "dual")
	namedFamily := inList(family, "ipv4", "ipv6") ||
		(reality && inList(family, "ipv4-prefer", "ipv6-prefer"))
	if strings.HasPrefix(server, "[") || err == nil && !literalMatchesIPVersion(address, family) ||
		err != nil && !namedFamily {
		return false
	}
	fingerprint := stringField(p, "client-fingerprint", "")
	simpleTrust := objectField(p, "ech-opts")["enable"] != true && !has(p, "certificate") && !has(p, "private-key") && !has(p, "name-cert-verify")
	if reality {
		if !tls || fingerprint != "chrome" || has(p, "alpn") || !simpleTrust ||
			objectField(p, "reality-opts")["support-x25519mlkem768"] != true {
			return false
		}
		_, validService := mihomoGRPCService(p)
		return network == "tcp" || (network == "grpc" && validService)
	}
	// The verified browser profiles retain their effective ALPN on RAW and gRPC.
	verifiedTLS := inList(fingerprint, "chrome", "firefox", "safari", "edge", "ios") &&
		compatibleBrowserTLSALPN(p["alpn"]) && simpleTrust
	switch network {
	case "tcp":
		return verifiedTLS
	case "ws":
		return compatibleWSOptionsDefaultXUDP(objectField(p, "ws-opts"), true)
	case "grpc":
		_, validService := mihomoGRPCService(p)
		return validService && (!tls || verifiedTLS)
	}
	return false
}

func compatibleVLESSXUDP(typ string, p map[string]any) bool {
	if typ != "vless" || p["udp"] != true || stringField(p, "flow", "") != "" {
		return false
	}
	if compatibleVLESSCarrierXUDP(typ, p) || compatiblePlainVLESSDefaultXUDP(typ, p) {
		return true
	}
	explicit := p["packet-encoding"] == "xudp"
	if explicit && compatibleVLESSStream(typ, p) {
		return true
	}
	if compatibleWSSStaticECHDefaultXUDP(p) {
		return true
	}
	if p["network"] != "xhttp" || !explicit && !compatibleXHTTPDefaultEncoder(p) {
		return false
	}
	xhttp := objectField(p, "xhttp-opts")
	if has(p, "reality-opts") {
		return compatibleRealityXHTTP(p, xhttp)
	}
	if p["tls"] != true {
		return compatiblePlainHTTP1XHTTP(p) || !has(xhttp, "download-settings") && !has(p, "alpn")
	}
	return compatibleTLSXHTTPXUDP(p, xhttp)
}

func compatibleWSSStaticECHDefaultXUDP(p map[string]any) bool {
	if p["network"] != "ws" || p["tls"] != true || has(p, "reality-opts") ||
		has(p, "packet-encoding") || has(p, "xudp") || has(p, "packet-addr") ||
		!inList(stringField(p, "encryption", ""), "", "none") {
		return false
	}
	address, err := netip.ParseAddr(stringField(p, "server", ""))
	ech := objectField(p, "ech-opts")
	if err != nil || !literalMatchesIPVersion(address, stringField(p, "ip-version", "dual")) ||
		ech["enable"] != true || stringField(ech, "config", "") == "" ||
		stringField(ech, "query-server-name", "") != "" || testedXHTTPALPN(p["alpn"]) != "h1" ||
		stringField(p, "client-fingerprint", "") != "" || stringField(p, "fingerprint", "") == "" ||
		has(p, "certificate") || has(p, "private-key") || has(p, "name-cert-verify") {
		return false
	}
	ws := objectField(p, "ws-opts")
	name := stringField(p, "servername", "")
	headers := objectField(ws, "headers")
	return name != "" && len(headers) == 1 && headers["Host"] == name && ws["v2ray-http-upgrade"] != true &&
		stringFieldNumber(ws, "max-early-data", 0) > 0 && compatibleWSEarlyData(ws)
}

func compatibleXHTTPDefaultEncoder(p map[string]any) bool {
	if p["type"] != "vless" || p["network"] != "xhttp" || p["udp"] != true || !mihomoVLESSEffectiveXUDP(p) ||
		stringField(p, "flow", "") != "" || !inList(stringField(p, "encryption", ""), "", "none") {
		return false
	}
	xhttp := objectField(p, "xhttp-opts")
	down := objectField(xhttp, "download-settings")
	if xhttpHasActiveECH(p, down) {
		for _, leg := range []map[string]any{p, down} {
			ech := objectField(leg, "ech-opts")
			if ech["enable"] == true && stringField(ech, "config", "") == "" {
				return false
			}
		}
		address, _ := literalQUICXHTTPAddresses(p, xhttp)
		return StrictXHTTPNamedHTTP2LiteralHTTP3(p) || preferredXHTTPDefaultEncoder(p, xhttp) ||
			address.IsValid() && compatibleTLSXHTTPXUDP(p, xhttp)
	}
	if preferredXHTTPDefaultEncoder(p, xhttp) || StrictXHTTPNamedHTTP2LiteralHTTP3(p) {
		return true
	}
	if compatibleXHTTPH2Profiles(p, xhttp) {
		return true
	}
	if address, _ := literalQUICXHTTPAddresses(p, xhttp); address.IsValid() && compatibleTLSXHTTPXUDP(p, xhttp) {
		return true
	}
	fingerprint := stringField(p, "client-fingerprint", "")
	if fingerprint != "" && !has(p, "reality-opts") {
		return false
	}
	if has(xhttp, "download-settings") {
		if stringField(down, "client-fingerprint", fingerprint) != fingerprint {
			return false
		}
		upALPN, downALPN := testedXHTTPALPN(p["alpn"]), testedXHTTPALPN(down["alpn"])
		if has(down, "alpn") && upALPN != downALPN &&
			(p["tls"] != true || has(p, "reality-opts") || !inList(stringField(p, "ip-version", ""), "ipv4", "ipv6") ||
				!inList(upALPN, "default", "h2", "h2-http1") || !inList(downALPN, "default", "h2", "h2-http1")) {
			return false
		}
	}
	if namedStrictXHTTPTCP(p) {
		return true
	}
	host := stringField(p, "server", "")
	address, _ := netip.ParseAddr(host)
	version := stringField(p, "ip-version", "dual")
	if !literalMatchesIPVersion(address, version) {
		return false
	}
	if !has(xhttp, "download-settings") {
		return true
	}
	downAddress, _ := netip.ParseAddr(stringField(down, "server", host))
	return literalMatchesIPVersion(downAddress, version) && address.Is4() == downAddress.Is4()
}

func xhttpHasActiveECH(up, down map[string]any) bool {
	return objectField(up, "ech-opts")["enable"] == true || objectField(down, "ech-opts")["enable"] == true
}

// literalQUICXHTTPAddresses returns the verified numeric endpoints for XHTTP over TLS with a QUIC leg.
// A single leg occupies both return values so strict family checks can treat both layouts uniformly.
func literalQUICXHTTPAddresses(p, xhttp map[string]any) (netip.Addr, netip.Addr) {
	fingerprint := stringField(p, "client-fingerprint", "")
	if p["type"] != "vless" || p["network"] != "xhttp" || p["tls"] != true || stringField(p, "flow", "") != "" ||
		has(p, "reality-opts") || !inList(fingerprint, "", "chrome") {
		return netip.Addr{}, netip.Addr{}
	}
	host := stringField(p, "server", "")
	address, _ := netip.ParseAddr(host)
	if !literalMatchesIPVersion(address, "dual") {
		return netip.Addr{}, netip.Addr{}
	}
	upALPN := testedXHTTPALPN(p["alpn"])
	if !has(xhttp, "download-settings") {
		if upALPN == "h3" {
			return address, address
		}
		return netip.Addr{}, netip.Addr{}
	}
	down := objectField(xhttp, "download-settings")
	if has(down, "tls") && down["tls"] != true || has(down, "reality-opts") ||
		stringField(down, "client-fingerprint", fingerprint) != fingerprint {
		return netip.Addr{}, netip.Addr{}
	}
	downALPN := upALPN
	if has(down, "alpn") {
		downALPN = testedXHTTPALPN(down["alpn"])
	}
	if !inList(upALPN, "h2", "h3") || !inList(downALPN, "h2", "h3") || upALPN != "h3" && downALPN != "h3" {
		return netip.Addr{}, netip.Addr{}
	}
	downAddress, _ := netip.ParseAddr(stringField(down, "server", host))
	if !literalMatchesIPVersion(downAddress, "dual") {
		return netip.Addr{}, netip.Addr{}
	}
	return address, downAddress
}

func preferredXHTTPDefaultEncoder(p, xhttp map[string]any) bool {
	if p["tls"] != true || has(p, "reality-opts") || !inList(stringField(p, "ip-version", ""), "ipv4-prefer", "ipv6-prefer") {
		return false
	}
	down := objectField(xhttp, "download-settings")
	name := stringField(p, "server", "")
	upALPN, downALPN := testedXHTTPALPN(p["alpn"]), testedXHTTPALPN(down["alpn"])
	switch {
	case upALPN == "h2" && downALPN == "h3":
	case upALPN == "h3" && downALPN == "h2":
		name = stringField(down, "server", name)
	default:
		return false
	}
	_, err := netip.ParseAddr(name)
	return err != nil && name != "" && !strings.ContainsAny(name, ":[]") && compatibleTLSXHTTPXUDP(p, xhttp)
}

// StrictXHTTPNamedHTTP2LiteralHTTP3 recognizes the verified split XHTTP topology.
// The chosen family applies to DNS for HTTP/2 and must match the HTTP/3 literal.
func StrictXHTTPNamedHTTP2LiteralHTTP3(p map[string]any) bool {
	version := stringField(p, "ip-version", "")
	return inList(version, "ipv4", "ipv6") && literalMatchesIPVersion(namedHTTP2LiteralHTTP3(p), version)
}

func namedHTTP2LiteralHTTP3(p map[string]any) netip.Addr {
	if p["type"] != "vless" || p["network"] != "xhttp" || p["tls"] != true || has(p, "reality-opts") {
		return netip.Addr{}
	}
	down := objectField(objectField(p, "xhttp-opts"), "download-settings")
	fingerprint := stringField(p, "client-fingerprint", "")
	if has(down, "tls") && down["tls"] != true || has(down, "reality-opts") ||
		stringField(down, "client-fingerprint", fingerprint) != fingerprint ||
		fingerprint != "" && (fingerprint != "chrome" || !xhttpHasActiveECH(p, down)) {
		return netip.Addr{}
	}
	name := stringField(p, "server", "")
	literal := stringField(down, "server", name)
	upALPN, downALPN := testedXHTTPALPN(p["alpn"]), testedXHTTPALPN(down["alpn"])
	switch {
	case upALPN == "h2" && downALPN == "h3":
	case upALPN == "h3" && downALPN == "h2":
		name, literal = literal, name
	default:
		return netip.Addr{}
	}
	_, nameErr := netip.ParseAddr(name)
	if nameErr == nil || name == "" || strings.ContainsAny(name, ":[]") {
		return netip.Addr{}
	}
	address, _ := netip.ParseAddr(literal)
	return address
}

func namedStrictXHTTPTCP(p map[string]any) bool {
	return namedStrictXHTTPTCPFamily(p, stringField(p, "ip-version", ""))
}

func namedStrictXHTTPTCPFamily(p map[string]any, version string) bool {
	if !inList(version, "ipv4", "ipv6") {
		return false
	}
	alpn := testedXHTTPALPN(p["alpn"])
	if !inList(alpn, "default", "h1", "h2", "h2-http1") || p["tls"] != true && alpn != "h1" {
		return false
	}
	host := stringField(p, "server", "")
	down := objectField(objectField(p, "xhttp-opts"), "download-settings")
	hasName := false
	for _, endpoint := range []string{host, stringField(down, "server", host)} {
		address, _ := netip.ParseAddr(endpoint)
		if address.IsValid() {
			if !literalMatchesIPVersion(address, version) {
				return false
			}
			continue
		}
		if endpoint == "" || strings.ContainsAny(endpoint, ":[]") {
			return false
		}
		hasName = true
	}
	return hasName
}

func compatiblePlainVLESSDefaultXUDP(typ string, p map[string]any) bool {
	if !compatibleVLESSStream(typ, p) || p["udp"] != true || !mihomoVLESSEffectiveXUDP(p) ||
		!inList(stringField(p, "encryption", ""), "", "none") || objectField(p, "ech-opts")["enable"] == true {
		return false
	}
	fingerprint := stringField(p, "client-fingerprint", "")
	websocket := p["network"] == "ws"
	if websocket {
		ws := objectField(p, "ws-opts")
		extra := fingerprint != "" || has(ws, "headers") || stringFieldNumber(ws, "max-early-data", 0) > 0 ||
			strings.ContainsAny(stringField(ws, "path", ""), "?#")
		if ws["v2ray-http-upgrade-fast-open"] == true || extra && !compatibleWSOptionsDefaultXUDP(ws, p["tls"] == true) {
			return false
		}
	}
	version := stringField(p, "ip-version", "")
	host := stringField(p, "server", "")
	address, err := netip.ParseAddr(host)
	reality := has(p, "reality-opts")
	if err == nil {
		if version == "" {
			version = "dual"
		}
		if !literalMatchesIPVersion(address, version) {
			return false
		}
	} else if strings.HasPrefix(host, "[") || p["tls"] != true || reality || !inList(version, "ipv4", "ipv6") {
		// Named servers require a verified family policy. In particular,
		// Mihomo's default dual-stack dial is not Xray's system dialer.
		return false
	}
	if reality {
		return !websocket && p["tls"] == true && fingerprint == "chrome" && !has(p, "alpn") &&
			objectField(p, "reality-opts")["support-x25519mlkem768"] == true
	}
	alpn := testedXHTTPALPN(p["alpn"])
	if fingerprint == "" {
		return alpn == "default" || p["tls"] == true && alpn == "h1"
	}
	return p["tls"] == true && inList(fingerprint, "chrome", "firefox", "safari", "edge", "ios") &&
		compatibleBrowserTLSALPN(p["alpn"]) &&
		!has(p, "certificate") && !has(p, "private-key") && !has(p, "name-cert-verify")
}

// These ALPN spellings preserve the observed browser profile on the verified
// Mihomo VLESS RAW, WebSocket, gRPC and HTTPUpgrade TLS paths.
func compatibleBrowserTLSALPN(value any) bool {
	if inList(testedXHTTPALPN(value), "default", "h1", "h2", "h3", "h2-http1") {
		return true
	}
	list, _ := value.([]any)
	return len(list) == 2 && list[0] == "http/1.1" && list[1] == "h2"
}

func compatibleVLESSCarrierXUDP(typ string, p map[string]any) bool {
	if typ != "vless" || p["udp"] != true || !mihomoVLESSEffectiveXUDP(p) ||
		stringField(p, "flow", "") != "" || !inList(stringField(p, "encryption", ""), "", "none") ||
		objectField(p, "ech-opts")["enable"] == true {
		return false
	}
	grpc := p["network"] == "grpc"
	upgrade := p["network"] == "ws" && objectField(p, "ws-opts")["v2ray-http-upgrade"] == true
	if !grpc && !upgrade {
		return false
	}
	if grpc {
		if _, ok := mihomoGRPCService(p); !ok {
			return false
		}
	}
	host := stringField(p, "server", "")
	address, err := netip.ParseAddr(host)
	if strings.HasPrefix(host, "[") || err == nil && !literalMatchesIPVersion(address, "dual") {
		return false
	}
	version := stringField(p, "ip-version", "")
	switch version {
	case "", "dual":
		if err != nil {
			// No exact equivalent for Mihomo's dual-stack dialing of names.
			return false
		}
	case "ipv4", "ipv6":
		if err == nil && !literalMatchesIPVersion(address, version) {
			return false
		}
	case "ipv4-prefer", "ipv6-prefer":
	default:
		return false
	}
	fingerprint := stringField(p, "client-fingerprint", "")
	if has(p, "reality-opts") {
		return grpc && p["tls"] == true && fingerprint == "chrome" && !has(p, "alpn") &&
			objectField(p, "reality-opts")["support-x25519mlkem768"] == true
	}
	alpn := testedXHTTPALPN(p["alpn"])
	simpleTrust := !has(p, "certificate") && !has(p, "private-key") && !has(p, "name-cert-verify")
	if fingerprint != "" {
		// The TLS profiles match with numeric addresses or strict DNS families.
		// A preferred DNS family can dial differently in the source.
		if p["tls"] != true || !inList(fingerprint, "chrome", "firefox", "safari", "edge", "ios") ||
			err != nil && !inList(version, "ipv4", "ipv6") || !simpleTrust {
			return false
		}
	}
	if p["tls"] != true {
		return alpn == "default"
	}
	if grpc {
		if inList(alpn, "default", "h2") {
			return true
		}
		// Mihomo gRPC constructs its own ALPN list. These spellings produce
		// the same ClientHello and traffic as its default on verified TLS.
		return fingerprint != "" && compatibleBrowserTLSALPN(p["alpn"])
	}
	if fingerprint != "" {
		return compatibleBrowserTLSALPN(p["alpn"]) && compatibleWSEarlyData(objectField(p, "ws-opts"))
	}
	return alpn == "default" || alpn == "h1"
}

// PacketAddr has distinct wire semantics. Mihomo's default uses XUDP even
// with xudp=false when packet-addr is inactive.
func mihomoVLESSEffectiveXUDP(p map[string]any) bool {
	return inList(stringField(p, "packet-encoding", ""), "", "xudp") &&
		(p["packet-addr"] != true || p["xudp"] == true)
}

func mihomoGRPCService(p map[string]any) (string, bool) {
	return MihomoGRPCServiceName(stringField(objectField(p, "grpc-opts"), "grpc-service-name", ""))
}

// MihomoGRPCServiceName returns the verified equivalent single-stream service.
// Mihomo sends custom method paths without Xray's per-segment escaping.
func MihomoGRPCServiceName(service string) (string, bool) {
	if service == "" {
		return "GunService", true
	}
	if !strings.Contains(service, "/") {
		return service, url.PathEscape(service) == service
	}
	path, absolute := strings.CutPrefix(service, "/")
	segments := strings.Split(path, "/")
	if len(segments) < 2 {
		return "", false
	}
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "$&:=@") ||
			url.PathEscape(segment) != segment {
			return "", false
		}
	}
	if absolute {
		return service, true
	}
	return "/" + service + "/Tun", true
}

func compatiblePlainHTTP1XHTTP(p map[string]any) bool {
	if p["type"] != "vless" || p["network"] != "xhttp" || p["tls"] == true || has(p, "reality-opts") ||
		stringField(p, "flow", "") != "" || !inList(stringField(p, "encryption", ""), "", "none") ||
		p["packet-encoding"] != "xudp" && !compatibleXHTTPDefaultEncoder(p) || testedXHTTPALPN(p["alpn"]) != "h1" {
		return false
	}
	xhttp := objectField(p, "xhttp-opts")
	mode := stringField(xhttp, "mode", "auto")
	if !inList(mode, "auto", "packet-up") {
		return false
	}
	if !has(xhttp, "download-settings") {
		return true
	}
	down := objectField(xhttp, "download-settings")
	return down["tls"] != true && !has(down, "reality-opts") &&
		(!has(down, "alpn") || testedXHTTPALPN(down["alpn"]) == "h1")
}

func compatibleTLSXHTTPXUDP(p, xhttp map[string]any) bool {
	if compatibleXHTTPH2Profiles(p, xhttp) {
		return true
	}
	mode := stringField(xhttp, "mode", "auto")
	alpn := testedXHTTPALPN(p["alpn"])
	fingerprint := stringField(p, "client-fingerprint", "")
	if !inList(mode, "auto", "stream-one", "stream-up", "packet-up") || alpn == "" ||
		alpn == "h1" && !inList(mode, "auto", "packet-up") || !inList(fingerprint, "", "chrome") {
		return false
	}
	if !has(xhttp, "download-settings") {
		if alpn != "h3" || !has(p, "ip-version") {
			return true
		}
		address, _ := netip.ParseAddr(stringField(p, "server", ""))
		return literalMatchesIPVersion(address, stringField(p, "ip-version", ""))
	}
	down := objectField(xhttp, "download-settings")
	if mode == "stream-one" || has(down, "reality-opts") || has(down, "tls") && down["tls"] != true {
		return false
	}
	downALPN := alpn
	if has(down, "alpn") {
		downALPN = testedXHTTPALPN(down["alpn"])
	}
	downFingerprint := stringField(down, "client-fingerprint", fingerprint)
	if alpn == "h3" || downALPN == "h3" {
		if StrictXHTTPNamedHTTP2LiteralHTTP3(p) {
			return true
		}
		server := stringField(p, "server", "")
		uploadAddress, upErr := netip.ParseAddr(server)
		downloadAddress, downErr := netip.ParseAddr(stringField(down, "server", server))
		if !inList(alpn, "h2", "h3") || !inList(downALPN, "h2", "h3") || downFingerprint != fingerprint {
			return false
		}
		version := stringField(p, "ip-version", "")
		if upErr != nil || downErr != nil {
			if !inList(version, "ipv4-prefer", "ipv6-prefer") {
				return false
			}
			// Happy Eyeballs applies to the named TCP destination. QUIC
			// uses its separately specified numeric destination.
			if alpn == "h2" && downALPN == "h3" {
				return upErr != nil && literalMatchesIPVersion(downloadAddress, version)
			}
			return alpn == "h3" && downALPN == "h2" && downErr != nil &&
				literalMatchesIPVersion(uploadAddress, version)
		}
		if !has(p, "ip-version") {
			return true
		}
		return literalMatchesIPVersion(uploadAddress, version) && literalMatchesIPVersion(downloadAddress, version)
	}
	// An explicitly HTTP/1.1 leg was verified only with HTTP/1.1 on both legs.
	compatibleALPN := downALPN == alpn || !inList(downALPN, "", "h1") && alpn != "h1"
	return compatibleALPN && inList(downFingerprint, "", "chrome")
}

func compatibleXHTTPH2Profiles(p, xhttp map[string]any) bool {
	if !compatibleXHTTPH2ProfileSettings(p, xhttp) {
		return false
	}
	if namedStrictXHTTPTCP(p) {
		return true
	}
	version := stringField(p, "ip-version", "dual")
	up, down := literalXHTTPEndpoints(p, xhttp)
	return literalMatchesIPVersion(up, version) && literalMatchesIPVersion(down, version)
}

func namedXHTTPH2BrowserPreference(p map[string]any, version string) bool {
	if p["network"] != "xhttp" || p["udp"] != true || stringField(p, "flow", "") != "" || !mihomoVLESSEffectiveXUDP(p) {
		return false
	}
	xhttp := objectField(p, "xhttp-opts")
	down := objectField(xhttp, "download-settings")
	if !has(xhttp, "download-settings") || xhttp["mode"] != "packet-up" || !compatibleXHTTPH2ProfileSettings(p, xhttp) ||
		!namedStrictXHTTPTCPFamily(p, strings.TrimSuffix(version, "-prefer")) {
		return false
	}
	upProfile := stringField(p, "client-fingerprint", "")
	downProfile := stringField(down, "client-fingerprint", upProfile)
	upHost := stringField(p, "server", "")
	_, upErr := netip.ParseAddr(upHost)
	_, downErr := netip.ParseAddr(stringField(down, "server", upHost))
	// Both default and grouped Xray dialing diverged from Mihomo on these named pairs.
	return upErr != nil && downErr != nil && inList(upProfile, "firefox", "chrome") && inList(downProfile, "firefox", "chrome")
}

func verifiedXHTTPH2BrowserProfile(profile string) bool {
	return inList(profile, "firefox", "safari", "edge", "ios")
}

func mixedXHTTPH2ChromeProfile(upload, download string) bool {
	return upload == "chrome" && verifiedXHTTPH2BrowserProfile(download) ||
		download == "chrome" && verifiedXHTTPH2BrowserProfile(upload)
}

func conflictingXHTTPH2LiteralFamily(p, xhttp map[string]any, version string) bool {
	up, down := literalXHTTPEndpoints(p, xhttp)
	if up.IsValid() {
		return !literalMatchesIPVersion(up, version) || !literalMatchesIPVersion(down, version)
	}
	download := objectField(xhttp, "download-settings")
	upProfile := stringField(p, "client-fingerprint", "")
	if !mixedXHTTPH2ChromeProfile(upProfile, stringField(download, "client-fingerprint", upProfile)) {
		return false
	}
	opposite := "ipv6"
	if version == "ipv6" {
		opposite = "ipv4"
	}
	if !namedStrictXHTTPTCPFamily(p, opposite) {
		return false
	}
	// This named layout matches the opposite family only when its numeric leg does.
	host := stringField(p, "server", "")
	up, _ = netip.ParseAddr(host)
	down, _ = netip.ParseAddr(stringField(download, "server", host))
	return literalMatchesIPVersion(up, opposite) || literalMatchesIPVersion(down, opposite)
}

// These uTLS profiles were compared on the wire with explicit HTTP/2.
func compatibleXHTTPH2ProfileSettings(p, xhttp map[string]any) bool {
	mode := stringField(xhttp, "mode", "auto")
	profile := stringField(p, "client-fingerprint", "")
	if p["tls"] != true || has(p, "reality-opts") || !inList(stringField(p, "encryption", ""), "", "none") ||
		testedXHTTPALPN(p["alpn"]) != "h2" || !inList(mode, "auto", "stream-one", "stream-up", "packet-up") {
		return false
	}
	down := objectField(xhttp, "download-settings")
	if xhttpHasActiveECH(p, down) {
		return false
	}
	if !has(xhttp, "download-settings") {
		return verifiedXHTTPH2BrowserProfile(profile)
	}
	downProfile := stringField(down, "client-fingerprint", profile)
	return mode != "stream-one" && !has(down, "reality-opts") &&
		(!has(down, "tls") || down["tls"] == true) && (!has(down, "alpn") || testedXHTTPALPN(down["alpn"]) == "h2") &&
		(verifiedXHTTPH2BrowserProfile(profile) && verifiedXHTTPH2BrowserProfile(downProfile) ||
			mixedXHTTPH2ChromeProfile(profile, downProfile))
}

// A single leg occupies both return values for family validation.
func literalXHTTPEndpoints(p, xhttp map[string]any) (netip.Addr, netip.Addr) {
	host := stringField(p, "server", "")
	up, _ := netip.ParseAddr(host)
	down, _ := netip.ParseAddr(stringField(objectField(xhttp, "download-settings"), "server", host))
	if !literalMatchesIPVersion(up, "dual") || !literalMatchesIPVersion(down, "dual") {
		return netip.Addr{}, netip.Addr{}
	}
	return up, down
}

func literalMatchesIPVersion(address netip.Addr, version string) bool {
	if !address.IsValid() || address.Is4In6() || address.Zone() != "" {
		return false
	}
	switch version {
	case "ipv4":
		return address.Is4()
	case "ipv6":
		return address.Is6()
	case "dual", "ipv4-prefer", "ipv6-prefer":
		// Both cores use the literal regardless of the DNS preference.
		return true
	default:
		return false
	}
}

func testedXHTTPALPN(value any) string {
	alpn, ok := value.([]any)
	switch {
	case value == nil || ok && len(alpn) == 0:
		return "default"
	case len(alpn) == 1 && alpn[0] == "h2":
		return "h2"
	case len(alpn) == 1 && alpn[0] == "http/1.1":
		return "h1"
	case len(alpn) == 1 && alpn[0] == "h3":
		return "h3"
	case len(alpn) == 2 && alpn[0] == "h2" && alpn[1] == "http/1.1":
		return "h2-http1"
	default:
		return ""
	}
}

func compatibleRealityXHTTP(p, xhttp map[string]any) bool {
	mode := stringField(xhttp, "mode", "auto")
	alpn := testedXHTTPALPN(p["alpn"])
	if p["tls"] != true || !inList(alpn, "h2", "default") || !inList(mode, "auto", "stream-one", "stream-up", "packet-up") ||
		stringField(p, "client-fingerprint", "") != "chrome" ||
		objectField(p, "reality-opts")["support-x25519mlkem768"] != true ||
		objectField(p, "ech-opts")["enable"] == true {
		return false
	}
	if !has(xhttp, "download-settings") {
		return true
	}
	down := objectField(xhttp, "download-settings")
	return mode != "stream-one" && (!has(down, "tls") || down["tls"] == true) &&
		(!has(down, "alpn") || testedXHTTPALPN(down["alpn"]) == alpn) &&
		stringField(down, "client-fingerprint", "chrome") == "chrome" &&
		!has(down, "reality-opts") && !has(down, "servername") && !has(down, "ech-opts")
}

func compatibleVLESSStream(typ string, p map[string]any) bool {
	return typ == "vless" && stringField(p, "flow", "") == "" &&
		inList(stringField(p, "network", "tcp"), "tcp", "ws") &&
		objectField(p, "ws-opts")["v2ray-http-upgrade"] != true
}

func compatibleVisionUDP443Family(typ string, p map[string]any) bool {
	version := stringField(p, "ip-version", "")
	flow := stringField(p, "flow", "")
	if typ != "vless" || stringField(p, "network", "tcp") != "tcp" ||
		!inList(flow, "xtls-rprx-vision", "xtls-rprx-vision-udp443") || p["udp"] != true || p["tls"] != true ||
		!inList(version, "", "dual", "ipv4", "ipv6", "ipv4-prefer", "ipv6-prefer") ||
		!mihomoVLESSEffectiveXUDP(p) ||
		!inList(stringField(p, "encryption", ""), "", "none") || objectField(p, "ech-opts")["enable"] == true {
		return false
	}
	host := stringField(p, "server", "")
	address, err := netip.ParseAddr(host)
	if flow == "xtls-rprx-vision" {
		// Mihomo's default family policy differs from Xray's system dialer
		// when the server is a name.
		if strings.HasPrefix(host, "[") {
			return false
		}
		if (version == "" || err == nil) && !literalMatchesIPVersion(address, "dual") {
			return false
		}
	}
	if strings.HasPrefix(host, "[") && !inList(version, "ipv4-prefer", "ipv6-prefer") {
		// A bracketed literal must not enter the newly supported DNS-name path.
		return false
	}
	// Strict DNS strategies cannot enforce the family of an IP literal.
	if err == nil && inList(version, "ipv4", "ipv6") && !literalMatchesIPVersion(address, version) {
		return false
	}
	// ForceIP without Happy Eyeballs does not guarantee failover for a DNS name.
	if version == "dual" && !literalMatchesIPVersion(address, version) {
		return false
	}
	// The native UDP/443 flow uses XUDP without an outer Mux.
	fingerprint := stringField(p, "client-fingerprint", "")
	if has(p, "reality-opts") {
		return fingerprint == "chrome" && !has(p, "alpn") &&
			objectField(p, "reality-opts")["support-x25519mlkem768"] == true
	}
	return fingerprint == "" && testedXHTTPALPN(p["alpn"]) == "default"
}

func compatibleVLESSIPPreference(typ string, p map[string]any) bool {
	if compatibleVLESSStream(typ, p) || compatibleVisionUDP443Family(typ, p) || compatibleVLESSCarrierXUDP(typ, p) {
		return true
	}
	if typ != "vless" || stringField(p, "flow", "") != "" || p["network"] != "xhttp" {
		return false
	}
	if p["tls"] != true {
		return compatiblePlainHTTP1XHTTP(p)
	}
	xhttp := objectField(p, "xhttp-opts")
	if has(p, "reality-opts") {
		return compatibleRealityXHTTP(p, xhttp)
	}
	return compatibleTLSXHTTPXUDP(p, xhttp)
}

func validateCapabilityFields(typ string, p map[string]any, checks xrayimport.Checks) {
	if typ == "ss" {
		validateShadowsocksSource(p)
	}
	if typ == "hysteria2" {
		validateHysteriaSource(p)
	}
	enum(p, "ip-version", "dual", "ipv4", "ipv6", "ipv4-prefer", "ipv6-prefer")
	validateSourceSecurity(p, checks)
	if has(p, "smux") {
		o := objectField(p, "smux")
		enum(o, "protocol", "", "smux", "yamux", "h2mux")
		for _, k := range []string{"max-connections", "min-streams", "max-streams"} {
			integerBounds(o, k, 0, 2147483647)
		}
		if has(o, "brutal-opts") {
			b := objectField(o, "brutal-opts")
			for _, k := range []string{"up", "down"} {
				sourceBandwidth(stringField(b, k, ""), b["enabled"] == true)
			}
		}
	}
	if has(p, "grpc-opts") {
		o := objectField(p, "grpc-opts")
		for _, k := range []string{"ping-interval", "max-connections", "min-streams", "max-streams"} {
			integerBounds(o, k, 0, 2147483647)
		}
		singleTransport := p["network"] == "grpc" && inList(typ, "vless", "vmess", "trojan") &&
			stringFieldNumber(o, "max-connections", 0) == 1
		if !singleTransport && stringFieldNumber(o, "max-streams", 0) > 0 {
			need(stringFieldNumber(o, "min-streams", 0) <= stringFieldNumber(o, "max-streams", 0))
		}
	}
	if has(p, "ws-opts") {
		integerBounds(objectField(p, "ws-opts"), "max-early-data", 0, 2147483647)
	}
	if has(p, "mkcp-opts") {
		o := objectField(p, "mkcp-opts")
		for _, k := range []string{"read-buffer", "write-buffer"} {
			integerBounds(o, k, 0, 4294967295)
		}
	}
	if has(p, "h2-opts") {
		need(stringField(p, "network", "") == "h2")
	}
	if has(p, "ech-opts") {
		o := objectField(p, "ech-opts")
		if s := stringField(o, "config", ""); o["enable"] == true && s != "" {
			_, err := base64.StdEncoding.DecodeString(s)
			need(err == nil)
		}
	}
	if has(p, "ss-opts") {
		o := objectField(p, "ss-opts")
		if o["enabled"] == true {
			requireText(o, "password")
			enum(o, "method", "aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305")
			need(has(o, "method"))
		}
	}
	if typ == "ss" && has(p, "plugin") {
		plugin := stringField(p, "plugin", "")
		o := objectField(p, "plugin-opts")
		switch plugin {
		case "obfs":
			enum(o, "mode", "http", "tls")
			need(has(o, "mode"))
		case "v2ray-plugin":
			need(stringField(o, "mode", "") == "websocket")
		case "gost-plugin":
			enum(o, "mode", "", "websocket", "ws", "http", "http2", "quic")
		case "shadow-tls":
			integerBounds(o, "version", 0, 3)
		case "kcptun":
			for _, k := range []string{"mtu", "sndwnd", "rcvwnd", "datashard", "parityshard", "conn", "keepalive"} {
				integerBounds(o, k, 0, 2147483647)
			}
		}
		validateSourceSecurity(o, checks)
	}
	for _, block := range []string{"shadow-tls-opts", "restls-opts", "jls-opts"} {
		if has(p, block) {
			o := objectField(p, block)
			validateSourceSecurity(o, checks)
			if block == "shadow-tls-opts" {
				integerBounds(o, "version", 0, 3)
			}
		}
	}
	if x := objectField(p, "xhttp-opts"); x["download-settings"] != nil {
		need(stringField(p, "network", "tcp") == "xhttp" && stringField(x, "mode", "auto") != "stream-one")
		d := obj(x["download-settings"])
		integerBounds(d, "port", 1, 65535)
		if has(d, "server") && d["server"] != nil {
			requireText(d, "server")
		}
		validateSourceSecurity(d, checks)
		if d["reuse-settings"] != nil {
			// Reuse the actual mapped range validator rather than accepting a
			// structurally valid but contradictory XMUX pair in a disabled node.
			xx := xhttpSettings(map[string]any{"reuse-settings": d["reuse-settings"]})
			out := map[string]any{"protocol": "vless", "settings": map[string]any{"address": "validation.invalid", "port": 443, "id": "00000000-0000-4000-8000-000000000357", "encryption": "none"}, "streamSettings": map[string]any{"network": "xhttp", "security": "none", "xhttpSettings": xx}}
			_, err := xrayimport.ConvertOutbound(map[string]any{}, out, 1, false, checks)
			need(err == nil)
		}
	}
}
