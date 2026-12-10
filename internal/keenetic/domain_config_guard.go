package keenetic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
)

type domainConfigGuardKey struct{}

type domainConfigGuard struct {
	transport Transport
	startup   string
	persist   func(string) error
}

// WithDomainConfigGuard attaches the saved-configuration checkpoint for one
// journaled domain group to the existing mutation context.
func WithDomainConfigGuard(ctx context.Context, t Transport, startup string, persist func(string) error) context.Context {
	return context.WithValue(ctx, domainConfigGuardKey{}, &domainConfigGuard{transport: t, startup: startup, persist: persist})
}

// CheckDomainConfig protects independent, unsaved Keenetic edits. A retry may
// save a partial change only against the exact previously recorded startup
// image, and only if all differences are confined to its own group and binding.
func CheckDomainConfig(ctx context.Context, group, iface string) (bool, error) {
	guard, _ := ctx.Value(domainConfigGuardKey{}).(*domainConfigGuard)
	if guard == nil {
		return false, nil
	}
	running, err := guard.transport.RunningConfig(ctx)
	if err != nil {
		return false, errors.Join(ErrDomainCancelConfigUnconfirmed, err)
	}
	startup, err := guard.transport.StartupConfig(ctx)
	if err != nil {
		return false, errors.Join(ErrDomainCancelConfigUnconfirmed, err)
	}
	runOutside, runOK := domainConfigOutsideGroup(running, group, iface)
	savedOutside, savedOK := domainConfigOutsideGroup(startup, group, iface)
	if !runOK || !savedOK || !slices.Equal(runOutside, savedOutside) {
		return false, ErrDomainCancelConfigUnconfirmed
	}
	digest := sha256.Sum256([]byte(strings.Join(normalize(startup), "\n")))
	savedHash := hex.EncodeToString(digest[:])
	if !equalConfig(running, startup) {
		if guard.startup != savedHash {
			return false, ErrDomainCancelConfigUnconfirmed
		}
		return true, nil
	}
	if guard.startup != savedHash {
		if err := guard.persist(savedHash); err != nil {
			return false, err
		}
		guard.startup = savedHash
	}
	return false, nil
}

func domainConfigOutsideGroup(lines []string, group, iface string) ([]string, bool) {
	lines = normalize(lines)
	if len(lines) == 0 || !nativeDomainGroup.MatchString(group) || !ValidProxyName(iface) {
		return nil, false
	}
	exact := func(field string) bool { return strings.Trim(field, "\"'") == group }
	var outside []string
	groups, bindings := 0, 0
	route := func(fields []string) bool {
		return len(fields) >= 4 && fields[0] == "route" && fields[1] == "object-group" &&
			exact(fields[2]) && strings.Trim(fields[3], "\"'") == iface &&
			!slices.ContainsFunc(fields[4:], func(option string) bool { return option != "auto" && option != "reject" })
	}
	indented := func(line string) bool { return line[0] == ' ' || line[0] == '\t' }
	for len(lines) != 0 {
		if indented(lines[0]) {
			return nil, false
		}
		end := 1
		for end < len(lines) && indented(lines[end]) {
			end++
		}
		block := lines[:end]
		lines = lines[end:]
		header := strings.Fields(block[0])
		if slices.ContainsFunc(header, exact) {
			switch {
			case len(header) == 3 && header[0] == "object-group" && header[1] == "fqdn" && exact(header[2]):
				groups++
			case header[0] == "dns-proxy" && route(header[1:]) && len(block) == 1:
				bindings++
			default:
				return nil, false
			}
			continue
		}
		dnsProxy := strings.TrimSpace(block[0]) == "dns-proxy"
		body := make([]string, 0, len(block)-1)
		for _, line := range block[1:] {
			fields := strings.Fields(line)
			if slices.ContainsFunc(fields, exact) {
				if !dnsProxy || !route(fields) {
					return nil, false
				}
				bindings++
				continue
			}
			body = append(body, line)
		}
		if !dnsProxy || len(body) != 0 {
			outside = append(outside, block[0])
			outside = append(outside, body...)
		}
	}
	return outside, len(outside) > 0 && groups <= 1 && bindings <= 1
}

func (r *RCI) saveDomainConfig(ctx context.Context, group, iface string) error {
	if _, err := CheckDomainConfig(ctx, group, iface); err != nil {
		return err
	}
	if err := r.nativeDomainCommand(ctx, "system configuration save"); err != nil {
		return err
	}
	if guard, _ := ctx.Value(domainConfigGuardKey{}).(*domainConfigGuard); guard != nil {
		_, err := waitSavedConfig(ctx, guard.transport, nil)
		return err
	}
	return nil
}
