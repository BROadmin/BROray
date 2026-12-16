(function () {
    "use strict";

    // Hotfix r2: account for the real Keenetic DoT/DoH capacity before apply.
    var TEST_TTL_MS = 10 * 60 * 1000;
    var STATUS_REFRESH_INTERVAL_MS = 30000;
    var status = null;
    var selected = Object.create(null);
    var busy = false;
    var autoSaving = false;
    var autoUnconfirmed = false;
    var autoGeneration = 0;
    var statusReadSerial = 0;
    var selectionInitialized = false;
    var pollTimer = null;

    function byId(id) { return document.getElementById(id); }
    function create(tag, className, text) {
        var node = document.createElement(tag);
        if (className) node.className = className;
        if (text !== undefined && text !== null) node.textContent = String(text);
        return node;
    }
    function setText(id, value) {
        var node = byId(id);
        if (node) node.textContent = value === null || value === undefined || value === "" ? "—" : String(value);
    }
    function unwrap(payload) {
        var error;
        if (payload && payload.success === false) {
            error = new Error(payload.error && payload.error.message ? payload.error.message : "Операция DNS-over-TLS завершилась ошибкой.");
            error.code = payload.error ? payload.error.code : null;
            error.details = payload.error ? payload.error.details : null;
            error.status = payload.status || null;
            throw error;
        }
        return payload && Object.prototype.hasOwnProperty.call(payload, "data") ? payload.data : payload;
    }
    function request(url, options) {
        return window.BROrayUI.apiRequest(url, options || {}).then(unwrap);
    }
    function formatDate(value) {
        var date;
        if (!value) return "Не выполнялась";
        date = new Date(value);
        return isNaN(date.getTime()) ? String(value) : date.toLocaleString("ru-RU");
    }
    function testTimeFresh(test) {
        if (!test || typeof test.testedEpoch !== "number" || !isFinite(test.testedEpoch) || test.testedEpoch <= 0) return false;
        var age = Date.now() - test.testedEpoch * 1000;
        return age >= 0 && age <= TEST_TTL_MS;
    }
    function testFresh(test) {
        return Boolean(test && test.ok === true && testTimeFresh(test));
    }

    function selectedIds() {
        return Object.keys(selected).filter(function (id) { return selected[id] === true; });
    }
    function selectedServers() {
        var ids = selectedIds();
        return status ? status.servers.filter(function (server) { return ids.indexOf(server.id) >= 0; }) : [];
    }
    function testedSelectedCount() {
        return selectedServers().filter(function (server) { return testFresh(server.test); }).length;
    }
    function presentSelectedCount() {
        return selectedServers().filter(function (server) { return server.present === true; }).length;
    }
    function allSelectedTested() {
        var servers = selectedServers();
        return servers.length > 0 && servers.every(function (server) { return testFresh(server.test); });
    }
    function effectivePort(entry) {
        var port;
        if (!entry) return null;
        port = Number(entry.effectivePort !== undefined && entry.effectivePort !== null ? entry.effectivePort : entry.port);
        return isFinite(port) && port > 0 ? port : null;
    }
    function sameEntry(first, second) {
        return first && second &&
            addressKey(first.address) === addressKey(second.address) &&
            effectivePort(first) === effectivePort(second) &&
            first.sni === second.sni;
    }
    function addressKey(value) {
        if (typeof value === "string" && value.indexOf(":") >= 0) {
            try { return new URL("http://[" + value + "]/").hostname; } catch (_) { return value; }
        }
        return value;
    }
    function endpointText(address, port) {
        var text = valueOrDash(address);
        return (text.indexOf(":") >= 0 ? "[" + text + "]" : text) + ":" + valueOrDash(port);
    }
    function projectedTotal() {
        var actual = status && status.actual && Array.isArray(status.actual.dot) ? status.actual.dot : [];
        var managed = status && Array.isArray(status.managed) ? status.managed : [];
        var external = actual.filter(function (entry) {
            return !managed.some(function (owned) { return sameEntry(entry, owned); });
        });
        var desiredNotExternal = selectedServers().filter(function (server) {
            return !external.some(function (entry) { return sameEntry(server, entry); });
        });
        var doh = status && status.actual ? Number(status.actual.dohCount || 0) : 0;
        if (status && isFinite(Number(status.projectedTotal)) && selectionSaved()) return Number(status.projectedTotal);
        return doh + external.length + desiredNotExternal.length;
    }
    // 3.5.0 (DEV5_DNS_STALE_PROJECTED_TOTAL_AFTER_SELECTION): the server's
    // projectedTotal/capacityExceeded describe the saved selection; while the
    // owner changes checkboxes, the forecast is computed from the local one.
    function selectionSaved() {
        var saved = status && Array.isArray(status.selectedIds) ? status.selectedIds.slice().sort() : null;
        var local = selectedIds().slice().sort();
        return Boolean(saved) && saved.length === local.length && saved.every(function (id, i) { return id === local[i]; });
    }
    function selectionOverLimit() {
        return selectedIds().length > Number(status && status.maxServers || 8);
    }
    function capacityExceeded() {
        if (status && typeof status.capacityExceeded === "boolean" && selectionSaved()) return status.capacityExceeded;
        return Boolean(status) && projectedTotal() > Number(status.maxServers || 8);
    }
    function selectionMatches() {
        var servers = selectedServers();
        var managed = status && Array.isArray(status.managed) ? status.managed : [];
        if (status && typeof status.matchesSelection === "boolean" && selectionSaved()) return status.matchesSelection;
        if (!servers.length) return false;
        if (!servers.every(function (server) { return server.present === true; })) return false;
        return managed.every(function (entry) {
            return servers.some(function (server) {
                return sameEntry(server, entry);
            });
        });
    }
    function observationDeterminate() {
        return Boolean(status && status.runningConfigAvailable === true && status.actual && status.actual.determinate === true);
    }
    function installationState() {
        if (!status || !observationDeterminate()) return "unknown";
        if (status.installationState === "installed" || status.installationState === "not-installed") return status.installationState;
        if (status.installed === true) return "installed";
        if (status.installed === false) return "not-installed";
        return "unknown";
    }
    function mutationAvailable() {
        return Boolean(status && observationDeterminate() && status.writeProtocolEnabled === true && status.mutationAvailable === true);
    }
    function mutationBlockText() {
        var reason = status && status.mutationBlockedReason;
        if (reason === "dot-component-missing") return "не установлен компонент «Прокси-сервер DNS-over-TLS»";
        if (status && status.writeProtocolEnabled !== true) return "изменение настроек недоступно в этой сборке";
        if (reason === "recovery-required") return "нужно завершить восстановление предыдущей транзакции";
        if (reason === "keenetic-unavailable") return "Keenetic CLI недоступен";
        if (reason === "dot-observation-underdetermined") return "фактические DoT-записи нельзя однозначно сверить";
        return valueOrDash(reason || "изменение недоступно");
    }
    function quarantinedReceipts() {
        return status && Array.isArray(status.quarantinedReceipts) ? status.quarantinedReceipts : [];
    }
    function savedSelectionMatches() {
        // delete.cgi reads saved config, NOT checkbox values or the request body.
        return status && Array.isArray(status.selectedIds) &&
            JSON.stringify(status.selectedIds.slice().sort()) === JSON.stringify(selectedIds().sort());
    }
    function deletionPreview() {
        if (!status || !mutationAvailable() || status.deleteEligible !== true ||
            !savedSelectionMatches() || !selectedIds().length) return null;
        var actual = status.actual && status.actual.dot;
        if (!Array.isArray(actual) || !Array.isArray(status.servers)) return null;
        var ids = selectedIds().sort();
        var entries = [];
        for (var i = 0; i < ids.length; i += 1) {
            var servers = status.servers.filter(function (server) { return server.id === ids[i]; });
            if (servers.length !== 1) return null;
            var server = servers[0];
            var matches = actual.filter(function (entry) {
                return entry.address === server.address && effectivePort(entry) === effectivePort(server);
            });
            if (!matches.length) return null;
            var entry = matches[0];
            if (matches.length !== 1 || entry.deleteEligible !== true || entry.valid !== true ||
                Number(entry.unknownTokenCount || 0) !== 0 || !sameEntry(entry, server) ||
                (entry.spki || "") !== (server.spki || "") ||
                (entry.interface || entry.on || "") !== (server.interface || server.on || "") ||
                (entry.domain || "") !== (server.domain || "")) return null;
            entries.push({address:entry.address, port:effectivePort(entry), sni:entry.sni,
                spki:entry.spki || "", interface:entry.interface || entry.on || "", domain:entry.domain || ""});
        }
        if (!entries.length) return null;
        return {entries:entries, signature:JSON.stringify({ids:ids, entries:entries, doh:status.actual.dohCount})};
    }
    function deleteAvailable() {
        return deletionPreview() !== null;
    }
    function deleteHint() {
        if (!status) return "Дождитесь чтения настроек роутера.";
        if (!savedSelectionMatches()) return "Выбор изменён только на экране. Перед удалением нажмите «Проверить выбранные», чтобы передать выбор BROray. Это не устанавливает DNS-серверы в роутер.";
        if (!deleteAvailable()) return "Удаление недоступно: выбранные записи отсутствуют или их состояние нельзя безопасно подтвердить. Обновите состояние.";
        return "Будут удалены только записи из списка подтверждения, в том числе добавленные не через BROray. Не выбранные DoT и все DoH-записи сохраняются.";
    }

    function recommendedAction() {
        if (!status || busy || !observationDeterminate()) return null;
        if (!selectedIds().length) return "test";
        if (selectionOverLimit() || capacityExceeded()) return null;
        if (!allSelectedTested()) return "test";
        if (!selectionMatches() && mutationAvailable()) return "apply";
        return null;
    }
    function buttonVariant(button, primary) {
        if (!button) return;
        button.classList.remove("button-primary", "button-secondary");
        button.classList.add(primary ? "button-primary" : "button-secondary");
        if (primary) button.setAttribute("data-recommended-action", "true");
        else button.removeAttribute("data-recommended-action");
    }
    function setPageStatus(text, kind, icon) {
        var badge = byId("dns-page-status");
        if (!badge) return;
        badge.className = "status-badge " + (kind === "success" ? "status-badge-success" : kind === "warning" ? "status-badge-warning" : kind === "error" ? "status-badge-danger" : kind === "loading" ? "status-loading" : "status-neutral");
        badge.textContent = text;
        badge.setAttribute("data-icon", icon || "dns");
    }
    function testDuration(test) {
        var value = test && test.latencyMs;
        if (test && test.dnsStatus && typeof value === "number" && isFinite(value) && value >= 0) return " · время " + (value === 0 ? "< 1" : value) + " мс";
        // Legacy rows measured whole seconds; do not invent finer precision.
        if (typeof value !== "number" || !isFinite(value) || value < 0 || value % 1000 !== 0) return "";
        return value === 0 ? " · время < 1 с" : " · время ≈ " + (value / 1000) + " с";
    }
    function testPresentation(server) {
        if (!server.test) return {text:"Не проверен", className:"status-unknown"};
        if (server.test.ok === false && server.test.status === "failed") {
            var stage = server.test.dnsStatus === "failed" ? "DNS" : server.test.tlsStatus === "failed" ? "TLS" : server.test.tcpStatus === "failed" ? "TCP" : "DoT";
            return {text:stage + ": " + (server.test.errorCode === "DOT_PROBE_TIMEOUT" ? "тайм-аут" : "ошибка") + (testTimeFresh(server.test) ? "" : " · последняя проверка"), className:"status-error"};
        }
        if (!testTimeFresh(server.test)) return {text:status && status.autoCheck && status.autoCheck.enabled ? "Ожидает перепроверки" : "Проверка устарела", className:status && status.autoCheck && status.autoCheck.enabled ? "status-neutral" : "status-warning"};
        if (server.test.ok === true) {
            var full = server.test.dnsStatus === "ok";
            return {text:(full ? "DoT: OK" : "TLS: OK · DNS не проверен") + testDuration(server.test), className:full ? "status-success" : "status-warning"};
        }
        if (server.test.status === "unavailable") return {text:"Проверка DoT недоступна", className:"status-warning"};
        return {text:"DoT: ошибка", className:"status-error"};
    }
    function probeStage(value) {
        return value === "ok" ? "OK" : value === "failed" ? "ошибка" : "не проверен";
    }

    function valueOrDash(value) {
        return value === null || value === undefined || value === "" ? "—" : String(value);
    }
    function portPresentation(entry) {
        var port = effectivePort(entry);
        if (entry && entry.portState === "omitted") {
            return "Порт в конфигурации: не указан · эффективный: " + valueOrDash(port);
        }
        return "Порт в конфигурации: " + valueOrDash(entry && entry.portRaw) + " · эффективный: " + valueOrDash(port);
    }
    function classificationPresentation(entry) {
        var value = entry && entry.classification ? String(entry.classification) : "unknown";
        if (value.indexOf("catalog:") === 0) {
            return {text:"В каталоге BROray: " + value.slice(8), className:"status-success"};
        }
        if (value === "catalog-endpoint-with-extra-attributes") {
            return {text:"Каталожный endpoint с дополнительными атрибутами", className:"status-warning"};
        }
        if (value === "not-in-broray-catalog") {
            return {text:"Не в каталоге BROray", className:"status-warning"};
        }
        if (value === "ambiguous") {
            return {text:"Неоднозначное совпадение каталога", className:"status-error"};
        }
        if (value === "selector-collision") {
            return {text:"Коллизия селектора адрес + порт", className:"status-error"};
        }
        return {text:"Ошибка разбора записи", className:"status-error"};
    }
    function ownershipPresentation(entry) {
        if (entry && entry.deleteEligible === true) {
            return {text:"Точная запись · удаляется при выборе", className:"status-success"};
        }
        return {text:"Неоднозначная запись · изменение запрещено", className:"status-warning"};
    }
    function actualAttribute(label, value) {
        return create("span", "dns-server-address", label + ": " + valueOrDash(value));
    }
    function parseErrorPresentation(entry) {
        if (!entry || entry.parseError === false || entry.parseError === null || entry.parseError === "") return "нет";
        if (entry.parseError === true) return "строгий разбор не пройден";
        return String(entry.parseError);
    }
    function createActualCard(entry, position) {
        var card = create("div", "dns-server-card");
        var marker = create("span", "status-badge status-neutral", "#" + valueOrDash(entry.index !== undefined ? entry.index : position + 1));
        var header = create("div", "dns-server-header");
        var copy = create("div", "dns-server-copy");
        var badges = create("div", "dns-server-badges");
        var classification = classificationPresentation(entry);
        var ownership = ownershipPresentation(entry);
        var matches = Array.isArray(entry.catalogMatchIds) && entry.catalogMatchIds.length ? entry.catalogMatchIds.join(", ") : "нет";
        var classificationBadge = create("span", "status-badge " + classification.className, classification.text);
        var ownershipBadge = create("span", "status-badge " + ownership.className, ownership.text);

        marker.setAttribute("data-icon", entry.valid === true ? "dns" : "warning");
        copy.append(
            create("span", "eyebrow", "Установленная DoT-запись"),
            create("strong", "dns-server-name", endpointText(entry.address, effectivePort(entry))),
            create("span", "dns-server-address", portPresentation(entry)),
            actualAttribute("SNI", entry.sni),
            actualAttribute("SPKI", entry.spki),
            actualAttribute("Интерфейс (on)", entry.interface !== undefined && entry.interface !== null ? entry.interface : entry.on),
            actualAttribute("Domain", entry.domain),
            actualAttribute("Совпадения каталога", matches),
            actualAttribute("Строгий разбор", entry.valid === true ? "корректен" : "ошибка"),
            actualAttribute("Неизвестных токенов", Number(entry.unknownTokenCount || 0)),
            actualAttribute("Ошибка разбора", parseErrorPresentation(entry))
        );
        badges.append(classificationBadge, ownershipBadge);
        header.append(copy, badges);
        card.append(marker, header);
        card.classList.toggle("is-installed", true);
        return card;
    }
    function renderActualEntries() {
        var list = byId("dns-actual-list");
        var empty = byId("dns-actual-empty");
        var actual = status && status.actual && Array.isArray(status.actual.dot) ? status.actual.dot : [];
        if (!list || !empty) return;
        list.replaceChildren();
        empty.hidden = actual.length > 0;
        actual.forEach(function (entry, index) { list.appendChild(createActualCard(entry, index)); });
    }
    function createServerCard(server) {
        var perCard = cardActionsEnabled();
        var displayName = perCard ? server.name.replace(/(^|\s)IPv[46](?=\s|$)/gi, "").trim() : server.name;
        var label = create(perCard ? "article" : "label", "dns-server-card");
        var checkbox;
        var header = create("div", "dns-server-header");
        var copy = create("div", "dns-server-copy");
        var badges = create("div", "dns-server-badges");
        var test = testPresentation(server);
        var known = observationDeterminate() && installationState() !== "unknown";
        var testBadge = create("span", "status-badge " + test.className, test.text);
        var ownership = create("span", "dns-server-ownership", !known ? "Состояние не определено" : server.present ? "Установлен в Keenetic" : "Не добавлен");


        copy.append(
            create("span", "eyebrow", server.provider),
            create("strong", "dns-server-name", displayName),
            create("span", "dns-server-address", (server.addressFamily || "IP") + " · " + endpointText(server.address, effectivePort(server))),
            create("span", "dns-server-sni", "TLS-домен: " + server.sni)
        );
        if (server.test && server.test.tcpStatus) copy.append(create("span", "dns-server-address",
            "TCP: " + probeStage(server.test.tcpStatus) + " · TLS: " + probeStage(server.test.tlsStatus) + " · DNS: " + probeStage(server.test.dnsStatus)));
        if (server.test && server.test.ok === false && server.test.message) copy.append(create("span", "dns-server-address", server.test.message));
        testBadge.setAttribute("data-icon", test.className === "status-success" ? "status" : "dns");
        badges.append(testBadge, ownership);
        header.append(copy, badges);
        if (perCard) {
            var icon = create("span", "dns-entry-icon");
            icon.setAttribute("data-icon", "servers");
            icon.setAttribute("aria-hidden", "true");
            label.append(icon, header);
            var remove = known && server.present === true;
            var title = (remove ? "Удалить " : "Установить ") + server.name;
            var action = create("button", "button dns-entry-action " + (remove ? "button-danger-outline" : "button-primary"));
            action.type = "button";
            action.title = title;
            action.setAttribute("aria-label", title);
            action.setAttribute("data-icon", remove ? "remove-circle" : "add");
            action.disabled = busy || !known || !mutationAvailable() || status.recoveryRequired === true ||
                (remove ? !server.managed : !testFresh(server.test));
            action.addEventListener("click", function () { onCardAction(server, remove); });
            label.append(action);
        } else {
            checkbox = create("input");
            checkbox.type = "checkbox";
            checkbox.checked = selected[server.id] === true;
            checkbox.disabled = busy;
            checkbox.setAttribute("aria-label", "Выбрать " + server.name);
            checkbox.addEventListener("change", function () {
                selected[server.id] = checkbox.checked;
                render();
            });
            label.append(checkbox, header);
            label.classList.toggle("is-selected", checkbox.checked);
        }
        label.classList.toggle("is-installed", known && server.present === true);
        return label;
    }
    function renderServerList(list) {
        if (!cardActionsEnabled()) {
            list.replaceChildren(...status.servers.map(createServerCard));
            return;
        }
        var groups = ["IPv4", "IPv6"].map(function (family) {
            var group = create("div", "dns-server-family dns-server-list ui-card");
            group.setAttribute("role", "group");
            group.setAttribute("aria-label", "Серверы " + family);
            return group;
        });
        status.servers.forEach(function (server) {
            var ipv6 = server.addressFamily === "IPv6" ||
                (!server.addressFamily && String(server.address).includes(":"));
            groups[ipv6 ? 1 : 0].appendChild(createServerCard(server));
        });
        list.replaceChildren(...groups.filter(function (group) { return group.hasChildNodes(); }));
    }
    function stateMessage() {
        var ids = selectedIds();
        var tested = testedSelectedCount();
        var present = presentSelectedCount();
        if (!status) return {text:"Получение состояния…", kind:"neutral", badge:"Загрузка…"};
        if (status.runningConfigAvailable !== true) return {text:"Не удалось прочитать фактическую конфигурацию Keenetic. Состояние установки неизвестно; установка и удаление заблокированы.", kind:"error", badge:"Состояние неизвестно"};
        if (!observationDeterminate() || installationState() === "unknown") return {text:"Фактические DoT-записи прочитаны не полностью или не удалось однозначно разобрать и сверить их с работающим роутером. Состояние установки неизвестно; установка и удаление заблокированы.", kind:"error", badge:"Состояние неизвестно"};
        if (cardActionsEnabled()) {
            if (status.capabilities && status.capabilities.dotComponent === "missing") return {text:"В Keenetic отсутствует компонент DNS-over-TLS.", kind:"warning", badge:"Компонент не установлен"};
            if (!mutationAvailable()) return {text:"Изменение DoT заблокировано: " + mutationBlockText() + ".", kind:"warning", badge:"Изменения заблокированы"};
            var installed = status.servers.filter(function (server) { return server.present === true; });
            var failed = installed.filter(function (server) { return server.test && server.test.ok === false; });
            if (failed.length) return {
                text: failed.length === 1
                    ? "Последняя проверка установленного сервера " + failed[0].name + " завершилась ошибкой."
                    : "Последняя проверка завершилась ошибкой у " + failed.length + " из " + installed.length + " установленных серверов.",
                kind: "warning",
                badge: "Ошибка проверки"
            };
            return {text:"Проверьте серверы, затем добавьте или удалите нужную запись в её карточке.", kind:installed.length ? "success" : "neutral", badge:installed.length ? "Установлено" : "Не настроено"};
        }
        if (!ids.length) return {text:selectionSaved() ? "Сохранён пустой выбор. Настройки DNS на роутере сохранены." : "Сохраните пустой выбор. Это остановит автопроверку выбранных серверов и сохранит настройки DNS на роутере.", kind:"neutral", badge:selectionSaved() ? "Выбор сохранён" : "Выбор не сохранён"};
        if (selectionOverLimit()) return {text:"Сохранено " + ids.length + " выбранных серверов, но Keenetic поддерживает максимум " + Number(status.maxServers || 8) + ". Фактически BROray управляет " + Number((status.effectiveIds || []).length || (status.managed || []).length) + ". Снимите выбор минимум с " + (ids.length - Number(status.maxServers || 8)) + " сервера. Текущая конфигурация Keenetic не изменяется.", kind:"warning", badge:"Выбор превышает лимит"};
        if (capacityExceeded()) return {text:"После экспорта будет " + projectedTotal() + " из " + Number(status.maxServers || 8) + " DoT/DoH-серверов. Снимите выбор минимум с " + (projectedTotal() - Number(status.maxServers || 8)) + " сервера или удалите лишнюю внешнюю запись в Keenetic.", kind:"error", badge:"Превышен лимит Keenetic"};
        if (selectionMatches()) {
            if (selectedServers().some(function (server) { return server.test && server.test.ok === false && server.test.status === "failed"; })) return {text:"Настройки установлены, но последняя проверка DoT выявила ошибку. " + (status.autoCheck && status.autoCheck.enabled ? "Повтор выполняется автоматически, когда автоматика BROray доступна." : "Повторите проверку."), kind:"error", badge:"Ошибка проверки"};
            if (tested !== ids.length && status.testAvailable === true && status.autoCheck && status.autoCheck.enabled === true && savedSelectionMatches()) return {text:"Установлено " + present + " из " + ids.length + ". Настройки роутера подтверждены; свежая проверка DoT ожидается автоматически. Это не подтверждение доступности серверов.", kind:"neutral", badge:"Установлено"};
            if (tested === ids.length) return {text:"Установлено " + present + " из " + ids.length + ". Фактическая конфигурация Keenetic соответствует выбранной.", kind:"success", badge:"Установлено"};
            if (status.testAvailable !== true) return {text:"Установлено " + present + " из " + ids.length + ". Фактическая конфигурация Keenetic соответствует выбранной, но повторная проверка DoT сейчас недоступна.", kind:"warning", badge:"Установлено"};
            return {text:"Установлено " + present + " из " + ids.length + ". Фактическая конфигурация Keenetic соответствует выбранной. Проверка DoT актуальна для " + tested + " из " + ids.length + ".", kind:"warning", badge:"Установлено"};
        }
        if (status.testAvailable !== true) return {text:"Проверка DoT сейчас недоступна. Обновите состояние и повторите попытку.", kind:"error", badge:"Проверка недоступна"};
        if (tested !== ids.length) return {text:"Проверено " + tested + " из " + ids.length + ". Перед установкой каждый выбранный сервер должен пройти проверку DoT.", kind:"warning", badge:"Требуется проверка"};
        if (!mutationAvailable()) return {text:"Изменение DoT заблокировано: " + mutationBlockText() + ".", kind:"error", badge:status.writeProtocolEnabled === true ? "Изменения заблокированы" : "Протокол записи не включён"};
        return {text:"Все выбранные серверы проверены. Следующее действие — установить конфигурацию в Keenetic.", kind:"warning", badge:"Готово к установке"};
    }
    function renderOperation() {
        var panel = byId("dns-operation");
        if (!panel) return;
        panel.hidden = !busy;
        if (busy) {
            byId("dns-operation-progress").removeAttribute("value");
        }
    }
    function render() {
        var list = byId("dns-server-list");
        var ids = selectedIds();
        var tested = testedSelectedCount();
        var present = presentSelectedCount();
        var message = stateMessage();
        var recommended = recommendedAction();
        var notice = byId("dns-notice");
        var buttons;
        var external;
        var saveEmptySelection = !ids.length && !selectionSaved();

        if (!status || !list) return;
        renderServerList(list);
        renderActualEntries();

        renderCapabilities();
        setText("dns-selected", ids.length);
        setText("dns-tested", tested + " из " + ids.length);
        setText("dns-installed", installationState() === "unknown" ? "Неизвестно" : present + " из " + ids.length);
        setText("dns-detail-selected", ids.length);
        setText("dns-detail-managed", Number(status.managedPresentCount || 0) + " из " + Number((status.managed || []).length));
        external = status.externalDotCount !== undefined ? status.externalDotCount : Math.max(0, Number(status.actual.dot.length || 0) - Number((status.managed || []).length));
        setText("dns-detail-external-dot", external);
        setText("dns-detail-doh", Number(status.actual.dohCount || 0));
        setText("dns-detail-total", Number(status.actual.totalSecure || 0) + " из " + Number(status.maxServers || 8));
        setText("dns-detail-filter-dot", ((status.actual.runtime && status.actual.runtime.filterDot) || []).length);
        setText("dns-detail-capacity", Number(status.maxServers || 8));
        setText("dns-detail-write-protocol", status.writeProtocolEnabled === true ? "Доступен в этой сборке" : "Не включён — изменения заблокированы");
        setText("dns-detail-delete-gate", deleteAvailable() ? "Разрешено для точных выбранных записей" : valueOrDash(status.deleteBlockedReason || "Удаление заблокировано"));
        setText("dns-detail-quarantined", quarantinedReceipts().length);
        setText("dns-detail-tested-at", formatDate(status.lastTestedAt));
        setText("dns-detail-applied-at", formatDate(status.lastAppliedAt));
        setText("dns-summary-message", message.text);
        setText("dns-notice-message", message.text);
        setText("dns-delete-hint", deleteHint());
        setText("dns-selection-hint", ids.length ? "Выбрано: " + ids.length + " · максимум: " + Number(status.maxServers || 8) : "Выберите серверы");
        setText("dns-action-state", message.badge);

        notice.className = "dns-notice status-" + message.kind;
        setPageStatus(message.badge, message.kind, message.kind === "error" ? "warning" : "dns");

        buttons = {
            test: byId("dns-test"),
            apply: byId("dns-apply"),
            refresh: byId("dns-refresh"),
            delete: byId("dns-delete")
        };
        var perCard = cardActionsEnabled();
        buttons.test.disabled = busy || (!perCard && ((!ids.length && !saveEmptySelection) || selectionOverLimit())) ||
            status.testAvailable !== true || status.recoveryRequired === true;
        buttons.test.textContent = perCard ? "Проверить все" : saveEmptySelection ? "Сохранить выбор" : "Проверить выбранные";
        buttons.apply.disabled = busy || !ids.length || selectionOverLimit() || capacityExceeded() || !allSelectedTested() || status.runningConfigAvailable !== true || !mutationAvailable() || selectionMatches();
        buttons.refresh.disabled = busy;
        buttons.delete.disabled = busy || !deleteAvailable();
        if (perCard) {
            var passed = status.servers.filter(function (server) { return testFresh(server.test); }).length;
            var failed = status.servers.filter(function (server) {
                return testTimeFresh(server.test) && server.test.ok === false;
            }).length;
            setText("dns-tested", passed + " из " + status.servers.length);
            setText("dns-failed", failed);
            setText("dns-untested", status.servers.length - passed - failed);
            setText("dns-installed", installationState() === "unknown" ? "Неизвестно" :
                Number(status.actual.dot.length || 0));
            setText("dns-selection-hint", status.servers.length + " в каталоге");
        }
        buttonVariant(buttons.test, perCard || recommended === "test");
        buttonVariant(buttons.apply, recommended === "apply");
        buttonVariant(buttons.refresh, false);
        renderOperation();
        renderAutoCheck();
        if (window.BROrayIcons) window.BROrayIcons.scan(document);
    }
    function renderCapabilities() {
        var cap = status && status.capabilities || {};
        var label = cap.dotComponent === "present" ? "Установлен" : cap.dotComponent === "missing" ? "Не установлен" : "Не определён";
        var hint = cap.dotComponent === "missing" ? "В Keenetic не установлен компонент «Прокси-сервер DNS-over-TLS». Проверьте компоненты KeeneticOS." :
            cap.dotComponent !== "present" ? "Не удалось однозначно определить наличие компонента DNS-over-TLS. Обновите состояние и проверьте компоненты KeeneticOS." :
            cap.ipv6DoT === "confirmed" ? "Поддержка DoT через IPv6 подтверждена текущей конфигурацией и работающим DNS-прокси роутера. Доступность сервера проверяется отдельно." :
            "Поддержка DoT через IPv6 на роутере пока не подтверждена. Проверка сервера показывает доступность соединения; применение проверяется отдельно. Глобальные настройки IPv6 не меняются.";
        if (cap.firmware) hint += " KeeneticOS: " + cap.firmware + ".";
        setText("dns-support", label);
        if (cardActionsEnabled()) {
            var badge = byId("dns-support");
            if (badge) badge.className = "status-badge " + (cap.dotComponent === "present" ? "status-success" :
                cap.dotComponent === "missing" ? "status-warning" : "status-neutral");
            hint = cap.dotComponent === "present" ? "" : cap.dotComponent === "missing" ?
                "Для DoT установите компонент «Прокси-сервер DNS-over-TLS» в KeeneticOS. Для остальной работы BROray он не обязателен." :
                "Не удалось проверить компонент DoT. Обновите состояние роутера.";
            var note = byId("dns-capability-hint");
            if (note) note.hidden = !hint;
        }
        setText("dns-capability-hint", hint);
    }
    function initializeSelection(data) {
        if (selectionInitialized) return;
        (data.selectedIds || []).forEach(function (id) { selected[id] = true; });
        selectionInitialized = true;
    }
    function handleError(error, settingsOnly) {
        if (error && (error.status === 401 || error.code === "AUTH_REQUIRED" || error.code === "SESSION_REQUIRED")) {
            window.BROrayUI.redirectToLogin();
            return;
        }
        if (!settingsOnly && window.BROrayActionFeedback && (!document.getElementById("dns-feedback") || !document.getElementById("dns-feedback").hasChildNodes())) {
            window.BROrayActionFeedback.show("dns-feedback", {
                title:"Проверьте состояние DNS-over-TLS",
                message:"Не удалось завершить действие. Его результат нужно проверить в роутере.",
                next:"Нажмите «Обновить состояние». Техническая причина приведена ниже.",
                details:[error && error.code, error && error.message, error && error.details].filter(Boolean).join("\n")
            });
        }
        window.BROrayUI.toast(error && error.message ? error.message : "Операция DNS-over-TLS завершилась ошибкой.", "error");
    }
    function loadStatus(silent, force) {
        var readSerial = ++statusReadSerial;
        var generation = autoGeneration;
        return request("/api/routes/dot-status.cgi" + (force ? "?force=1" : ""), {method:"GET", credentials:"same-origin"}).then(function (data) {
            if (readSerial !== statusReadSerial) return status;
            if (autoSaving || generation !== autoGeneration) {
                if (status) data.autoCheck = status.autoCheck;
            } else {
                autoUnconfirmed = !validAutoInfo(data.autoCheck);
            }
            status = data;
            initializeSelection(data);
            render();
            return data;
        }).catch(function (error) {
            if (!silent) handleError(error);
            throw error;
        });
    }
    function setBusy(value, title, message) {
        busy = value;
        if (title) setText("dns-operation-title", title);
        if (message) setText("dns-operation-message", message);
        render();
    }
    function runAction(action, payload, propagateError) {
        var endpoint = action === "test" ? "dot-test.cgi" : action === "apply" ? "dot-apply.cgi" : "dot-delete.cgi";
        var all = action === "test" && payload && payload.all === true;
        var emptySave = action === "test" && payload && Array.isArray(payload.serverIds) && !payload.serverIds.length;
        var remove = action === "apply" && payload && payload.change === "remove";
        var title = action === "test" ? (emptySave ? "Сохранение выбора" : "Проверка DoT") : action === "apply" && !remove ? "Установка в Keenetic" : "Удаление записи DNS-over-TLS";
        var failure = null;
        if (window.BROrayActionFeedback) window.BROrayActionFeedback.clear("dns-feedback");
        setBusy(true, title, "Подождите. После завершения состояние обновится автоматически.");
        return request("/api/routes/" + endpoint, {
            method:"POST",
            credentials:"same-origin",
            headers:{"Accept":"application/json", "Content-Type":"application/json"},
            body: payload ? JSON.stringify(payload) : undefined
        }).then(function (data) {
            status = data;
            if (all) {
                var passed = status.servers.filter(function (server) { return testFresh(server.test); }).length;
                window.BROrayUI.toast("Проверка DoT завершена: подтверждено " + passed + " из " + status.servers.length + ".",
                    passed === status.servers.length ? "success" : "warning");
            } else if (action === "test") window.BROrayUI.toast(emptySave ? "Пустой выбор сохранён. Настройки DNS на роутере сохранены." :
                "Проверка DoT завершена: подтверждено " + testedSelectedCount() + " из " + selectedIds().length + ".",
                emptySave || allSelectedTested() ? "success" : "warning");
            if (action === "apply") window.BROrayUI.toast(remove ? "Запись DNS-over-TLS удалена." : "Запись DNS-over-TLS установлена и проверена в Keenetic.", "success");
            if (action === "delete") {
                selected = Object.create(null);
                selectionInitialized = false;
                initializeSelection(data);
            }
            if (action === "delete") window.BROrayUI.toast("Точные выбранные DNS-over-TLS записи удалены. Остальные DoT/DoH сохранены.", "success");
        }).catch(function (error) {
            failure = error;
            if (!propagateError) handleError(error);
        }).then(function () {
            busy = false;
            return loadStatus(true, false).catch(function () { render(); });
        }).then(function () {
            if (failure && propagateError) throw failure;
        });
    }
    function confirmAction(options) {
        if (!window.BROrayDialogs || typeof window.BROrayDialogs.confirm !== "function") {
            return Promise.reject(new Error("Окно подтверждения недоступно."));
        }
        return window.BROrayDialogs.confirm(options);
    }
    function cardActionsEnabled() {
        var list = byId("dns-server-list");
        return list && typeof list.getAttribute === "function" && list.getAttribute("data-card-actions") === "true";
    }

    function onCardAction(server, remove) {
        if (busy || !mutationAvailable() || (remove ? !server.managed || !server.present : !testFresh(server.test))) return;
        confirmAction({
            title: (remove ? "Удалить " : "Установить ") + server.name + "?",
            message: "Действие применяется к этой записи DNS-over-TLS.",
            confirmText: remove ? "Удалить" : "Установить",
            variant: remove ? "danger" : "primary",
            icon: remove ? "remove-circle" : "add"
        }).then(function (confirmed) {
            if (confirmed) return runAction("apply", {serverId: server.id, change: remove ? "remove" : "install"});
            return null;
        }).catch(handleError);
    }

    function onTest() {
        if (cardActionsEnabled()) {
            if (!busy && status && status.testAvailable === true && status.recoveryRequired !== true) runAction("test", {all: true});
            return;
        }
        var ids = selectedIds();
        if ((!ids.length && selectionSaved()) || selectionOverLimit() || busy) return;
        runAction("test", {serverIds:ids, allowUntested:false});
    }
    function onApply() {
        var ids = selectedIds();
        if (!ids.length || selectionOverLimit() || capacityExceeded() || !allSelectedTested() || !mutationAvailable() || busy) return;
        confirmAction({
            eyebrow:"DNS-over-TLS",
            title:"Установить подтверждённую конфигурацию",
            message:"После операции в Keenetic будет " + projectedTotal() + " из " + Number(status.maxServers || 8) + " DoT/DoH-серверов. Сторонние записи не удаляются и не переходят под управление BROray.",
            confirmText:"Установить",
            cancelText:"Отмена",
            variant:"primary",
            icon:"dns"
        }).then(function (confirmed) {
            if (confirmed) return runAction("apply", {serverIds:ids, allowUntested:false});
            return null;
        }).catch(handleError);
    }
    function readDeleteStatus() {
        // Read-only refresh. No delayed response is allowed to overwrite status.
        return new Promise(function (resolve, reject) {
            var done = false;
            var controller = typeof AbortController === "function" ? new AbortController() : null;
            var timer = window.setTimeout(function () {
                if (done) return;
                done = true;
                if (controller) controller.abort();
                reject(new Error("Роутер не ответил на проверку перед удалением."));
            }, 15000);
            request("/api/routes/dot-status.cgi?force=1", {method:"GET", credentials:"same-origin", signal:controller ? controller.signal : undefined}).then(function (data) {
                if (done) return;
                done = true; window.clearTimeout(timer);
                status = data; render(); resolve(data);
            }, function (error) {
                if (done) return;
                done = true; window.clearTimeout(timer); reject(error);
            });
        });
    }
    function readDeletePreview() {
        return request("/api/routes/dot-delete-preview.cgi", {
            method:"POST",
            credentials:"same-origin",
            headers:{"Accept":"application/json"}
        });
    }
    function onDelete() {
        if (busy || !deleteAvailable()) return;
        var preview;
        var sent = false;
        if (window.BROrayActionFeedback) window.BROrayActionFeedback.clear("dns-feedback");
        stopBackgroundRefresh();
        setBusy(true, "Проверка перед удалением", "Получение списка записей из роутера…");
        return readDeleteStatus().then(function () {
            if (!deletionPreview()) throw new Error("Выбор или настройки изменились. Обновите состояние и проверьте выбранные серверы.");
            return readDeletePreview();
        }).then(function (serverPreview) {
            preview = serverPreview;
            if (!preview || preview.schemaVersion !== 1 || !Array.isArray(preview.serverIds) ||
                !Array.isArray(preview.entries) || !preview.entries.length ||
                typeof preview.expectedFingerprint !== "string" || preview.expectedFingerprint.length !== 64) {
                throw new Error("BROray не смог сформировать безопасное подтверждение удаления.");
            }
            return confirmAction({
                eyebrow:"Опасное действие",
                title:"Удалить выбранные DoT-записи?",
                message:"Будут удалены следующие записи из роутера:\n" + preview.entries.map(function (entry) {
                    return endpointText(entry.address, entry.effectivePort) + " · TLS-домен: " + entry.sni;
                }).join("\n") + "\n\nЗаписи удаляются независимо от того, кто их добавил. Не выбранные DoT и все DoH-записи сохраняются. Эти DNS-серверы перестанут использоваться роутером. Если других рабочих DNS-серверов нет, доступ по именам сайтов может пропасть.",
                confirmText:"Удалить перечисленные записи", cancelText:"Отмена", variant:"danger", icon:"delete"
            });
        }).then(function (confirmed) {
            if (!confirmed) return null;
            sent = true;
            return runAction("delete", {
                schemaVersion:1,
                serverIds:preview.serverIds.slice(),
                expectedFingerprint:preview.expectedFingerprint
            }, true);
        }).catch(function (error) {
            if (error && (error.status === 401 || error.code === "AUTH_REQUIRED" || error.code === "SESSION_REQUIRED")) { handleError(error); return; }
            if (window.BROrayActionFeedback) window.BROrayActionFeedback.show("dns-feedback", {
                title:"Удаление не выполнено",
                message:error && error.code === "DOT_DELETE_CONFIRMATION_STALE" ?
                    "Настройки DNS-over-TLS изменились после подтверждения. Ничего не удалено." :
                    (sent ? "Результат удаления не подтверждён. Обновите состояние." : "Запрос на удаление не отправлен."),
                next:"Обновите состояние и повторно откройте подтверждение удаления.",
                details:error && error.message || "Причина не получена."
            });
            handleError(error);
        }).then(function () { busy = false; render(); startBackgroundRefresh(); });
    }

    function reveal(session) {
        var app = byId("app");
        var loader = byId("page-loader");
        var user = byId("current-user");
        if (user) user.textContent = session && session.user ? session.user : "admin";
        if (loader) loader.hidden = true;
        if (app) app.hidden = false;
    }
    function startBackgroundRefresh() {
        if (pollTimer || document.hidden) return;
        pollTimer = window.setTimeout(function () {
            pollTimer = null;
            if (busy) {
                startBackgroundRefresh();
                return;
            }
            loadStatus(true, false).catch(function () { return null; }).then(startBackgroundRefresh);
        }, STATUS_REFRESH_INTERVAL_MS);
    }
    function stopBackgroundRefresh() {
        if (!pollTimer) return;
        window.clearTimeout(pollTimer);
        pollTimer = null;
    }
    function onVisibilityChange() {
        if (document.hidden) {
            stopBackgroundRefresh();
            return;
        }
        if (busy) {
            startBackgroundRefresh();
            return;
        }
        loadStatus(true, false).catch(function () { return null; }).then(startBackgroundRefresh);
    }
    function renderAutoCheck() {
        var toggle = byId("dns-auto-check");
        var info = status && status.autoCheck;
        if (!toggle) return;
        toggle.disabled = busy || autoSaving || autoUnconfirmed || !validAutoInfo(info);
        if (!autoSaving) toggle.checked = Boolean(info && info.enabled === true);
        var message = "Не удалось получить настройки автопроверки.";
        if (info && info.settingsValid === true) {
            if (!info.enabled) message = cardActionsEnabled() ? "Автопроверка выключена. Кнопка «Проверить все» остаётся доступной." :
                "Автопроверка выключена. Кнопка «Проверить выбранные» остаётся доступной.";
            else if (info.paused === true) message = "Автопроверка приостановлена общей паузой BROray.";
            else if (info.paused === null) message = "Состояние общей автоматики не подтверждено. Проверьте страницу BROray.";
            else if (!info.savedIds.length) message = "Нет установленных серверов для автопроверки.";
            else if (!cardActionsEnabled() && !savedSelectionMatches()) message = "Автоматически проверяется сохранённый выбор. Чтобы изменить его, нажмите «Проверить выбранные».";
            else if (info.last && info.last.status === "error") message = "Последняя автопроверка не завершена. BROray повторит попытку; прежние результаты не объявляются свежими.";
            else message = cardActionsEnabled() ? "Установленные через BROray серверы · каждые 5 минут." :
                "Повторная проверка каждые 5 минут, даже при закрытой странице. Занятые операции имеют приоритет. Настройки DNS в роутере не меняются.";
        }
        setText("dns-auto-hint", autoSaving ? "Сохранение настройки…" : autoUnconfirmed ? "Состояние автопроверки не подтверждено. Обновите состояние перед изменением." : message);
    }
    function validAutoInfo(info) {
        return Boolean(info && info.settingsValid === true && typeof info.enabled === "boolean" &&
            typeof info.revision === "string" && info.revision.length === 64);
    }
    function onAutoCheckChange() {
        var info = status && status.autoCheck;
        if (busy || autoSaving || autoUnconfirmed || !validAutoInfo(info)) { renderAutoCheck(); return; }
        var enabled = byId("dns-auto-check").checked;
        var revision = info.revision;
        autoGeneration++;
        autoSaving = true; renderAutoCheck();
        request("/api/routes/dot-auto-settings.cgi", {method:"POST", credentials:"same-origin",
            headers:{"Accept":"application/json", "Content-Type":"application/json", "X-BROray-Request":"operations", "X-BROray-Origin":window.location.origin}, body:JSON.stringify({enabled:enabled, expectedRevision:revision})
        }).then(function (data) {
            if (!validAutoInfo(data) || data.enabled !== enabled) throw new Error("Сохранение автопроверки не подтверждено.");
            status.autoCheck = data; autoUnconfirmed = false;
        }).catch(function (error) {
            handleError(error, true);
            return request("/api/routes/dot-status.cgi?force=1", {method:"GET", credentials:"same-origin"}).then(function (data) {
                if (!validAutoInfo(data.autoCheck)) throw new Error("Состояние автопроверки не подтверждено.");
                status.autoCheck = data.autoCheck; autoUnconfirmed = false;
            }).catch(function () { autoUnconfirmed = true; });
        }).then(function () { autoGeneration++; autoSaving = false; render(); });
    }

    function initialize() {
        byId("dns-auto-check").addEventListener("change", onAutoCheckChange);
        byId("dns-test").addEventListener("click", onTest);
        byId("dns-apply").addEventListener("click", onApply);
        byId("dns-refresh").addEventListener("click", function () {
            if (busy) return;
            setBusy(true, "Обновление состояния", "Чтение фактической конфигурации Keenetic…");
            loadStatus(false, true).then(function () { busy = false; render(); }).catch(function () { busy = false; render(); });
        });
        byId("dns-delete").addEventListener("click", onDelete);
        document.addEventListener("visibilitychange", onVisibilityChange);
        request("/api/session.cgi", {method:"GET", credentials:"same-origin"}).then(function (session) {
            reveal(session);
            return loadStatus(false, false);
        }).then(startBackgroundRefresh).catch(function (error) {
            reveal(null);
            handleError(error);
        });
    }

    if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", initialize, {once:true});
    else initialize();
})();
