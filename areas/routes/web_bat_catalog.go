package routes

import (
	_ "embed"
	"encoding/json"
	"net/netip"
	"net/url"
	"strings"
)

// Review the two source exports and the service endpoints before replacing
// this snapshot. Only public host routes corroborated by both sources ship.
//
//go:embed sources/web-bat-snapshots.json
var webBATSnapshotJSON []byte

const maxWebBATRoutes = 128

type webBATSource struct {
	URL    string
	SHA256 string
}

type webBATSnapshot struct {
	IPv4      []netip.Addr
	Hosts     []string
	RockBlack webBATSource
	ImpDomain webBATSource
}

var webBATSnapshots = readWebBATSnapshots(webBATSnapshotJSON)

func readWebBATSnapshots(data []byte) map[string]webBATSnapshot {
	var snapshots map[string]webBATSnapshot
	if json.Unmarshal(data, &snapshots) != nil {
		return nil
	}
	for id, snapshot := range snapshots {
		if !snapshot.valid() {
			delete(snapshots, id)
		}
	}
	return snapshots
}

func (source webBATSource) from(hosts ...string) bool {
	link, err := url.Parse(source.URL)
	if err != nil || link.Scheme != "https" || link.User != nil || !isHex64(source.SHA256) {
		return false
	}
	for _, host := range hosts {
		if link.Host == host {
			return true
		}
	}
	return false
}

func (snapshot webBATSnapshot) valid() bool {
	if len(snapshot.IPv4) == 0 || len(snapshot.IPv4) > maxWebBATRoutes || len(snapshot.Hosts) == 0 ||
		!snapshot.RockBlack.from("raw.githubusercontent.com", "rockbl.info") || !snapshot.ImpDomain.from("impdomain.com") {
		return false
	}
	routes := make([]string, 0, len(snapshot.IPv4))
	for _, addr := range snapshot.IPv4 {
		if !addr.Is4() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
			return false
		}
		routes = append(routes, netip.PrefixFrom(addr, 32).String())
	}
	kept, _ := filterBogons(sortedUnique(routes))
	return len(kept) == len(routes)
}

func (snapshot webBATSnapshot) bat(provider string, source webBATSource) string {
	var body strings.Builder
	body.WriteString("# " + provider + " source SHA-256 " + source.SHA256 + "\n")
	for _, addr := range snapshot.IPv4 {
		body.WriteString("route add " + addr.String() + " mask 255.255.255.255 0.0.0.0\n")
	}
	return body.String()
}

func webBATBuiltins() []builtin {
	bundles := make([]builtin, 0, len(webBATSnapshots))
	forEachCatalogService(func(service catalogService, _ bool) {
		snapshot, ok := webBATSnapshots[service.id]
		if !ok {
			return
		}
		file := "rockblack-" + service.id + "-ipv4.bat"
		body := snapshot.bat("RockBlack", snapshot.RockBlack)
		bundles = append(bundles, builtin{
			ID: service.id, Name: service.name, MaxSourceBytes: 65536, MaxRoutes: maxWebBATRoutes,
			EmbeddedBAT: body, EmbeddedDate: verifiedBATDate, EmbeddedProvider: "rockblack-vpn",
			EmbeddedURL: snapshot.RockBlack.URL, WebIPv4Only: true,
			Files: []pinnedFile{{Name: file, SHA256: sha256Hex([]byte(body)), Size: len(body)}},
		})
	})
	return bundles
}
