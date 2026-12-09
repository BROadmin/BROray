package routes

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/modules/geodata"
	"github.com/BROadmin/broray/modules/routepolicy"
)

func hNativeDomainPreview(e *engine, c *cgi.Req) (any, error) {
	if c.R.Method == http.MethodGet {
		return map[string]any{"presets": nativeDomainPresets(), "pendingPresets": additionalDomainPresets(false),
			"retiredPresets": retiredDomainPresets}, nil
	}
	if err := requestGuard(c); err != nil {
		return nil, err
	}
	var request struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(c.Body(), &request); err != nil {
		return nil, cgi.E(400, "DOMAIN_PRESET_INVALID", "Выберите готовый доменный набор.")
	}
	preset, ok := nativeDomainPresetByID(request.ID)
	if !ok {
		preview, _, err := e.nativeOwnPreview(c.R.Context(), request.ID)
		return preview, err
	}
	if e.published != nil && !preset.Retired {
		e.refreshPublishedForCard(c.R.Context())
		return e.nativePublishedPreview(c.R.Context(), request.ID, "")
	}
	if len(preset.Domains) != 0 {
		return e.nativePresetPreview(c.R.Context(), request.ID, bundledDomainRevision)
	}
	revision, err := e.geoResolve(c.R.Context(), geodata.GeoSite)
	if err != nil {
		return nil, err
	}
	return e.nativePresetPreview(c.R.Context(), request.ID, revision)
}

type nativeDomainPreview struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Revision string `json:"sourceRevision"`
	Hash     string `json:"sourceSHA256"`
	nativeDomainContent
}

var nativeOwnID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

func (e *engine) nativeOwnPreview(ctx context.Context, id string) (nativeDomainPreview, bool, error) {
	var result nativeDomainPreview
	if !nativeOwnID.MatchString(id) {
		return result, false, cgi.E(400, "DOMAIN_PRESET_INVALID", "Выберите сохранённый доменный список.")
	}
	if list, ok := premiumListByID(id); ok {
		record, err := readNativeDomainRecord(nativeDomainRecordPath(e.root, id), id)
		if err != nil {
			return result, false, err
		}
		if record != nil {
			return record.Preview, false, nil
		}
		saved, err := e.readSavedPremium(list)
		if err != nil {
			return result, false, err
		}
		if saved != nil {
			return *saved, false, nil
		}
		return result, false, cgi.E(400, "DOMAIN_PRESET_INVALID", "Список Premium ещё не сохранён.")
	}
	state, err := routepolicy.ReadState(ctx, e.root)
	if err != nil {
		return result, false, err
	}
	draft, err := readDNSDraft(e.dnsDraftPath(id), id)
	if err != nil {
		return result, false, err
	}
	if draft != nil {
		for _, rule := range state.Rules {
			if rule.ID == id {
				return *draft, rule.Enabled, nil
			}
		}
		return *draft, false, nil
	}
	for _, rule := range state.Rules {
		if rule.ID != id || len(rule.Domains) == 0 || len(rule.CountryCodes) != 0 || len(rule.GeoSiteTags) != 0 {
			continue
		}
		source, err := json.Marshal(rule)
		if err != nil {
			return result, false, err
		}
		matchers := make([]geodata.DomainMatcher, 0, len(rule.Domains))
		for _, entry := range rule.Domains {
			prefix, name, _ := strings.Cut(entry, ":")
			switch prefix {
			case "domain":
				matchers = append(matchers, geodata.DomainMatcher{Kind: geodata.MatchSuffix, Value: name})
			case "full":
				matchers = append(matchers, geodata.DomainMatcher{Kind: geodata.MatchExact, Value: name})
			default:
				return result, false, fmt.Errorf("invalid saved domain matcher")
			}
		}
		return nativeDomainPreview{ID: id, Name: rule.Name, Revision: "own", Hash: fmt.Sprintf("%x", sha256.Sum256(source)),
			nativeDomainContent: nativeDomainSubset(matchers)}, rule.Enabled, nil
	}
	return result, false, cgi.E(400, "DOMAIN_PRESET_INVALID", "Выберите готовый набор или сохранённый доменный список.")
}

func (e *engine) nativePresetPreview(ctx context.Context, id, revision string) (nativeDomainPreview, error) {
	preset, ok := nativeDomainPresetByID(id)
	if !ok {
		return nativeDomainPreview{}, fmt.Errorf("unknown native domain preset")
	}
	if e.published != nil && !preset.Retired {
		return e.nativePublishedPreview(ctx, id, revision)
	}
	if len(preset.Domains) != 0 {
		if revision != bundledDomainRevision {
			return nativeDomainPreview{}, cgi.E(409, "NATIVE_DOMAIN_PREVIEW_CHANGED", "Состав списка изменился. Повторите предпросмотр.")
		}
		content, err := nativeBundledDomainContent(preset)
		if err != nil {
			return nativeDomainPreview{}, err
		}
		return nativeDomainPreview{ID: id, Revision: revision,
			Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(content.Domains, "\n")))), nativeDomainContent: content}, nil
	}
	sources, err := geodata.SourcePlan(geodata.Selection{GeoSiteTags: []string{preset.Tag}}, geodata.Revisions{GeoSite: revision})
	if err != nil {
		return nativeDomainPreview{}, err
	}
	data, err := e.geoFetch(ctx, sources[0])
	if err != nil {
		return nativeDomainPreview{}, err
	}
	content, err := nativePresetContent(data, id)
	if err != nil {
		return nativeDomainPreview{}, err
	}
	return nativeDomainPreview{ID: id, Revision: revision, Hash: fmt.Sprintf("%x", sha256.Sum256(data)), nativeDomainContent: content}, nil
}

type nativeDomainPreset struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Russian bool     `json:"russian,omitempty"`
	Tag     string   `json:"-"`
	Domains []string `json:"-"`
	Retired bool     `json:"-"`
}

// Keep the original identities and sources for lists enabled on older versions.
var retiredDomainPresets = []nativeDomainPreset{
	{ID: "service-hornet", Name: "Hornet", Domains: []string{"hornet.com"}},
	{ID: "service-bluesky", Name: "Bluesky", Tag: "bluesky"},
	{ID: "service-reddit", Name: "Reddit", Tag: "reddit"},
	{ID: "service-vkvideo", Name: "VK Видео", Domains: []string{"vkvideo.ru", "id.vk.com", "vkvideo.live"}},
	{ID: "service-yandex-market", Name: "Яндекс Маркет", Domains: []string{"market.yandex.ru", "passport.yandex.ru", "avatars.mds.yandex.net"}},
	{ID: "service-yandex-disk", Name: "Яндекс Диск", Domains: []string{"disk.yandex.ru", "disk.yandex.com", "360.yandex.ru", "passport.yandex.ru", "yadi.sk"}},
	{ID: "service-alfa", Name: "Альфа-Банк", Domains: []string{"alfabank.ru"}},
	{ID: "service-avito", Name: "Авито", Tag: "avito"},
	{ID: "service-bbc", Name: "BBC News", Tag: "bbc"},
	{ID: "service-canva", Name: "Canva", Tag: "canva"},
	{ID: "service-epic", Name: "Epic Games", Tag: "epicgames"},
	{ID: "service-ozon", Name: "Ozon", Domains: []string{"ozon.ru"}},
	{ID: "service-sber", Name: "СберБанк Онлайн", Domains: []string{"online.sberbank.ru", "sberbank.ru"}},
	{ID: "service-steam", Name: "Steam", Tag: "steam"},
	{ID: "service-tbank", Name: "Т-Банк", Domains: []string{"tbank.ru", "tinkoff.ru"}},
	{ID: "service-vtb", Name: "ВТБ Онлайн", Domains: []string{"online.vtb.ru"}},
	{ID: "service-wildberries", Name: "Wildberries", Domains: []string{"wildberries.ru"}},
}

const bundledDomainRevision = "bundled-v1"

func nativeBundledDomainContent(preset nativeDomainPreset) (nativeDomainContent, error) {
	domains := slices.Clone(preset.Domains)
	for _, name := range domains {
		if !keenetic.ValidNativeDomainName(name) {
			return nativeDomainContent{}, fmt.Errorf("invalid bundled native domain")
		}
	}
	slices.Sort(domains)
	return nativeDomainContent{Domains: slices.Compact(domains), Skipped: []skippedDomainMatcher{}}, nil
}

func nativeDomainPresets() []nativeDomainPreset {
	tags := map[string]string{"chatgpt": "openai", "claude": "anthropic", "wikipedia": "wikimedia"}
	result := make([]nativeDomainPreset, 0, len(builtins))
	for _, b := range builtins {
		if strings.HasPrefix(b.ID, "service-") {
			continue
		}
		tag := tags[b.ID]
		if tag == "" {
			tag = b.ID
		}
		result = append(result, nativeDomainPreset{ID: b.ID, Name: b.Name, Tag: tag})
	}
	return append(result, additionalDomainPresets(true)...)
}

func additionalDomainPresets(available bool) []nativeDomainPreset {
	result := make([]nativeDomainPreset, 0)
	forEachCatalogService(func(service catalogService, russian bool) {
		domains := serviceWebDomains[service.id]
		if service.hasDomainPreset() == available {
			result = append(result, nativeDomainPreset{ID: service.id, Name: service.name, Russian: russian, Tag: service.geoSite, Domains: domains})
		}
	})
	return result
}

func nativeDomainPresetByID(id string) (nativeDomainPreset, bool) {
	for _, p := range nativeDomainPresets() {
		if p.ID == id {
			return p, true
		}
	}
	for _, p := range retiredDomainPresets {
		if p.ID == id {
			p.Retired = true
			return p, true
		}
	}
	return nativeDomainPreset{}, false
}

type skippedDomainMatcher struct {
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	Reason string `json:"reason"`
}

type nativeDomainContent struct {
	Domains []string               `json:"domains"`
	Skipped []skippedDomainMatcher `json:"skipped"`
}

func nativeDomainSubset(matchers []geodata.DomainMatcher) nativeDomainContent {
	result := nativeDomainContent{Domains: []string{}, Skipped: []skippedDomainMatcher{}}
	for _, m := range matchers {
		var kind, reason string
		switch m.Kind {
		case geodata.MatchSuffix:
			name := strings.ToLower(m.Value)
			if keenetic.ValidNativeDomainName(name) {
				result.Domains = append(result.Domains, name)
				continue
			}
			kind, reason = "suffix", "invalid-native-name"
		case geodata.MatchExact:
			kind, reason = "exact", "keenetic-includes-subdomains"
		case geodata.MatchRegexp:
			kind, reason = "regexp", "unsupported-regexp"
		case geodata.MatchKeyword:
			kind, reason = "keyword", "unsupported-keyword"
		default:
			kind, reason = "unknown", "unsupported-type"
		}
		result.Skipped = append(result.Skipped, skippedDomainMatcher{Kind: kind, Value: m.Value, Reason: reason})
	}
	slices.Sort(result.Domains)
	result.Domains = slices.Compact(result.Domains)
	return result
}

func nativePresetContent(data []byte, id string) (nativeDomainContent, error) {
	preset, ok := nativeDomainPresetByID(id)
	if !ok {
		return nativeDomainContent{}, fmt.Errorf("unknown native domain preset")
	}
	if len(preset.Domains) != 0 {
		return nativeBundledDomainContent(preset)
	}
	matchers, err := geodata.GeoSiteMatchers(data, preset.Tag)
	if err != nil {
		return nativeDomainContent{}, err
	}
	return nativeDomainSubset(matchers), nil
}
