package routes

import "strings"

// Services can have a native domain list, a static IP bundle, both, or neither yet.
type catalogService struct {
	id, name, geoSite string
}

var internationalServices = []catalogService{
	{"service-warehouse", "3D Warehouse (SketchUp)", ""},
	{"service-adobe", "Adobe", ""},
	{"service-anydesk", "AnyDesk", ""},
	{"service-autodesk", "Autodesk", ""},
	{"service-binance", "Binance", ""},
	{"service-discord", "Discord", "discord"},
	{"service-element", "Element", ""},
	{"service-envato", "Envato", ""},
	{"service-figma", "Figma", ""},
	{"service-gemini", "Gemini / Google AI Studio", ""},
	{"service-github", "GitHub", "github"},
	{"service-grok", "Grok", ""},
	{"service-hetzner", "Hetzner", ""},
	{"service-jetbrains", "JetBrains", ""},
	{"service-linkedin", "LinkedIn", "linkedin"},
	{"service-manus", "Manus", ""},
	{"service-patreon", "Patreon", "patreon"},
	{"service-pinterest", "Pinterest", ""},
	{"service-protonmail", "Proton Mail", ""},
	{"service-qoder", "Qoder", ""},
	{"service-roblox", "Roblox", ""},
	{"service-signal", "Signal", "signal"},
	{"service-snapchat", "Snapchat", ""},
	{"service-soundcloud", "SoundCloud", "soundcloud"},
	{"service-spotify", "Spotify", "spotify"},
	{"service-tor", "Tor", ""},
	{"service-trae", "TRAE", ""},
	{"service-tuta", "Tuta Mail", ""},
	{"service-twitch", "Twitch", "twitch"},
	{"service-viber", "Viber", "viber"},
	{"service-wechat", "WeChat", ""},
	{"service-windsurf", "Windsurf", ""},
	{"service-x", "X (Twitter)", "twitter"},
	{"service-zoom", "Zoom Meetings", ""},
}

var russianServices = []catalogService{
	{"service-aeroflot", "Аэрофлот", ""},
	{"service-vk", "ВКонтакте", ""},
	{"service-gosuslugi", "Госуслуги", ""},
	{"service-dzen", "Дзен", "dzen"},
	{"service-ivi", "Иви", ""},
	{"service-kinopoisk", "Кинопоиск", ""},
	{"service-mvd", "МВД России", ""},
	{"service-mos", "Мос.ру", ""},
	{"service-ok", "Одноклассники", ""},
	{"service-mail", "Почта Mail", ""},
	{"service-rzd", "РЖД", ""},
	{"service-rosreestr", "Росреестр", ""},
	{"service-smotrim", "Смотрим", ""},
	{"service-sfr", "Социальный фонд России (СФР)", ""},
	{"service-nalog", "ФНС России", ""},
	{"service-yandex", "Яндекс", ""},
	{"service-keenetic", "Keenetic", ""},
	{"service-kion", "KION", ""},
	{"service-okko", "Okko", ""},
	{"service-premier", "PREMIER", ""},
	{"service-rockblack", "RockBlack", ""},
	{"service-rutube", "RUTUBE", "rutube"},
	{"service-viju", "viju", ""},
	{"service-wink", "Wink", ""},
}

// Explicit web endpoints for services without a suitable dedicated GeoSite
// tag. Keep shared authentication hosts specific to the provider and never
// select the whole parent domain for a single product.
var serviceWebDomains = map[string][]string{
	"service-adobe":      {"adobe.com"},
	"service-aeroflot":   {"aeroflot.ru"},
	"service-anydesk":    {"anydesk.com"},
	"service-autodesk":   {"autodesk.com"},
	"service-binance":    {"binance.com"},
	"service-element":    {"element.io", "app.element.io"},
	"service-envato":     {"envato.com"},
	"service-figma":      {"figma.com"},
	"service-gemini":     {"aistudio.google.com", "gemini.google.com", "generativelanguage.googleapis.com"},
	"service-gosuslugi":  {"gosuslugi.ru"},
	"service-grok":       {"grok.com", "x.ai"},
	"service-hetzner":    {"hetzner.com", "hetzner.cloud", "hetzner.de"},
	"service-ivi":        {"ivi.ru"},
	"service-jetbrains":  {"jetbrains.com"},
	"service-keenetic":   {"keenetic.ru"},
	"service-kinopoisk":  {"kinopoisk.ru"},
	"service-kion":       {"kion.ru"},
	"service-mail":       {"mail.ru", "imgsmail.ru"},
	"service-manus":      {"manus.im"},
	"service-mos":        {"mos.ru"},
	"service-mvd":        {"xn--b1aew.xn--p1ai"},
	"service-nalog":      {"nalog.gov.ru", "nalog.ru"},
	"service-ok":         {"ok.ru", "odnoklassniki.ru", "okcdn.ru"},
	"service-okko":       {"okko.ru"},
	"service-pinterest":  {"pinterest.com", "pinimg.com", "pin.it"},
	"service-premier":    {"premier.one"},
	"service-protonmail": {"protonmail.com", "mail.proton.me", "account.proton.me"},
	"service-qoder":      {"qoder.com"},
	"service-roblox":     {"roblox.com", "js.rbxcdn.com", "setup.rbxcdn.com", "static.rbxcdn.com", "roblox-api.arkoselabs.com"},
	"service-rockblack":  {"rockblack.su"},
	"service-rosreestr":  {"rosreestr.gov.ru", "gosuslugi.ru"},
	"service-rzd":        {"rzd.ru", "rzd-bonus.ru"},
	"service-sfr":        {"sfr.gov.ru", "gosuslugi.ru"},
	"service-smotrim":    {"smotrim.ru"},
	"service-snapchat":   {"snapchat.com", "sc-cdn.net"},
	"service-tor":        {"torproject.org"},
	"service-trae":       {"trae.ai"},
	"service-tuta":       {"tuta.com", "tuta.io", "tutanota.com"},
	"service-viju":       {"viju.ru"},
	"service-vk":         {"vk.com", "vk.ru", "vkuseraudio.net", "userapi.com"},
	"service-warehouse":  {"3dwarehouse.sketchup.com"},
	"service-wechat":     {"wechat.com", "weixin.qq.com", "wx.qq.com"},
	"service-windsurf":   {"windsurf.com"},
	"service-wink":       {"wink.ru", "wink.rt.ru"},
	"service-yandex":     {"ya.ru", "yandex.ru", "yandex.com", "yastatic.net"},
	"service-zoom":       {"zoom.com", "zoom.us"},
}

func forEachCatalogService(visit func(service catalogService, russian bool)) {
	for _, service := range internationalServices {
		visit(service, false)
	}
	for _, service := range russianServices {
		visit(service, true)
	}
}

func (s catalogService) hasDomainPreset() bool {
	return s.geoSite != "" || len(serviceWebDomains[s.id]) != 0
}

func (e *engine) additionalStaticServices() []obj {
	services := make([]obj, 0, len(internationalServices)+len(russianServices))
	forEachCatalogService(func(service catalogService, russian bool) {
		bundle, available := findBuiltin(service.id)
		entry := obj{"id": service.id, "name": service.name, "russian": russian, "available": available,
			"domainAvailable": service.hasDomainPreset()}
		if available {
			entry["source"] = bundle.sourceURL()
			if e.published != nil {
				entry["source"] = publicCatalogSite
			}
			if bundle.WebIPv4Only {
				scope := "Проверенные IPv4 для веб-доступа"
				if snapshot, ok := webBATSnapshots[service.id]; ok {
					scope += ": " + strings.Join(snapshot.Hosts, ", ")
				}
				entry["description"] = scope + ". Один IP может использоваться несколькими сайтами."
			}
		}
		services = append(services, entry)
	})
	return services
}
