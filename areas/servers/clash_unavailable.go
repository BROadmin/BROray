package servers

import (
	"encoding/json"
	"maps"
	"strings"

	"github.com/BROadmin/broray/internal/clashimport"
	"github.com/BROadmin/broray/internal/clashschema"
	"github.com/BROadmin/broray/internal/xrayimport"
	"github.com/BROadmin/broray/internal/xrayschema"
)

const importedProfileUnavailable = "Конфигурация сервера сохранена со всеми параметрами. Подключение с этими параметрами пока недоступно в BROray."

func serverImportChecks() xrayimport.Checks {
	return xrayimport.Checks{
		VlessEncryptionValid:  VlessEncryptionValid,
		ValidateStreamOptions: ValidateStreamOptions,
		ValidateClientFields:  ValidateClientFields,
	}
}

// ParseUnavailableClash accepts only an explicit, semantically validated
// capability result. No validation failure is converted into an unavailable
// profile, and no stripped projection can become executable.
func ParseUnavailableClash(input map[string]any, id string, source map[string]any) (Record, error) {
	converted, err := clashimport.ConvertNode(input, serverImportChecks())
	if err != nil || converted.Unavailable == nil || converted.Capability == nil || converted.Link != "" {
		return nil, unavailableProfileError()
	}
	if source == nil {
		source = map[string]any{"type": "manual"}
	}
	node := normalize(converted.Unavailable.Fields)
	address, port := unavailableEndpoint(node)
	name := asString(node["name"])
	if name == "" {
		name = converted.Unavailable.Type
	}
	rec := normalize(Record{
		"schemaVersion": 2, "id": id, "name": name, "source": cloneSource(source),
		"protocol": converted.Unavailable.Type, "address": address, "port": port,
		"network": "unavailable", "security": "none",
		"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
	})
	addNativeImportWarning(rec, importedProfileUnavailable)
	for _, warning := range converted.Warnings {
		addNativeImportWarning(rec, warning)
	}
	if err := validateUnavailableProfile(rec); err != nil {
		return nil, err
	}
	return rec, nil
}

func unavailableProfileError() *ParseError {
	return die("неправильная сохранённая конфигурация импортированного сервера")
}

// Source formats have independent pinned schemas and capability classifiers.
// Reasons and supported flags are never persisted as authority.
type unavailableSource struct {
	Protocol   string
	Address    string
	Port       any
	Node       map[string]any
	Projection Record
}

func classifyUnavailableProfile(profile map[string]any) (*unavailableSource, *ParseError) {
	if !keysSubset(profile, "format", "sourceCommit", "node") {
		return nil, unavailableProfileError()
	}
	node, ok := profile["node"].(map[string]any)
	if !ok {
		return nil, unavailableProfileError()
	}
	b, err := json.Marshal(node)
	if err != nil || len(b) > 256*1024 {
		return nil, unavailableProfileError()
	}
	switch profile["format"] {
	case "clash":
		if profile["sourceCommit"] != clashschema.SourceCommit {
			return nil, unavailableProfileError()
		}
		converted, err := clashimport.ConvertNode(node, serverImportChecks())
		var fields map[string]any
		if err != nil || converted.Unavailable == nil || converted.Capability == nil || converted.Link != "" {
			runnable := err == nil && converted.Unavailable == nil && (converted.Link != "" || converted.NativeOutbound != nil)
			fields = legacyUnavailableClashFields(node, runnable)
			if fields == nil {
				return nil, unavailableProfileError()
			}
		} else {
			fields = converted.Unavailable.Fields
		}
		address, port := unavailableEndpoint(fields)
		return &unavailableSource{Protocol: asString(fields["type"]), Address: address, Port: port, Node: fields}, nil
	case "xray":
		if profile["sourceCommit"] != xrayschema.SourceCommit {
			return nil, unavailableProfileError()
		}
		return classifyUnavailableXray(node, true)
	}
	return nil, unavailableProfileError()
}

// Earlier versions stored these parameters in unavailable source envelopes.
// Validate the old envelope without turning that private source into an outbound.
func legacyUnavailableClashFields(source map[string]any, runnable bool) map[string]any {
	shadowsocks := source["type"] == "ss" && (has(source, "udp-over-tcp") || has(source, "udp-over-tcp-version"))
	pool := get(source, "grpc-opts")
	pingInterval, pingIntervalOK := freshUnsigned(get(pool, "ping-interval"), 31)
	grpcZeroPing := in(asString(source["type"]), "vmess", "trojan") && pingIntervalOK && pingInterval == 0
	grpc := runnable && in(asString(source["type"]), "vless", "vmess", "trojan") && source["network"] == "grpc" &&
		(grpcZeroPing || has(pool, "max-connections") || has(pool, "min-streams") || has(pool, "max-streams"))
	vmessAEAD := runnable && source["type"] == "vmess" && source["global-padding"] == true
	hysteria := runnable && source["type"] == "hysteria2" &&
		(has(source, "handshake-timeout") || has(source, "cwnd") || has(source, "udp-mtu") ||
			in(asString(source["ip-version"]), "ipv4-prefer", "ipv6-prefer"))
	trojanPreference := runnable && source["type"] == "trojan" &&
		in(asString(source["ip-version"]), "ipv4-prefer", "ipv6-prefer")
	wsLimit, wsLimitOK := freshUnsigned(get(source, "ws-opts", "max-early-data"), 31)
	httpUpgrade := get(source, "ws-opts", "v2ray-http-upgrade") == true
	customEarlyHeader := !strings.EqualFold(asString(get(source, "ws-opts", "early-data-header-name")), "Sec-WebSocket-Protocol")
	websocket := runnable && source["network"] == "ws" && wsLimitOK && wsLimit > 0 && (httpUpgrade || customEarlyHeader)
	visionFamily := runnable && source["type"] == "vless" &&
		in(asString(source["flow"]), "xtls-rprx-vision-udp443", "xtls-rprx-vision") &&
		(in(asString(source["ip-version"]), "ipv4-prefer", "ipv6-prefer") ||
			has(source, "packet-encoding") || has(source, "xudp") || has(source, "packet-addr"))
	carrierXUDP := runnable && source["type"] == "vless" &&
		(source["network"] == "grpc" || source["network"] == "ws" && httpUpgrade) &&
		(has(source, "packet-encoding") || has(source, "xudp") || has(source, "packet-addr") ||
			in(asString(source["ip-version"]), "ipv4-prefer", "ipv6-prefer"))
	defaultXUDP := runnable && source["type"] == "vless" && source["udp"] == true && asString(source["flow"]) == ""
	legacyEncoder := has(source, "xudp") || has(source, "packet-addr") || source["packet-encoding"] == ""
	plainXUDP := defaultXUDP && in(asString(source["network"]), "", "tcp", "ws") && !httpUpgrade && legacyEncoder
	alpn, _ := source["alpn"].([]any)
	legacyClearXHTTP := source["tls"] != true && !has(source, "packet-encoding") && len(alpn) == 1 && alpn[0] == "http/1.1"
	xhttpXUDP := defaultXUDP && source["network"] == "xhttp" && (legacyEncoder || legacyClearXHTTP)
	xhttpMixedQUIC := defaultXUDP && source["packet-encoding"] == "xudp" && clashimport.StrictXHTTPNamedHTTP2LiteralHTTP3(source)
	if !shadowsocks && !grpc && !vmessAEAD && !hysteria && !trojanPreference && !websocket &&
		!visionFamily && !carrierXUDP && !plainXUDP && !xhttpXUDP && !xhttpMixedQUIC {
		return nil
	}
	node, err := clashschema.Parse(source)
	if err != nil {
		return nil
	}
	if shadowsocks {
		projection := maps.Clone(node.Fields)
		delete(projection, "udp-over-tcp")
		delete(projection, "udp-over-tcp-version")
		if _, err := clashimport.ConvertNode(projection, serverImportChecks()); err != nil {
			return nil
		}
	}
	return node.Fields
}

// Mesh protocols may have no host/port pair; their classifier validates their
// own endpoint shape. Presentation must still match the normalized source.
func unavailableEndpoint(node map[string]any) (string, any) {
	port := node["port"]
	if port == nil {
		port = json.Number("0")
	}
	return asString(node["server"]), port
}

func validateUnavailableProfile(rec Record) *ParseError {
	if !jsonEq(rec["schemaVersion"], 2) || !ValidID(asString(rec["id"])) || !isText(rec["name"]) || !isObject(rec["source"]) || !nonEmptyString(get(rec, "source", "type")) || rec["network"] != "unavailable" || rec["security"] != "none" {
		return unavailableProfileError()
	}
	profile, ok := rec["importProfile"].(map[string]any)
	if !ok {
		return unavailableProfileError()
	}
	node, err := classifyUnavailableProfile(profile)
	if err != nil {
		return err
	}
	if rec["protocol"] != node.Protocol || rec["address"] != node.Address || !jsonEq(rec["port"], node.Port) {
		return unavailableProfileError()
	}
	return nil
}

func unavailableProfileIdentity(rec Record) map[string]any {
	profile, _ := rec["importProfile"].(map[string]any)
	identity := normalize(profile)
	// Schema provenance must validate, but does not change connection intent.
	delete(identity, "sourceCommit")
	if node, ok := identity["node"].(map[string]any); ok {
		switch identity["format"] {
		case "clash":
			delete(node, "name")
		case "xray":
			delete(node, "tag")
		}
	}
	return map[string]any{"importProfile": identity}
}

func parseClashDocument(text, id string, source map[string]any) (Record, bool, *ParseError) {
	nodes, recognized, err := clashimport.DecodeDocument([]byte(text), 1)
	if !recognized {
		return nil, false, nil
	}
	if err == clashimport.ErrTooManyNodes || err == nil && len(nodes) != 1 {
		return nil, true, die("для ручного импорта Clash нужен один сервер; список добавьте как подписку")
	}
	if err != nil || nodes[0] == nil {
		return nil, true, die("неправильная структура документа Clash")
	}
	input, err := clashimport.ConvertNode(nodes[0], serverImportChecks())
	if err != nil {
		return nil, true, die("неправильные параметры сервера Clash")
	}
	var rec Record
	if input.Unavailable != nil {
		rec, err = ParseUnavailableClash(input.Unavailable.Fields, id, source)
	} else {
		if input.NativeOutbound != nil {
			rec, err = ParseNativeOutbound(input.NativeOutbound, input.Name, id, source)
		} else {
			rec, err = ParseLink(input.Link, id, source)
		}
		if err == nil && len(input.ClientFields) > 0 {
			rec, err = ApplyClientFields(rec, input.ClientFields)
		}
	}
	if err != nil {
		return nil, true, die("неправильные параметры сервера Clash")
	}
	addNativeImportWarning(rec, clashimport.DocumentWarning)
	for _, warning := range input.Warnings {
		addNativeImportWarning(rec, warning)
	}
	return rec, true, nil
}
