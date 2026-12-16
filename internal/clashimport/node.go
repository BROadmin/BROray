// Package clashimport converts individual Mihomo server definitions without
// applying foreign routing, DNS, proxy groups or process configuration.
package clashimport

import (
	"fmt"
	"net/netip"
	"reflect"
	"strings"

	"github.com/BROadmin/broray/internal/clashschema"
	"github.com/BROadmin/broray/internal/xrayimport"
	"github.com/BROadmin/broray/internal/xrayschema"
)

// Input is private import state; the caller must apply ClientFields before
// using a Link. An Unavailable input must never produce a runnable outbound.
type Input struct {
	Link           string
	NativeOutbound map[string]any
	Name           string
	ClientFields   map[string]any
	Warnings       []string
	Unavailable    *clashschema.Node
	Capability     *CapabilityError
}

type CapabilityError struct {
	Kind                      string   `json:"kind"`
	Fields                    []string `json:"fields"`
	AddressFamilyConflict     bool     `json:"-"`
	AddressPreferenceMismatch bool     `json:"-"`
	PluginMuxMismatch         bool     `json:"-"`
	GRPCServicePathMismatch   bool     `json:"-"`
}

func (e *CapabilityError) Error() string { return "Clash client capability is unavailable" }

type FieldError struct{ Field string }

func (e *FieldError) Error() string {
	return "invalid or unmapped Clash client field: " + safeField(e.Field)
}

// ConvertNode checks the pinned source shape, then validates every mapped
// target field through the shared Xray importer. Structural validation by
// itself never establishes runtime capability.
func ConvertNode(source map[string]any, checks xrayimport.Checks) (input Input, err error) {
	return convertNode(source, checks, false)
}

func convertNode(source map[string]any, checks xrayimport.Checks, knownProjection bool) (input Input, err error) {
	field := "parameters"
	defer func() {
		if failure := recover(); failure != nil {
			if f, ok := failure.(fieldFailure); ok && f.field != "" {
				field += "." + f.field
			}
			input, err = Input{}, &FieldError{Field: safeField(field)}
		}
	}()
	node, err := clashschema.Parse(source)
	if err != nil {
		return Input{}, &FieldError{Field: "parameters"}
	}
	p := node.Fields
	typ := node.Type
	if !knownProjection && len(node.UnknownPaths) > 0 {
		known := node.KnownFields
		// Existing BROray aliases have an explicit validator below. Preserve
		// them in the validation projection rather than treating them as opaque.
		for _, alias := range directFields(typ) {
			if has(p, alias) && !has(known, alias) {
				known[alias] = p[alias]
			}
		}
		if !reflect.DeepEqual(known, p) {
			// Remove only declared-unknown fields for this validation pass.
			// Known unmapped fields remain and cannot be hidden by an extension.
			validated, err := convertNode(known, checks, true)
			if err != nil {
				return Input{}, err
			}
			capability := &CapabilityError{Kind: "unknown-extension", Fields: node.UnknownPaths}
			if validated.Capability != nil {
				capability.AddressFamilyConflict = validated.Capability.AddressFamilyConflict
				capability.AddressPreferenceMismatch = validated.Capability.AddressPreferenceMismatch
				capability.PluginMuxMismatch = validated.Capability.PluginMuxMismatch
				capability.GRPCServicePathMismatch = validated.Capability.GRPCServicePathMismatch
			}
			return Input{Unavailable: node, Capability: capability}, nil
		}
	}
	field = "type"
	if kind, remote := remoteBackends[typ]; remote {
		field = typ
		validateRemote(typ, p, checks)
		if typ == "masque" {
			return convertMasque(node, checks)
		}
		return Input{Unavailable: node, Capability: &CapabilityError{Kind: kind, Fields: []string{"type"}}}, nil
	}
	need(inList(typ, "vless", "vmess", "trojan", "ss", "http", "socks5", "hysteria2", "wireguard"))
	if version := stringField(p, "ip-version", ""); inList(version, "ipv4", "ipv6") {
		if compatibleVLESSStream(typ, p) {
			address, err := netip.ParseAddr(stringField(p, "server", ""))
			if err == nil && literalMatchesIPVersion(address, "dual") && !literalMatchesIPVersion(address, version) {
				// Xray's DNS strategy does not enforce the family of a literal.
				return Input{}, &FieldError{Field: "ip-version"}
			}
		}
		if typ == "vless" && p["network"] == "xhttp" && p["udp"] == true && stringField(p, "flow", "") == "" {
			xhttp := objectField(p, "xhttp-opts")
			if compatibleXHTTPH2ProfileSettings(p, xhttp) && conflictingXHTTPH2LiteralFamily(p, xhttp, version) {
				return Input{}, &FieldError{Field: "ip-version"}
			}
		}
	}
	if p["udp"] == false {
		// The source explicitly disables UDP. Removing the flag is only a
		// validation pass; returning that projection would broaden its policy.
		if _, err := convertNode(without(p, "udp"), checks, true); err != nil {
			return Input{}, err
		}
		return Input{Unavailable: node, Capability: &CapabilityError{Kind: "local-policy", Fields: []string{"udp"}}}, nil
	}
	if typ == "wireguard" {
		field = "wireguard"
		if has(p, "smux") {
			validateCapabilityFields(typ, p, checks)
			wireGuard(without(p, "smux"))
			return Input{Unavailable: node, Capability: &CapabilityError{Kind: "core-unsupported", Fields: []string{"smux"}}}, nil
		}
		// The WG parser retains the exact source as well as its typed semantic
		// extension model, including deliberate source-only capabilities.
		input.Link = wireGuard(source)
		return input, nil
	}
	field = "parameters"
	if typ == "ss" && mappedWSPlugin(p, checks) {
		validateCapabilityFields(typ, p, checks)
		prepared := wsPluginProxy(p)
		converted, err := convertNode(prepared, checks, true)
		if err != nil {
			return Input{}, err
		}
		if converted.Unavailable != nil {
			return Input{Unavailable: node, Capability: converted.Capability}, nil
		}
		return converted, nil
	}
	projection, capability := capabilityProjection(typ, p, checks)
	if capability != nil {
		// This is an explicit field disposition, not a catch-all fallback on
		// conversion failure. Credentials and all remaining known settings
		// still pass through the normal importer before source preservation.
		if _, err := convertNode(projection, checks, true); err != nil {
			return Input{}, err
		}
		return Input{Unavailable: node, Capability: capability}, nil
	}
	need(keysOnly(p, directFields(typ)...))
	port := p["port"]
	if typ == "hysteria2" {
		pool := stringField(p, "ports", "")
		// Limit runnable imports to Mihomo's 28 terms. Archived unavailable
		// nodes can still be checked through the validation-only projection.
		if !knownProjection && strings.Count(pool, ",")+strings.Count(pool, "/") >= 28 {
			return Input{}, &FieldError{Field: "ports"}
		}
		port = hysteriaBasePort(p)
	}
	need(textValue(p["name"]) && textValue(p["server"]) && p["server"] != "" && isInt(port, 1, 65535))
	if has(p, "udp") {
		_, ok := p["udp"].(bool)
		need(ok)
	}
	s := map[string]any{"address": p["server"], "port": port}
	proto := typ
	switch typ {
	case "vless":
		s["id"] = p["uuid"]
		for _, k := range []string{"encryption", "flow"} {
			if has(p, k) {
				s[k] = p[k]
			}
		}
		if s["flow"] == "xtls-rprx-vision" && compatibleVisionUDP443Family(typ, p) {
			// The suffix preserves UDP/443 and stays local to the Xray client.
			s["flow"] = "xtls-rprx-vision-udp443"
		}
	case "vmess":
		s["id"], s["security"] = p["uuid"], stringField(p, "cipher", "auto")
		if has(p, "alterId") {
			s["alterId"] = p["alterId"]
		}
		if p["authenticated-length"] == true {
			s["experiments"] = "AuthenticatedLength"
		}
	case "ss":
		proto, s["method"], s["password"] = "shadowsocks", p["cipher"], p["password"]
		if s["method"] == "xchacha20-ietf-poly1305" {
			s["method"] = "xchacha20-poly1305"
		}
	case "trojan":
		s["password"] = p["password"]
	case "http", "socks5":
		if typ == "socks5" {
			proto = "socks"
		}
		s["user"], s["pass"] = stringField(p, "username", ""), stringField(p, "password", "")
		if has(p, "headers") {
			s["headers"] = p["headers"]
		}
	case "hysteria2":
		proto, s["version"] = "hysteria", 2
	}
	st := map[string]any{"network": stringField(p, "network", "tcp"), "security": "none"}
	netw := st["network"].(string)
	vmessXUDP := compatibleVMessXUDP(typ, p)
	field = "network"
	need(inList(netw, "tcp", "ws", "grpc", "xhttp", "httpupgrade", "http", "mkcp", "kcp"))
	field = "transport"
	for opt, n := range map[string]string{"ws-opts": "ws", "grpc-opts": "grpc", "xhttp-opts": "xhttp", "http-upgrade-opts": "httpupgrade", "http-opts": "http", "mkcp-opts": "mkcp"} {
		if has(p, opt) {
			need(netw == n || n == "mkcp" && netw == "kcp")
		}
	}
	switch netw {
	case "ws":
		field = "ws-opts"
		o := mappedWSOptions(objectField(p, "ws-opts"))
		if has(o, "v2ray-http-upgrade") {
			_, ok := o["v2ray-http-upgrade"].(bool)
			need(ok)
		}
		if o["v2ray-http-upgrade"] == true {
			st["network"], st["httpupgradeSettings"] = "httpupgrade", without(o, "v2ray-http-upgrade")
		} else {
			st["wsSettings"] = without(o, "v2ray-http-upgrade")
		}
	case "grpc":
		field = "grpc-opts"
		o := objectField(p, "grpc-opts")
		need(keysOnly(o, "grpc-service-name", "grpc-user-agent", "ping-interval", "max-connections", "min-streams", "max-streams"))
		// The capability check admits pool settings that select the source default.
		// Xray's ordinary gRPC settings already select its default transport.
		grpc := mappedFields(o, map[string]string{
			"grpc-service-name": "serviceName", "grpc-user-agent": "user_agent",
		})
		if interval, ok := o["ping-interval"]; ok && typ == "vless" {
			grpc["idle_timeout"] = interval
		}
		if typ == "trojan" || vmessXUDP || compatibleVLESSCarrierXUDP(typ, p) {
			service, ok := mihomoGRPCService(p)
			need(ok)
			grpc["serviceName"] = service
		}
		st["grpcSettings"] = grpc

	case "httpupgrade":
		field = "http-upgrade-opts"
		o := objectField(p, "http-upgrade-opts")
		need(keysOnly(o, "path", "host", "headers"))
		st["httpupgradeSettings"] = o
	case "http":
		field = "http-opts"
		need(inList(typ, "vless", "vmess"))
		o := objectField(p, "http-opts")
		need(keysOnly(o, "method", "path", "headers"))
		st["network"] = "raw"
		st["rawSettings"] = map[string]any{"header": map[string]any{"type": "http", "request": o}}
	case "mkcp", "kcp":
		field = "mkcp-opts"
		need(typ == "vmess")
		o := objectField(p, "mkcp-opts")
		need(keysOnly(o, "mtu", "tti", "uplink-capacity", "downlink-capacity", "seed", "header"))
		k := mappedFields(o, map[string]string{"mtu": "mtu", "tti": "tti", "uplink-capacity": "uplinkCapacity", "downlink-capacity": "downlinkCapacity", "seed": "seed"})
		if has(o, "header") {
			k["header"] = map[string]any{"type": o["header"]}
		}
		st["network"], st["kcpSettings"] = "kcp", k
	case "xhttp":
		field = "xhttp-opts"
		st["xhttpSettings"] = xhttpSettings(without(objectField(p, "xhttp-opts"), "download-settings"))
	}
	field = "socket"
	socket := mappedFields(p, map[string]string{"tfo": "tcpFastOpen", "mptcp": "tcpMptcp", "interface-name": "interface", "routing-mark": "mark"})
	namedTrojan := false
	if typ == "trojan" {
		address, _ := netip.ParseAddr(strings.Trim(stringField(p, "server", ""), "[]"))
		namedTrojan = !address.IsValid()
	}
	strictTrojan := namedTrojan && inList(stringField(p, "ip-version", ""), "ipv4", "ipv6") &&
		p["tfo"] != true && !has(p, "interface-name") && !has(p, "routing-mark")
	orderedTrojanReality := strictTrojan && inList(netw, "tcp", "grpc") && p["udp"] == true &&
		p["client-fingerprint"] == "chrome" &&
		objectField(p, "reality-opts")["support-x25519mlkem768"] == true
	orderedTrojan := orderedTrojanReality || strictTrojan && inList(netw, "tcp", "ws", "grpc") && !has(p, "reality-opts")
	if has(p, "ip-version") {
		preference := stringField(p, "ip-version", "")
		switch preference {
		case "ipv4-prefer", "ipv6-prefer":
			if typ == "hysteria2" || typ == "trojan" {
				// Capability validation admits only numeric endpoints for these protocols.
				// The source preference has no DNS lookup to influence.
				break
			}
			// Resolve both families so a failed connection can still fall back.
			socket["domainStrategy"] = "ForceIP"
			socket["happyEyeballs"] = map[string]any{
				"tryDelayMs": 300, "prioritizeIPv6": preference == "ipv6-prefer",
				"interleave": 1, "maxConcurrentTry": 2,
			}
		default:
			strategy, ok := map[string]string{"dual": "ForceIP", "ipv4": "ForceIPv4", "ipv6": "ForceIPv6"}[preference]
			need(ok)
			socket["domainStrategy"] = strategy
			// Active Fast Open can report a connection before the first write.
			// Keep its existing dial mode and leave local socket bindings alone.
			if orderedTrojan || compatibleXHTTPDefaultEncoder(p) && (namedStrictXHTTPTCP(p) || StrictXHTTPNamedHTTP2LiteralHTTP3(p)) && compatibleVLESSXUDP(typ, p) {
				// With one in-flight TCP attempt, try the next address after a failure.
				// A forced family without Happy Eyeballs dials a single address.
				socket["happyEyeballs"] = map[string]any{"tryDelayMs": 1, "interleave": 1, "maxConcurrentTry": 1}
			}
		}
	}
	if len(socket) > 0 {
		st["sockopt"] = socket
	}
	field = "tls"
	mtls := configureTLS(p, typ, st)
	if typ == "vmess" && netw == "ws" && st["security"] == "tls" {
		settings := "wsSettings"
		if st["network"] == "httpupgrade" {
			settings = "httpupgradeSettings"
		}
		setMihomoDefaultTLSHost(obj(st[settings]), stringField(p, "server", ""))
	}
	xudp := compatibleVLESSXUDP(typ, p)
	profile := stringField(p, "client-fingerprint", "")
	if (vmessXUDP || orderedTrojanReality) && st["security"] == "reality" {
		obj(st["realitySettings"])["fingerprint"] = "hellochrome_133"
	}
	if vmessXUDP && st["security"] == "tls" && inList(netw, "tcp", "grpc") {
		tlsSettings := obj(st["tlsSettings"])
		if profile == "chrome" {
			tlsSettings["fingerprint"] = "hellochrome_133"
		}
		if netw == "grpc" {
			// The gRPC transport requires h2. The browser keeps its advertised ALPN.
			tlsSettings["alpn"] = []any{"h2"}
		} else if testedXHTTPALPN(p["alpn"]) == "h1" {
			// Xray's RAW transport would override the browser's ALPN with this singleton.
			delete(tlsSettings, "alpn")
		}
	}
	plainTLS := st["security"] == "tls" && compatiblePlainVLESSDefaultXUDP(typ, p)
	if plainTLS && netw == "ws" {
		setMihomoDefaultTLSHost(obj(st["wsSettings"]), stringField(p, "server", ""))
	}
	if plainTLS && profile != "" {
		tlsSettings := obj(st["tlsSettings"])
		if profile == "chrome" {
			tlsSettings["fingerprint"] = "hellochrome_133"
		}
		// Mihomo's named presets advertise only HTTP/1.1 on WebSocket.
		// On RAW they keep the browser's ALPN list even when the YAML asks for HTTP/1.1.
		if netw == "ws" {
			tlsSettings["alpn"] = []any{"http/1.1"}
		} else if testedXHTTPALPN(p["alpn"]) == "h1" {
			delete(tlsSettings, "alpn")
		}
	}
	if xudp && st["security"] == "tls" && (netw == "grpc" || st["network"] == "httpupgrade") {
		tlsSettings := obj(st["tlsSettings"])
		if profile == "chrome" {
			// Mihomo's verified TLS Chrome preset matches Chrome 133 in Xray.
			tlsSettings["fingerprint"] = "hellochrome_133"
		}
		if netw == "grpc" && profile != "" && testedXHTTPALPN(p["alpn"]) != "default" {
			// Xray's browser presets retain their own ALPN advertisement.
			tlsSettings["alpn"] = []any{"h2"}
		}
		if st["network"] == "httpupgrade" && profile != "" {
			// Mihomo advertises HTTP/1.1 and defaults Host to the server
			// address independently of SNI, including numeric IPv6.
			tlsSettings["alpn"] = []any{"http/1.1"}
			setMihomoDefaultTLSHost(obj(st["httpupgradeSettings"]), stringField(p, "server", ""))
		}
	}
	if netw == "xhttp" && objectField(p, "xhttp-opts")["download-settings"] != nil {
		xhttp := objectField(p, "xhttp-opts")
		download := xhttpDownloadStream(p)
		upProfile := stringField(p, "client-fingerprint", "")
		downProfile := stringField(objectField(xhttp, "download-settings"), "client-fingerprint", upProfile)
		if xudp && mixedXHTTPH2ChromeProfile(upProfile, downProfile) && compatibleXHTTPH2Profiles(p, xhttp) {
			// These Mihomo Chrome ClientHellos match Xray's Chrome 133 preset.
			chrome := st
			if downProfile == "chrome" {
				chrome = download
			}
			obj(chrome["tlsSettings"])["fingerprint"] = "hellochrome_133"
		}
		if socket := st["sockopt"]; socket != nil {
			download["sockopt"] = socket
		}
		obj(obj(st["xhttpSettings"])["extra"])["downloadSettings"] = download
	}
	if typ == "hysteria2" {
		need(netw == "tcp")
		st["network"] = "hysteria"
		st["hysteriaSettings"] = map[string]any{"version": 2, "auth": p["password"]}
		if mask := hysteriaMask(p); len(mask) > 0 {
			st["finalmask"] = mask
		}
	}
	out := map[string]any{"protocol": proto, "tag": p["name"], "settings": s, "streamSettings": st}
	if xudp || vmessXUDP {
		// XUDP uses its own Mux client. TCP stays on the ordinary protocol,
		// and UDP/443 is forwarded as on the equivalent Mihomo node.
		out["mux"] = map[string]any{
			"enabled": true, "concurrency": -1, "xudpConcurrency": 16, "xudpProxyUDP443": "allow",
		}
	}
	input, err = fromXray(node, out, checks)
	if err != nil || input.Unavailable != nil {
		return input, err
	}
	if mtls {
		return Input{Unavailable: node, Capability: &CapabilityError{Kind: "core-unsupported", Fields: []string{"certificate", "private-key"}}}, nil
	}
	if namedTrojan && p["ip-version"] == "dual" {
		input.Warnings = append(input.Warnings, "Trojan с доменом и ip-version=dual. Если выбранный IP-адрес недоступен, Xray может завершить подключение без попытки по другому адресу.")
	}
	vlessPreference := typ == "vless" && inList(netw, "tcp", "ws", "grpc")
	vmessPreference := vmessXUDP && st["security"] == "reality"
	if inList(stringField(p, "ip-version", ""), "ipv4-prefer", "ipv6-prefer") {
		address, _ := netip.ParseAddr(strings.Trim(stringField(p, "server", ""), "[]"))
		if !address.IsValid() {
			switch {
			case vlessPreference || vmessPreference:
				protocol := "VLESS"
				if vmessPreference {
					protocol = "VMess REALITY"
				}
				input.Warnings = append(input.Warnings, fmt.Sprintf("Доменный %s с предпочтением IPv4 или IPv6. При нескольких IP-адресах в DNS Xray может выбрать другое семейство, чем Mihomo.", protocol))
			case typ == "vless" && netw == "xhttp" && st["security"] == "tls" && splitXHTTPNamedH2Preference(p):
				input.Warnings = append(input.Warnings, "XHTTP с предпочтением IPv4 или IPv6. Если у домена отправки или загрузки несколько адресов и предпочтительный порт закрыт, Xray может выбрать другое семейство, чем Mihomo.")
			}
		}
	}
	if rm, ok := p["reality-opts"].(map[string]any); ok {
		if z, ok := rm["support-x25519mlkem768"]; ok {
			parts := strings.SplitN(input.Link, "#", 2)
			input.Link = parts[0] + "&support-x25519mlkem768=" + fmt.Sprint(z)
			if len(parts) == 2 {
				input.Link += "#" + parts[1]
			}
		}
	}
	return input, nil
}

func splitXHTTPNamedH2Preference(p map[string]any) bool {
	options := objectField(p, "xhttp-opts")
	download := objectField(options, "download-settings")
	if !has(options, "download-settings") || xhttpHasActiveECH(p, download) {
		return false
	}
	down := downloadProxy(p)
	address, _ := netip.ParseAddr(strings.Trim(stringField(down, "server", ""), "[]"))
	return !address.IsValid() && down["tls"] == true &&
		testedXHTTPALPN(p["alpn"]) == "h2" && testedXHTTPALPN(down["alpn"]) == "h2" &&
		stringField(p, "client-fingerprint", "") == "" && stringField(down, "client-fingerprint", "") == ""
}

func fromXray(node *clashschema.Node, out map[string]any, checks xrayimport.Checks) (Input, error) {
	field := "parameters"
	inputs, conversionError := xrayimport.ConvertOutbound(map[string]any{}, out, 1, false, checks)
	if conversionError != nil {
		if e, ok := conversionError.(*xrayimport.FieldError); ok && e.Field != "" {
			field = e.Field
		}
		return Input{}, &FieldError{Field: field}
	}
	need(len(inputs) == 1)
	if inputs[0].UnavailableSource != nil {
		// The target importer may supply a validated projection together with
		// its source-only controls. Never consume that projection's Link.
		assessment, err := xrayschema.Classify(inputs[0].UnavailableSource)
		if err != nil || len(assessment.Reasons) == 0 {
			return Input{}, &FieldError{Field: "parameters"}
		}
		capability := &CapabilityError{Kind: assessment.Reasons[0].Kind}
		for _, reason := range assessment.Reasons {
			path := reason.Path
			switch path {
			case "Xray.streamSettings.sockopt.interface":
				path = "interface-name"
			case "Xray.streamSettings.sockopt.mark":
				path = "routing-mark"
			}
			capability.Fields = append(capability.Fields, safeField(path))
		}
		return Input{Unavailable: node, Capability: capability}, nil
	}
	return Input{Link: inputs[0].Link, NativeOutbound: inputs[0].NativeOutbound, Name: inputs[0].Name,
		ClientFields: inputs[0].ClientFields, Warnings: inputs[0].Warnings}, nil
}

func setMihomoDefaultTLSHost(settings map[string]any, server string) {
	for key := range objectField(settings, "headers") {
		if strings.EqualFold(key, "Host") {
			return
		}
	}
	// Mihomo uses the original address without the port, independent of SNI.
	settings["host"] = server
}

func configureTLS(p map[string]any, typ string, st map[string]any) bool {
	tls := typ == "trojan" || typ == "hysteria2"
	if has(p, "tls") {
		value, ok := p["tls"].(bool)
		need(ok)
		tls = tls || value
	}
	if has(p, "skip-cert-verify") {
		need(p["skip-cert-verify"] == false)
	}
	sn := stringField(p, "servername", stringField(p, "sni", ""))
	if has(p, "servername") && has(p, "sni") {
		need(p["servername"] == p["sni"])
	}
	if typ == "hysteria2" && sn == "" {
		// Mihomo's Hysteria2 constructor defaults empty SNI to Server. This
		// must be explicit before attaching TLS fields over the parsed link.
		sn = stringField(p, "server", "")
	}
	// Xray treats commas in these fields as alternatives. Mihomo expects
	// one fingerprint or one certificate name.
	for _, field := range []string{"fingerprint", "name-cert-verify"} {
		if strings.Contains(stringField(p, field, ""), ",") {
			panic(fieldFailure{field: field})
		}
	}
	t := mappedFields(p, map[string]string{"client-fingerprint": "fingerprint", "fingerprint": "pinnedPeerCertSha256", "name-cert-verify": "verifyPeerCertByName", "alpn": "alpn"})
	t["serverName"] = sn
	if ech := objectField(p, "ech-opts"); ech["enable"] == true {
		need(tls && stringField(ech, "config", "") != "")
		t["echConfigList"] = ech["config"]
	}
	mtls := has(p, "certificate") || has(p, "private-key")
	if mtls {
		need(tls && has(p, "certificate") && has(p, "private-key"))
		lines := func(v any) []any {
			s, ok := v.(string)
			need(ok && len(s) <= 128*1024)
			out := []any{}
			for _, line := range strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")), "\n") {
				out = append(out, line)
			}
			return out
		}
		t["certificates"] = []any{map[string]any{"certificate": lines(p["certificate"]), "key": lines(p["private-key"]), "usage": "encipherment"}}
	}
	if has(p, "reality-opts") {
		// Xray's verified XHTTP Reality stack negotiates h2 without tlsSettings.
		verifiedXHTTP := typ == "vless" && st["network"] == "xhttp" && compatibleRealityXHTTP(p, objectField(p, "xhttp-opts"))
		need(tls && (!has(p, "alpn") || verifiedXHTTP) && !mtls && !has(p, "fingerprint") && !has(p, "name-cert-verify"))
		rm := obj(p["reality-opts"])
		need(keysOnly(rm, "public-key", "short-id", "support-x25519mlkem768"))
		if has(rm, "support-x25519mlkem768") {
			_, ok := rm["support-x25519mlkem768"].(bool)
			need(ok)
		}
		st["security"] = "reality"
		st["realitySettings"] = map[string]any{"serverName": sn, "publicKey": rm["public-key"], "shortId": stringField(rm, "short-id", ""), "fingerprint": stringField(p, "client-fingerprint", "chrome")}
	} else if tls {
		st["security"], st["tlsSettings"] = "tls", t
	} else {
		// In this cleartext source form ALPN selects HTTP/1.1. Xray selects
		// that version for plain XHTTP without any TLS settings.
		need(!has(p, "alpn") || compatiblePlainHTTP1XHTTP(p))
		for _, k := range []string{"servername", "sni", "client-fingerprint", "fingerprint", "name-cert-verify", "certificate", "private-key"} {
			need(!has(p, k))
		}
	}
	return mtls
}

func xhttpSettings(o map[string]any) map[string]any {
	mapping := map[string]string{
		"headers": "headers", "no-grpc-header": "noGRPCHeader", "x-padding-bytes": "xPaddingBytes", "x-padding-obfs-mode": "xPaddingObfsMode",
		"x-padding-key": "xPaddingKey", "x-padding-header": "xPaddingHeader", "x-padding-placement": "xPaddingPlacement", "x-padding-method": "xPaddingMethod",
		"uplink-http-method": "uplinkHTTPMethod", "session-placement": "sessionIDPlacement", "session-key": "sessionIDKey", "session-table": "sessionIDTable", "session-length": "sessionIDLength",
		"seq-placement": "seqPlacement", "seq-key": "seqKey", "uplink-data-placement": "uplinkDataPlacement", "uplink-data-key": "uplinkDataKey",
		"uplink-chunk-size": "uplinkChunkSize", "sc-max-each-post-bytes": "scMaxEachPostBytes", "sc-min-posts-interval-ms": "scMinPostsIntervalMs",
	}
	keys := []string{"host", "path", "mode", "reuse-settings"}
	for k := range mapping {
		keys = append(keys, k)
	}
	need(keysOnly(o, keys...))
	x := mappedFields(o, map[string]string{"host": "host", "path": "path", "mode": "mode"})
	extra := mappedFields(o, mapping)
	if has(o, "reuse-settings") {
		rm := obj(o["reuse-settings"])
		mapping := map[string]string{"h-max-request-times": "hMaxRequestTimes", "h-max-reusable-secs": "hMaxReusableSecs", "max-concurrency": "maxConcurrency", "max-connections": "maxConnections", "c-max-reuse-times": "cMaxReuseTimes", "h-keep-alive-period": "hKeepAlivePeriod"}
		keys := []string{}
		for k := range mapping {
			keys = append(keys, k)
		}
		need(keysOnly(rm, keys...))
		extra["xmux"] = mappedFields(rm, mapping)
	}
	x["extra"] = extra
	return x
}
