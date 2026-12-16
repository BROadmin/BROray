package servers

import (
	"encoding/json"

	"github.com/BROadmin/broray/internal/clashimport"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/xrayid"
)

func lower(v any) any {
	if s, ok := v.(string); ok {
		return asciiOnlyLower(s)
	}
	return v
}

// importKeyObject is the object of broray_server_subscription_import_key
// (server-subscription-service.sh:66-102).
func importKeyObject(s Record) map[string]any {
	if s["protocol"] == BalancedProfileProtocol {
		return map[string]any{"balancedProfile": s["balancedProfile"]}
	}
	if has(s, "importProfile") {
		return unavailableProfileIdentity(s)
	}
	key := baseImportKeyObject(s)
	// The core accepts UUID text and short names for the same credential.
	// Keep the imported spelling in the record, but compare the effective ID.
	if in(asString(s["protocol"]), "vless", "vmess") {
		if id, ok := xrayid.Canonical(asString(s["uuid"])); ok {
			key["uuid"] = id
		}
	}
	addClientFieldIdentity(key, s)
	if mux, ok := key["mux"].(map[string]any); ok && get(s, "source", "type") == "subscription" {
		if origins, ok := get(s, "source", "muxFields").(map[string]any); ok {
			// A subscription default can change on refresh. Explicit node
			// fields still distinguish variants from one another.
			explicit := make(map[string]any, len(mux))
			for field, value := range mux {
				origin, _ := origins[field].(string)
				if origin != "happ-header" && origin != "happ-body" && origin != "happ-transport-guard" {
					explicit[field] = value
				}
			}
			if len(explicit) == 0 {
				delete(key, "mux")
			} else {
				key["mux"] = explicit
			}
		}
	}
	return key
}

func baseImportKeyObject(s Record) map[string]any {
	if s["network"] == "xdrive" || s["protocol"] == "masque" {
		key := map[string]any{"protocol": s["protocol"], "network": s["network"], "security": s["security"], "address": lower(s["address"]), "port": s["port"]}
		for _, k := range []string{"uuid", "encryption", "flow", "tls", "xdrive", "masque", "mux", "remoteDNS", "transport"} {
			if has(s, k) {
				key[k] = s[k]
			}
		}
		return key
	}
	if s["protocol"] == "wireguard" {
		key := map[string]any{"protocol": "wireguard", "settings": s["wireguard"]}
		if extensions := WireGuardExtensionIdentity(s); extensions != nil {
			key["extensions"] = extensions
		}
		return key
	}
	if in(asString(s["protocol"]), "http", "socks") {
		key := map[string]any{"protocol": s["protocol"], "address": lower(s["address"]), "port": s["port"], "username": s["username"], "password": s["password"], "security": s["security"], "tls": s["tls"]}
		if s["network"] != "raw" || s["security"] == "reality" || lenPositive(get(s, "transport", "header")) || lenPositive(get(s, "transport", "finalMask")) || get(s, "transport", "headerType") == "http" {
			key["network"], key["transport"], key["reality"] = s["network"], s["transport"], s["reality"]
		}
		return key
	}
	if s["protocol"] == "amneziawg" {
		return map[string]any{"protocol": "amneziawg", "profile": s["amneziawg"]}
	}
	var serverName, fingerprint any
	if s["security"] == "reality" {
		serverName = alt(get(s, "reality", "serverName"), "")
		fingerprint = alt(get(s, "reality", "fingerprint"), "chrome")
	} else {
		serverName = alt(get(s, "tls", "serverName"), get(s, "reality", "serverName"), s["sni"], "")
		fingerprint = alt(get(s, "tls", "fingerprint"), get(s, "reality", "fingerprint"), "chrome")
	}
	return map[string]any{
		"protocol":             alt(s["protocol"], ""),
		"address":              lower(alt(s["address"], "")),
		"port":                 alt(s["port"], json.Number("0")),
		"network":              alt(s["network"], get(s, "transport", "type"), ""),
		"security":             alt(s["security"], "none"),
		"uuid":                 alt(s["uuid"], ""),
		"encryption":           alt(s["encryption"], ""),
		"flow":                 alt(s["flow"], ""),
		"alterId":              alt(s["alterId"], json.Number("0")),
		"password":             alt(s["password"], ""),
		"method":               alt(s["method"], ""),
		"auth":                 alt(s["auth"], ""),
		"serverName":           serverName,
		"fingerprint":          fingerprint,
		"alpn":                 alt(get(s, "tls", "alpn"), []any{}),
		"allowInsecure":        alt(get(s, "tls", "allowInsecure"), false),
		"publicKey":            alt(get(s, "reality", "publicKey"), ""),
		"shortId":              alt(get(s, "reality", "shortId"), ""),
		"spiderX":              alt(get(s, "reality", "spiderX"), ""),
		"pinnedPeerCertSha256": alt(get(s, "tls", "pinnedPeerCertSha256"), ""),
		"host":                 alt(get(s, "transport", "host"), get(s, "grpc", "authority"), get(s, "ws", "host"), get(s, "httpupgrade", "host"), ""),
		"path":                 alt(get(s, "xhttp", "path"), get(s, "ws", "path"), get(s, "httpupgrade", "path"), get(s, "transport", "path"), ""),
		"serviceName":          alt(get(s, "grpc", "serviceName"), get(s, "transport", "serviceName"), ""),
		"mode":                 alt(get(s, "xhttp", "mode"), get(s, "transport", "mode"), ""),
		"headerType":           alt(get(s, "transport", "headerType"), "none"),
		"header":               alt(get(s, "transport", "header"), map[string]any{}),
		"extra":                alt(get(s, "xhttp", "extra"), get(s, "transport", "extra"), map[string]any{}),
		"ports":                alt(get(s, "hysteria", "ports"), ""),
		"obfs":                 alt(get(s, "hysteria", "obfs"), ""),
		"obfsPassword":         alt(get(s, "hysteria", "obfsPassword"), ""),
		"finalMask":            alt(get(s, "hysteria", "finalMask"), get(s, "transport", "finalMask"), map[string]any{}),
		"echConfigList":        alt(get(s, "tls", "echConfigList"), ""),
		"verifyPeerCertByName": alt(get(s, "tls", "verifyPeerCertByName"), ""),
		"mldsa65Verify":        alt(get(s, "reality", "mldsa65Verify"), ""),
		"kcp":                  alt(get(s, "transport", "kcp"), map[string]any{}),
		"kcpSeed":              alt(get(s, "transport", "kcpSeed"), ""),
		"kcpLegacy":            alt(get(s, "transport", "kcpLegacy"), false),
	}
}

// CanonicalKey is broray_server_subscription_import_key: the sha256 (64
// lowercase hex) of the canonical (sorted, compact) connection identity of a
// record; the name, id, uri and source are excluded. Equal keys = duplicate.
// The bytes are produced by compat.Canonical (Go is producer and consumer).
func CanonicalKey(rec Record) (string, error) {
	s := normalize(rec)
	key := importKeyObject(s)
	if has(s["hysteria"], "udpIdleTimeout") {
		key["udpIdleTimeout"] = get(s, "hysteria", "udpIdleTimeout")
	}
	if interval, ok := freshUnsigned(get(s, "hysteria", "portHopInterval"), 31); ok && interval != defaultHysteriaHopInterval {
		key["portHopInterval"] = interval
	}
	if lenPositive(s["streamOptions"]) {
		key["streamOptions"] = s["streamOptions"]
	}
	return compat.CanonicalSHA256(key)
}

// RotationKey groups exact connection variants differing only in SNI/ShortID.
// Use only inside one subscription and when the incoming variant is unique.
// Credentials, transport options and peer verification keys remain significant.
func RotationKey(rec Record) (string, error) {
	s := normalize(rec)
	key := importKeyObject(s)
	delete(key, "serverName")
	delete(key, "shortId")
	if tls, ok := key["tls"].(map[string]any); ok {
		copy := make(map[string]any, len(tls))
		for k, v := range tls {
			if k != "serverName" {
				copy[k] = v
			}
		}
		key["tls"] = copy
	}
	if has(s["hysteria"], "udpIdleTimeout") {
		key["udpIdleTimeout"] = get(s, "hysteria", "udpIdleTimeout")
	}
	if interval, ok := freshUnsigned(get(s, "hysteria", "portHopInterval"), 31); ok && interval != defaultHysteriaHopInterval {
		key["portHopInterval"] = interval
	}
	if lenPositive(s["streamOptions"]) {
		key["streamOptions"] = s["streamOptions"]
	}
	return compat.CanonicalSHA256(key)
}

// ContinuityKey is broray_server_subscription_continuity_key
// (server-subscription-service.sh:104-119): the endpoint identity used to keep
// a subscription server id across credential rotation.
func ContinuityKey(rec Record) (string, error) {
	s := normalize(rec)
	if s["protocol"] == BalancedProfileProtocol {
		if name := asString(get(s, "balancedProfile", "remarks")); name != "" {
			return compat.CanonicalSHA256(map[string]any{"balancedProfileName": name})
		}
		return CanonicalKey(s)
	}
	if has(s, "importProfile") {
		// An unmapped endpoint may have credentials which also select its
		// destination. Keep exact private identity until that mapping is known.
		return compat.CanonicalSHA256(unavailableProfileIdentity(s))
	}
	if s["network"] == "xdrive" || s["protocol"] == "masque" {
		// A cloud profile's formal address does not identify its storage.
		// Keep credential rotation possible without reassigning a different
		// bucket/folder/template to an existing active server ID.
		endpoint := map[string]any{"protocol": s["protocol"], "network": s["network"], "address": lower(s["address"]), "port": s["port"], "security": s["security"]}
		if s["network"] == "xdrive" {
			for _, field := range []string{"service", "remoteFolder", "s3"} {
				endpoint[field] = get(s, "xdrive", field)
			}
			if template, ok := get(s, "xdrive", "template").(map[string]any); ok {
				// Only storage endpoints identify the node. Auth tokens,
				// headers, response selectors and retry tuning are mutable
				// configuration, still included in CanonicalKey.
				locations := map[string]any{}
				for _, op := range []string{"list", "get", "put", "delete"} {
					locations[op] = map[string]any{"url": get(template, op, "url"), "method": get(template, op, "method")}
				}
				endpoint["template"] = locations
			}
		} else {
			for _, field := range []string{"host", "path"} {
				endpoint[field] = get(s, "masque", field)
			}
			endpoint["warp"] = has(s["masque"], "warp")
		}
		return compat.CanonicalSHA256(endpoint)
	}
	if s["protocol"] == "amneziawg" || s["protocol"] == "wireguard" {
		return compat.CanonicalSHA256(map[string]any{"protocol": s["protocol"], "address": lower(s["address"]), "port": s["port"]})
	}
	serviceName := asString(alt(get(s, "grpc", "serviceName"), get(s, "transport", "serviceName"), ""))
	if (s["protocol"] == "vless" || s["protocol"] == "vmess") && s["network"] == "grpc" && s["sourceFormat"] == "clash-yaml" {
		if name, ok := clashimport.MihomoGRPCServiceName(serviceName); ok {
			serviceName = name
		}
	}
	host := alt(get(s, "transport", "host"), get(s, "grpc", "authority"), get(s, "ws", "host"), get(s, "httpupgrade", "host"), "")
	mihomoDefaultHost := (s["protocol"] == "vless" || s["protocol"] == "vmess") &&
		(s["network"] == "httpupgrade" || s["network"] == "ws")
	if host == "" && mihomoDefaultHost && s["security"] == "tls" && s["sourceFormat"] == "clash-yaml" {
		// Earlier imports omitted Mihomo's default HTTP authority. A refresh
		// that materializes the server address still refers to the same node.
		host = alt(s["address"], "")
	}
	return compat.CanonicalSHA256(map[string]any{
		"protocol":    alt(s["protocol"], ""),
		"address":     lower(alt(s["address"], "")),
		"port":        alt(s["port"], json.Number("0")),
		"network":     alt(s["network"], get(s, "transport", "type"), ""),
		"security":    alt(s["security"], "none"),
		"host":        host,
		"path":        alt(get(s, "xhttp", "path"), get(s, "ws", "path"), get(s, "httpupgrade", "path"), get(s, "transport", "path"), ""),
		"serviceName": serviceName,
		"mode":        alt(get(s, "xhttp", "mode"), get(s, "transport", "mode"), ""),
	})
}
