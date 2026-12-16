package dns

import (
	"context"
	"net/netip"
	"strings"
	"time"

	kn "github.com/BROadmin/broray/internal/keenetic"
)

func (s *service) capabilities(ctx context.Context, obs observed) map[string]any {
	version := map[string]any{}
	if s.d.App != nil && s.d.App.T != nil {
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := s.d.App.T.Show(bounded, "show/version", &version); err != nil {
			version = nil
		}
	}
	firmware, _ := version["release"].(string)
	if len(firmware) > 64 || strings.ContainsAny(firmware, "\r\n\x00") {
		firmware = ""
	}
	inventory, valid := kn.InstalledComponents(version)
	component, source, code := "unknown", "unavailable", "DOT_CAPABILITY_UNKNOWN"
	if valid {
		component, source, code = "missing", "show-version.ndw.components", "DOT_COMPONENT_MISSING"
		if inventory["dns-tls"] {
			component, code = "present", ""
		}
	}
	runtime, ok := obs.Runtime.(runtimeObs)
	runtimeProof := ok && obs.Determinate && obs.RuntimeReconciled && runtime.Determinate && runtime.SystemProxyTLSSections == 1
	if runtimeProof {
		if component == "missing" {
			component, source, code = "unknown", "conflicting-observations", "DOT_CAPABILITY_CONFLICT"
		} else if component == "unknown" {
			component, source, code = "present", "reconciled-system-tls", ""
		}
	}
	ipv6 := "unknown"
	if component == "missing" {
		ipv6 = "component-missing"
	}
	if component == "present" && runtimeProof {
		for _, row := range runtime.Dot {
			ip, err := netip.ParseAddr(row.Address)
			if err == nil && ip.Is6() && !ip.Is4In6() && row.clean() {
				ipv6 = "confirmed"
				break
			}
		}
	}
	evidence := ""
	if ipv6 == "confirmed" {
		evidence = "reconciled-router-runtime"
	}
	return map[string]any{"dotComponent": component, "source": source, "code": code, "firmware": firmware,
		"ipv6DoT": ipv6, "ipv6Evidence": evidence, "minimumFirmware": nil}
}

func addCapabilities(status, capabilities map[string]any) {
	status["capabilities"] = capabilities
	switch capabilities["dotComponent"] {
	case "present":
		status["supported"] = true
	case "missing":
		status["supported"] = false
		status["mutationAvailable"] = false
		status["mutationBlockedReason"] = "dot-component-missing"
		status["deleteEligible"] = false
		status["deleteBlockedReason"] = "dot-component-missing"
	default:
		status["supported"] = nil
	}
}
