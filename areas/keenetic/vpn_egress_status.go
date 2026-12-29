package keenetic

import (
	"context"
	"github.com/BROadmin/broray/internal/compat"
)

// Compare the generated file only. This is not a claim about a socket
// already opened by Xray, nor permission to restart it from a status read.
func (s *service) reportVPNBinding(ctx context.Context, st map[string]any, sn snapshots) {
	if st["ownershipConfirmed"] != true || st["upstreamReachable"] != true {
		return
	}
	doc, ok := compat.ReadObject(s.d.Root.XrayConfig())
	if !ok {
		return
	}
	obs, _ := doc["outbounds"].([]any)
	if len(obs) == 0 {
		return
	}
	device, err := s.resolveVPNEgress(ctx, sn.running)
	state := "matched"
	if err != nil {
		state = "unavailable"
	} else {
		seen := false
		for _, raw := range obs {
			ob, _ := raw.(map[string]any)
			switch ob["protocol"] {
			case "freedom", "blackhole", "dns", "loopback":
				continue
			case nil:
				state = "unknown"
				continue
			}
			seen = true
			stream, _ := ob["streamSettings"].(map[string]any)
			sock, _ := stream["sockopt"].(map[string]any)
			bound, _ := sock["interface"].(string)
			if bound != device {
				state = "pending"
				break
			}
		}
		if !seen {
			return
		}
	}
	st["vpnEgressConfig"] = state
	var msg, code string
	switch state {
	case "pending":
		msg = "Выбранное подключение Keenetic не совпадает с конфигурацией Xray. Требуется повторное применение конфигурации VPN."
		code = "VPN_EGRESS_PENDING"
	case "unavailable":
		msg = "Не удалось подтвердить выбранное подключение VPN. Проверьте его состояние в Keenetic."
		code = "VPN_EGRESS_UNAVAILABLE"
	default:
		return
	}
	problems, _ := st["problems"].([]string)
	st["problems"] = uniqueSorted(append(problems, msg))
	if health, ok := st["health"].(map[string]any); ok {
		if health["severity"] == "ok" {
			health["severity"] = "warning"
		}
		health["consistent"] = false
		reasons, _ := health["reasons"].([]any)
		health["reasons"] = append(reasons, map[string]any{"code": code, "message": msg, "details": nil})
	}
}
