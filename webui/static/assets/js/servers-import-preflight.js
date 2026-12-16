(function () {
    "use strict";

    var SUMMARY_URL =
        "/api/servers/summary.cgi";

    var IMPORT_URL =
        "/api/servers/import.cgi";

    var IMPORT_KEY =
        "uri";

    var state = {
        busy: false,
        valid: false,
        readyValue: null,
        items: [],
        importModes: Object.create(null),
        importModeOptions: Object.create(null),
        observers: Object.create(null),
        observerOptions: Object.create(null),
        message: "",
        messageType: "neutral"
    };
    var fileGeneration = 0;
    var fileReading = false;

    async function importFile(file) {
        if (!file || state.busy) return;
        resetPreflight(true);
        var generation = fileGeneration;
        var chooser = document.getElementById("server-import-file");
        state.busy = fileReading = true;
        if (chooser) chooser.disabled = true;
        setButton("Чтение файла…", true);
        try {
            if (file.size > 65536) throw new Error("Файл превышает 64 КБ.");
            var bytes = await file.arrayBuffer();
            if (generation !== fileGeneration) return;
            var value;
            try { value = new TextDecoder("utf-8", {fatal: true}).decode(bytes); }
            catch (_) { throw new Error("Файл должен быть текстом в кодировке UTF-8."); }
            if (new TextEncoder().encode(JSON.stringify({uri: value, preview: true})).length > 65536) {
                throw new Error("Конфигурация вместе с оформлением запроса превышает 64 КБ.");
            }
            findField().value = value;
        } catch (error) {
            if (generation === fileGeneration) BROrayUI.toast(
                error.message === "Файл превышает 64 КБ." || error.message === "Файл должен быть текстом в кодировке UTF-8." ||
                error.message === "Конфигурация вместе с оформлением запроса превышает 64 КБ."
                    ? error.message : "Не удалось прочитать файл конфигурации.", "error");
        } finally {
            if (generation === fileGeneration) resetPreflight(true);
        }
    }

    function trim(value) {
        return String(
            value === null || value === undefined
                ? ""
                : value
        ).replace(
            /^[\s\u00a0]+|[\s\u00a0]+$/g,
            ""
        );
    }

    function safeDecode(value) {
        try {
            return decodeURIComponent(value);
        } catch (error) {
            return value;
        }
    }

    function normalizeProtocol(value) {
        value = trim(value).toLowerCase();

        if (value === "hy2") {
            return "hysteria2";
        }

        if (value === "ss") {
            return "shadowsocks";
        }

        return value;
    }

    function normalizeHost(value) {
        value = trim(value).toLowerCase();

        if (
            value.charAt(0) === "[" &&
            value.charAt(value.length - 1) === "]"
        ) {
            value = value.substring(
                1,
                value.length - 1
            );
        }

        return value;
    }

    function cleanName(value) {
        value = trim(value)
            .replace(/[\u0000-\u001f\u007f]/g, "")
            .replace(/\s+/g, " ");

        if (value.length > 96) {
            value = value.substring(0, 96);
        }

        return value;
    }

    function parsePort(value) {
        var port = Number(value);

        if (
            !isFinite(port) ||
            Math.floor(port) !== port ||
            port < 1 ||
            port > 65535
        ) {
            throw new Error(
                "Порт должен быть числом от 1 до 65535."
            );
        }

        return port;
    }

    function isUuid(value) {
        return /^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i
            .test(value);
    }

    function canonical(
        protocol,
        host,
        port
    ) {
        return [
            normalizeProtocol(protocol),
            normalizeHost(host),
            String(port)
        ].join("|");
    }

    function decodeBase64(value) {
        var normalized = trim(value)
            .replace(/-/g, "+")
            .replace(/_/g, "/")
            .replace(/\s/g, "");

        var binary;
        var encoded = "";
        var index;
        var hex;

        while (normalized.length % 4) {
            normalized += "=";
        }

        try {
            binary = window.atob(normalized);
        } catch (error) {
            throw new Error(
                "VMess содержит некорректные данные Base64."
            );
        }

        for (index = 0; index < binary.length; index++) {
            hex = binary.charCodeAt(index)
                .toString(16);

            if (hex.length < 2) {
                hex = "0" + hex;
            }

            encoded += "%" + hex;
        }

        try {
            return decodeURIComponent(encoded);
        } catch (error) {
            return binary;
        }
    }

    function parseVmess(raw) {
        var encoded = raw.substring(
            raw.indexOf("://") + 3
        );

        var separator = encoded.search(/[?#]/);

        if (separator !== -1) {
            encoded = encoded.substring(0, separator);
        }

        var decoded = decodeBase64(encoded);
        var data;

        try {
            data = JSON.parse(decoded);
        } catch (error) {
            throw new Error(
                "VMess содержит некорректный JSON."
            );
        }

        var host = normalizeHost(
            data.add || data.host || ""
        );

        if (!host) {
            throw new Error(
                "В VMess не указан адрес сервера."
            );
        }

        var port = parsePort(data.port);

        var userId = trim(data.id);

        if (!userId) {
            throw new Error(
                "В VMess отсутствует идентификатор пользователя."
            );
        }

        if (!isUuid(userId)) {
            throw new Error(
                "VMess содержит некорректный UUID."
            );
        }

        var transport = trim(
            data.net || data.type || "tcp"
        ).toLowerCase();

        var security = trim(
            data.tls ||
            data.security ||
            "none"
        ).toLowerCase();

        if (
            security === "" ||
            security === "0"
        ) {
            security = "none";
        }

        var name = cleanName(
            data.ps ||
            data.name ||
            "VMess " + host + ":" + port
        );

        return {
            raw: raw,
            protocol: "vmess",
            name: name,
            host: host,
            port: port,
            transport: transport,
            security: security,
            canonical:
                canonical("vmess", host, port)
        };
    }

    function parseStandard(raw) {
        var parsed;

        try {
            parsed = new URL(raw);
        } catch (error) {
            throw new Error(
                "Некорректный формат URI."
            );
        }

        var protocol = normalizeProtocol(
            parsed.protocol.replace(/:$/, "")
        );

        if (
            protocol !== "vless" &&
            protocol !== "trojan" &&
            protocol !== "hysteria2" &&
            protocol !== "shadowsocks"
        ) {
            throw new Error(
                "Неподдерживаемый протокол: " +
                protocol +
                "."
            );
        }

        var host = normalizeHost(parsed.hostname);

        if (!host) {
            throw new Error(
                "Не указан адрес сервера."
            );
        }

        var port = parsePort(parsed.port);

        var username = safeDecode(
            parsed.username || ""
        );

        var password = safeDecode(
            parsed.password || ""
        );

        var credential = username;

        if (password) {
            credential += ":" + password;
        }

        if (protocol === "vless") {
            if (!username) {
                throw new Error(
                    "В VLESS отсутствует UUID."
                );
            }

            if (!isUuid(username)) {
                throw new Error(
                    "VLESS содержит некорректный UUID."
                );
            }
        }

        if (
            protocol === "trojan" &&
            !credential
        ) {
            throw new Error(
                "В Trojan отсутствует пароль."
            );
        }

        if (
            protocol === "hysteria2" &&
            !credential
        ) {
            throw new Error(
                "В Hysteria2 отсутствует пароль."
            );
        }

        if (
            protocol === "shadowsocks" &&
            !username
        ) {
            throw new Error(
                "В Shadowsocks отсутствуют данные доступа."
            );
        }

        var query = parsed.searchParams;

        var transport;

        if (protocol === "hysteria2") {
            transport = "hysteria2";
        } else if (protocol === "shadowsocks") {
            transport = "raw";
        } else {
            transport = trim(
                query.get("type") ||
                query.get("network") ||
                "tcp"
            ).toLowerCase();
        }

        var security;

        if (protocol === "trojan") {
            security = trim(
                query.get("security") || "tls"
            ).toLowerCase();
        } else if (protocol === "hysteria2") {
            security = "tls";
        } else if (protocol === "shadowsocks") {
            security = "none";
        } else {
            security = trim(
                query.get("security") || "none"
            ).toLowerCase();
        }

        var fragment = parsed.hash
            ? parsed.hash.substring(1)
            : "";

        var name = cleanName(
            safeDecode(fragment) ||
            protocol.toUpperCase() +
                " " +
                host +
                ":" +
                port
        );

        return {
            raw: raw,
            protocol: protocol,
            name: name,
            host: host,
            port: port,
            transport: transport,
            security: security,
            canonical:
                canonical(protocol, host, port)
        };
    }

    function parseUri(raw) {
        var match = /^([A-Za-z][A-Za-z0-9+.-]*):\/\//.exec(
            raw
        );

        if (!match) {
            throw new Error(
                "Строка не является URI-конфигурацией."
            );
        }

        var protocol = normalizeProtocol(match[1]);

        if (protocol === "vmess") {
            return parseVmess(raw);
        }

        if (
            protocol === "vless" ||
            protocol === "trojan" ||
            protocol === "hysteria2" ||
            protocol === "shadowsocks"
        ) {
            return parseStandard(raw);
        }

        throw new Error(
            "Поддерживаются только vless://, vmess://, " +
            "trojan://, hysteria2:// и ss://."
        );
    }

    function parseInput(value) {
        if (value.length > 262144) {
            throw new Error(
                "Общий объём конфигураций слишком большой."
            );
        }

        // An INI is one profile, including comments and peer sections.
        if (/^(?:\s*(?:[#;][^\n]*\n))*\s*\[Interface\]/.test(value)) {
            return [{line:1,raw:value,error:value.length>65536?"Конфигурация WireGuard слишком длинная.":null,duplicate:null,importState:"ready"}];
        }
        // JSON is one private document. Only the backend validates it;
        // browser JSON.parse would erase duplicate keys before that check.
        if (/^\s*[\[{]/.test(value)) {
            return [{line:1,raw:value,error:null,duplicate:null,importState:"ready"}];
        }
        // A Clash YAML profile or bare node is one document. Preserve its
        // exact bytes for backend duplicate-key, bounds and singleton checks.
        if (/^(?:proxies|type|'proxies'|'type'|"proxies"|"type")[ \t]*:/m.test(value.replace(/^\uFEFF/, ""))) {
            return [{line:1,raw:value,error:null,duplicate:null,importState:"ready"}];
        }
        // Keep encoded documents intact, including line wrapping. The server
        // decodes one envelope and enforces its single-endpoint contract.
        var compactEnvelope = value.replace(/[\r\n\t ]/g, "");
        if (/^[A-Za-z0-9+/_-]+={0,2}$/.test(compactEnvelope) &&
            compactEnvelope.length >= 4 && compactEnvelope.length % 4 !== 1) {
            return [{line:1,raw:value,error:null,duplicate:null,importState:"ready"}];
        }
        var lines = value
            .split(/\r?\n/)
            .map(trim)
            .filter(function (line) {
                return line !== "";
            });

        if (!lines.length) {
            throw new Error(
                "Введите хотя бы одну URI-конфигурацию."
            );
        }

        if (lines.length > 50) {
            throw new Error(
                "За один раз можно проверить не более 50 серверов."
            );
        }

        return lines.map(function (line, index) {
            var item = {
                line: index + 1,
                raw: line,
                error: null,
                duplicate: null,
                importState: "ready"
            };

            if (line.length > 16384) {
                item.error =
                    "Строка конфигурации слишком длинная.";

                return item;
            }

            // Only frame lines here. The installed backend owns URI semantics.
            if (!/^(vless|vmess|trojan|hysteria2|hy2|ss|vpn|socks|socks5|http|https):\/\//i.test(line)) {
                item.error = "Неподдерживаемая схема URI.";
            }

            return item;
        });
    }

    function unwrap(payload) {
        if (
            payload &&
            payload.success === true &&
            payload.data !== undefined
        ) {
            return payload.data;
        }

        return payload;
    }

    function errorMessage(error) {
        if (
            error &&
            error.payload &&
            error.payload.error &&
            error.payload.error.message
        ) {
            return error.payload.error.message;
        }

        if (
            error &&
            error.payload &&
            error.payload.message
        ) {
            return error.payload.message;
        }

        return error && error.message
            ? error.message
            : "Операция завершилась ошибкой.";
    }

    function request(url, options) {
        return BROrayUI
            .apiRequest(url, options)
            .then(unwrap);
    }

    function findCard() {
        return (
            document.getElementById(
                "server-import-card"
            ) ||
            document.querySelector(
                ".server-import-card"
            )
        );
    }

    function findForm() {
        var card = findCard();

        return (
            document.getElementById(
                "server-import-form"
            ) ||
            (
                card
                    ? card.querySelector("form")
                    : null
            )
        );
    }

    function findField() {
        var card = findCard();

        return (
            document.getElementById("server-uri") ||
            document.getElementById(
                "server-import-uri"
            ) ||
            document.getElementById(
                "server-config"
            ) ||
            document.getElementById(
                "server-import-config"
            ) ||
            (
                card
                    ? card.querySelector(
                        "textarea, " +
                        "input[name*='uri'], " +
                        "input[type='url'], " +
                        "input[type='text']"
                    )
                    : null
            )
        );
    }

    function findSubmit() {
        var form = findForm();

        if (!form) {
            return null;
        }

        return (
            form.querySelector(
                "button[type='submit']"
            ) ||
            form.querySelector(
                "input[type='submit']"
            ) ||
            Array.prototype.filter.call(
                form.querySelectorAll("button"),
                function (button) {
                    return /импорт|добав|провер/i.test(
                        trim(button.textContent)
                    );
                }
            )[0] ||
            null
        );
    }

    function closestButton(node) {
        while (
            node &&
            node !== document &&
            node.nodeType === 1
        ) {
            if (
                String(node.tagName).toLowerCase() ===
                "button"
            ) {
                return node;
            }

            node = node.parentNode;
        }

        return null;
    }

    function create(
        tag,
        className,
        content
    ) {
        var node = document.createElement(tag);

        if (className) {
            node.className = className;
        }

        if (
            content !== undefined &&
            content !== null
        ) {
            node.textContent = String(content);
        }

        return node;
    }

    function setButton(label, busy) {
        var button = findSubmit();

        if (!button) {
            return;
        }

        button.disabled = Boolean(busy);

        if (busy) {
            button.setAttribute("aria-busy", "true");
        } else {
            button.removeAttribute("aria-busy");
        }

        if (
            String(button.tagName).toLowerCase() ===
            "input"
        ) {
            button.value = label;
        } else {
            button.textContent = label;
        }
    }

    function previewRoot() {
        return document.getElementById(
            "server-import-preflight"
        );
    }

    function ensureInterface() {
        var card = findCard();
        var field = findField();

        if (!card || !field) {
            return false;
        }

        field.setAttribute("spellcheck", "false");
        field.setAttribute(
            "autocapitalize",
            "none"
        );

        if (!field.getAttribute("placeholder")) {
            field.setAttribute(
                "placeholder",
                [
                    "vless://...",
                    "vmess://...",
                    "trojan://...",
                    "hysteria2://...",
                    "ss://...",
                    "vpn://... (AmneziaWG — только сохранение)",
                    '{"protocol":"vless", ...} или профиль Xray JSON с одним сервером'
                ].join("\n")
            );
        }

        if (
            !document.getElementById(
                "server-import-preflight-hint"
            )
        ) {
            var hint = create(
                "p",
                "server-import-preflight-hint"
            );

            hint.id =
                "server-import-preflight-hint";

            hint.textContent =
                "Поддерживаются VLESS, VMess, Trojan, " +
                "Hysteria2, Shadowsocks, SOCKS/HTTP и WireGuard. AmneziaWG (vpn://) можно сохранить без подключения. " +
                "Xray JSON с roundRobin, random, leastPing или leastLoad сохраняется как один профиль. Для leastPing и leastLoad нужен наблюдатель. Обычный JSON и Clash YAML/JSON принимаются с одним сервером. Можно загрузить файл .json, .yaml, .yml, .txt, .conf или .ini. Несколько ссылок вставляйте по одной на строку.";

            var fieldContainer =
                field.closest
                    ? field.closest(".field")
                    : field.parentNode;

            if (!fieldContainer) {
                fieldContainer = field.parentNode;
            }

            if (fieldContainer) {
                fieldContainer.appendChild(hint);
            }
        }

        if (!previewRoot()) {
            var preview = create(
                "section",
                "server-import-preflight"
            );

            preview.id =
                "server-import-preflight";

            preview.hidden = true;
            preview.setAttribute(
                "aria-live",
                "polite"
            );

            var anchor =
                field.closest
                    ? field.closest(".field")
                    : field.parentNode;

            if (!anchor) {
                anchor = field;
            }

            if (anchor.parentNode) {
                anchor.parentNode.insertBefore(
                    preview,
                    anchor.nextSibling
                );
            } else {
                card.appendChild(preview);
            }
        }

        if (!state.busy && !state.valid) {
            setButton(
                "Проверить конфигурацию",
                false
            );
        }

        return true;
    }

    function observerKey(item) {
        return JSON.stringify([item.raw, item.importMode || "", item.importItem || 0]);
    }

    function requestImportPreview(item) {
        var body = {uri:item.raw, preview:true};
        if (item.importMode) body.importMode = item.importMode;
        if (item.importItem) body.importItem = item.importItem;
        if (item.observer) body.observer = item.observer;
        return request(IMPORT_URL, {method:"POST", body:body}).then(unwrap);
    }

    function previewItems(items) {
        var inserted = Object.create(null);
        function settle(item, data) {
            if (data && typeof data.error === "string") {
                item.error = data.error;
            } else if (data && Array.isArray(data.observerChoices) && !item.observer) {
                item.observerChoices = data.observerChoices;
                state.observerOptions[observerKey(item)] = data.observerChoices;
            } else {
                if (!data || typeof data.canonical !== "string" ||
                    !/^[0-9a-f]{64}$/.test(data.canonical)) {
                    throw new Error("Роутер не подтвердил разбор конфигурации.");
                }
                Object.keys(data).forEach(function (key) { item[key] = data[key]; });
                if (inserted[item.canonical]) {
                    item.duplicate = "Эта конфигурация повторяется во вставленном списке.";
                }
                inserted[item.canonical] = true;
            }
        }
        return items.reduce(function (previous, item) {
            return previous.then(async function (output) {
                item.importMode = state.importModes[item.raw];
                item.importModeChoices = state.importModeOptions[item.raw];
                item.observer = state.observers[observerKey(item)];
                item.observerChoices = state.observerOptions[observerKey(item)];
                try {
                    var data = await requestImportPreview(item);
                    if (data && !item.importMode && Array.isArray(data.importModeChoices)) {
                        item.importModeChoices = data.importModeChoices;
                        state.importModeOptions[item.raw] = data.importModeChoices;
                    } else if (data && item.importMode && Array.isArray(data.items) && data.items.length) {
                        for (var index = 0; index < data.items.length; index++) {
                            var row = data.items[index];
                            var child = {raw:item.raw, line:row.importItem, importItem:row.importItem,
                                importMode:item.importMode, importState:"ready"};
                            if (index === 0) child.importModeChoices = item.importModeChoices;
                            if (Array.isArray(row.observerChoices)) {
                                child.observerChoices = row.observerChoices;
                                child.observer = state.observers[observerKey(child)];
                                if (child.observer) row = await requestImportPreview(child);
                            }
                            settle(child, row);
                            output.push(child);
                        }
                        return output;
                    } else {
                        settle(item, data);
                    }
                } catch (error) {
                    if (error.status === 401) throw error;
                    item.error = errorMessage(error);
                }
                output.push(item);
                return output;
            });
        }, Promise.resolve([]));
    }

    function statusFor(item) {
        if (item.importState === "importing") {
            return {
                className: "is-checking",
                title: "Импортируется"
            };
        }

        if (item.importState === "imported") {
            return {
                className: "is-imported",
                title: "Импортирован"
            };
        }

        if (item.importState === "failed") {
            return {
                className: "is-error",
                title: "Ошибка"
            };
        }

        if (item.error) {
            return {
                className: "is-error",
                title: "Ошибка"
            };
        }

        if (item.importModeChoices && !item.importMode) {
            return {className:"is-checking", title:"Выберите способ импорта"};
        }
        if (item.observerChoices && !item.observer) {
            return {className: "is-checking", title: "Выберите наблюдателя"};
        }

        if (item.duplicate) {
            return {
                className: "is-duplicate",
                title: "Дубликат"
            };
        }

        if (item.connectionSupport && item.connectionSupport.supported === false) {
            return {className: "is-ready", title: item.connectionSupport.mode === "requires-core" ? "Обновите Xray" : "Только сохранение"};
        }

        return {
            className: "is-ready",
            title: "Готов"
        };
    }

    function appendDetail(
        root,
        label,
        value
    ) {
        var detail = create(
            "div",
            "server-import-preview-detail"
        );

        detail.appendChild(
            create("span", "", label)
        );

        detail.appendChild(
            create(
                "strong",
                "",
                value || "—"
            )
        );

        root.appendChild(detail);
    }

    function renderObserverChoice(item) {
        var field = create("label", "server-form-note server-import-observer", "Наблюдатель Xray");
        var select = create("select");
        var empty = create("option", "", "Выберите наблюдателя");
        empty.value = "";
        select.appendChild(empty);
        item.observerChoices.forEach(function (choice) {
            var name = {observatory: "Обычный", burstObservatory: "Серийный"}[choice.id];
            if (typeof name !== "string") return;
            var probeHost = choice.probeURL ? new URL(choice.probeURL).hostname : null;
            var details = choice.available ? [choice.subjectCount + " вых.", choice.probeInterval, probeHost] : ["Недоступен"];
            var option = create("option", "", [name].concat(details.filter(Boolean)).join(" · "));
            option.value = choice.id;
            option.disabled = choice.available !== true;
            select.appendChild(option);
        });
        select.value = item.observer || "";
        select.disabled = state.busy;
        select.addEventListener("change", function () {
            if (state.busy || state.items.indexOf(item) < 0) return;
            state.observers[observerKey(item)] = select.value;
            validateInput();
        });
        field.appendChild(select);
        return field;
    }

    function renderImportModeChoice(item) {
        var block = create("div");
        var field = create("label", "server-form-note server-import-observer", "Способ импорта");
        block.appendChild(field);
        var select = create("select");
        var empty = create("option", "", "Выберите способ импорта");
        empty.value = "";
        select.appendChild(empty);
        item.importModeChoices.forEach(function (choice) {
            var option = create("option", "", choice.label);
            option.value = choice.id;
            select.appendChild(option);
            if (choice.id === item.importMode && choice.warning) {
                block.appendChild(create("p", "server-form-note", choice.warning));
            }
        });
        select.value = item.importMode || "";
        select.disabled = state.busy;
        select.addEventListener("change", function () {
            if (state.busy || state.items.indexOf(item) < 0) return;
            state.importModes[item.raw] = select.value;
            validateInput();
        });
        field.appendChild(select);
        return block;
    }

    function renderPreview() {
        var root = previewRoot();

        if (!root) {
            return;
        }

        root.innerHTML = "";
        root.hidden = false;

        var header = create(
            "div",
            "server-import-preflight-header"
        );

        var heading = create("div");

        heading.appendChild(
            create(
                "span",
                "eyebrow",
                "Предварительная проверка"
            )
        );

        heading.appendChild(
            create(
                "h3",
                "",
                "Результат разбора конфигураций"
            )
        );

        heading.appendChild(
            create(
                "p",
                "",
                state.message
            )
        );

        header.appendChild(heading);

        var totalBadge = create(
            "span",
            "server-import-preflight-summary " +
                "is-" +
                state.messageType,
            state.items.length
                ? String(state.items.length)
                : "0"
        );

        header.appendChild(totalBadge);
        root.appendChild(header);

        var list = create(
            "div",
            "server-import-preview-list"
        );

        state.items.forEach(function (item) {
            var status = statusFor(item);

            var article = create(
                "article",
                "server-import-preview-item " +
                    status.className
            );

            article.setAttribute(
                "data-import-line",
                String(item.line)
            );

            var top = create(
                "div",
                "server-import-preview-top"
            );

            top.appendChild(
                create(
                    "strong",
                    "server-import-preview-name",
                    item.name ||
                    "Строка " + item.line
                )
            );

            top.appendChild(
                create(
                    "span",
                    "server-import-preview-status " +
                        status.className,
                    status.title
                )
            );

            article.appendChild(top);

            if (item.importModeChoices) {
                article.appendChild(renderImportModeChoice(item));
                if (!item.importMode) {
                    list.appendChild(article);
                    return;
                }
            }
            if (item.observerChoices) {
                article.appendChild(renderObserverChoice(item));
                if (!item.observer) {
                    list.appendChild(article);
                    return;
                }
            }

            if (item.error || item.duplicate) {
                article.appendChild(
                    create(
                        "p",
                        "server-import-preview-error",
                        item.error ||
                        item.duplicate
                    )
                );

                list.appendChild(article);
                return;
            }

            article.appendChild(
                create(
                    "p",
                    "server-import-preview-endpoint",
                    item.xrayProfile ? "Единый профиль Xray" : item.host + ":" + item.port
                )
            );

            var tags = create(
                "div",
                "server-import-preview-tags"
            );

            [
                item.protocol,
                item.transport,
                item.security
            ].forEach(function (value) {
                tags.appendChild(
                    create(
                        "span",
                        "server-tag",
                        value
                    )
                );
            });

            article.appendChild(tags);

            if (item.connectionSupport && item.connectionSupport.supported === false && item.connectionSupport.mode !== "requires-core") {
                article.appendChild(create("p", "server-form-note",
                    "Конфигурация будет сохранена без возможности подключения."));
            }

            if (item.connectionSupport && item.connectionSupport.message) {
                article.appendChild(create("p", "server-form-note", item.connectionSupport.message));
            }
            if (item.connectionSupport && item.connectionSupport.notice) {
                article.appendChild(create("p", "server-form-note", item.connectionSupport.notice));
            }
            (item.importWarnings || []).forEach(function (warning) {
                article.appendChild(create("p", "server-form-note", String(warning)));
            });

            var details = create(
                "div",
                "server-import-preview-details"
            );

            if (item.xrayProfile) {
                appendDetail(details, "Стратегия", item.xrayProfile.strategy);
                appendDetail(details, "Выходы", item.xrayProfile.outboundCount);
                appendDetail(details, "Группы", item.xrayProfile.balancerCount);
                appendDetail(details, "Правила", item.xrayProfile.ruleCount);
            } else {
                appendDetail(details, "Адрес", item.host);
                appendDetail(details, "Порт", item.port);
                appendDetail(details, "Транспорт", item.transport);
                appendDetail(details, "Защита", item.security);
            }

            article.appendChild(details);

            if (item.importState === "failed") {
                article.appendChild(
                    create(
                        "p",
                        "server-import-preview-error",
                        item.importError ||
                        "Импорт завершился ошибкой."
                    )
                );
            }

            list.appendChild(article);
        });

        root.appendChild(list);
    }

    function resetPreflight(hidePreview) {
        fileGeneration++;
        fileReading = false;
        var chooser = document.getElementById("server-import-file");
        if (chooser) { chooser.value = ""; chooser.disabled = false; }
        state.busy = false;
        state.valid = false;
        state.readyValue = null;
        state.items = [];
        state.importModes = Object.create(null);
        state.importModeOptions = Object.create(null);
        state.observers = Object.create(null);
        state.observerOptions = Object.create(null);
        state.message = "";
        state.messageType = "neutral";

        if (hidePreview) {
            var root = previewRoot();

            if (root) {
                root.hidden = true;
                root.innerHTML = "";
            }
        }

        setButton(
            "Проверить конфигурацию",
            false
        );
    }

    function validateInput() {
        if (!ensureInterface()) {
            BROrayUI.toast(
                "Форма импорта не найдена.",
                "error"
            );

            return;
        }

        var field = findField();
        var value = field ? field.value : "";

        var items;

        try {
            items = parseInput(value);
        } catch (error) {
            state.items = [
                {
                    line: 1,
                    error: error.message,
                    importState: "ready"
                }
            ];

            state.message =
                "Конфигурации не готовы к импорту.";

            state.messageType = "error";
            state.valid = false;
            state.readyValue = null;

            renderPreview();

            setButton(
                "Проверить повторно",
                false
            );

            return;
        }

        state.busy = true;
        state.valid = false;
        state.readyValue = null;
        state.items = items;
        state.message =
            "Проверяется список сохранённых серверов…";
        state.messageType = "checking";

        renderPreview();

        setButton(
            "Проверка…",
            true
        );

        var hasParseErrors =
            items.some(function (item) {
                return Boolean(item.error);
            });

        if (hasParseErrors) {
            state.busy = false;
            state.message =
                "Исправьте ошибки в конфигурациях.";
            state.messageType = "error";

            renderPreview();

            setButton(
                "Проверить повторно",
                false
            );

            return;
        }

        previewItems(items).then(function (previewed) {
            items = state.items = previewed;

            var blocked =
                items.some(function (item) {
                    return Boolean(
                        item.error ||
                        item.duplicate
                    );
                });
            var choosing = items.some(function (item) { return item.observerChoices && !item.observer; });
            var choosingMode = items.some(function (item) { return item.importModeChoices && !item.importMode; });

            state.busy = false;

            if (blocked) {
                state.valid = false;
                state.readyValue = null;
                state.message =
                    "Обнаружены ошибки или дубликаты. " +
                    "Импорт заблокирован.";
                state.messageType = "error";

                setButton(
                    "Проверить повторно",
                    false
                );
            } else if (choosing || choosingMode) {
                state.valid = false;
                state.readyValue = null;
                state.message = choosingMode ? "Выберите способ импорта профиля Xray."
                    : "Выберите наблюдателя Xray для каждого профиля.";
                state.messageType = "neutral";
                setButton("Проверить конфигурацию", true);
            } else {
                state.valid = true;
                state.readyValue = value;
                state.message =
                    "Все обязательные параметры заполнены. " +
                    "Дубликаты не найдены.";
                state.messageType = "ready";

                setButton(
                    items.length === 1
                        ? "Импортировать сервер"
                        : "Импортировать серверы: " +
                            items.length,
                    false
                );
            }

            renderPreview();
        }).catch(function (error) {
            state.busy = false;
            state.valid = false;
            state.readyValue = null;
            state.message =
                "Не удалось проверить сохранённые серверы: " +
                errorMessage(error);
            state.messageType = "error";

            renderPreview();

            setButton(
                "Проверить повторно",
                false
            );

            if (error.status === 401) {
                BROrayUI.redirectToLogin();
            }
        });
    }

    function updateItemState(
        index,
        importState,
        importError
    ) {
        if (!state.items[index]) {
            return;
        }

        state.items[index].importState =
            importState;

        state.items[index].importError =
            importError || null;

        renderPreview();
    }

    function delay(milliseconds) {
        return new Promise(function (resolve) {
            window.setTimeout(
                resolve,
                milliseconds
            );
        });
    }

    function importNext(index) {
        if (index >= state.items.length) {
            return Promise.resolve();
        }

        var item = state.items[index];

        updateItemState(
            index,
            "importing"
        );

        state.message =
            "Импортируется " +
            (index + 1) +
            " из " +
            state.items.length +
            "…";

        state.messageType = "checking";

        renderPreview();

        setButton(
            "Импорт " +
                (index + 1) +
                " из " +
                state.items.length +
                "…",
            true
        );

        var requestBody = {};

        // API field names are part of the backend contract. Never derive
        // them from presentation-layer DOM attributes such as name=server-uri.
        requestBody[IMPORT_KEY] = item.raw;
        if (item.observer) requestBody.observer = item.observer;
        if (item.importMode) {
            requestBody.importMode = item.importMode;
            requestBody.importItem = item.importItem;
            requestBody.importCanonical = item.canonical;
        }

        return request(
            IMPORT_URL,
            {
                method: "POST",
                body: requestBody
            }
        ).then(function () {
            updateItemState(
                index,
                "imported"
            );

            return delay(160);
        }).then(function () {
            return importNext(index + 1);
        }).catch(function (error) {
            updateItemState(
                index,
                "failed",
                errorMessage(error)
            );

            throw {
                index: index,
                original: error
            };
        });
    }

    function refreshServers() {
        var refresh =
            document.getElementById(
                "refresh-servers"
            );

        if (refresh) {
            refresh.click();
        }
    }

    function importValidated() {
        var field = findField();

        if (
            !field ||
            !state.valid ||
            state.readyValue !== field.value
        ) {
            resetPreflight(false);
            validateInput();
            return;
        }

        state.busy = true;

        importNext(0).then(function () {
            var imported = state.items.length;

            state.message =
                "Импорт успешно завершён.";
            state.messageType = "ready";

            renderPreview();

            BROrayUI.toast(
                imported === 1
                    ? "Сервер импортирован."
                    : "Импортировано серверов: " +
                        imported +
                        ".",
                "success"
            );

            refreshServers();

            field.value = "";

            window.setTimeout(function () {
                resetPreflight(true);

                var cancel =
                    document.getElementById(
                        "cancel-import"
                    );

                if (cancel) {
                    cancel.click();
                }
            }, 700);
        }).catch(function (failure) {
            state.busy = false;
            state.valid = false;
            state.readyValue = null;

            var imported = state.items.filter(
                function (item) {
                    return (
                        item.importState ===
                        "imported"
                    );
                }
            ).length;

            state.message =
                "Импорт остановлен. Успешно: " +
                imported +
                " из " +
                state.items.length +
                ".";

            state.messageType = "error";

            renderPreview();

            setButton(
                "Проверить повторно",
                false
            );

            refreshServers();

            BROrayUI.toast(
                errorMessage(
                    failure.original || failure
                ),
                "error"
            );
        });
    }

    function runPrimaryAction() {
        if (state.busy) {
            return;
        }

        var field = findField();

        if (
            state.valid &&
            field &&
            state.readyValue === field.value
        ) {
            importValidated();
        } else {
            validateInput();
        }
    }

    document.addEventListener(
        "submit",
        function (event) {
            var form = findForm();

            if (!form || event.target !== form) {
                return;
            }

            event.preventDefault();
            event.stopPropagation();
            event.stopImmediatePropagation();

            runPrimaryAction();
        },
        true
    );

    document.addEventListener(
        "click",
        function (event) {
            var button = closestButton(
                event.target
            );

            if (!button) {
                return;
            }

            var submit = findSubmit();

            if (
                submit &&
                button === submit
            ) {
                event.preventDefault();
                event.stopPropagation();
                event.stopImmediatePropagation();

                runPrimaryAction();
                return;
            }

            if (button.id === "cancel-import") {
                resetPreflight(true);
                return;
            }

            if (button.id === "toggle-import") {
                window.setTimeout(
                    ensureInterface,
                    0
                );
            }
        },
        true
    );

    document.addEventListener(
        "input",
        function (event) {
            var field = findField();

            if (field && event.target === field && fileReading) resetPreflight(true);

            if (
                field &&
                event.target === field &&
                !state.busy
            ) {
                resetPreflight(true);
            }
        },
        true
    );

    document.addEventListener("change", function (event) {
        if (event.target.id === "server-import-file") importFile(event.target.files[0]);
    });

    function initialize() {
        ensureInterface();

        var attempts = 0;

        var timer = window.setInterval(
            function () {
                attempts++;

                if (
                    ensureInterface() ||
                    attempts >= 20
                ) {
                    window.clearInterval(timer);
                }
            },
            250
        );
    }

    if (document.readyState === "loading") {
        document.addEventListener(
            "DOMContentLoaded",
            initialize
        );
    } else {
        initialize();
    }
})();
