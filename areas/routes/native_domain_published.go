package routes

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/keenetic"
)

func (e *engine) nativePublishedPreview(ctx context.Context, id, revision string) (nativeDomainPreview, error) {
	manifest := e.publicListing()
	row := manifest.service(id)
	current := "catalog-" + manifest.Version
	if row.ID == "" || (revision != "" && revision != current) {
		return nativeDomainPreview{}, cgi.E(409, "NATIVE_DOMAIN_PREVIEW_CHANGED", "Состав списка изменился. Повторите предпросмотр.")
	}
	domains, err := e.readPublicFile(ctx, row.Files.Domains)
	if err != nil {
		return nativeDomainPreview{}, cgi.E(502, "NATIVE_DOMAIN_SOURCE_UNAVAILABLE", "Не удалось получить проверенный список доменов из каталога.")
	}
	ip, hash := nativePublishedIPAndHash(row)
	networks, err := e.readPublicFile(ctx, ip)
	if err != nil {
		return nativeDomainPreview{}, cgi.E(502, "NATIVE_DOMAIN_SOURCE_UNAVAILABLE", "Не удалось получить проверенный список IP из каталога.")
	}
	content := nativePublishedContent(domains, networks)
	if len(content.Domains) == 0 {
		return nativeDomainPreview{}, cgi.E(422, "NATIVE_DOMAIN_NO_COMPATIBLE_ENTRIES", "В опубликованном наборе нет совместимых записей для Keenetic.")
	}
	return nativeDomainPreview{ID: id, Revision: current,
		Hash:                hash,
		nativeDomainContent: content}, nil
}

func nativePublishedIPAndHash(row publicService) (publicFile, string) {
	ip := row.Files.IP
	if row.Multipart != nil {
		ip = row.Multipart.IP
	}
	return ip, sha256Hex(fmt.Appendf(nil, "%s\n%s", row.Files.Domains.SHA256, ip.SHA256))
}

func nativePublishedContent(domains, networks []byte) nativeDomainContent {
	content := nativeDomainContent{Domains: []string{}, Skipped: []skippedDomainMatcher{}}
	for _, raw := range strings.Split(string(domains), "\n") {
		name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
		if name == "" || strings.HasPrefix(name, "#") {
			continue
		}
		if keenetic.ValidNativeDomainName(name) {
			content.Domains = append(content.Domains, name)
		} else {
			content.Skipped = append(content.Skipped, skippedDomainMatcher{Kind: "suffix", Value: name, Reason: "invalid-native-name"})
		}
	}
	for _, raw := range strings.Split(string(networks), "\n") {
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		host, ok := keenetic.DNSRouteTarget(raw)
		reason := "invalid-native-ip"
		switch {
		case ok:
			if addr, valid := premiumIP(host); valid {
				content.Domains = append(content.Domains, addr.String())
				continue
			} else if _, err := netip.ParseAddr(host); err == nil {
				reason = "non-public-ip"
			}
		default:
			if _, err := netip.ParsePrefix(raw); err == nil {
				reason = "keenetic-host-ip-only"
			}
		}
		content.Skipped = append(content.Skipped, skippedDomainMatcher{Kind: "ip", Value: raw, Reason: reason})
	}
	if len(content.Domains) > 0 {
		content.Domains = sortedUnique(content.Domains)
	}
	return content
}
