package routes

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BROadmin/broray/modules/geodata"
)

func TestNativeDomainSubsetDoesNotWidenMatchers(t *testing.T) {
	content := nativeDomainSubset([]geodata.DomainMatcher{
		{Kind: geodata.MatchSuffix, Value: "Video.Example"},
		{Kind: geodata.MatchSuffix, Value: "video.example"},
		{Kind: geodata.MatchExact, Value: "exact.example"},
		{Kind: geodata.MatchRegexp, Value: "^cdn[0-9]+\\.example$"},
		{Kind: geodata.MatchKeyword, Value: "keyword"},
		{Kind: geodata.MatchSuffix, Value: "*.invalid.example"},
	})
	if !reflect.DeepEqual(content.Domains, []string{"video.example"}) {
		t.Fatal("unrepresentable entries became native suffixes", content.Domains)
	}
	want := []skippedDomainMatcher{
		{Kind: "exact", Value: "exact.example", Reason: "keenetic-includes-subdomains"},
		{Kind: "regexp", Value: "^cdn[0-9]+\\.example$", Reason: "unsupported-regexp"},
		{Kind: "keyword", Value: "keyword", Reason: "unsupported-keyword"},
		{Kind: "suffix", Value: "*.invalid.example", Reason: "invalid-native-name"},
	}
	if !reflect.DeepEqual(content.Skipped, want) {
		t.Fatal("skipped expressions not preserved", content.Skipped)
	}
}

func TestNativeDomainCatalogPinnedSource(t *testing.T) {
	path := os.Getenv("BRORAY_NATIVE_DOMAIN_TEST_SOURCE")
	if path == "" {
		core := os.Getenv("BRORAY_XRAY_BIN")
		if core == "" {
			t.Skip("BRORAY_XRAY_BIN and adjacent pinned data fixtures required")
		}
		path = filepath.Join(filepath.Dir(core), "dlc.dat")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if hash := fmt.Sprintf("%x", sha256.Sum256(data)); hash != "c449116a9ad4cf406a31c23ff254b94f4d341db0c2d5ad2924410daa62b4277b" {
		t.Fatal("pinned GeoSite fixture changed", hash)
	}
	for _, b := range builtins {
		if strings.HasPrefix(b.ID, "service-") {
			continue
		}
		if preset, ok := nativeDomainPresetByID(b.ID); !ok || preset.Name != b.Name {
			t.Fatal("existing catalog entry is missing", b.ID)
		}
	}
	for _, preset := range nativeDomainPresets() {
		content, err := nativePresetContent(data, preset.ID)
		if err != nil || len(content.Domains) == 0 {
			t.Errorf("%s has no compatible source content: %v", preset.ID, err)
		}
	}
	env := newEnv(t)
	resolves := 0
	env.e.geoResolve = func(_ context.Context, kind geodata.Kind) (string, error) {
		resolves++
		if kind != geodata.GeoSite {
			t.Fatalf("unexpected source %q", kind)
		}
		return strings.Repeat("a", 40), nil
	}
	env.e.geoFetch = func(_ context.Context, source geodata.Source) ([]byte, error) {
		if !reflect.DeepEqual(source.Tags, []string{"openai"}) {
			t.Fatal("preview selected the wrong GeoSite tag", source.Tags)
		}
		return data, nil
	}
	const endpoint = "/api/routes/native-domain-preview.cgi"
	env.wantErr(env.callH("POST", endpoint, `{"id":"chatgpt"}`, nil), 403, "CSRF_REJECTED")
	env.wantErr(env.callH("POST", endpoint, `{"id":"discord"}`, policyHeaders), 400, "DOMAIN_PRESET_INVALID")
	env.wantErr(env.callH("POST", endpoint, `{"id":"service-facetime"}`, policyHeaders), 400, "DOMAIN_PRESET_INVALID")
	bundled := env.mustOK(env.callH("POST", endpoint, `{"id":"service-nalog"}`, policyHeaders))
	if bundled["sourceRevision"] != bundledDomainRevision || !reflect.DeepEqual(bundled["domains"], []any{"nalog.gov.ru", "nalog.ru"}) {
		t.Fatal("incorrect bundled preview", bundled)
	}
	if resolves != 0 {
		t.Fatal("invalid or unguarded request reached upstream")
	}
	preview := env.mustOK(env.callH("POST", endpoint, `{"id":"chatgpt"}`, policyHeaders))
	if preview["id"] != "chatgpt" || len(preview["domains"].([]any)) == 0 || len(preview["skipped"].([]any)) == 0 || resolves != 1 {
		t.Fatal("preview did not return compatible and omitted source entries")
	}
}

func TestAdditionalServicesAcrossRouteCatalogs(t *testing.T) {
	env := newEnv(t)
	expected := [][]string{
		[]string{"3D Warehouse (SketchUp)", "Adobe", "AnyDesk", "Autodesk", "Binance", "ChatGPT (OpenAI)", "Claude", "Discord", "Element", "Envato", "Facebook", "Figma", "Gemini / Google AI Studio", "GitHub", "Grok", "Hetzner", "Instagram", "JetBrains", "LinkedIn", "Manus", "Meta", "Netflix", "Patreon", "Pinterest", "Proton Mail", "Qoder", "Roblox", "Signal", "Snapchat", "SoundCloud", "Speedtest", "Spotify", "Telegram", "TikTok", "Tor", "TRAE", "Tuta Mail", "Twitch", "Viber", "WhatsApp", "Wikipedia", "Windsurf", "X (Twitter)", "YouTube", "Zoom Meetings", "WeChat"},
		[]string{"Аэрофлот", "ВКонтакте", "Госуслуги", "Дзен", "Иви", "Кинопоиск", "МВД России", "Мос.ру", "Одноклассники", "Почта Mail", "РЖД", "Росреестр", "Смотрим", "Социальный фонд России (СФР)", "ФНС России", "Яндекс", "Keenetic", "KION", "Okko", "PREMIER", "RockBlack", "RUTUBE", "viju", "Wink"},
	}
	static := env.mustOK(env.get("/api/routes/catalog-summary.cgi"))
	domain := env.mustOK(env.get("/api/routes/native-domain-preview.cgi"))
	staticCards := map[string]map[string]any{}
	for _, raw := range static["bundles"].([]any) {
		card := raw.(map[string]any)
		card["name"] = sub(card, "metadata")["name"]
		staticCards[card["id"].(string)] = card
	}
	for _, raw := range static["additionalServices"].([]any) {
		card := raw.(map[string]any)
		staticCards[card["id"].(string)] = card
	}
	if len(staticCards) != approvedBATCount || len(anyList(domain["pendingPresets"])) != 0 {
		t.Fatalf("want %d unique static route cards and no pending domain cards, got %d and %d", approvedBATCount, len(staticCards), len(anyList(domain["pendingPresets"])))
	}
	want := [2]map[string]bool{{}, {}}
	for group, names := range expected {
		for _, name := range names {
			want[group][name] = true
		}
	}
	registry := make(map[string]bool)
	for _, field := range []string{"presets", "pendingPresets"} {
		for _, raw := range domain[field].([]any) {
			preset := raw.(map[string]any)
			id, name := preset["id"].(string), preset["name"].(string)
			group := 0
			if preset["russian"] == true {
				group = 1
			}
			staticCard := staticCards[id]
			if registry[id] || !want[group][name] || staticCard["name"] != name ||
				(staticCard["russian"] == true) != (group == 1) {
				t.Fatalf("catalogs disagree about service %s: %v / %v", id, preset, staticCard)
			}
			if domainAvailable, ok := staticCard["domainAvailable"]; ok && domainAvailable != (field == "presets") {
				t.Fatalf("domain action should match catalog readiness: %s", id)
			}
			registry[id] = true
			delete(want[group], name)
		}
	}
	if len(registry) != approvedBATCount || len(want[0]) != 0 || len(want[1]) != 0 {
		t.Fatalf("missing domain cards: foreign %v, Russian %v", want[0], want[1])
	}
	retired := domain["retiredPresets"].([]any)
	if len(retired) != 17 {
		t.Fatalf("want 17 retained domain presets, got %d", len(retired))
	}
	for _, raw := range retired {
		id := raw.(map[string]any)["id"].(string)
		if _, ok := nativeDomainPresetByID(id); !ok || staticCards[id] != nil || registry[id] {
			t.Fatalf("retired preset should stay manageable outside both active catalogs: %s", id)
		}
	}
	env.wantErr(env.callH("POST", "/api/routes/native-domain-apply.cgi",
		`{"id":"service-canva","action":"enable","sourceRevision":"bundled-v1","sourceSHA256":"unused"}`, policyHeaders), 400, "DOMAIN_PRESET_RETIRED")
	env.wantErr(env.callH("POST", "/api/routes/native-domain-apply.cgi",
		`{"id":"service-hornet","action":"enable","sourceRevision":"bundled-v1","sourceSHA256":"unused"}`, policyHeaders), 400, "DOMAIN_PRESET_RETIRED")
	if spotify, ok := nativeDomainPresetByID("service-spotify"); !ok || spotify.Tag != "spotify" || !registry[spotify.ID] {
		t.Fatal("Spotify must return with its existing domain identity")
	}
	if zoom, ready := findBuiltin("service-zoom"); !ready || zoom.sourceURL() != zoomIPv4URL {
		t.Fatal("the Zoom Meetings BAT must use the official IPv4 scope")
	}
	for id, hosts := range map[string][]any{
		"service-snapchat":  {"sc-cdn.net", "snapchat.com"},
		"service-pinterest": {"pin.it", "pinimg.com", "pinterest.com"},
		"service-kinopoisk": {"kinopoisk.ru"},
		"service-yandex":    {"ya.ru", "yandex.com", "yandex.ru", "yastatic.net"},
		"service-ok":        {"odnoklassniki.ru", "ok.ru", "okcdn.ru"},
		"service-zoom":      {"zoom.com", "zoom.us"},
	} {
		preview := env.mustOK(env.callH("POST", "/api/routes/native-domain-preview.cgi", `{"id":"`+id+`"}`, policyHeaders))
		if preview["sourceRevision"] != bundledDomainRevision || !reflect.DeepEqual(preview["domains"], hosts) {
			t.Fatalf("wrong bundled domain scope for %s: %v", id, preview)
		}
	}
}
