package routes

import (
	"embed"
	"strings"
)

// Each snapshot contains only IPv4 prefixes present in both the pinned
// primary BAT and the corresponding published impDomain BAT. At check time
// the current primary BAT must still contain the same prefix.
//
//go:embed sources/impdomain-*-verified.bat
var impDomainSnapshots embed.FS

var impDomainServices = map[string]string{
	"chatgpt":           "chatgpt.com",
	"claude":            "claude.ai",
	"facebook":          "facebook.com",
	"service-github":    "github.com",
	"service-tuta":      "tuta.io",
	"instagram":         "instagram.com",
	"meta":              "meta.com",
	"netflix":           "netflix.com",
	"speedtest":         "speedtest.net",
	"telegram":          "telegram.org",
	"tiktok":            "tiktok.com",
	"whatsapp":          "whatsapp.com",
	"wikipedia":         "wikipedia.org",
	"youtube":           "youtube.com",
	"service-ivi":       "ivi.ru",
	"service-zoom":      "zoom.us",
	"service-wechat":    "",
	"service-ok":        "",
	"service-rosreestr": "",
}

type supplementalSource struct {
	name, content, url string
}

func (s supplementalSource) digest() string {
	if s.name == "" {
		return ""
	}
	return sha256Hex([]byte(s.content))
}

func verifiedSupplement(id string) supplementalSource {
	if snapshot, ok := webBATSnapshots[id]; ok {
		return supplementalSource{
			name: "impdomain-" + id + "-ipv4.bat", content: snapshot.bat("impDomain", snapshot.ImpDomain), url: snapshot.ImpDomain.URL,
		}
	}
	slug, ok := impDomainServices[id]
	if !ok {
		return supplementalSource{}
	}
	name := "impdomain-" + strings.TrimPrefix(id, "service-") + "-verified.bat"
	body, err := impDomainSnapshots.ReadFile("sources/" + name)
	if err != nil {
		return supplementalSource{}
	}
	sourceURL := "https://impdomain.com/generate"
	if slug != "" {
		sourceURL = "https://impdomain.com/services/" + slug
	}
	return supplementalSource{name, string(body), sourceURL}
}
