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
        openPanels: new Map(),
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
            if (button.hasAttribute("title")) button.setAttribute("title", label.textContent);
        }
    }

    function renderSummary(summary) {
        var presentation = summary ? statusPresentation(summary.lastUpdateStatus) :
            {tone: "warning", label: "Сводка недоступна"};
        summary = summary || {};

        byId("subscriptions-total").textContent = summary.total == null ? "—" : summary.total;
        byId("subscriptions-enabled").textContent = summary.enabled == null ? "—" : summary.enabled;
        byId("subscriptions-servers").textContent = summary.serversReceived == null ? "—" : summary.serversReceived;
        var status = byId("subscriptions-last-status");
        status.className = "status-badge status-" + presentation.tone;
        status.textContent = presentation.label;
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
            text = text.replace(
                /^(Узел \d+: )?Из JSON импортируются отдельные серверы\. DNS, маршрутизация, балансировка и фрагментация профиля не применяются\./,
                "$1Режим «Отдельные серверы». Для этих записей не переносятся DNS, маршрутизация, балансировка и фрагментация исходного профиля. Балансировка Xray переносится при импорте единым профилем."
            );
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

    function renderObserverRequests(item, busy) {
        var result = item.lastUpdateResult;
        if (!result || result.errorCode !== "PROFILE_OBSERVER_SELECTION_REQUIRED" || !Array.isArray(result.observerChoices)) return "";
        var rows = result.observerChoices.map(function (profile) {
            if (!profile || !/^[0-9a-f]{64}$/.test(profile.profileKey) || !Array.isArray(profile.options)) return "";
            var options = profile.options.map(function (choice) {
                if (!choice || (choice.id !== "observatory" && choice.id !== "burstObservatory")) return "";
                var name = choice.id === "observatory" ? "Обычный" : "Серийный";
                var valid = choice.available === true && /^[0-9a-f]{64}$/.test(choice.revision);
                var host = /^https:\/\/([a-z0-9.-]+)\//i.exec(choice.probeURL || "");
                var details = valid ? [choice.subjectCount + " вых.", choice.probeInterval, host && host[1]] : ["Недоступен"];
                return '<option value="' + (valid ? choice.id + ':' + choice.revision : '') + '"' +
                    (valid ? '' : ' disabled') + '>' + escapeHtml([name].concat(details.filter(Boolean)).join(" · ")) + '</option>';
            }).join("");
            return '<div class="subscription-observer-choice" data-observer-profile="' + profile.profileKey + '">' +
                '<label>' + escapeHtml(profile.name || "Профиль Xray") + '<select aria-label="Наблюдатель Xray"' + (busy ? ' disabled' : '') + '>' +
                '<option value="">Выберите наблюдателя</option>' + options + '</select></label>' +
                actionButton('button-primary', 'save-observer', 'save', 'Сохранить выбор', busy, false) + '</div>';
        }).join("");
        return rows ? '<section class="subscription-panel" aria-label="Наблюдатели Xray">' + rows + '</section>' : "";
    }

    function renderProfileImportChoice(item, busy) {
        var result = item.lastUpdateResult;
        var revision = result && result.profileImportRevision;
        if (typeof revision !== "string" || !/^[0-9a-f]{32}$/.test(revision)) return "";
        var disabled = busy ? " disabled" : "";
        return '<section class="subscription-panel" aria-label="Импорт Xray">' +
            '<div class="subscription-observer-choice" data-profile-import-revision="' + revision + '">' +
            '<label>Способ импорта Xray<select aria-label="Способ импорта Xray"' + disabled + '>' +
            '<option value="">Выберите способ импорта</option>' +
            '<option value="profile"' + (item.profileImportMode === "profile" ? ' selected' : '') + '>Импортировать профиль с балансировкой</option>' +
            '<option value="servers"' + (item.profileImportMode === "servers" ? ' selected' : '') + '>Импортировать отдельные серверы</option>' +
            '</select></label>' + actionButton('button-primary', 'save-profile-import', 'save', 'Сохранить выбор', busy, false) +
            '</div><p>При импорте отдельных серверов балансировка и правила группы не будут применяться.</p></section>';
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
            "получено " + escapeHtml(result.received || 0),
            "принято " + escapeHtml(result.accepted || 0),
            "добавлено " + escapeHtml(result.added || 0),
            "обновлено " + escapeHtml(result.updated || 0),
            "удалено " + escapeHtml(result.removed || 0),
            "отклонено " + escapeHtml(result.rejected || 0)
        ].join(" · ") + (Number.isSafeInteger(result.retained) && result.retained > 0
            ? " · сохранено прежних " + result.retained : "") + failure;
    }

    function renderCompactResult(item) {
        var result = item.lastUpdateResult;
        if (!result) return "";
        var hasWarnings = Array.isArray(result.warnings) && result.warnings.length > 0;
        if (item.lastUpdateStatus === "success" && !item.lastError && !result.errorCode && !hasWarnings &&
            (result.rejected == null || result.rejected === 0) && (result.retained == null || result.retained === 0) &&
            Number.isSafeInteger(result.received) && result.received > 0 && result.accepted === result.received) {
            return '<p class="subscription-outcome subscription-outcome-success">Принято ' +
                result.accepted + ' из ' + result.received + ' серверов без ошибок.</p>';
        }
        if (item.lastUpdateStatus === "partial") {
            var counts = [];
            if (Number.isSafeInteger(result.rejected) && result.rejected > 0) counts.push("Отклонено узлов: " + result.rejected);
            if (Number.isSafeInteger(result.retained) && result.retained > 0) counts.push("Сохранено прежних: " + result.retained);
            if (counts.length) return '<p class="subscription-outcome subscription-outcome-warning">' + counts.join(" · ") + '</p>';
        }
        return hasWarnings
            ? '<p class="subscription-outcome subscription-outcome-warning">Есть предупреждения обновления.</p>' : "";
    }

    function updateIntervalLabel(value) {
        if (!Number.isSafeInteger(value) || value <= 0) return "";
        return value % 60 === 0 ? (value / 60) + " ч" : value + " мин";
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

    function actionButton(className, action, icon, label, disabled, loading, options) {
        var iconOnly = options && options.iconOnly;
        return '<button class="button ' + className + (loading ? ' is-loading' : '') +
            (iconOnly ? ' subscription-icon-action' : '') + '" type="button" data-action="' + action + '"' +
            (icon ? ' data-icon="' + icon + '"' : '') +
            (iconOnly ? ' title="' + escapeHtml(label) + '"' : '') +
            (options && options.controls ? ' aria-controls="' + options.controls + '" aria-expanded="' + Boolean(options.expanded) + '"' : '') +
            (loading ? ' aria-busy="true"' : '') +
            (disabled ? ' disabled' : '') +
            '><span class="button-label' + (iconOnly ? ' visually-hidden' : '') + '">' + escapeHtml(label) + '</span>' +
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

        var focused = document.activeElement;
        var focusedCard = focused && listElement.contains(focused) && focused.closest(".subscription-card");
        var focusedAction = focusedCard && focused.dataset.action;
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
                : applying ? {label: applyUnknown ? "Применение не подтверждено" : "Применяются параметры",
                    tone: applyUnknown ? "warning" : "loading"}
                : statusPresentation(running ? "running" : item.lastUpdateStatus);
            var key = String(item.id);
            var id = escapeHtml(key);
            var serversOpen = String(state.openServersId) === key;
            var panel = state.openPanels.get(key);
            var interval = updateIntervalLabel(item.updateIntervalMinutes);
            var auto = item.autoUpdateEnabled
                ? (item.enabled && interval ? "Авто каждые " + interval : "Автообновление включено")
                : "Автообновление выключено";
            var operationActions = "";
            if (item.pendingActiveProfile || applying) {
                operationActions += actionButton('button-secondary', 'apply-profile', 'update',
                    applyUnknown ? 'Проверить применение' : 'Применить параметры VPN',
                    running && !applyUnknown, !!applying && !applyUnknown);
            }
            if (!removal && !applying && pending && queued.state === "queued") {
                operationActions += actionButton('button-danger-outline', 'cancel-update', 'stop', 'Отменить ожидание', false, false);
            } else if (!removal && !applying && running && operation.id) {
                operationActions += actionButton('button-danger-outline', 'cancel-update', 'stop', operation.cancelRequested
                    ? 'Останавливается…' : (operation.canCancel ? 'Остановить обновление' : 'Применяются изменения'), !operation.canCancel, false);
            }
            if (removal && removal.state === "unknown") {
                operationActions += actionButton('button-danger-outline', 'delete', 'delete', 'Проверить удаление', false, false);
            }

            return '<article class="subscription-card' + (running ? ' subscription-card-running' : '') + '" data-id="' + id + '">' +
                '<header class="subscription-card-header">' +
                    '<h3>' + escapeHtml(item.name) + '</h3>' +
                    '<span class="status-badge status-' + update.tone + '">' + escapeHtml(update.label) + '</span>' +
                '</header>' +
                '<div class="subscription-card-main">' +
                    '<div class="subscription-card-copy">' +
                        '<div class="subscription-card-facts">' +
                            '<span>Серверов: <strong>' + escapeHtml(item.serversCount) + '</strong></span>' +
                            '<span>' + (item.enabled ? 'Активна' : 'Отключена') + '</span><span>' + escapeHtml(auto) + '</span>' +
                        '</div>' +
                        '<div class="subscription-card-outcomes" role="status">' +
                            (running ? '<p class="subscription-outcome">' + escapeHtml(phase) + '</p>' : renderCompactResult(item)) +
                            (item.lastError ? '<p class="subscription-outcome subscription-outcome-error">' + escapeHtml(item.lastError) + '</p>' : '') +
                            (item.pendingActiveProfile ? '<p class="subscription-outcome subscription-outcome-warning">' +
                                escapeHtml("Новые параметры ожидают применения " +
                                    (item.applyProfileAtUTC ? "вручную или по расписанию в " + item.applyProfileAtUTC + " UTC." : "вручную.")) + '</p>' : '') +
                        '</div>' +
                    '</div>' +
                    '<div class="subscription-card-actions subscription-card-primary-actions">' +
                        actionButton('button-primary', 'refresh', 'refresh-clockwise', removal ? 'Обновить подписку' :
                            pending ? BROrayUI.queueLabel(queued) : running ? 'Обновляется' : 'Обновить подписку',
                            running, running && !pending, {iconOnly: true}) +
                        actionButton('button-secondary', 'servers', 'servers', 'Серверы подписки', false, false,
                            {iconOnly: true, controls: 'subscription-servers-' + id, expanded: serversOpen}) +
                        actionButton('button-secondary', 'settings', 'cog', 'Настройки подписки', false, false,
                            {iconOnly: true, controls: 'subscription-settings-' + id, expanded: panel === 'settings'}) +
                        actionButton('button-secondary', 'info', 'info', 'Сведения о подписке', false, false,
                            {iconOnly: true, controls: 'subscription-info-' + id, expanded: panel === 'info'}) +
                    '</div>' +
                '</div>' +
                (operationActions ? '<div class="subscription-card-actions">' + operationActions + '</div>' : '') +
                renderProfileImportChoice(item, running) +
                renderObserverRequests(item, running) +
                '<div id="subscription-servers-' + id + '"' + (serversOpen ? '' : ' hidden') + '>' + renderNodes(item.id) + '</div>' +
                '<section id="subscription-info-' + id + '" class="subscription-panel" aria-label="Сведения о подписке"' +
                    (panel === 'info' ? '' : ' hidden') + '>' +
                    '<h4>Сведения о подписке</h4>' +
                    '<dl class="subscription-card-meta">' +
                        '<div><dt>Источник</dt><dd>' + escapeHtml(item.displayUrl || "—") + '</dd></div>' +
                        '<div><dt>Последняя попытка обновления</dt><dd>' + escapeHtml(formatDate(item.lastUpdatedAt)) + '</dd></div>' +
                    '</dl>' +
                    '<h4>Отчёт об обновлении</h4><div class="subscription-result">' + renderResult(item) + renderRefreshImpact(item) + '</div>' +
                    (window.BRORAYSubscriptionProvider ? window.BRORAYSubscriptionProvider.render(item) : "") +
                    renderWarnings(item) +
                '</section>' +
                '<section id="subscription-settings-' + id + '" class="subscription-panel" aria-label="Настройки подписки"' +
                    (panel === 'settings' ? '' : ' hidden') + '>' +
                    '<h4>Настройки подписки</h4>' +
                    '<dl class="subscription-card-meta">' +
                        '<div><dt>Интервал обновления</dt><dd>' + escapeHtml(interval || "—") + '</dd></div>' +
                        '<div><dt>Следующее обновление</dt><dd>' + escapeHtml(formatDate(item.nextUpdateAt)) + '</dd></div>' +
                        '<div><dt>Применение параметров VPN</dt><dd>' +
                            (item.applyProfileAtUTC ? escapeHtml(item.applyProfileAtUTC) + ' UTC' : 'Вручную') + '</dd></div>' +
                    '</dl>' +
                    '<div class="subscription-card-actions">' +
                        actionButton('button-secondary', 'edit', 'edit', 'Изменить подписку', running, false) +
                        actionButton('button-secondary', 'toggle-enabled', 'cog', item.enabled ? 'Отключить' : 'Включить', running, false) +
                        actionButton('button-secondary', 'toggle-auto', 'refresh-clockwise',
                            item.autoUpdateEnabled ? 'Отключить автообновление' : 'Включить автообновление', running, false) +
                        (removal && removal.state === 'unknown' ? '' :
                            actionButton('button-danger-outline', 'delete', 'delete', removal ? 'Удаление…' : 'Удалить', running, false)) +
                    '</div>' +
                '</section>' +
            '</article>';
        }).join("");

        listElement.setAttribute("aria-busy", "false");
        if (focusedAction) {
            var card = Array.from(listElement.querySelectorAll(".subscription-card")).find(function (entry) {
                return entry.dataset.id === focusedCard.dataset.id;
            });
            var button = card && Array.from(card.querySelectorAll("button[data-action]")).find(function (entry) {
                return entry.dataset.action === focusedAction;
            });
            if (button && !button.disabled && !button.closest("[hidden]")) button.focus({preventScroll: true});
        }
    }

    async function loadAll(silent) {
        var hasRunning;
        var generation = ++state.catalogGeneration;
        window.clearTimeout(state.polling);

        if (!silent) {
            listElement.setAttribute("aria-busy", "true");
            listElement.innerHTML = '<div class="subscription-loading"><span class="loader-spinner" aria-hidden="true"></span><span>Загрузка подписок…</span></div>';
        }

        var catalogRequest = api(paths.list);
        var summaryRequest = api(paths.summary).then(function (summary) {
            if (generation === state.catalogGeneration) renderSummary(summary || {});
            return true;
        }, function () {
            if (generation === state.catalogGeneration) renderSummary(null);
            return false;
        });

        try {
            var result = await catalogRequest;
            if (generation !== state.catalogGeneration) return;
            var subscriptions = Array.isArray(result) ? result : [];
            reconcileServerCatalog(subscriptions);
            state.subscriptions = subscriptions;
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
            summaryRequest.then(function (summaryAvailable) {
                if (generation !== state.catalogGeneration || (!hasRunning && summaryAvailable)) return;
                state.polling = window.setTimeout(function () {
                    loadAll(true);
                }, hasRunning ? 3000 : 5000);
            });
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
            body.profileImportMode = "review";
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

    function saveObserverChoice(item, button) {
        var row = button.closest('[data-observer-profile]');
        var select = row && row.querySelector('select');
        var value = select && /^(observatory|burstObservatory):([0-9a-f]{64})$/.exec(select.value);
        if (!value) {
            toast("Выберите наблюдателя Xray.", "error");
            return;
        }
        setButtonBusy(button, true, "Сохранение…");
        patchSubscription(item.id, {profileObserverChoice: {profileKey: row.dataset.observerProfile, observer: value[1], revision: value[2]}},
            "Выбор сохранён. Обновите подписку после выбора наблюдателей для всех профилей.").finally(function () {
            setButtonBusy(button, false);
        });
    }

    function saveProfileImportChoice(item, button) {
        var row = button.closest('[data-profile-import-revision]');
        var select = row && row.querySelector('select');
        if (!select || !/^(profile|servers)$/.test(select.value)) {
            toast("Выберите способ импорта Xray.", "error");
            return;
        }
        setButtonBusy(button, true, "Сохранение…");
        patchSubscription(item.id, {profileImportChoice: {mode: select.value, revision: row.dataset.profileImportRevision}},
            "Выбор сохранён. Обновите подписку, чтобы импортировать конфигурацию.").finally(function () {
            setButtonBusy(button, false);
        });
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
            state.openPanels.delete(key);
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

    function toggleCardPanel(card, id, action) {
        var key = String(id);
        var next = state.openPanels.get(key) === action ? null : action;
        if (next) state.openPanels.set(key, next);
        else state.openPanels.delete(key);
        ["settings", "info"].forEach(function (name) {
            var button = card.querySelector('[data-action="' + name + '"]');
            var expanded = next === name;
            button.setAttribute("aria-expanded", String(expanded));
            byId(button.getAttribute("aria-controls")).hidden = !expanded;
        });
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
                case "save-observer":
                    saveObserverChoice(item, button);
                    break;
                case "save-profile-import":
                    saveProfileImportChoice(item, button);
                    break;
                case "servers":
                    toggleServers(item.id);
                    break;
                case "settings":
                case "info":
                    toggleCardPanel(card, item.id, button.dataset.action);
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
