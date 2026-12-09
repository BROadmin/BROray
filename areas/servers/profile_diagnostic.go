package servers

import (
	"context"
	"fmt"
	"net/netip"
	"reflect"
	"regexp"
	"time"

	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/xray"
)

var diagnosticRange = regexp.MustCompile(`^[0-9]{1,10}(-[0-9]{1,10})?$`)

func diagnosticMode(value any, allowed ...string) string {
	mode, _ := value.(string)
	if in(mode, allowed...) {
		return mode
	}
	return ""
}

func diagnosticSettings(out map[string]any) map[string]any {
	stream, _ := out["streamSettings"].(map[string]any)
	transport := diagnosticMode(stream["network"], "raw", "tcp", "xhttp", "splithttp", "ws", "grpc", "httpupgrade",
		"kcp", "hysteria", "quic", "xdrive")
	if transport == "tcp" {
		transport = "raw"
	}
	if transport == "splithttp" {
		transport = "xhttp"
	}
	result := map[string]any{
		"protocol": diagnosticMode(out["protocol"], "vless", "vmess", "trojan", "shadowsocks", "socks", "http",
			"wireguard", "hysteria", "hysteria2", "masque"),
		"transport": transport,
		"security":  diagnosticMode(stream["security"], "none", "tls", "reality"),
	}
	mux := map[string]any{}
	if enabled, ok := get(out, "mux", "enabled").(bool); ok {
		mux["enabled"] = enabled
	}
	for _, field := range []string{"concurrency", "xudpConcurrency"} {
		if value, ok := freshSigned(get(out, "mux", field), 16); ok {
			mux[field] = value
		}
	}
	if mode := diagnosticMode(get(out, "mux", "xudpProxyUDP443"), "allow", "reject", "skip"); mode != "" {
		mux["xudpProxyUDP443"] = mode
	}
	result["muxConfigured"] = len(mux) != 0
	result["mux"] = mux
	if transport == "xhttp" {
		settings := get(stream, "xhttpSettings")
		if settings == nil {
			settings = get(stream, "splithttpSettings")
		}
		mode := diagnosticMode(get(settings, "mode"), "auto", "packet-up", "stream-up", "stream-one")
		if mode == "" {
			mode = "auto"
		}
		result["xhttpMode"] = mode
		xmux := get(settings, "extra", "xmux")
		if xmux == nil {
			xmux = get(settings, "xmux")
		}
		result["xmux"] = diagnosticXMux(xmux)
		if down := get(settings, "extra", "downloadSettings"); down != nil {
			download := get(down, "xhttpSettings")
			if download == nil {
				download = get(down, "splithttpSettings")
			}
			result["xhttpDownloadXMux"] = diagnosticXMux(get(download, "extra", "xmux"))
		}
	}
	return result
}

func diagnosticXMux(xmux any) map[string]any {
	result := map[string]any{}
	for _, field := range []string{"maxConcurrency", "maxConnections", "cMaxReuseTimes", "hMaxRequestTimes", "hMaxReusableSecs", "hKeepAlivePeriod"} {
		switch v := get(xmux, field).(type) {
		case string:
			if diagnosticRange.MatchString(v) {
				result[field] = v
			}
		default:
			if n, ok := freshSigned(v, 32); ok {
				result[field] = n
			}
		}
	}
	return result
}

func diagnosticOutbound(config []byte, tag string) map[string]any {
	v, err := strictjson.Decode(config)
	if err != nil {
		return nil
	}
	rows, _ := get(v, "outbounds").([]any)
	var selected map[string]any
	for _, row := range rows {
		if out, ok := row.(map[string]any); ok && out["tag"] == tag {
			if selected != nil {
				return nil
			}
			selected = out
		}
	}
	return selected
}

func diagnosticListener(config []byte, pid int, executable string) bool {
	v, err := strictjson.Decode(config)
	if err != nil {
		return false
	}
	rows, _ := get(v, "inbounds").([]any)
	for _, row := range rows {
		if get(row, "protocol") != "socks" || get(row, "tag") != "socks" {
			continue
		}
		addr, err := netip.ParseAddr(asString(get(row, "listen")))
		port, valid := freshUnsigned(get(row, "port"), 16)
		if err != nil || !valid || port == 0 {
			return false
		}
		if addr.IsUnspecified() {
			addr = netip.IPv6Loopback()
			if asString(get(row, "listen")) == "0.0.0.0" {
				addr = netip.MustParseAddr("127.0.0.1")
			}
		}
		owner, err := reserve.CaptureProcess(pid, executable)
		if err != nil {
			return false
		}
		_, err = reserve.VerifyListener(owner, netip.AddrPortFrom(addr, uint16(port)))
		return err == nil
	}
	return false
}

// ProfileDiagnosticForRecord is the same allowlist for a validated proposal.
func ProfileDiagnosticForRecord(rec Record) map[string]any {
	out := diagnosticRecordOutbound(rec)
	if out == nil {
		return nil
	}
	return diagnosticSettings(out)
}

func diagnosticRecordOutbound(rec Record) map[string]any {
	cfg, err := XrayConfig(rec, GenSettings{Listen: "127.0.0.1"}, "diagnostics")
	if err != nil {
		return nil
	}
	return diagnosticOutbound(cfg, "proxy")
}

func diagnosticMuxOrigins(rec Record, out, settings map[string]any) map[string]string {
	origins := map[string]string{}
	mux, _ := settings["mux"].(map[string]any)
	saved := diagnosticRecordOutbound(rec)
	matches := saved != nil && reflect.DeepEqual(saved["settings"], out["settings"]) &&
		reflect.DeepEqual(saved["protocol"], out["protocol"]) && reflect.DeepEqual(saved["streamSettings"], out["streamSettings"])
	savedMux, _ := diagnosticSettings(saved)["mux"].(map[string]any)
	for field, value := range mux {
		source := "xray-config"
		if matches && reflect.DeepEqual(value, savedMux[field]) {
			source = diagnosticMode(get(rec, "source", "muxFields", field), "profile", "happ-body", "happ-header", "happ-transport-guard")
			if source == "" {
				source = "profile"
			}
		}
		origins[field] = source
	}
	return origins
}

func (s *svc) effectiveProfileDiagnostic(ctx context.Context) map[string]any {
	if s.d.App == nil || s.d.App.Xray == nil {
		return map[string]any{"state": "unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	p := s.d.App.Xray
	snapshot := p.RuntimeSnapshot()
	if !snapshot.Running {
		return map[string]any{"state": "stopped"}
	}
	id := ActiveID(s.d)
	raw, tag, err := p.ProfileConfig(snapshot)
	if err != nil {
		return map[string]any{"state": "unconfirmed", "reason": "launch-config-unconfirmed"}
	}
	executable := fmt.Sprintf("/proc/%d/exe", snapshot.PID)
	if !diagnosticListener(raw, snapshot.PID, executable) {
		return map[string]any{"state": "unconfirmed", "reason": "listener-unconfirmed"}
	}
	_, hot := reserve.HotLayoutSocket(raw)
	if hot {
		if tag == "" || tag == "broray-reserve-blocked" || p.VerifyReserveOutboundIfCurrent(ctx, snapshot, tag) != nil {
			return map[string]any{"state": "unconfirmed", "reason": "reserve-selector-unconfirmed"}
		}
	} else {
		tag = "proxy"
	}
	out := diagnosticOutbound(raw, tag)
	if out == nil {
		return map[string]any{"state": "unconfirmed", "reason": "outbound-unconfirmed"}
	}
	settings := diagnosticSettings(out)
	facts := map[string]any{"state": "observed", "source": "supervised-xray-config", "applied": settings}
	version, _ := xray.Version(ctx, executable)
	if version != "" {
		facts["xrayVersion"] = version
	}
	if version == "26.11.9" {
		mux := get(settings, "mux")
		enabled := get(mux, "enabled") == true
		tcp, _ := freshSigned(get(mux, "concurrency"), 16)
		udp, _ := freshSigned(get(mux, "xudpConcurrency"), 16)
		effective := map[string]any{"enabled": enabled}
		if enabled {
			if tcp >= 0 && tcp < 128 {
				tcp = 128
			}
			mode := diagnosticMode(get(mux, "xudpProxyUDP443"), "allow", "skip", "reject")
			if mode == "" {
				mode = "reject"
			}
			effective["tcpConcurrency"], effective["xudpConcurrency"], effective["udp443Policy"] = tcp, udp, mode
		}
		facts["effectiveMux"] = effective
	}
	if record, err := ReadRecord(s.d, id); err == nil {
		facts["muxSources"] = diagnosticMuxOrigins(record, out, settings)
		source, _ := get(record, "source", "subscriptionId").(string)
		if source != "" && s.d.Svc.SubscriptionsPendingProfile != nil {
			if pending := s.d.Svc.SubscriptionsPendingProfile(source, id); pending != nil {
				facts["pending"] = pending
				facts["pendingSettingsDiffer"] = !reflect.DeepEqual(settings, pending)
			}
		}
	}
	if _, currentTag, err := p.ProfileConfig(snapshot); err != nil || (hot && currentTag != tag) || ActiveID(s.d) != id {
		return map[string]any{"state": "unconfirmed", "reason": "profile-changed-during-read"}
	}
	return facts
}
