package clashimport

import (
	"fmt"
	"net/netip"
	"net/textproto"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BROadmin/broray/internal/clashschema"
	"github.com/BROadmin/broray/internal/xrayimport"
)

// These conversions are pinned to the source adapters and target constructors
// named by clash_equivalent_357_test.go. Unsupported context never authorizes
// execution of the validation projection.
func mappedWSPlugin(p map[string]any, checks xrayimport.Checks) bool {
	if p["plugin"] != "v2ray-plugin" {
		return false
	}
	o := objectField(p, "plugin-opts")
	if o["mux"] != false || o["v2ray-http-upgrade-fast-open"] == true {
		return false
	}
	for key := range o {
		if !inList(key, "mode", "mux", "host", "path", "headers", "tls", "skip-cert-verify", "fingerprint", "name-cert-verify", "certificate", "private-key", "ech-opts", "v2ray-http-upgrade", "v2ray-http-upgrade-fast-open") {
			return false
		}
	}
	// These source transport aliases are not part of the actual SS plugin;
	// allowing both could silently replace an independently requested layer.
	for _, key := range []string{"network", "ws-opts", "tls", "servername", "sni", "ech-opts", "reality-opts"} {
		if has(p, key) {
			return false
		}
	}
	if o["v2ray-http-upgrade"] == true {
		return mappedSSPluginHTTPUpgrade(p, o, checks)
	}
	return true
}

func ssPluginWithUnsupportedMux(p map[string]any, checks xrayimport.Checks) bool {
	if p["plugin"] != "v2ray-plugin" || p["udp"] != true || p["udp-over-tcp"] == true ||
		p["cipher"] != "aes-128-gcm" {
		return false
	}
	options := objectField(p, "plugin-opts")
	if options["mux"] == false || options["tls"] == true {
		return false
	}
	// With the plugin Mux disabled, this can be an already supported profile.
	// Use a copy so that the original remains unavailable and retains its Mux setting.
	projection := without(p)
	plainOptions := without(options)
	plainOptions["mux"] = false
	projection["plugin-opts"] = plainOptions
	return mappedWSPlugin(projection, checks)
}

func mappedSSPluginHTTPUpgrade(p, options map[string]any, checks xrayimport.Checks) bool {
	if p["udp"] != true || has(p, "http-upgrade-opts") || options["tls"] == true ||
		!inList(stringField(p, "cipher", ""), "aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305",
			"xchacha20-ietf-poly1305", "2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305") {
		return false
	}
	for key := range options {
		if !inList(key, "mode", "mux", "host", "path", "headers", "tls", "v2ray-http-upgrade", "v2ray-http-upgrade-fast-open") {
			return false
		}
	}
	if stringField(options, "host", "bing.com") == "" {
		return false
	}
	headers, ok := ssHTTPUpgradeHeaders(objectField(options, "headers"))
	if !ok {
		return false
	}
	if len(headers) > 0 && (checks.ValidateStreamOptions == nil || checks.ValidateStreamOptions("httpupgrade", map[string]any{
		"httpupgradeSettings": map[string]any{"headers": headers},
	}) != nil) {
		return false
	}
	_, supported := mihomoHTTPUpgradePath(stringField(options, "path", ""))
	return supported
}

func mihomoHTTPUpgradePath(source string) (string, bool) {
	u, err := url.Parse(source)
	if err != nil || u.IsAbs() || u.Host != "" || strings.HasPrefix(source, "//") {
		return "", false
	}
	if u.RawQuery != "" {
		query, err := url.ParseQuery(u.RawQuery)
		ed := query["ed"]
		if err != nil || len(query) != 1 || len(ed) != 1 {
			return "", false
		}
		size, err := strconv.ParseInt(ed[0], 10, 32)
		if err != nil || size > 0 {
			return "", false
		}
	}
	// Mihomo creates a new URL from the decoded path. Xray also takes
	// decoded path text, but first reads ed from that text as a URL.
	path := u.Path
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if !textValue(path) || strings.HasPrefix(path, "//") || strings.ContainsRune(path, '\\') {
		return "", false
	}
	if target, err := url.Parse(path); err == nil && target.Query().Get("ed") != "" {
		return "", false
	}
	return path, true
}

func ssHTTPUpgradeHeaders(source map[string]any) (map[string]any, bool) {
	headers, seen := map[string]any{}, map[string]bool{}
	for key, raw := range source {
		name := strings.ToLower(key)
		value, ok := raw.(string)
		if !ok || value == "" || seen[name] {
			return nil, false
		}
		seen[name] = true
		if name == "host" {
			continue
		}
		// Leave handshake and framing headers under the target core's control.
		if !inList(name, "authorization", "cookie", "user-agent") && !webSocketExtensionHeader.MatchString(name) {
			return nil, false
		}
		if strings.TrimSpace(value) != value || strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
			return nil, false
		}
		headers[textproto.CanonicalMIMEHeaderKey(key)] = value
	}
	return headers, true
}

func wsPluginProxy(p map[string]any) map[string]any {
	o := objectField(p, "plugin-opts")
	q := without(p, "plugin", "plugin-opts")
	host := stringField(o, "host", "bing.com")
	headers := without(objectField(o, "headers"))
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			host = v.(string)
		}
	}
	path := stringField(o, "path", "")
	if o["v2ray-http-upgrade"] == true {
		path, _ := mihomoHTTPUpgradePath(path)
		headers, _ := ssHTTPUpgradeHeaders(headers)
		q["network"] = "httpupgrade"
		q["http-upgrade-opts"] = map[string]any{"path": path, "host": host, "headers": headers}
		return q
	}
	// Mihomo uses the plugin host for both the WebSocket Host and TLS SNI.
	q["network"] = "ws"
	headers["Host"] = host
	q["ws-opts"] = map[string]any{"path": path, "headers": headers}
	for _, key := range []string{"tls", "skip-cert-verify", "fingerprint", "name-cert-verify", "certificate", "private-key", "ech-opts"} {
		if has(o, key) {
			q[key] = o[key]
		}
	}
	if o["tls"] == true {
		q["servername"], q["alpn"] = host, []any{"http/1.1"}
	}
	return q
}

func compatibleWSEarlyData(o map[string]any) bool {
	_, supported := clashWSEarlyDataPath(o)
	return supported
}

var webSocketExtensionHeader = regexp.MustCompile(`^x-[a-z0-9][a-z0-9-]*$`)

func compatibleWSOptionsDefaultXUDP(o map[string]any, allowDefaultHost bool) bool {
	path := stringField(o, "path", "")
	if path == "" && allowDefaultHost {
		path = "/"
	}
	u, err := url.Parse(path)
	if err != nil || !strings.HasPrefix(u.Path, "/") || u.Host != "" || u.RawPath != "" ||
		u.ForceQuery || strings.ContainsAny(path, "#\\") {
		return false
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	if values, exists := query["ed"]; exists {
		if len(values) != 1 {
			return false
		}
		limit, err := strconv.ParseInt(values[0], 10, 32)
		if err != nil || limit > 0 {
			return false
		}
	} else if stringFieldNumber(o, "max-early-data", 0) > 0 {
		return false
	}
	// Without TLS, Mihomo picks a different Host for each handshake.
	// Only static extension headers were verified with XUDP.
	seen := map[string]bool{}
	for key, raw := range objectField(o, "headers") {
		name := strings.ToLower(key)
		value, ok := raw.(string)
		if !ok || value == "" || strings.TrimSpace(value) != value || seen[name] ||
			strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
			return false
		}
		if name == "host" {
			authority, err := url.Parse("//" + value)
			if err != nil || authority.User != nil || authority.Hostname() == "" || authority.Host != value {
				return false
			}
		} else if !webSocketExtensionHeader.MatchString(name) {
			return false
		}
		seen[name] = true
	}
	return seen["host"] || allowDefaultHost
}

func clashWSEarlyDataPath(o map[string]any) (string, bool) {
	path := stringField(o, "path", "")
	if o["v2ray-http-upgrade-fast-open"] == true {
		return path, false
	}
	if o["v2ray-http-upgrade"] == true {
		return clashHTTPUpgradePath(o, path)
	}
	size := stringFieldNumber(o, "max-early-data", 0)
	u, err := url.Parse(path)
	if err != nil {
		return path, size <= 0
	}
	query := u.Query()
	if raw := query.Get("ed"); raw != "" {
		limit, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return path, false
		}
		// Mihomo uses the first numeric ed and sets the standard header.
		// Negative values disable early data there, but wrap in Xray.
		if limit >= 0 && size <= 0 {
			return path, true
		}
		if limit < 0 {
			query.Set("ed", "0")
		}
	} else {
		if size <= 0 {
			return path, true
		}
		if _, literal := query["ed"]; literal || !strings.EqualFold(stringField(o, "early-data-header-name", ""), "Sec-WebSocket-Protocol") {
			return path, false
		}
		query.Set("ed", strconv.FormatInt(int64(size), 10))
	}
	u.RawQuery = query.Encode()
	return u.String(), true
}

func clashHTTPUpgradePath(o map[string]any, path string) (string, bool) {
	u, err := url.Parse(path)
	if err != nil {
		return path, false
	}
	size := int64(stringFieldNumber(o, "max-early-data", 0))
	query := u.Query()
	raw := query.Get("ed")
	configuredPath := path
	if raw != "" {
		size, err = strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return path, false
		}
		query.Del("ed")
		u.RawQuery = query.Encode()
		configuredPath = u.String()
	}
	// Xray treats any remaining query as part of the path. Its positive ed
	// also sends a raw stream before 101 instead of putting data in a header.
	if size > 0 || u.RawQuery != "" {
		return path, false
	}
	normalized, ok := mihomoHTTPUpgradePath(configuredPath)
	if !ok {
		return path, false
	}
	// Keep the previous link shape when Xray already sends the same path.
	if !strings.HasPrefix(configuredPath, "/") {
		configuredPath = "/" + configuredPath
	}
	if configuredPath != normalized {
		return normalized, true
	}
	if raw != "" && size < 0 {
		u.RawQuery = "ed=0"
		return u.String(), true
	}
	return path, true
}

func mappedWSOptions(o map[string]any) map[string]any {
	need(keysOnly(o, "path", "headers", "v2ray-http-upgrade", "max-early-data", "early-data-header-name", "v2ray-http-upgrade-fast-open"))
	path, supported := clashWSEarlyDataPath(o)
	need(supported)
	out := without(o, "max-early-data", "early-data-header-name", "v2ray-http-upgrade-fast-open")
	if path != stringField(o, "path", "") {
		out["path"] = path
	}
	return out
}

func downloadProxy(p map[string]any) map[string]any {
	x := objectField(p, "xhttp-opts")
	d := obj(x["download-settings"])
	q := without(p)
	options := without(x, "download-settings")
	for _, key := range []string{"host", "path", "headers", "reuse-settings"} {
		if d[key] != nil {
			options[key] = d[key]
		}
	}
	q["xhttp-opts"] = options
	for _, key := range []string{"server", "port", "tls", "alpn", "ech-opts", "shadow-tls-opts", "restls-opts", "jls-opts", "reality-opts", "skip-cert-verify", "name-cert-verify", "fingerprint", "certificate", "private-key", "servername", "client-fingerprint"} {
		if d[key] != nil {
			q[key] = d[key]
		}
	}
	if d["servername"] != nil {
		delete(q, "sni")
	}
	if stringField(options, "host", "") == "" {
		host := stringField(q, "servername", stringField(q, "sni", ""))
		if host == "" {
			host = stringField(q, "server", "")
		}
		if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() {
			host = "[" + host + "]"
		}
		options["host"] = host
	}
	if q["tls"] == false {
		for _, key := range []string{"reality-opts", "shadow-tls-opts", "restls-opts", "jls-opts"} {
			need(len(objectField(q, key)) == 0)
		}
		// Source download TLS=false disables inherited TLS-only values. Keep
		// the independently inherited HTTP Host above, including its fallback.
		for _, key := range []string{"servername", "sni", "alpn", "ech-opts", "client-fingerprint", "fingerprint", "name-cert-verify", "certificate", "private-key", "skip-cert-verify"} {
			delete(q, key)
		}
		if compatiblePlainHTTP1XHTTP(p) {
			q["alpn"] = p["alpn"]
		}
	}
	return q
}

func xhttpDownloadStream(p map[string]any) map[string]any {
	q := downloadProxy(p)
	st := map[string]any{"address": q["server"], "port": q["port"], "network": "xhttp", "security": "none",
		"xhttpSettings": xhttpSettings(objectField(q, "xhttp-opts"))}
	configureTLS(q, q["type"].(string), st)
	return st
}

func hysteriaBasePort(p map[string]any) any {
	if port, exists := p["port"]; exists && !isInt(port, 0, 0) {
		return port
	}
	// With a configured hop pool Xray chooses a member before dialing.
	// Its outbound still requires a valid base port.
	first, _, _ := strings.Cut(hysteriaPorts(p), ",")
	first, _, _ = strings.Cut(first, "-")
	port, err := strconv.Atoi(first)
	need(err == nil)
	return port
}

func hysteriaPorts(p map[string]any) string {
	raw := strings.TrimSpace(stringField(p, "ports", ""))
	if raw == "" || raw == "*" {
		return ""
	}
	parts := strings.Split(strings.ReplaceAll(raw, "/", ","), ",")
	readPort := func(value string) uint64 {
		port, err := strconv.ParseUint(strings.Trim(value, "[ ]"), 10, 16)
		need(err == nil && port > 0)
		return port
	}
	// Each occurrence contributes to the probability of choosing a port.
	// Keep the order and duplicates while converting the source syntax.
	ports := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		start, end, isRange := strings.Cut(strings.TrimSpace(part), "-")
		lo := readPort(start)
		if !isRange {
			ports = append(ports, strconv.FormatUint(lo, 10))
			continue
		}
		hi := readPort(end)
		ports = append(ports, fmt.Sprintf("%d-%d", min(lo, hi), max(lo, hi)))
	}
	return strings.Join(ports, ",")
}

func hysteriaIntervalText(p map[string]any) string {
	raw, exists := p["hop-interval"]
	if !exists {
		return ""
	}
	text, ok := raw.(string)
	need(ok && utf8.RuneCountInString(text) <= 4096)
	// Compact leading-plus inputs keep their previous syntax.
	if !strings.ContainsRune(text, '+') {
		text = strings.TrimSpace(text)
	}
	need(textValue(text))
	return text
}

func hysteriaMask(p map[string]any) map[string]any {
	intervalText := hysteriaIntervalText(p)
	fm := map[string]any{}
	q := mappedFields(p, map[string]string{"up": "brutalUp", "down": "brutalDown", "bbr-profile": "bbrProfile",
		"initial-stream-receive-window": "initStreamReceiveWindow", "max-stream-receive-window": "maxStreamReceiveWindow",
		"initial-connection-receive-window": "initConnectionReceiveWindow", "max-connection-receive-window": "maxConnectionReceiveWindow"})
	for _, key := range []string{"brutalUp", "brutalDown"} {
		if raw, exists := q[key]; exists {
			rate, exact := hysteriaBandwidth(raw.(string))
			need(exact)
			q[key] = rate
		}
	}
	if len(q) > 0 {
		fm["quicParams"] = q
	}
	var masks []any
	if obfs := stringField(p, "obfs", ""); obfs != "" {
		settings := map[string]any{"password": p["obfs-password"]}
		if obfs == "gecko" {
			lo, hi := stringFieldNumber(p, "obfs-min-packet-size", 0), stringFieldNumber(p, "obfs-max-packet-size", 0)
			if lo == 0 {
				lo = 512
			}
			if hi == 0 {
				hi = 1200
			}
			settings["packetSize"] = fmt.Sprintf("%d-%d", int64(lo), int64(hi))
		}
		masks = append(masks, map[string]any{"type": "salamander", "settings": settings})
	}
	if ports := hysteriaPorts(p); ports != "" {
		lo, hi := int64(0), int64(0)
		if intervalText != "" {
			parts := strings.Split(intervalText, "-")
			need(len(parts) <= 2)
			if !strings.ContainsRune(intervalText, '+') {
				for i, part := range parts {
					parts[i] = strings.Trim(part, "[ ]")
				}
			}
			var err error
			lo, err = strconv.ParseInt(parts[0], 10, 32)
			need(err == nil && lo >= 0)
			hi = lo
			if len(parts) == 2 {
				hi, err = strconv.ParseInt(parts[1], 10, 32)
				need(err == nil && hi >= 0)
				lo, hi = min(lo, hi), max(lo, hi)
			}
		}
		if lo == 0 {
			lo = 30
		} else if lo < 5 {
			lo = 5
		}
		if hi < lo {
			hi = lo
		}
		masks = append(masks, map[string]any{"type": "udphop", "settings": map[string]any{"mode": "intervalremote", "remotePorts": ports, "interval": fmt.Sprintf("%d-%d", lo, hi)}})
	}
	if len(masks) > 0 {
		fm["udp"] = masks
	}
	return fm
}

func convertMasque(node *clashschema.Node, checks xrayimport.Checks) (Input, error) {
	p := node.Fields
	capability := &CapabilityError{Kind: "conversion-unimplemented"}
	allowed := []string{"name", "type", "server", "port", "private-key", "public-key", "ip", "ipv6", "sni", "uri", "network", "udp", "tfo", "mptcp", "interface-name", "routing-mark", "skip-cert-verify"}
	for key := range p {
		if !inList(key, allowed...) {
			capability.Fields = append(capability.Fields, key)
		}
	}
	if network := stringField(p, "network", "h3"); network != "h3" && network != "" {
		capability.Fields = append(capability.Fields, "network")
	}
	if p["udp"] == false {
		capability.Kind = "local-policy"
		capability.Fields = append(capability.Fields, "udp")
	}
	if p["skip-cert-verify"] == true {
		capability.Kind = "core-removed"
		capability.Fields = append(capability.Fields, "skip-cert-verify")
	}
	if len(capability.Fields) > 0 {
		sort.Strings(capability.Fields)
		return Input{Unavailable: node, Capability: capability}, nil
	}
	addresses := []any{}
	for _, key := range []string{"ip", "ipv6"} {
		if text := stringField(p, key, ""); text != "" {
			if !strings.Contains(text, "/") {
				if strings.Contains(text, ":") {
					text += "/128"
				} else {
					text += "/32"
				}
			}
			addresses = append(addresses, text)
		}
	}
	sni := stringField(p, "sni", "")
	if sni == "" {
		sni = "consumer-masque.cloudflareclient.com"
	}
	uri := stringField(p, "uri", "")
	if uri == "" {
		uri = "https://cloudflareaccess.com"
	}
	u, err := url.Parse(uri)
	need(err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == "")
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	st := map[string]any{"network": "masque", "security": "tls",
		"tlsSettings":    map[string]any{"serverName": sni, "alpn": []any{"h3"}},
		"masqueSettings": map[string]any{"warp": map[string]any{"privateKey": p["private-key"], "publicKey": p["public-key"], "address": addresses}}}
	obj(st["masqueSettings"])["host"], obj(st["masqueSettings"])["path"] = u.Host, path
	if sock := mappedFields(p, map[string]string{"tfo": "tcpFastOpen", "mptcp": "tcpMptcp", "interface-name": "interface", "routing-mark": "mark"}); len(sock) > 0 {
		st["sockopt"] = sock
	}
	return fromXray(node, map[string]any{"protocol": "masque", "tag": p["name"], "settings": map[string]any{"address": p["server"], "port": p["port"]}, "streamSettings": st}, checks)
}

var sourceHY2Bandwidth = regexp.MustCompile(`^(\d+)\s*([KMGT]?)([Bb])ps$`)

const xrayHY2MinBytesPerSecond = 65536

func hysteriaBandwidth(value string) (string, bool) {
	var quantity uint64
	multiplier := uint64(1_000_000)
	if bare, err := strconv.ParseInt(value, 10, 64); err == nil {
		if bare <= 0 {
			return "0", true
		}
		quantity = uint64(bare)
	} else {
		m := sourceHY2Bandwidth.FindStringSubmatch(value)
		if m == nil {
			return "0", true
		}
		quantity, err = strconv.ParseUint(m[1], 10, 64)
		if err != nil {
			return "", false
		}
		multiplier = 1
		switch m[2] {
		case "K":
			multiplier = 1_000
		case "M":
			multiplier = 1_000_000
		case "G":
			multiplier = 1_000_000_000
		case "T":
			multiplier = 1_000_000_000_000
		}
		if m[3] == "B" {
			multiplier *= 8
		}
	}
	if quantity > ^uint64(0)/multiplier {
		return "", false
	}
	// Match Mihomo's whole bytes per second. An unprefixed bit rate avoids
	// Xray's binary prefixes; check its float64 parser at large values.
	bytesPerSecond := quantity * multiplier / 8
	if bytesPerSecond == 0 {
		return "0", true
	}
	if bytesPerSecond < xrayHY2MinBytesPerSecond {
		return "", false
	}
	bits := bytesPerSecond * 8
	decoded := float64(bits)
	if decoded >= 1<<64 || uint64(decoded)/8 != bytesPerSecond {
		return "", false
	}
	return strconv.FormatUint(bits, 10) + " bps", true
}

func validateHysteriaSource(p map[string]any) {
	for _, key := range []string{"up", "down"} {
		stringField(p, key, "")
	}
	enum(p, "obfs", "", "salamander", "gecko")
	if stringField(p, "obfs", "") != "" {
		requireText(p, "obfs-password")
	}
	enum(p, "bbr-profile", "", "standard", "conservative", "aggressive")
	for _, key := range []string{"obfs-min-packet-size", "obfs-max-packet-size"} {
		integerBounds(p, key, 0, 2048)
	}
	if p["obfs"] == "gecko" {
		lo, hi := stringFieldNumber(p, "obfs-min-packet-size", 0), stringFieldNumber(p, "obfs-max-packet-size", 0)
		if lo == 0 {
			lo = 512
		}
		if hi == 0 {
			hi = 1200
		}
		need(lo <= hi)
	}
	// Check the remaining mask fields before classifying rates that cannot
	// be represented exactly by the target core.
	hysteriaMask(without(p, "up", "down"))
}
