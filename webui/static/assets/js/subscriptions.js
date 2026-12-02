(function () {
    "use strict";

    if (window.BROraySubscriptionsInitialized) {
        return;
    }
    window.BROraySubscriptionsInitialized = true;

    var paths = {
        list: "/api/subscriptions/list.cgi",
        details: "/api/subscriptions/details.cgi",
        create: "/api/subscriptions/create.cgi",
        update: "/api/subscriptions/update.cgi",
        refresh: "/api/subscriptions/refresh.cgi",
        applyProfile: "/api/subscriptions/apply-profile.cgi",
        remove: "/api/subscriptions/delete.cgi",
        servers: "/api/subscriptions/servers.cgi",
        summary: "/api/subscriptions/summary.cgi",
        cancel: "/api/operations/cancel.cgi"
    };

    var state = {
        subscriptions: [],
        editingId: null,
        openServersId: null,
        serverCache: new Map(),
        serverVersions: new Map(),
        serverPending: new Map(),
        serverErrors: new Map(),
        serverStale: new Set(),
        catalogGeneration: 0,
        foregroundLoad: null,
        queued: {},
        applying: {},
        removing: {},
        polling: null
    };

    function byId(id) {
        return document.getElementById(id);
    }

    var app = byId("app");
    var loader = byId("page-loader");
    var currentUser = byId("current-user");
    var listElement = byId("subscriptions-list");
    var formPanel = byId("subscription-form-panel");
    var form = byId("subscription-form");

    function escapeHtml(value) {
        return String(value == null ? "" : value)
            .replace(/&/g, "&amp;")
            .replace(/</g, "&lt;")
            .replace(/>/g, "&gt;")
            .replace(/"/g, "&quot;")
            .replace(/'/g, "&#039;");
    }

    function toast(message, type) {
        window.BROrayUI.toast(message, type || "success");
    }

    async function api(url, options) {
        var request = Object.assign({
            credentials: "same-origin",
            cache: "no-store",
            headers: {"Accept": "application/json"}
        }, options || {});
        var response;
        var payload;
        var apiError;
        var error;
        var controller = new AbortController();
        var timer = window.setTimeout(function () { controller.abort(); }, 30000);
        request.signal = controller.signal;

        if (request.body && typeof request.body !== "string") {
            request.headers = Object.assign({}, request.headers, {
                "Content-Type": "application/json"
            });
            request.body = JSON.stringify(request.body);
        }

        try {
            response = await fetch(url, request);
            payload = await response.json();
        } catch (parseError) {
            if (parseError.name === "AbortError") {
                throw new Error("Ответ роутера не получен за 30 секунд. Операция могла запуститься — проверьте список подписок перед повтором.");
            }
            throw new Error(response ? "Сервер вернул некорректный ответ." : "Не удалось связаться с роутером. Проверьте состояние подписки перед повтором.");
        } finally {
            window.clearTimeout(timer);
        }

        if (response.status === 401) {
            window.BROrayUI.redirectToLogin();
            error = new Error("Сессия завершена.");
            error.status = 401;
            throw error;
        }

        if (!payload || typeof payload !== "object" || !response.ok || payload.success === false || payload.ok === false) {
            apiError = payload && payload.error ? payload.error : null;
            error = new Error(
                apiError && apiError.message
                    ? apiError.message
                    : "Операция завершилась ошибкой."
            );
            error.code = apiError && apiError.code ? apiError.code : (payload && payload.errorCode || "HTTP_ERROR");
            if (error.code === "CANCEL_NOT_SUPPORTED") {
                error.message = "Сейчас применяются изменения. Дождитесь завершения этого этапа.";
            }
            error.status = response.status;
            throw error;
        }

        return payload && Object.prototype.hasOwnProperty.call(payload, "data")
            ? payload.data
            : payload;
    }

    function formatDate(value) {
        var date;

        if (!value) {
            return "—";
        }
        date = new Date(value);
        if (Number.isNaN(date.getTime())) {
            return String(value);
        }
        return new Intl.DateTimeFormat("ru-RU", {
            dateStyle: "short",
            timeStyle: "medium"
        }).format(date);
    }

    function statusPresentation(status) {
        return ({
            never: {label: "Не обновлено", tone: "unknown"},
            running: {label: "Обновляется", tone: "loading"},
            success: {label: "Обновлено", tone: "success"},
            partial: {label: "Обновлено частично", tone: "warning"},
            error: {label: "Ошибка", tone: "error"}
        })[status] || {label: "Не определено", tone: "unknown"};
    }

    function setButtonBusy(button, busy, busyLabel) {
        var label;

        if (!button) {
            return;
        }

        label = button.querySelector(".button-label");
        if (!button.hasAttribute("data-default-label")) {
            button.setAttribute(
                "data-default-label",
                label ? label.textContent : button.textContent.trim()
            );
        }

        button.disabled = Boolean(busy);
        button.classList.toggle("is-loading", Boolean(busy));
        button.setAttribute("aria-busy", busy ? "true" : "false");

        if (label) {
            label.textContent = busy
                ? busyLabel
                : button.getAttribute("data-default-label");
        }
    }

    function renderSummary(summary) {
        var presentation = statusPresentation(summary.lastUpdateStatus);

        byId("subscriptions-total").textContent = summary.total == null ? "—" : summary.total;
        byId("subscriptions-enabled").textContent = summary.enabled == null ? "—" : summary.enabled;
        byId("subscriptions-servers").textContent = summary.serversReceived == null ? "—" : summary.serversReceived;
        byId("subscriptions-last-status").textContent = presentation.label;
        byId("subscriptions-last-time").textContent = formatDate(summary.lastUpdatedAt);
    }

    function renderWarnings(item) {
        var result = item && item.lastUpdateResult ? item.lastUpdateResult : null;
        var warnings = result && Array.isArray(result.warnings) ? result.warnings : [];

        if (!warnings.length) return "";

        var groups = new Map();
        warnings.forEach(function (warning) {
            var message = warning && typeof warning === "object"
                ? warning.message || warning.details || JSON.stringify(warning)
                : warning;
            var text = String(message == null ? "" : message);
            var key = text.replace(/^Узел \d+: /, "");
            var group = groups.get(key);
            if (group) group.count++;
            else groups.set(key, {original: text, count: 1});
        });
        return '<details class="subscription-provider subscription-warning">' +
            '<summary>Предупреждения обновления</summary>' +
            '<ul>' + Array.from(groups, function (entry) {
                var key = entry[0], group = entry[1];
                var text = group.count > 1 ? key + " · ×" + group.count : group.original;
                return '<li>' + escapeHtml(text) + '</li>';
            }).join("") + '</ul>' +
        '</details>';
    }

    function renderResult(item) {
        var result = item.lastUpdateResult;

        if (!result) {
            return "Обновление ещё не выполнялось.";
        }
        var failure = result.errorCode ? " · Код: " + escapeHtml(result.errorCode) +
                (typeof result.durationMs === "number" && Number.isFinite(result.durationMs) && result.durationMs >= 0
                    ? " · длительность: " + escapeHtml(result.durationMs) + " мс" : "") : "";
        return [
            "получено " + (result.received || 0),
            "принято " + (result.accepted || 0),
            "добавлено " + (result.added || 0),
            "обновлено " + (result.updated || 0),
            "удалено " + (result.removed || 0),
            "отклонено " + (result.rejected || 0)
        ].join(" · ") + (Number.isSafeInteger(result.retained) && result.retained > 0
            ? " · сохранено прежних " + result.retained : "") + failure;
    }

    function renderRefreshImpact(item) {
        var result = item.lastUpdateResult;
        var lines = [];
        if (result && !result.errorCode && ["success", "partial"].includes(item.lastUpdateStatus)) {
            var history = {
                "none": "Активное подключение при обновлении не менялось.",
                "display-name-changed": "Обновилось название активного сервера.",
                "configuration-changed": "Обновление изменило параметры активного VPN.",
                "configuration-pending": "Обновление получило новые параметры активного VPN.",
                "configuration-retained": "Частичный ответ не изменил параметры активного VPN.",
                "removed-replaced": "Активный сервер исчез из полного списка. BROray выбрал замену."
            }[result.activeServerImpact];
            if (history) lines.push(history);
            var backup = {
                "retained": "Сохранённые резервные серверы остались в списке.",
                "partial": "Ответ неполный. Наличие сохранённых резервных серверов в подписке не подтверждено.",
                "unconfirmed": "Сведения о сохранённом резерве не подтверждены."
            }[result.reserveImpact];
            if (result.reserveImpact === "missing" && result.deletionPolicy === "replace" &&
                    Number.isSafeInteger(result.reserveMissing) && result.reserveMissing > 0) {
                backup = "В полном списке отсутствуют резервные серверы (" + result.reserveMissing + ").";
            }
            if (backup) lines.push(backup);
        }
        var active = item.currentActiveServer;
        if (active && typeof active.name === "string") {
            var connection = {
                "confirmed": "VPN подтверждён", "failed": "проверка VPN не прошла",
                "wan-unavailable": "сбой интернет-подключения"
            }[active.connection] || "связь пока не подтверждена";
            lines.push("Активный сервер сейчас — " + active.name + ". " + connection + ".");
        }
        if (item.pendingActiveProfile) {
            lines.push("Новые параметры ожидают применения " +
                (item.applyProfileAtUTC ? "вручную или по расписанию в " + item.applyProfileAtUTC + " UTC." : "вручную."));
        }
        return lines.map(function (line) {
            return '<p class="policy-hint">' + escapeHtml(line) + '</p>';
        }).join("");
    }

    function renderNodes(subscriptionId) {
        var key = String(subscriptionId);
        var cached;
        var items;

        if (String(state.openServersId) !== key) {
            return "";
        }

        cached = state.serverCache.get(key);
        var error = state.serverErrors.get(key);
        var notice = error ? '<div class="subscription-error" role="status">Не удалось обновить список серверов. ' + escapeHtml(error) + (cached ? ' Показан последний загруженный список.' : '') + '</div>' : '';
        if (!cached) {
            if (error) return notice;
            return '<div class="subscription-nodes subscription-loading"><span class="loader-spinner" aria-hidden="true"></span><span>Загрузка серверов…</span></div>';
        }
        if (!cached.items || !cached.items.length) {
            return notice + '<div class="subscription-nodes subscription-empty-compact">Серверы отсутствуют.</div>';
        }

        items = cached.items.map(function (server) {
            var details = [
                server.protocol,
                server.address && server.port ? server.address + ":" + server.port : server.address,
                server.network
            ].filter(Boolean).join(" · ");

            return '<div class="subscription-node">' +
                '<div class="subscription-node-copy">' +
                    '<strong>' + escapeHtml(server.name) + '</strong>' +
                    '<small>' + escapeHtml(details) + '</small>' +
                '</div>' +
                '<div class="subscription-badges">' +
                    (server.active ? '<span class="status-badge status-success">Активен</span>' : '') +
                    (!server.enabled ? '<span class="status-badge status-neutral">Отключён</span>' : '') +
                '</div>' +
            '</div>';
        }).join("");

        return notice + '<div class="subscription-nodes">' +
            '<div class="subscription-nodes-heading"><strong>Серверы</strong><span>' + escapeHtml(cached.total) + '</span></div>' +
            '<div class="subscription-node-list">' + items + '</div>' +
        '</div>';
    }

    function actionButton(className, action, icon, label, disabled, loading) {
        return '<button class="button ' + className + (loading ? ' is-loading' : '') + '" type="button" data-action="' + action + '"' +
            (icon ? ' data-icon="' + icon + '"' : '') +
            (disabled ? ' disabled' : '') +
            '><span class="button-label">' + escapeHtml(label) + '</span>' +
            '<span class="button-spinner" aria-hidden="true"></span></button>';
    }

    function renderSubscriptions() {
        if (!state.subscriptions.length) {
            listElement.innerHTML = '<div class="subscription-empty">' +
                '<span class="subscription-empty-icon" data-icon="subscriptions" aria-hidden="true"></span>' +
                '<h2>Подписок пока нет</h2>' +
                '<p>Добавьте URL провайдера, чтобы импортировать серверы.</p>' +
            '</div>';
            listElement.setAttribute("aria-busy", "false");
            return;
        }

        listElement.innerHTML = state.subscriptions.map(function (item) {
            var queued=state.queued[item.id];
            var pending=queued && ["queued","running"].includes(queued.state);
            var removal = state.removing[item.id];
            var applying = state.applying[item.id];
            var applyUnknown = applying && applying.state === "unknown";
            var running = item.lastUpdateStatus === "running" || pending || !!removal || !!applying;
            var operation = item.updateOperation || {};
            var phase = ({fetching: "Загрузка подписки…", parsing: "Разбор серверов…", committing: "Сохранение серверов…", waiting: "Ожидание запуска…"})[operation.phase] || "Обновление подписки…";
            var progress = item.parseProgress || {};
            if (pending) phase=BROrayUI.queueLabel(queued);
            if (operation.phase === "parsing" && Number.isInteger(progress.processed) && Number.isInteger(progress.total)) {
                phase += " Обработано " + progress.processed + " из " + progress.total + ".";
            }
            if (applying) phase = applyUnknown ? "Результат применения не подтверждён." : "Применяются параметры VPN…";
            if (removal) phase = removal.state === "unknown" ? "Удаление не подтверждено. Проверьте состояние." :
                removal.state === "queued" ? "Удаление ожидает запуска…" : "Удаление подписки…";
            var update = removal ? removal.state === "unknown"
                ? {label: "Удаление не подтверждено", tone: "warning"}
                : {label: "Удаление…", tone: "loading"}
                : statusPresentation(item.lastUpdateStatus);
            var enabled = item.enabled
                ? {label: "Активна", tone: "success"}
                : {label: "Отключена", tone: "neutral"};
            var auto = item.autoUpdateEnabled
                ? {label: "Автообновление включено", tone: "success"}
                : {label: "Автообновление отключено", tone: "neutral"};
            var id = escapeHtml(item.id);
            var serversOpen = String(state.openServersId) === String(item.id);

            return '<article class="subscription-card' + (running ? ' subscription-card-running' : '') + '" data-id="' + id + '">' +
                '<div class="subscription-card-header">' +
                    '<div class="subscription-card-title">' +
                        '<span class="subscription-card-icon" data-icon="subscriptions" aria-hidden="true"></span>' +
                        '<div><h2>' + escapeHtml(item.name) + '</h2><p class="subscription-url">' + escapeHtml(item.displayUrl) + '</p></div>' +
                    '</div>' +
                    '<div class="subscription-badges">' +
                        '<span class="status-badge status-' + update.tone + '">' + escapeHtml(update.label) + '</span>' +
                        '<span class="status-badge status-' + enabled.tone + '">' + enabled.label + '</span>' +
                        '<span class="status-badge status-' + auto.tone + '">' + auto.label + '</span>' +
                    '</div>' +
                '</div>' +
                '<dl class="subscription-card-meta">' +
                    '<div><dt>Серверы</dt><dd>' + escapeHtml(item.serversCount) + '</dd></div>' +
                    '<div><dt>Интервал</dt><dd>' + escapeHtml(item.updateIntervalMinutes) + ' мин.</dd></div>' +
                    '<div><dt>Последнее обновление</dt><dd>' + escapeHtml(formatDate(item.lastUpdatedAt)) + '</dd></div>' +
                    '<div><dt>Следующее обновление</dt><dd>' + escapeHtml(formatDate(item.nextUpdateAt)) + '</dd></div>' +
                    (item.applyProfileAtUTC ? '<div><dt>Применение параметров VPN</dt><dd>' + escapeHtml(item.applyProfileAtUTC) + ' UTC</dd></div>' : '') +
                '</dl>' +
                '<div class="subscription-result" role="status">' + (running ? escapeHtml(phase) : renderResult(item)) +
                    renderRefreshImpact(item) + '</div>' +
                (window.BRORAYSubscriptionProvider ? window.BRORAYSubscriptionProvider.render(item) : "") +
                renderWarnings(item) +
                (item.lastError ? '<div class="subscription-error"><strong>Ошибка обновления</strong><span>' + escapeHtml(item.lastError) + '</span></div>' : '') +
                '<div class="subscription-card-actions">' +
                    actionButton('button-primary', 'refresh', 'update', removal ? 'Обновить' : pending ? BROrayUI.queueLabel(queued) : running ? 'Обновляется' : 'Обновить', running, running && !pending) +
                    (item.pendingActiveProfile || applying ? actionButton('button-secondary', 'apply-profile', 'update',
                        applyUnknown ? 'Проверить применение' : 'Применить параметры VPN', running && !applyUnknown, !!applying && !applyUnknown) : '') +
                    (!removal && !applying && pending && queued.state === "queued" ? actionButton('button-danger-outline', 'cancel-update', 'stop', 'Отменить ожидание', false, false) :
                        !removal && !applying && running && operation.id ? actionButton('button-danger-outline', 'cancel-update', 'stop', operation.cancelRequested ? 'Останавливается…' : (operation.canCancel ? 'Остановить обновление' : 'Применяются изменения'), !operation.canCancel, false) : '') +
                    actionButton('button-secondary', 'servers', 'servers', serversOpen ? 'Скрыть серверы' : 'Серверы', false, false) +
                    actionButton('button-secondary', 'edit', 'edit', 'Изменить', running, false) +
                    actionButton('button-secondary', 'toggle-enabled', 'settings', item.enabled ? 'Отключить' : 'Включить', running, false) +
                    actionButton('button-secondary', 'toggle-auto', 'update', item.autoUpdateEnabled ? 'Отключить автообновление' : 'Включить автообновление', running, false) +
                    actionButton('button-danger-outline', 'delete', 'delete', removal ? (removal.state === 'unknown' ? 'Проверить удаление' : 'Удаление…') : 'Удалить', removal ? removal.state !== 'unknown' : running, false) +
                '</div>' +
                renderNodes(item.id) +
            '</article>';
        }).join("");

        listElement.setAttribute("aria-busy", "false");
    }

    async function loadAll(silent) {
        var result;
        var hasRunning;
        var generation = ++state.catalogGeneration;
        window.clearTimeout(state.polling);

        if (!silent) {
            listElement.setAttribute("aria-busy", "true");
            listElement.innerHTML = '<div class="subscription-loading"><span class="loader-spinner" aria-hidden="true"></span><span>Загрузка подписок…</span></div>';
        }

        try {
            result = await Promise.allSettled([api(paths.list), api(paths.summary)]);
            if (generation !== state.catalogGeneration) return;
            var failed = result.find(function (entry) { return entry.status === "rejected"; });
            if (failed) { throw failed.reason; }
            result = result.map(function (entry) { return entry.value; });
            var subscriptions = Array.isArray(result[0]) ? result[0] : [];
            reconcileServerCatalog(subscriptions);
            state.subscriptions = subscriptions;
            renderSummary(result[1] || {});
            renderSubscriptions();
            if (state.openServersId !== null) loadServerNodes(String(state.openServersId));
            state.subscriptions.forEach(function (item) {
                if (state.removing[item.id]) return;
                if (BROrayUI.hasQueuedRequest(paths.applyProfile,item.id)) {
                    if (!state.applying[item.id]) applyPendingProfile(item,true);
                    return;
                }
                if (BROrayUI.hasQueuedRequest(paths.remove,item.id)) { watchSourceRemoval(String(item.id)); return; }
                if (state.queued[item.id] || !BROrayUI.hasQueuedRequest(paths.refresh,item.id)) return;
                var card=Array.from(listElement.querySelectorAll("[data-id]")).find(function (element) { return element.dataset.id === item.id; });
                if (card) refreshSubscription(item.id,card.querySelector('[data-action="refresh"]'));
            });
            hasRunning = state.subscriptions.some(function (item) {
                return item.lastUpdateStatus === "running";
            });
            window.clearTimeout(state.polling);
            if (hasRunning) {
                state.polling = window.setTimeout(function () {
                    loadAll(true);
                }, 3000);
            }
        } catch (error) {
            if (generation !== state.catalogGeneration) return;
            listElement.setAttribute("aria-busy", "false");
            listElement.innerHTML = '<div class="subscription-error-panel"><h2>Не удалось загрузить подписки</h2><p>' + escapeHtml(error.message) + '</p></div>';
            state.polling = window.setTimeout(function () { loadAll(true); }, 5000);
        }
    }

    function resetForm() {
        var message = byId("subscription-form-message");
        if (message) { message.textContent = ""; }
        state.editingId = null;
        form.reset();
        byId("subscription-form-title").textContent = "Добавить подписку";
        byId("subscription-enabled").checked = true;
        byId("subscription-auto").checked = true;
        byId("subscription-device-info").checked = false;
        byId("subscription-fetch-json").checked = false;
        byId("subscription-fetch-clash").checked = false;
        byId("subscription-immediate").checked = true;
        byId("subscription-interval").value = "360";
        byId("subscription-profile-apply-time").value = "";
        byId("subscription-immediate-row").hidden = false;
        formPanel.hidden = true;
    }

    async function openEdit(id) {
        var item;

        try {
            item = await api(paths.details + "?id=" + encodeURIComponent(id));
            state.editingId = String(id);
            byId("subscription-form-title").textContent = "Изменить подписку";
            byId("subscription-name").value = item.name || "";
            byId("subscription-url").value = item.url || "";
            byId("subscription-user-agent").value = item.httpUserAgent || "";
            byId("subscription-interval").value = item.updateIntervalMinutes || 360;
            byId("subscription-profile-apply-time").value = item.applyProfileAtUTC || "";
            byId("subscription-enabled").checked = item.enabled === true;
            byId("subscription-auto").checked = item.autoUpdateEnabled === true;
            byId("subscription-device-info").checked = item.sendDeviceInfo === true;
            byId("subscription-fetch-json").checked = item.fetchJSON === true;
            byId("subscription-fetch-clash").checked = item.fetchClash === true;
            byId("subscription-immediate-row").hidden = true;
            formPanel.hidden = false;
            byId("subscription-name").focus();
            formPanel.scrollIntoView({behavior: "smooth", block: "start"});
        } catch (error) {
            toast(error.message, "error");
        }
    }

    async function saveForm(event) {
        var submit = byId("subscription-submit");
        var body;
        var result;
        var message = byId("subscription-form-message");
        if (!message) {
            message = document.createElement("p");
            message.id = "subscription-form-message";
            message.setAttribute("role", "status");
            form.appendChild(message);
        }

        event.preventDefault();
        body = {
            name: byId("subscription-name").value.trim(),
            url: byId("subscription-url").value.trim(),
            httpUserAgent: byId("subscription-user-agent").value,
            sendDeviceInfo: byId("subscription-device-info").checked,
            fetchJSON: byId("subscription-fetch-json").checked,
            fetchClash: byId("subscription-fetch-clash").checked,
            updateIntervalMinutes: Number(byId("subscription-interval").value),
            applyProfileAtUTC: byId("subscription-profile-apply-time").value,
            enabled: byId("subscription-enabled").checked,
            autoUpdateEnabled: byId("subscription-auto").checked
        };
        if (!state.editingId) {
            body.updateImmediately = byId("subscription-immediate").checked;
        }

        setButtonBusy(submit, true, "Сохранение…");
        message.textContent = "Сохранение подписки…";
        try {
            if (state.editingId) {
                await api(paths.update + "?id=" + encodeURIComponent(state.editingId), {
                    method: "POST",
                    body: body
                });
                toast("Настройки подписки сохранены.");
            } else {
                result = await api(paths.create, {method: "POST", body: body});
                toast(result.accepted ? "Подписка сохранена. Обновление запущено; его можно остановить в карточке." : "Подписка добавлена.");
            }
            resetForm();
            await loadAll(false);
        } catch (error) {
            message.textContent = error.message;
            toast(error.message, "error");
            await loadAll(true);
        } finally {
            setButtonBusy(submit, false, "Сохранение…");
        }
    }

    async function patchSubscription(id, patch, successMessage) {
        try {
            await api(paths.update + "?id=" + encodeURIComponent(id), {
                method: "POST",
                body: patch
            });
            toast(successMessage);
            await loadAll(true);
        } catch (error) {
            toast(error.message, "error");
        }
    }

    async function refreshSubscription(id, button) {
        setButtonBusy(button, true, "Обновление…");
        try {
            await BROrayUI.followQueued(paths.refresh,id,function (result) {
                if (["queued","running"].includes(result.state)) {
                    state.queued[id]=result;renderSubscriptions();
                } else {
                    delete state.queued[id];renderSubscriptions();
                    invalidateServerNodes(String(id));
                    toast(result.state === "completed" ? "Обновление подписки завершено." :
                        result.message || BROrayUI.queueLabel(result),result.state === "completed" ? "success" : "warning");
                    loadAll(true);
                }
            });
        } catch (error) {
            toast(error.message, "error");
            setButtonBusy(button,false);
        }
    }

    async function applyPendingProfile(item, resume) {
        var id = item.id;
        var existing = state.applying[id];
        if (existing && existing.state !== "unknown") return;
        var revision = (item.pendingActiveProfile || {}).revision;
        if (!resume && !/^[0-9a-f]{64}$/.test(revision)) return;
        state.applying[id] = {state: "admitting"};
        try {
            if (!resume) {
                var confirmed = await window.BROrayDialogs.confirm({
                    title: "Применить параметры VPN?",
                    message: "Подключение может кратковременно прерваться.",
                    confirmText: "Применить"
                });
                if (!confirmed) {
                    delete state.applying[id];
                    return;
                }
                var current = state.subscriptions.find(function (row) { return row.id === id; });
                if (!current || (current.pendingActiveProfile || {}).revision !== revision) {
                    delete state.applying[id];
                    toast("Ожидающие параметры изменились. Повторите действие с актуальной ревизией.", "warning");
                    return;
                }
            }
            renderSubscriptions();
            await BROrayUI.followQueued(paths.applyProfile, id, function (result) {
                if (["queued", "running", "unknown"].includes(result.state)) {
                    state.applying[id] = result;
                    renderSubscriptions();
                    return;
                }
                delete state.applying[id];
                renderSubscriptions();
                toast(result.message || BROrayUI.queueLabel(result), result.state === "completed" ? "success" : "warning");
                loadAll(true);
            }, resume ? undefined : {revision: revision});
        } catch (error) {
            if (BROrayUI.hasQueuedRequest(paths.applyProfile, id)) {
                state.applying[id] = {state: "unknown"};
            } else {
                delete state.applying[id];
            }
            renderSubscriptions();
            toast(error.message, "warning");
            if (!state.applying[id] && error.status === 409) loadAll(true);
        }
    }

    async function cancelUpdate(item, button) {
        var queued = state.queued[item.id];
        var waiting = queued && queued.state === "queued";
        var target = waiting ? {requestId: queued.requestId} : {operationId: (item.updateOperation || {}).id};
        setButtonBusy(button, true, "Остановка…");
        try {
            await api(paths.cancel, {method: "POST", headers: {"Accept": "application/json", "X-BROray-Request": "operations", "X-BROray-Origin": window.location.origin}, body: target});
            if (waiting) {
                // Keep the confirmed terminal state until the queue watcher
                // settles, so loadAll cannot restore its older queued result.
                state.queued[item.id] = {state: "cancelled", requestId: queued.requestId};
            }
            toast(waiting ? "Ожидание отменено." : "Остановка запрошена. Дождитесь завершения операции.");
        } catch (error) {
            if (waiting && error.status === 409 && error.code === "OPERATION_BUSY") {
                // Keep a marker until the existing queue watcher settles. Otherwise
                // loadAll reattaches to its stale "queued" result and restores the
                // obsolete cancel button before the next poll.
                state.queued[item.id] = {state: "unknown"};
                toast("Обновление уже началось. Проверьте текущее состояние; если оно ещё идёт, остановите его.", "warning");
            } else {
                toast(error.message, "error");
            }
        } finally {
            await loadAll(true);
        }
    }

    function catalogSignature(item) {
        // Ignore volatile progress/phase and nextUpdateAt. A completed update
        // can replace every node while retaining exactly the same count.
        return JSON.stringify([item.enabled, item.serversCount, item.updatedAt,
            item.lastUpdatedAt, item.lastUpdateStatus, item.lastUpdateResult,
            item.backgroundOperationId, (item.updateOperation || {}).id]);
    }

    function invalidateServerNodes(key, removed) {
        state.serverVersions.set(key, (state.serverVersions.get(key) || 0) + 1);
        state.serverPending.delete(key);
        state.serverErrors.delete(key);
        state.serverStale.add(key);
        if (removed) {
            state.serverCache.delete(key);
            state.serverStale.delete(key);
            if (String(state.openServersId) === key) state.openServersId = null;
        }
    }

    function reconcileServerCatalog(subscriptions) {
        var next = new Map(subscriptions.map(function (item) { return [String(item.id), item]; }));
        state.subscriptions.forEach(function (previous) {
            var key = String(previous.id);
            var item = next.get(key);
            if (!item || catalogSignature(previous) !== catalogSignature(item)) invalidateServerNodes(key, !item);
        });
    }

    async function loadServerNodes(key) {
        var item = state.subscriptions.find(function (entry) { return String(entry.id) === key; });
        if (!item || item.lastUpdateStatus === "running" || state.serverPending.has(key) ||
            state.serverErrors.has(key) || (state.serverCache.has(key) && !state.serverStale.has(key))) return;
        var version = state.serverVersions.get(key) || 0;
        var token = {};
        state.serverPending.set(key, token);
        function current() {
            return state.serverPending.get(key) === token && (state.serverVersions.get(key) || 0) === version &&
                state.subscriptions.some(function (entry) { return String(entry.id) === key; });
        }
        try {
            var servers = await api(paths.servers + "?id=" + encodeURIComponent(key));
            if (!servers || !Array.isArray(servers.items)) throw new Error("Сервер вернул некорректный список узлов.");
            if (!current()) return;
            state.serverCache.set(key, servers);
            state.serverStale.delete(key);
        } catch (error) {
            if (!current()) return;
            state.serverErrors.set(key, error.message);
            toast(error.message, "error");
        } finally {
            if (current()) {
                state.serverPending.delete(key);
                if (String(state.openServersId) === key) renderSubscriptions();
            }
        }
    }

    async function toggleServers(id) {
        var key = String(id);

        if (String(state.openServersId) === key) {
            state.openServersId = null;
            renderSubscriptions();
            return;
        }

        state.openServersId = key;
        state.serverErrors.delete(key); // An explicit reopen permits a retry.
        renderSubscriptions();
        await loadServerNodes(key);
    }

    async function watchSourceRemoval(id) {
        if (state.removing[id] && state.removing[id].state !== "unknown") return;
        state.removing[id] = {state: "submitting"};
        renderSubscriptions();
        var settled = false;
        try {
            await BROrayUI.followQueued(paths.remove, id, function (result) {
                if (settled) return;
                if (["queued", "running"].includes(result.state)) {
                    state.removing[id] = result;
                    renderSubscriptions();
                    return;
                }
                settled = true;
                if (result.state === "unknown") state.removing[id] = result;
                else delete state.removing[id];
                if (result.state === "completed") {
                    if (state.editingId === id) resetForm();
                    invalidateServerNodes(id, true);
                    toast("Подписка и серверы этого источника удалены.", "success");
                } else {
                    invalidateServerNodes(id);
                    toast(result.message || "Удаление подписки не подтверждено.", "warning");
                }
                renderSubscriptions();
                loadAll(true);
            });
        } catch (error) {
            if (settled) return;
            if (BROrayUI.hasQueuedRequest(paths.remove, id)) state.removing[id] = {state: "unknown"};
            else delete state.removing[id];
            renderSubscriptions();
            toast(error.message, "error");
            if (state.removing[id]) loadAll(true);
        }
    }

    async function removeSubscription(item) {
        var id = String(item.id);
        if (state.removing[id]) {
            if (state.removing[id].state === "unknown") await watchSourceRemoval(id);
            return;
        }
        if (BROrayUI.hasQueuedRequest(paths.remove, id)) { await watchSourceRemoval(id); return; }
        var serverText = Number(item.serversCount) > 0
            ? " Вместе с ней будут удалены серверы этого источника: " + item.serversCount + "."
            : "";
        var confirmed;
        state.removing[id] = {state: "confirming"};
        renderSubscriptions();
        try {
            confirmed = await window.BROrayDialogs.confirm({
                eyebrow: "Опасное действие",
                title: "Удалить подписку?",
                message: "Подписка «" + item.name + "» будет удалена." + serverText,
                confirmText: "Удалить",
                variant: "danger"
            });
        } catch (error) {
            toast(error.message, "error");
        }
        delete state.removing[id];
        renderSubscriptions();
        if (confirmed) await watchSourceRemoval(id);
    }

    function bindEvents() {
        function refreshOnReturn() {
            if (document.visibilityState === "hidden" || state.foregroundLoad) return;
            state.foregroundLoad = loadAll(true).finally(function () { state.foregroundLoad = null; });
        }
        window.addEventListener("focus", refreshOnReturn);
        document.addEventListener("visibilitychange", refreshOnReturn);
        listElement.addEventListener("click", function (event) {
            var button = event.target.closest("button[data-action]");
            var card;
            var item;

            if (!button) {
                return;
            }
            card = button.closest("[data-id]");
            if (!card) {
                return;
            }
            item = state.subscriptions.find(function (entry) {
                return String(entry.id) === String(card.dataset.id);
            });
            if (!item) {
                return;
            }

            switch (button.dataset.action) {
                case "cancel-update":
                    cancelUpdate(item, button);
                    break;
                case "refresh":
                    refreshSubscription(item.id, button);
                    break;
                case "apply-profile":
                    applyPendingProfile(item, BROrayUI.hasQueuedRequest(paths.applyProfile, item.id));
                    break;
                case "servers":
                    toggleServers(item.id);
                    break;
                case "edit":
                    openEdit(item.id);
                    break;
                case "toggle-enabled":
                    patchSubscription(
                        item.id,
                        {enabled: !item.enabled},
                        item.enabled ? "Подписка отключена." : "Подписка включена."
                    );
                    break;
                case "toggle-auto":
                    patchSubscription(
                        item.id,
                        {autoUpdateEnabled: !item.autoUpdateEnabled},
                        item.autoUpdateEnabled
                            ? "Автообновление отключено."
                            : "Автообновление включено."
                    );
                    break;
                case "delete":
                    removeSubscription(item);
                    break;
            }
        });

        form.addEventListener("submit", saveForm);
        byId("subscription-cancel").addEventListener("click", resetForm);
        byId("add-subscription").addEventListener("click", function () {
            resetForm();
            formPanel.hidden = false;
            byId("subscription-name").focus();
        });
    }

    async function initialize() {
        var session;

        try {
            session = await api("/api/session.cgi", {method: "GET"});
            if (!session || session.ok !== true) {
                throw new Error("AUTH_REQUIRED");
            }
            currentUser.textContent = session.user || "admin";
            loader.hidden = true;
            app.hidden = false;
            resetForm();
            await loadAll(false);
        } catch (error) {
            if (error.status === 401) return;
            loader.hidden = false;
            app.hidden = true;
            loader.textContent = error.message + " ";
            var retry = document.createElement("button");
            retry.type = "button";
            retry.className = "button button-secondary";
            retry.textContent = "Повторить";
            retry.addEventListener("click", function () {
                retry.disabled = true;
                initialize();
            });
            loader.appendChild(retry);
        }
    }

    function start() {
        bindEvents();
        initialize();
    }

    if (document.readyState === "loading") {
        document.addEventListener("DOMContentLoaded", start, {once: true});
    } else {
        start();
    }
})();
