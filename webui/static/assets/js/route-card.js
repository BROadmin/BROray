(function () {
    "use strict";

    var icons = {
        telegram: "telegram.ico",
        whatsapp: "whatsapp.webp",
        youtube: "youtube.ico",
        chatgpt: "chatgpt.svg",
        facebook: "facebook.ico",
        instagram: "instagram.png",
        meta: "meta.ico",
        tiktok: "tiktok.png",
        speedtest: "speedtest.ico",
        wikipedia: "wikipedia.svg",
        claude: "claude.ico",
        netflix: "netflix-custom.svg",
        "service-github": "github.png",
        "service-roblox": "roblox.png",
        "service-aeroflot": "aeroflot.png?v=8c187354cd3d",
        "service-alfa": "alfa.png?v=5fdaf3a61489",
        "service-avito": "avito.png?v=0263c8c553fb",
        "service-bbc": "bbc.png?v=4f085c9bd2a9",
        "service-bluesky": "bluesky.png?v=648aebd5e6f3",
        "service-canva": "canva.png?v=2bba6f6189f5",
        "service-discord": "discord.png?v=fec05f948a00",
        "service-dzen": "dzen.png?v=6ee2186000f7",
        "service-epic": "epic.png?v=9891e42c0f45",
        "service-facetime": "facetime.png?v=95e39ea2ba5b",
        "service-gemini": "gemini.png?v=e503fceb68f9",
        "service-gosuslugi": "gosuslugi.png?v=5436b5f6d39e",
        "service-kinopoisk": "kinopoisk.png?v=c6fff543c3e3",
        "service-linkedin": "linkedin.png?v=acb3210d5a32",
        "service-mail": "mail.png?v=25053354f34b",
        "service-nalog": "nalog.png?v=eafc29f53cfd",
        "service-ok": "ok.png?v=b3d172f777ba0",
        "service-ozon": "ozon.png?v=ca4056453d2e",
        "service-patreon": "patreon.png?v=e333333a5f32",
        "service-pinterest": "pinterest.png?v=36fe393139fc",
        "service-reddit": "reddit.png?v=b713718c41b3",
        "service-rosreestr": "rosreestr.png?v=78100e1cd47e",
        "service-rutube": "rutube.png?v=3bd041838801",
        "service-rzd": "rzd.svg?v=3136cbb088a4",
        "service-sber": "sber.png?v=97754c0be4f2",
        "service-sfr": "sfr.png?v=9c7c4c2ce655",
        "service-signal": "signal.png?v=e34a4b4db08d",
        "service-snapchat": "snapchat.png?v=4b46a0aaf0d4",
        "service-soundcloud": "soundcloud.png?v=f20304bb7eb9",
        "service-spotify": "spotify.png?v=e9b09e70b5c0",
        "service-steam": "steam.png?v=0a0488ff67f1",
        "service-tbank": "tbank.png?v=683908fadd67",
        "service-twitch": "twitch.png?v=4fd09edbafa4",
        "service-viber": "viber.png?v=781d9b08b275",
        "service-vk": "vk.png?v=2935245aa11f",
        "service-vkvideo": "vkvideo.png?v=2935245aa11f",
        "service-vtb": "vtb.png?v=e0cf8a83fdf3",
        "service-wechat": "wechat.png?v=c35a944e6e0d",
        "service-wildberries": "wildberries.png?v=f455626bd96b",
        "service-x": "x.png?v=0268f9e36913",
        "service-yandex": "yandex.png?v=853fe139979e",
        "service-yandex-disk": "yandex-disk.png?v=b0c179742b43",
        "service-yandex-market": "yandex-market.png?v=2fdf538dd4c7",
        "service-adobe": "adobe.png?v=60735274eeea",
        "service-anydesk": "anydesk.png?v=01e0e61de1ed",
        "service-autodesk": "autodesk.png?v=da18be58dfe3",
        "service-binance": "binance.png?v=c3ecbc9fd019",
        "service-element": "element.png?v=b1388267ffcd",
        "service-envato": "envato.png?v=13328e039761",
        "service-figma": "figma.png?v=d810501d2255",
        "service-grok": "grok.png?v=e858acee0f8b",
        "service-hetzner": "hetzner.png?v=3e0fa98ff0fa",
        "service-hornet": "hornet.png?v=587e1a476eb5",
        "service-ivi": "ivi.png?v=1af81fdfd061",
        "service-jetbrains": "jetbrains.png?v=42de4ebf4b7e",
        "service-keenetic": "keenetic.png?v=6aefba5d7e85",
        "service-kion": "kion.png?v=030374176b6a",
        "service-manus": "manus.png?v=a3d8fd7ed86c",
        "service-mos": "mos.svg?v=74590548d6ce",
        "service-mvd": "mvd.png?v=ac859ec64d80",
        "service-okko": "okko.png?v=9cabefeb9e82",
        "service-premier": "premier.png?v=6648a7e7f561",
        "service-protonmail": "protonmail.svg?v=ed6af1133451",
        "service-qoder": "qoder.svg?v=5e1843cb50c4",
        "service-rockblack": "rockblack.png?v=375e1705b1fb",
        "service-smotrim": "smotrim.png?v=327c851c644a",
        "service-tor": "tor.png?v=2615150f0ae1",
        "service-trae": "trae.png?v=47f5bc7f7d9a",
        "service-tuta": "tuta.svg?v=2482bad21633",
        "service-viju": "viju.svg?v=72696c5495e4",
        "service-warehouse": "warehouse.png?v=60397031a676",
        "service-windsurf": "windsurf.png?v=c71fc2631326",
        "service-wink": "wink.png?v=34d2e484e1ae",
        "service-zoom": "zoom.png?v=649c7ebf99df"
    };

    function serviceIcon(id, className) {
        if (!Object.prototype.hasOwnProperty.call(icons, id)) return null;
        var image = document.createElement("img");
        image.className = className;
        image.src = "/assets/images/routes/" + icons[id];
        image.alt = "";
        image.loading = "lazy";
        image.decoding = "async";
        return image;
    }

    function metrics() {
        var table = document.createElement("table");
        var heading = table.createTHead().insertRow();
        var values = table.createTBody().insertRow();
        table.className = "route-card-table";
        table.setAttribute("aria-label", "Состав и установка маршрутов");
        [["Маршруты", "route-count"], ["Источники", "source-count"], ["Установлено", "presence-count"]].forEach(function (item) {
            var label = document.createElement("th");
            var value = values.insertCell();
            label.scope = "col";
            label.textContent = item[0];
            heading.appendChild(label);
            value.setAttribute("data-field", item[1]);
            value.textContent = "—";
        });
        return table;
    }

    function installation(presence) {
        if (!presence || presence.available !== true || presence.registered !== true) return null;
        var expected = presence.expectedRouteCount;
        var present = presence.presentRouteCount;
        if (!Number.isSafeInteger(expected) || expected <= 0 || !Number.isSafeInteger(present) || present < 0 || present > expected) return null;
        return {text: present + "/" + expected, partial: present > 0 && present < expected, missing: expected - present};
    }

    window.BROrayRouteCard = {metrics: metrics, installation: installation, serviceIcon: serviceIcon};
})();
