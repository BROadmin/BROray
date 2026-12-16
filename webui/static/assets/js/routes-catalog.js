/* BROray routes immediate operation window r1 */
(function () {
    "use strict";

    var REQUEST_TIMEOUT_MS = 180000;
    var LONG_OPERATION_TIMEOUT_MS = 8 * 60 * 60 * 1000;
    var PROGRESS_POLL_INTERVAL_MS = 750;
    var PASSIVE_REFRESH_INTERVAL_MS = 30000;
    var SUMMARY_TIMEOUT_MS = 10000;
    var OPERATION_EVENT = "broray:routes-operation-state";
    var CONTROL_EVENT = "broray:routes-operation-control";
    var states = Object.create(null);
    var retiredBundles = [];
    var operationRunning = false;
    var globalOperation = null;
    var progressWatchers = Object.create(null);
    var longOperationRequests = Object.create(null);
    var progressPollErrors = Object.create(null);
    var expandedBundles = Object.create(null);
    var peerOperation = null;
    var passiveRefreshTimer = null;
    var lastPublishedOperationSignature = "";
    var lastPeerOperationSignature = "";
    var latestSummary = null;
    var summaryRequest = null;
    var summaryController = null;
    var operationWaitTimer = null;
    var waitingForOperation = false;

    var BUNDLES = [
        {
            id: "telegram",
            name: "Telegram",
            description: "Маршруты для Telegram и его сервисов.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "whatsapp",
            name: "WhatsApp",
            description: "Маршруты для WhatsApp.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "youtube",
            name: "YouTube",
            description: "Все маршруты из .bat-файлов раздела YouTube.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "chatgpt",
            name: "ChatGPT (OpenAI)",
            description: "Маршруты для ChatGPT и OpenAI.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "facebook",
            name: "Facebook",
            description: "Маршруты для Facebook.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "instagram",
            name: "Instagram",
            description: "Маршруты для Instagram.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "meta",
            name: "Meta",
            description: "Маршруты для сервисов Meta.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "tiktok",
            name: "TikTok",
            description: "Маршруты для TikTok.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "speedtest",
            name: "Speedtest",
            description: "Маршруты для сервисов проверки скорости.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "wikipedia",
            name: "Wikipedia",
            description: "Маршруты для Wikipedia и инфраструктуры Wikimedia.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "claude",
            name: "Claude",
            description: "Маршруты для Claude и Anthropic.",
            source: "https://routes.brovibe.cloud/"
        },
        {
            id: "netflix",
            name: "Netflix",
            description: "Маршруты для Netflix.",
            source: "https://routes.brovibe.cloud/"
        }
    ];
    // BROray 3.5.0: one alphabetical list of ready-made sets (no featured order).
    function byServiceName(a, b) { return a.name.localeCompare(b.name, "ru", {sensitivity: "base"}); }
    BUNDLES.sort(byServiceName);

    window.BROrayRouteBundles = BUNDLES.slice();


    var busyBundles = Object.create(null);

    function waitForRouteOperation() {
        if (waitingForOperation) return;
        waitingForOperation = true;
        clearPreparationFeedback();
        window.BROrayUI.toast("Другая операция выполняется. Кнопки станут доступны после её завершения.", "info");
        renderAll();
        function poll() {
            if (document.hidden) {
                operationWaitTimer = null;
                return;
            }
            operationWaitTimer = window.setTimeout(function () {
                refreshAllStatesAfterOperation().then(function (summary) {
                    var operation = summary && summary.globalOperation;
                    if (!operation || (operation.active && !operation.pending && !operation.resumable)) {
                        poll();
                        return;
                    }
                    operationWaitTimer = null;
                    waitingForOperation = false;
                    if (operation.active === false && !operationRunning) peerOperation = null;
                    renderAll();
                }).catch(poll);
            }, 1000);
        }
        poll();
    }

    function showPreparationFeedback(error, phase) {
        if (error && (error.status === 401 || error.code === "AUTH_REQUIRED" || error.code === "SESSION_REQUIRED")) {
            window.BROrayUI.redirectToLogin(); return;
        }
        if (error && error.code === "ROUTES_OPERATION_BUSY") {
            waitForRouteOperation();
            return;
        }
        if (window.BROrayActionFeedback) window.BROrayActionFeedback.show("routes-feedback",
            window.BROrayActionFeedback.describe(error, phase), function () { return loadAllStates(); });
        else window.BROrayUI.toast(error && error.message || "Не удалось завершить проверку.", "error");
    }
    function clearPreparationFeedback() {
        if (window.BROrayActionFeedback) window.BROrayActionFeedback.clear("routes-feedback");
    }

    function byId(id) {
        return document.getElementById(id);
    }

    function create(tag, className, text) {
        var node = document.createElement(tag);
        if (className) node.className = className;
        if (text !== undefined && text !== null) node.textContent = String(text);
        return node;
    }

    function unwrap(payload) {
        var error;
        if (payload && payload.success === false) {
            error = new Error(payload.error && payload.error.message
                ? payload.error.message
                : "Операция с маршрутами завершилась ошибкой.");
            error.code = payload.error ? payload.error.code : null;
            error.details = payload.error ? payload.error.details : null;
            error.status = payload.status || null;
            throw error;
        }
        return payload && Object.prototype.hasOwnProperty.call(payload, "data")
            ? payload.data
            : payload;
    }

    function request(url, options) {
        return window.BROrayUI.apiRequest(url, options || {}).then(unwrap);
    }

    function withTimeout(promise, milliseconds) {
        return new Promise(function (resolve, reject) {
            var finished = false;
            var timer = window.setTimeout(function () {
                if (!finished) {
                    finished = true;
                    reject(new Error("Операция не завершилась за отведённое время."));
                }
            }, milliseconds);
            promise.then(function (value) {
                if (!finished) {
                    finished = true;
                    window.clearTimeout(timer);
                    resolve(value);
                }
            }, function (error) {
                if (!finished) {
                    finished = true;
                    window.clearTimeout(timer);
                    reject(error);
                }
            });
        });
    }

    function sameRouteVersion(left, right) {
        if (!left || !right) return false;
        if (left.contentSha256 && right.contentSha256) {
            return left.contentSha256 === right.contentSha256;
        }
        return String(left.sourceCommit || "") === String(right.sourceCommit || "") &&
            String(left.sourceDate || "") === String(right.sourceDate || "");
    }

    function sameSourceVersion(left, right) {
        if (!left || !right) return false;
        if (left.sourceSetSha256 && right.sourceSetSha256) {
            return left.sourceSetSha256 === right.sourceSetSha256;
        }
        return sameRouteVersion(left, right);
    }

    function formatDate(value) {
        var date;
        if (!value) return "Не выполнялась";
        date = new Date(value);
        return isNaN(date.getTime()) ? String(value) : date.toLocaleString("ru-RU");
    }

    function formatVersion(value, emptyValue) {
        var parts = [];
        if (!value) return emptyValue;
        if (typeof value === "string") return value;
        if (value.sourceDate) parts.push(formatDate(value.sourceDate));
        if (value.sourceCommit) parts.push(String(value.sourceCommit).slice(0, 7));
        return parts.length ? parts.join(" · ") : emptyValue;
    }

    function formatBytes(value) {
        var size = Number(value);
        if (!isFinite(size) || size <= 0) return "—";
        if (size < 1024) return size + " Б";
        if (size < 1024 * 1024) return Math.round(size / 1024) + " КБ";
        return (size / (1024 * 1024)).toFixed(1).replace(".", ",") + " МБ";
    }

    function sourceFiles(state) {
        if (state && state.availableVersion && Array.isArray(state.availableVersion.sourceFiles)) {
            return state.availableVersion.sourceFiles;
        }
        if (state && state.checkResult && Array.isArray(state.checkResult.sourceFiles)) {
            return state.checkResult.sourceFiles;
        }
        if (state && state.downloadedVersion && Array.isArray(state.downloadedVersion.sourceFiles)) {
            return state.downloadedVersion.sourceFiles;
        }
        return [];
    }

    function routerPresence(state) {
        return state && state.routerPresence ? state.routerPresence : null;
    }

    function hasRouterDrift(state) {
        var presence = routerPresence(state);
        return Boolean(state && state.installedVersion && presence &&
            presence.available === true && presence.registered === true &&
            presence.drift === true);
    }

    function isActuallyInstalled(state) {
        var presence = routerPresence(state);
        var installed = window.BROrayRouteCard.installation(presence);
        return Boolean(installed && installed.missing === 0 && presence.actualInstalled === true);
    }

    function routerStateUnknown(state) {
        return Boolean(state && state.installedVersion &&
            !window.BROrayRouteCard.installation(routerPresence(state)));
    }

    function downloadRequired(state) {
        if (!state || !state.availableVersion) return false;
        return !sameSourceVersion(state.availableVersion, state.downloadedVersion);
    }

    function sourceUpdateAvailable(state) {
        return Boolean(state && state.downloadedVersion && downloadRequired(state));
    }

    function verificationResult(state) {
        return state && state.verifyResult && typeof state.verifyResult === "object"
            ? state.verifyResult
            : null;
    }

    function localSetInvalid(state) {
        var result = verificationResult(state);
        return Boolean(result && result.local && result.local.valid === false &&
            state && state.downloadedVersion &&
            String(result.contentSha256 || "") === String(state.downloadedVersion.contentSha256 || ""));
    }

    function verificationCurrent(state) {
        var result = verificationResult(state);
        var presence;
        var status;
        if (!state || !state.downloadedVersion || !result || !result.local) return false;
        if (result.local.valid !== true ||
            !result.contentSha256 ||
            String(result.contentSha256) !== String(state.downloadedVersion.contentSha256 || "")) {
            return false;
        }

        presence = routerPresence(state);
        if (!presence || !result.keenetic) return true;
        status = String(result.keenetic.status || "");

        if (presence.available !== true) {
            return result.keenetic.available === false && status === "unavailable";
        }
        if (result.keenetic.available !== true) return false;
        if (presence.registered !== true) {
            return status === "not_installed" || status === "conflict";
        }
        if (presence.complete === true) {
            return status === "complete" || status === "update_pending" || status === "conflict";
        }
        return status === "restore_required" || status === "conflict";
    }

    function verificationRequired(state) {
        return Boolean(state && state.downloadedVersion &&
            !localSetInvalid(state) && !verificationCurrent(state));
    }

    function verificationConflict(state) {
        var result = verificationResult(state);
        return Boolean(verificationCurrent(state) && result && result.keenetic &&
            result.keenetic.status === "conflict");
    }

    function verificationRetryRequired(state) {
        var result = verificationResult(state);
        return Boolean(verificationCurrent(state) && result && result.keenetic &&
            (result.keenetic.available === false || result.keenetic.status === "unavailable"));
    }

    // BROray 3.5.0: the scheduled check marked this version «Требует проверки»
    // (mass removal or rejected files) and it has not been installed since.
    function scheduledReview(state) {
        var mark = state && state.scheduledUpdate;
        if (!mark || mark.status !== "review_required") return false;
        return !mark.contentSha256 || !state.installedVersion ||
            String(state.installedVersion.contentSha256 || "") !== String(mark.contentSha256);
    }

    function scheduledApplied(state) {
        var mark = state && state.scheduledUpdate;
        return Boolean(mark && mark.status === "applied" && state.installedVersion &&
            String(state.installedVersion.contentSha256 || "") === String(mark.contentSha256 || ""));
    }

    function downloadActionRequired(state) {
        return downloadRequired(state) || localSetInvalid(state);
    }

    function downloadStageRequired(state) {
        return Boolean(!state || !state.downloadedVersion || downloadActionRequired(state));
    }

    function keeneticAction(state) {
        var presence;
        if (!state || !state.downloadedVersion) return null;
        presence = routerPresence(state);
        if (state.installedVersion &&
            (!presence || presence.available !== true || presence.registered !== true)) {
            return null;
        }
        if (hasRouterDrift(state)) {
            return {action: "export", text: "Восстановить в Keenetic", icon: "route-restore", mode: "restore"};
        }
        if (!state.installedVersion || (presence && presence.actualInstalled === false)) {
            return {action: "export", text: "Установить в Keenetic", icon: "add", mode: "install"};
        }
        if (!sameRouteVersion(state.downloadedVersion, state.installedVersion)) {
            return {action: "export", text: "Обновить в Keenetic", icon: "refresh-clockwise", mode: "update"};
        }
        return null;
    }

    function nextAction(state) {
        var keenetic = keeneticAction(state);
        var progress = operationProgress(state);
        if (progress && progress.resumable && !progress.running) return "resume";
        if (downloadStageRequired(state)) return "download";
        if (verificationRequired(state) || verificationRetryRequired(state) || verificationConflict(state) || routerStateUnknown(state)) return "verify";
        if (hasRouterDrift(state) && keenetic) return "export";
        if (keenetic) return "export";
        return null;
    }

    function actionVisibility(state) {
        var keenetic = keeneticAction(state);
        var download = downloadStageRequired(state);
        var verify = !download && Boolean(state && state.downloadedVersion) &&
            (verificationRequired(state) || verificationRetryRequired(state) ||
                verificationConflict(state) || routerStateUnknown(state));
        var apply = !download && !verify && Boolean(keenetic) &&
            verificationCurrent(state) && !verificationRetryRequired(state) &&
            !verificationConflict(state);
        var check = isActuallyInstalled(state) && !download && !verify && !apply &&
            !verificationConflict(state) && !hasRouterDrift(state);

        return {
            download: download,
            verify: verify,
            keenetic: apply,
            check: check
        };
    }

    function checkLabel() {
        return "Проверить обновления";
    }

    function statusPresentation(state) {
        var action;
        var progress = operationProgress(state);
        if (progress && progress.resumable && !progress.running) {
            return {text: progress.stoppedByUser ? "Остановлено" : "Можно продолжить", className: "status-badge-warning", icon: "restore"};
        }
        if (localSetInvalid(state)) {
            return {text: "Набор повреждён", className: "status-badge-danger", icon: "status"};
        }
        if (verificationRetryRequired(state) || routerStateUnknown(state)) {
            return {text: "Не проверено", className: "status-badge-warning", icon: "status"};
        }
        if (state && state.lastError) {
            return {text: "Ошибка", className: "status-badge-danger", icon: "status"};
        }
        if (scheduledReview(state)) {
            return {text: "Требует проверки", className: "status-badge-warning", icon: "status"};
        }
        if (verificationConflict(state)) {
            return {text: "Обнаружен конфликт", className: "status-badge-danger", icon: "status"};
        }
        if (hasRouterDrift(state)) {
            var installed = window.BROrayRouteCard.installation(routerPresence(state));
            return {text: installed && installed.partial ? "Частично" : "Требуется восстановление", className: "status-badge-warning", icon: "restore"};
        }
        if (sourceUpdateAvailable(state)) {
            if (state.checkResult && state.checkResult.routesChanged === false) {
                return {text: "Источник изменился", className: "status-badge-warning", icon: "update"};
            }
            return {text: "Доступно обновление", className: "status-badge-warning", icon: "update"};
        }
        if (verificationRequired(state)) {
            return {text: "Готово к проверке", className: state.installedVersion ? "status-badge-warning" : "status-badge-neutral", icon: "status"};
        }

        action = keeneticAction(state);
        if (action && action.mode === "update") {
            return {text: "Готово обновление", className: "status-badge-warning", icon: "update"};
        }
        if (action && action.mode === "install") {
            return {text: "Готово к установке", className: "status-badge-neutral", icon: "routes"};
        }
        if (isActuallyInstalled(state)) {
            return {text: "Установлено", className: "status-badge-success", icon: "status"};
        }
        if (state && state.availableVersion) {
            return {text: "Доступно для загрузки", className: "status-badge-neutral", icon: "backup"};
        }
        return {text: "Источник не проверен", className: "status-unknown", icon: "search"};
    }

    function fileChangeText(state) {
        var changes = state && state.checkResult ? state.checkResult.fileChanges : null;
        if (!changes) return "";
        return "На GitHub добавлено " + Number((changes.addedFiles || []).length) +
            ", изменено " + Number((changes.changedFiles || []).length) +
            ", удалено " + Number((changes.removedFiles || []).length) + " файлов.";
    }

    function routeChangeText(state) {
        var changes = state && state.checkResult ? state.checkResult.routeChanges : null;
        if (!changes) return "";
        return "Маршруты: добавлено " + Number(changes.added || 0) +
            ", удалено " + Number(changes.removed || 0) +
            ", без изменений " + Number(changes.unchanged || 0) + ".";
    }

    function messageFor(state) {
        var action;
        var lastError;
        var parts = [];

        if (localSetInvalid(state)) {
            return verificationResult(state).message ||
                "Локальный набор не прошёл проверку. Скачайте файлы заново.";
        }

        if (state && state.lastError) {
            lastError = typeof state.lastError === "string"
                ? state.lastError
                : state.lastError.message;
            return lastError || "Последняя операция завершилась ошибкой.";
        }

        if (verificationConflict(state)) {
            return verificationResult(state).message ||
                "Локальный набор исправен, но в Keenetic обнаружен конфликт.";
        }

        if (routerStateUnknown(state)) {
            return "Локальная запись установки есть, но фактическое состояние Keenetic не подтверждено. Нажмите «Повторить проверку».";
        }

        if (scheduledReview(state)) {
            parts.push(state.scheduledUpdate.message || "Найденное обновление требует проверки.");
            if (downloadActionRequired(state)) {
                parts.push(routeChangeText(state));
                parts.push("Если изменения ожидаемы, нажмите «Скачать обновление».");
            } else if (keeneticAction(state) && keeneticAction(state).mode === "update") {
                parts.push("Если изменения ожидаемы, нажмите «Обновить в Keenetic».");
            }
            return parts.filter(Boolean).join(" ");
        }

        if (state && state.verifyResult && state.downloadedVersion && !verificationCurrent(state)) {
            return "Состояние маршрутов изменилось. Подготовьте набор повторно.";
        }

        if (hasRouterDrift(state)) {
            var installed = window.BROrayRouteCard.installation(routerPresence(state));
            return (installed.missing ? "Не хватает маршрутов: " + installed.missing : "Keenetic сообщает о расхождении состава") +
                (verificationRequired(state)
                    ? ". Сначала подготовьте набор."
                    : ". Нажмите «Обновить».");
        }

        if (downloadActionRequired(state)) {
            if (localSetInvalid(state)) {
                return "Локальный набор повреждён. Нажмите «Скачать заново».";
            }
            if (state.checkResult && state.checkResult.sourceChanged) parts.push(fileChangeText(state));
            if (state.checkResult && state.checkResult.routesChanged) parts.push(routeChangeText(state));
            if (state.checkResult && state.checkResult.routesChanged === false && state.downloadedVersion) {
                parts.push("Итоговый список маршрутов не изменился. Обновление Keenetic не требуется.");
            } else {
                parts.push(state && state.downloadedVersion
                    ? "Нажмите «Скачать обновление»."
                    : "Нажмите «Скачать маршруты».");
            }
            return parts.filter(Boolean).join(" ");
        }

        if (verificationRequired(state)) {
            return "Файлы скачаны. Эта загрузка не изменяет маршруты в роутере. Нажмите «Подготовить к установке», затем подтвердите установку в Keenetic.";
        }

        action = keeneticAction(state);
        if (action && action.mode === "update") {
            parts.push("Новая версия файлов загружена.");
            parts.push(routeChangeText(state));
            parts.push("Нажмите «Обновить в Keenetic».");
            return parts.filter(Boolean).join(" ");
        }
        if (action && action.mode === "install") {
            return (verificationResult(state) && verificationResult(state).message
                ? verificationResult(state).message + " "
                : "") + "Нажмите «Установить в Keenetic».";
        }
        if (isActuallyInstalled(state)) {
            if (scheduledApplied(state)) {
                return (state.scheduledUpdate.message || "Обновление установлено автоматически.") +
                    " " + formatDate(state.scheduledUpdate.at) + ".";
            }
            if (state.checkResult && state.checkResult.result === "source_changed_routes_unchanged") {
                return "Источник изменился, но итоговый список маршрутов не изменился. Обновление Keenetic не требуется.";
            }
            return "Все зарегистрированные маршруты присутствуют в Keenetic.";
        }
        if (state && state.checkResult && state.checkResult.message) {
            return state.checkResult.message;
        }
        if (state && state.availableVersion) {
            return "Источник проверен. Нажмите «Скачать маршруты».";
        }
        return "Нажмите «Скачать маршруты». BROray сначала проверит источник, затем загрузит точную найденную версию.";
    }

    function button(bundleId, action, text, variant, icon) {
        var node = create("button", "button " + variant, text);
        node.type = "button";
        node.setAttribute("data-bundle-id", bundleId);
        node.setAttribute("data-action", action);
        node.setAttribute("data-icon", icon);
        node.addEventListener("click", onAction);
        if (icon && ["check", "download", "verify", "export", "delete"].indexOf(action) !== -1) {
            node.classList.add("approved-action-icon");
            node.title = text;
        }
        return node;
    }

    function dataRow(label, fieldName) {
        var row = create("div", "ui-data-row");
        var labelNode = create("span", "ui-data-row__label", label);
        var valueNode = create("strong", "ui-data-row__value", "—");
        valueNode.setAttribute("data-field", fieldName);
        row.append(labelNode, valueNode);
        return row;
    }

    function createCard(bundle) {
        var card = create("article", "route-bundle-card route-card-compact ui-card");
        var summary = create("div", "route-card-summary");
        var service = create("div", "route-card-service");
        var logoBox = create("span", "route-card-logo");
        var logo = window.BROrayRouteCard.serviceIcon(bundle.id, "route-card-logo-image");
        var copy = create("div", "route-card-copy");
        var title = create("h2", "route-card-title", bundle.name);
        var status = bundle.pending ? create("span", "status-badge status-neutral", "Готовится") :
            button(bundle.id, "toggle-details", "Загрузка…", "status-badge status-loading", "status");
        var metrics = window.BROrayRouteCard.metrics();
        var notice = create("div", "route-card-notice status-neutral");
        var actions = create("div", "route-card-actions");
        var details = create("div", "route-card-details");
        var detailsGrid = create("div", "route-details-grid");
        var sourceBlock = create("section", "route-source-block");
        var sourceHeading = create("div", "route-source-heading");
        var sourceList = create("ul", "route-source-list");
        var technical = create("details", "route-technical-details");
        var technicalSummary = create("summary", "route-technical-summary", "Последняя операция");
        var operationOutput = create("pre", "route-operation-output", "Нет данных.");
        var deleteButton;
        var stopActionButton;

        card.setAttribute("data-route-card", "");
        card.setAttribute("data-bundle-id", bundle.id);
        title.id = "route-title-" + bundle.id;
        card.setAttribute("aria-labelledby", title.id);
        logoBox.setAttribute("aria-hidden", "true");
        if (logo && bundle.id !== "service-signal" &&
            (bundle.id.startsWith("service-") || ["wikipedia", "chatgpt"].includes(bundle.id))) {
            logoBox.classList.add("route-card-logo-light");
        }
        if (logo) {
            logo.addEventListener("error", function () {
                logo.remove();
                logoBox.setAttribute("data-icon", "routes");
            }, {once: true});
            logoBox.appendChild(logo);
        } else {
            logoBox.setAttribute("data-icon", "routes");
        }

        copy.append(title);
        service.append(logoBox, copy);
        summary.append(service, status);
        if (bundle.pending) {
            card.append(summary, metrics);
            if (bundle.domainAvailable) {
                var domainLink = create("a", "button button-secondary", "Открыть домены");
                domainLink.href = "/routes-domains.html#domain-preset-" + encodeURIComponent(bundle.id);
                actions.append(domainLink);
                card.append(actions);
            }
            return card;
        }
        status.setAttribute("data-field", "status");
        status.setAttribute("aria-expanded", "false");
        status.setAttribute("aria-controls", "route-details-" + bundle.id);
        status.title = "Подробности маршрута";

        notice.setAttribute("data-field", "notice-box");
        notice.setAttribute("role", "status");
        notice.append(create("span", "route-card-notice-icon", ""), create("p", "", "Загрузка состояния…"));
        notice.firstChild.setAttribute("data-icon", "status");
        notice.lastChild.setAttribute("data-field", "message");

        stopActionButton = button(bundle.id, "stop", "Остановить операцию", "button-secondary", "stop");
        stopActionButton.hidden = true;
        stopActionButton.disabled = true;
        deleteButton = button(bundle.id, "delete", "Удалить", "button-danger-outline", "delete");
        deleteButton.hidden = true;
        deleteButton.disabled = true;
        actions.append(
            button(bundle.id, "check", "Проверить обновления", "button-secondary", "route-check"),
            button(bundle.id, "download", "Скачать маршруты", "button-secondary", "download"),
            button(bundle.id, "verify", "Подготовить к установке", "button-secondary", "route-check"),
            button(bundle.id, "export", "Установить в Keenetic", "button-primary", "add"),
            deleteButton,
            stopActionButton
        );

        details.id = "route-details-" + bundle.id;
        details.hidden = true;
        detailsGrid.append(
            dataRow("Установленная версия", "installed-version"),
            dataRow("Доступная версия", "available-version"),
            dataRow("Проверка обновления", "last-checked"),
            dataRow("Проверка набора", "last-verified"),
            dataRow("Локальный набор", "local-verification"),
            dataRow("Состояние в Keenetic", "keenetic-verification"),
            dataRow("Уникальных маршрутов", "owned-unique"),
            dataRow("Пересечений с другими наборами", "owned-shared"),
            dataRow("Добавлено файлов", "files-added"),
            dataRow("Изменено файлов", "files-changed"),
            dataRow("Удалено файлов", "files-removed"),
            dataRow("Добавлено маршрутов", "routes-added"),
            dataRow("Удалено маршрутов", "routes-removed"),
            dataRow("Без изменений", "routes-unchanged"),
            dataRow("Интерфейс", "target-interface"),
            dataRow("Метрика", "managed-metric")
        );

        sourceHeading.append(create("div", "route-source-title", "Файлы источника"));
        if (bundle.source) {
            var sourceLink = create("a", "route-source-root", "Открыть раздел GitHub");
            sourceLink.href = bundle.source;
            sourceLink.target = "_blank";
            sourceLink.rel = "noopener noreferrer";
            sourceHeading.append(sourceLink);
        }
        sourceList.setAttribute("data-field", "source-files");
        sourceBlock.append(sourceHeading, sourceList);
        technical.append(technicalSummary, operationOutput);
        operationOutput.setAttribute("data-field", "operation-output");
        details.append(notice, detailsGrid, sourceBlock, technical);
        card.append(summary, create("p", "route-card-description route-short-description", bundle.description), metrics, actions, details);
        return card;
    }

    function cardFor(bundleId) {
        return document.querySelector('[data-route-card][data-bundle-id="' + bundleId + '"]');
    }

    function setField(card, name, value) {
        var node = card.querySelector('[data-field="' + name + '"]');
        if (node) node.textContent = value === null || value === undefined || value === "" ? "—" : String(value);
    }

    function setButtonLabel(node, label, icon) {
        if (!node) return;
        if (node.classList.contains("approved-action-icon")) node.title = label;
        node.textContent = label;
        if (icon) node.setAttribute("data-icon", icon);
        if (window.BROrayIcons) window.BROrayIcons.scan(node);
    }

    function setButtonVariant(node, primary, warning) {
        if (!node) return;
        node.classList.remove("button-primary", "button-secondary", "button-warning");
        node.classList.add(warning ? "button-warning" : (primary ? "button-primary" : "button-secondary"));
        if (primary) node.setAttribute("data-recommended-action", "true");
        else node.removeAttribute("data-recommended-action");
    }

    function setStatus(card, presentation) {
        var node = card.querySelector('[data-field="status"]');
        if (!node) return;
        node.className = "status-badge " + presentation.className;
        node.textContent = presentation.text;
        node.setAttribute("aria-label", presentation.text + " — подробности маршрута");
        node.setAttribute("data-icon", presentation.icon);
        if (window.BROrayIcons) window.BROrayIcons.scan(node);
    }

    function findBundle(bundleId) {
        return BUNDLES.concat(retiredBundles).find(function (item) { return item.id === bundleId; });
    }

    function bundleName(bundleId) {
        var match = findBundle(bundleId);
        if (match) return match.name;
        if (peerOperation && peerOperation.bundleId === bundleId && peerOperation.name) return peerOperation.name;
        return bundleId;
    }

    function operationSignature(operation) {
        var progress = operation && operation.progress ? operation.progress : null;
        if (!operation || operation.active !== true) return "inactive";
        return [
            operation.source || "",
            operation.bundleId || "",
            operation.action || "",
            operation.pending ? "1" : "0",
            operation.resumable ? "1" : "0",
            progress ? String(progress.running === true) : "",
            progress ? String(progress.resumable === true) : "",
            progress ? String(progress.current || 0) : "",
            progress ? String(progress.total || 0) : "",
            progress ? String(progress.stopRequested === true) : "",
            progress ? String(progress.message || "") : ""
        ].join("|");
    }

    function currentCatalogContext() {
        var found = null;
        BUNDLES.concat(retiredBundles).some(function (bundle) {
            var progress = operationProgress(states[bundle.id]);
            if (progress && (progress.running || progress.resumable)) {
                found = {
                    source: "catalog",
                    active: true,
                    pending: Boolean(progress.resumable && !progress.running),
                    resumable: Boolean(progress.resumable && !progress.running),
                    bundleId: bundle.id,
                    name: bundle.name,
                    action: progress.operation || "operation",
                    progress: progress
                };
                return true;
            }
            return false;
        });
        if (found) return found;
        if (globalOperation && globalOperation.active) {
            return {
                source: "catalog",
                active: true,
                pending: Boolean(globalOperation.pending),
                resumable: Boolean(globalOperation.resumable),
                bundleId: globalOperation.bundleId || null,
                name: globalOperation.bundleId ? bundleName(globalOperation.bundleId) : null,
                action: globalOperation.action || "operation",
                scope: globalOperation.scope || "routes",
                progress: globalOperation.bundleId ? operationProgress(states[globalOperation.bundleId]) : null
            };
        }
        return null;
    }

    function publishOperationState() {
        var context = currentCatalogContext();
        var detail = context || {source: "catalog", active: false, pending: false, resumable: false, bundleId: null, progress: null};
        var signature = operationSignature(detail);
        if (signature === lastPublishedOperationSignature) return;
        lastPublishedOperationSignature = signature;
        document.dispatchEvent(new CustomEvent(OPERATION_EVENT, {detail: detail}));
    }

    function effectiveGlobalOperation() {
        if (peerOperation && peerOperation.active) return peerOperation;
        if (globalOperation && globalOperation.active) return globalOperation;
        return currentCatalogContext();
    }

    function globalOperationMessage(operation) {
        var action;
        var name;
        if (!operation || operation.active !== true) return "";
        action = String(operation.action || "operation");
        name = operation.bundleId ? " «" + bundleName(operation.bundleId) + "»" : "";
        if (operation.pending || operation.resumable) {
            return "Операция с маршрутами" + name + " приостановлена. Завершите её кнопкой «Продолжить».";
        }
        if (operation.scope === "system") {
            if (action === "update") return "Сейчас выполняется обновление BROray. Операции с маршрутами временно недоступны.";
            if (action === "restore") return "Сейчас выполняется восстановление BROray. Операции с маршрутами временно недоступны.";
            if (action === "uninstall") return "Сейчас выполняется удаление BROray. Операции с маршрутами временно недоступны.";
            if (action === "cleanup") return "Сейчас выполняется очистка BROray. Операции с маршрутами временно недоступны.";
            if (action === "reinstall") return "Сейчас выполняется переустановка BROray. Операции с маршрутами временно недоступны.";
            return "Сейчас выполняется системная операция BROray. Операции с маршрутами временно недоступны.";
        }
        if (action.indexOf("preflight:") === 0) return "Выполняется предварительная проверка" + name + ". Остальные действия временно заблокированы.";
        if (action.indexOf("custom:") === 0) return "Выполняется операция с пользовательскими маршрутами. Остальные действия временно заблокированы.";
        if (action === "check") return "Проверяется обновление" + name + ". Остальные действия временно заблокированы.";
        if (action === "download") return "Загружаются маршруты" + name + ". Остальные действия временно заблокированы.";
        if (action === "verify" || action === "plan") return "Проверяется набор" + name + ". Остальные действия временно заблокированы.";
        if (action === "delete") return "Удаляются маршруты" + name + ". Остальные действия временно заблокированы.";
        if (action === "resume") return "Продолжается операция" + name + ". Остальные действия временно заблокированы.";
        return "Выполняется операция с маршрутами" + name + ". Остальные действия временно заблокированы.";
    }

    function setGlobalOperationNotice(card, operation) {
        var box = card.querySelector('[data-field="notice-box"]');
        if (!box) return;
        box.className = "route-card-notice status-neutral";
        box.firstChild.setAttribute("data-icon", "access");
        setField(card, "message", globalOperationMessage(operation));
        if (window.BROrayIcons) window.BROrayIcons.scan(box);
    }

    function setNotice(card, state) {
        var box = card.querySelector('[data-field="notice-box"]');
        var status = statusPresentation(state);
        if (!box) return;
        box.className = "route-card-notice ";
        if (status.className === "status-badge-danger") box.className += "status-error";
        else if (status.className === "status-badge-warning") box.className += "status-warning";
        else if (status.className === "status-badge-success") box.className += "status-success";
        else box.className += "status-neutral";
        box.firstChild.setAttribute("data-icon", status.icon);
        setField(card, "message", messageFor(state));
        if (window.BROrayIcons) window.BROrayIcons.scan(box);
    }

    function operationProgress(state) {
        return state && state.operationProgress && typeof state.operationProgress === "object"
            ? state.operationProgress
            : null;
    }

    function operationProgressTitle(progress) {
        if (!progress) return "Операция с маршрутами";
        if (progress.operation === "delete") return "Удаление маршрутов из Keenetic";
        if (progress.operation === "update") return "Обновление маршрутов в Keenetic";
        if (progress.operation === "restore") return "Восстановление маршрутов в Keenetic";
        return "Установка маршрутов в Keenetic";
    }

    function initialOperationProgress(bundleId, action) {
        var state = states[bundleId] || {};
        var existing = operationProgress(state);
        var keenetic = keeneticAction(state);
        var operation = action === "delete" ? "delete" :
            action === "resume" && existing && existing.operation ? existing.operation :
            (keenetic && keenetic.mode ? keenetic.mode : "install");
        return {
            schemaVersion: 2,
            kind: "routes",
            bundleId: bundleId,
            operation: operation,
            phase: "preparing",
            current: action === "resume" && existing ? Number(existing.current || 0) : 0,
            total: action === "resume" && existing ? Number(existing.total || 0) : 0,
            percent: action === "resume" && existing ? Number(existing.percent || 0) : 0,
            currentRoute: null,
            message: "Подготовка безопасного плана операции.",
            running: true,
            success: null,
            rolledBack: false,
            resumable: false,
            stopRequested: false,
            stoppedByUser: false,
            resumed: action === "resume"
        };
    }

    function renderOperationProgress(card, progress) {
        var box = card ? card.querySelector('[data-field="operation-progress"]') : null;
        var bar;
        var current;
        var total;
        var route;
        if (!box) return;
        if (!progress || progress.phase === "idle") {
            box.hidden = true;
            box.className = "route-card-progress";
            return;
        }

        current = Math.max(0, Number(progress.current || 0));
        total = Math.max(0, Number(progress.total || 0));
        if (total > 0 && current > total) current = total;
        box.hidden = false;
        box.className = "route-card-progress";
        if (progress.running) box.classList.add("is-running");
        else if (progress.resumable) box.classList.add("is-paused");
        else if (progress.success === true) box.classList.add("is-success");
        else if (progress.success === false) box.classList.add("is-error");

        setField(card, "operation-progress-title", operationProgressTitle(progress));
        setField(card, "operation-progress-counter", current + " из " + total);
        setField(card, "operation-progress-message", (progress.message || "Операция выполняется.") + (progress.running ? " Остановка операций с маршрутами недоступна." : ""));
        route = progress.currentRoute ? "Текущий маршрут: " + progress.currentRoute : "";
        var routeNode = card.querySelector('[data-field="operation-progress-route"]');
        if (routeNode) {
            routeNode.textContent = route;
            routeNode.hidden = !route;
        }
        bar = card.querySelector('[data-field="operation-progress-bar"]');
        if (bar) {
            if (total > 0) {
                bar.max = total;
                bar.value = current;
            } else {
                bar.max = 1;
                bar.removeAttribute("value");
            }
            bar.setAttribute("aria-label", operationProgressTitle(progress) + ": " + current + " из " + total);
        }
        var stopButton = card.querySelector('[data-action="stop"]');
        var resumeButton = card.querySelector('[data-action="resume"]');
        if (stopButton) {
            var stoppable = Boolean(progress && progress.running && progress.canStop && progress.backgroundOperationId);
            stopButton.hidden = !stoppable;
            stopButton.disabled = !stoppable || progress.stopRequested;
            setButtonLabel(stopButton, progress.stopRequested ? "Остановка запрошена…" :
                progress.operation === "delete" ? "Остановить после текущей группы" : "Остановить и отменить изменения", "stop");
        }
        if (resumeButton) {
            resumeButton.hidden = !(progress.resumable && !progress.running);
            resumeButton.disabled = progress.running;
            setButtonVariant(resumeButton, progress.resumable && !progress.running);
        }
    }

    function renderSourceFiles(card, state) {
        var list = card.querySelector('[data-field="source-files"]');
        var files = sourceFiles(state);
        if (!list) return;
        list.textContent = "";
        if (!files.length) {
            var message = card.closest("#routes-retired") ? "Локальные файлы недоступны." :
                "Локальные файлы ещё не загружены. Источник набора доступен по ссылке выше; нажмите «Скачать маршруты».";
            list.appendChild(create("li", "route-source-empty", message));
            return;
        }
        files.forEach(function (file) {
            var item = create("li", "route-source-item");
            var link = create("a", "route-source-link", file.name || "Файл маршрутов");
            var meta = create("span", "route-source-meta");
            var hash = file.sha256 ? String(file.sha256).slice(0, 12) : "—";
            if (file.htmlUrl) {
                link.href = file.htmlUrl;
                link.target = "_blank";
                link.rel = "noopener noreferrer";
            } else {
                link.href = "#";
                link.addEventListener("click", function (event) { event.preventDefault(); });
            }
            meta.textContent = String(file.routeCount || 0) + " маршрутов · " + formatBytes(file.sizeBytes) + " · SHA " + hash;
            item.append(link, meta);
            list.appendChild(item);
        });
    }

    function operationOutput(state) {
        var output;
        if (state && state.operation && state.operation.output) return state.operation.output;
        if (state && state.lastError) {
            output = typeof state.lastError === "string" ? state.lastError : state.lastError.message;
            if (typeof state.lastError === "object" && state.lastError.details) {
                output = (output || "Последняя операция завершилась ошибкой.") +
                    "\n\nТехническая причина:\n" + String(state.lastError.details);
            }
            return output || "Последняя операция завершилась ошибкой.";
        }
        if (state && state.exportResult) return "Последняя установка: " + (state.exportResult.message || "завершена") + ".";
        if (state && state.verifyResult && verificationCurrent(state)) {
            return state.verifyResult.message || "Подготовка набора завершена.";
        }
        if (state && state.verifyResult && state.downloadedVersion) {
            return "Состояние маршрутов изменилось. Подготовьте набор повторно.";
        }
        if (state && state.downloadResult) return state.downloadResult.message || "Файлы маршрутов загружены.";
        if (state && state.checkResult) return state.checkResult.message || "Проверка обновления завершена.";
        if (state && state.deleteResult) return "Последнее удаление: " + (state.deleteResult.message || "завершено") + ".";
        return "Нет данных о выполненных операциях.";
    }

    function renderCard(bundleId, state) {
        var card = cardFor(bundleId);
        var presence = routerPresence(state);
        var files = sourceFiles(state);
        var changes = state && state.checkResult ? state.checkResult : {};
        var fileChanges = changes.fileChanges || {};
        var routeChanges = changes.routeChanges || {};
        var next = nextAction(state);
        var keenetic = keeneticAction(state);
        var checkButton;
        var downloadButton;
        var verifyButton;
        var keeneticButton;
        var deleteButton;
        var stopButton;
        var resumeButton;
        var actions;
        var orderedButtons;
        var visibleActions;
        var downloadVisible;
        var verifyVisible;
        var keeneticVisible;
        var checkVisible;
        var progress = operationProgress(state);
        var progressRunning = Boolean(progress && progress.running);
        var progressResumable = Boolean(progress && progress.resumable && !progress.running);
        var effectiveOperation = effectiveGlobalOperation();
        var operationBelongsToCard = Boolean(effectiveOperation && effectiveOperation.active && effectiveOperation.bundleId === bundleId);
        var globalBusy = Boolean(effectiveOperation && effectiveOperation.active && effectiveOperation.bundleId !== bundleId);
        var busy;
        var installation = window.BROrayRouteCard.installation(presence);
        var targetInterface = (latestSummary && latestSummary.managedInterfaceDisplay) ||
            (state.exportBuild && state.exportBuild.targetInterfaceDisplay) ||
            (state.checkResult && state.checkResult.managedInterfaceDisplay) ||
            (state.exportResult && state.exportResult.targetInterfaceDisplay) || "BROray";
        var metric = (state.exportBuild && state.exportBuild.managedMetric) ||
            (state.exportResult && state.exportResult.managedMetric) || 1200;

        if (!card) return;
        states[bundleId] = state;
        busy = waitingForOperation || Boolean(busyBundles[bundleId]) || Boolean(operationRunning) ||
            Boolean(effectiveOperation && effectiveOperation.active) || progressRunning || progressResumable;
        setStatus(card, progressRunning
            ? {text: progress && progress.stopRequested ? "Останавливается" : "Выполняется", className: "status-loading", icon: "update"}
            : operationBelongsToCard
                ? {text: "Подготовка", className: "status-loading", icon: "update"}
                : globalBusy
                    ? {text: "Временно недоступно", className: "status-badge-neutral", icon: "access"}
                    : statusPresentation(state));
        setNotice(card, state);
        renderOperationProgress(card, progress);
        setField(card, "route-count", state.routeCount || 0);
        var sourceCount = state.metadata && (state.metadata.sourceProviderCount || state.metadata.sourceFileCount);
        setField(card, "source-count", Number.isSafeInteger(sourceCount) && sourceCount > 0 ? sourceCount : files.length || "—");
        setField(card, "presence-count", installation && installation.text);
        setField(card, "installed-version", formatVersion(state.installedVersion, "Не установлено"));
        setField(card, "available-version", formatVersion(state.availableVersion, "Не проверялась"));
        setField(card, "last-checked", formatDate(state.lastCheckedAt));
        setField(card, "last-verified", formatDate(state.lastVerifiedAt));
        setField(card, "local-verification", localSetInvalid(state)
            ? "Повреждён"
            : verificationCurrent(state) ? "Исправен" : "Не проверен");
        setField(card, "keenetic-verification", verificationCurrent(state) && verificationResult(state).keenetic
            ? ({
                complete: "Соответствует",
                not_installed: "Не установлен",
                update_pending: "Ожидает обновления",
                restore_required: "Требуется восстановление",
                conflict: "Конфликт",
                unavailable: "Недоступен"
            }[verificationResult(state).keenetic.status] || "Проверен")
            : "Не проверен");
        setField(card, "files-added", (fileChanges.addedFiles || []).length || 0);
        setField(card, "files-changed", (fileChanges.changedFiles || []).length || 0);
        setField(card, "files-removed", (fileChanges.removedFiles || []).length || 0);
        setField(card, "routes-added", routeChanges.added || 0);
        setField(card, "routes-removed", routeChanges.removed || 0);
        setField(card, "routes-unchanged", routeChanges.unchanged || 0);
        setField(card, "target-interface", targetInterface);
        setField(card, "managed-metric", metric);
        setField(card, "owned-unique", state.ownership ? Number(state.ownership.uniqueRouteCount || 0) : 0);
        setField(card, "owned-shared", state.ownership ? Number(state.ownership.sharedRouteCount || 0) : 0);
        setField(card, "operation-output", operationOutput(state));
        renderSourceFiles(card, state);

        checkButton = card.querySelector('[data-action="check"]');
        downloadButton = card.querySelector('[data-action="download"]');
        verifyButton = card.querySelector('[data-action="verify"]');
        keeneticButton = card.querySelector('[data-action="export"]');
        deleteButton = card.querySelector('[data-action="delete"]');
        stopButton = card.querySelector('[data-action="stop"]');
        resumeButton = card.querySelector('[data-action="resume"]');

        visibleActions = card.closest("#routes-retired") ? {} : actionVisibility(state);
        downloadVisible = visibleActions.download;
        verifyVisible = visibleActions.verify;
        keeneticVisible = visibleActions.keenetic;
        checkVisible = visibleActions.check;

        setButtonLabel(checkButton, busyBundles[bundleId] === "check" ? "Проверка обновления…" : checkLabel(state), "route-check");
        checkButton.disabled = busy;
        checkButton.hidden = !checkVisible;
        setButtonVariant(checkButton, false);

        setButtonLabel(downloadButton,
            localSetInvalid(state) ? "Скачать заново" : state.downloadedVersion ? "Скачать обновление" : "Скачать маршруты",
            "download");
        downloadButton.disabled = busy;
        downloadButton.hidden = !downloadVisible;
        setButtonVariant(downloadButton, next === "download");

        setButtonLabel(verifyButton,
            busyBundles[bundleId] === "verify" ? "Подготовка набора…" :
                verificationConflict(state) ? "Повторить подготовку" :
                    verificationRetryRequired(state) || routerStateUnknown(state) ? "Повторить проверку" :
                        "Подготовить к установке",
            "route-check");
        verifyButton.disabled = busy || !state.downloadedVersion;
        verifyButton.hidden = !verifyVisible;
        setButtonVariant(verifyButton, next === "verify");

        if (keeneticVisible) {
            setButtonLabel(keeneticButton, keenetic.mode === "restore" ? "Восстановить" : keenetic.mode === "install" ? "Установить" : "Обновить", keenetic.icon);
            keeneticButton.disabled = busy;
            keeneticButton.hidden = false;
            setButtonVariant(keeneticButton, next === "export");
        } else {
            keeneticButton.hidden = true;
            keeneticButton.disabled = true;
            setButtonVariant(keeneticButton, false);
        }

        setButtonLabel(deleteButton, busyBundles[bundleId] === "delete" ? "Удаление…" : "Удалить", "delete");
        deleteButton.hidden = !state.installedVersion;
        deleteButton.disabled = busy || progressResumable || !installation;
        deleteButton.setAttribute("aria-label", "Удалить маршруты из Keenetic");
        if (stopButton) {
            stopButton.hidden = !progressRunning || !progress.canStop || !progress.backgroundOperationId;
            stopButton.disabled = stopButton.hidden || progress.stopRequested;
        }
        if (resumeButton) {
            resumeButton.hidden = !progressResumable;
            resumeButton.disabled = progressRunning;
            setButtonVariant(resumeButton, progressResumable);
        }

        actions = checkButton.parentElement;
        orderedButtons = [downloadButton, verifyButton, keeneticButton, checkButton, deleteButton, stopButton];
        orderedButtons.forEach(function (node) {
            if (node && node.parentElement === actions) actions.appendChild(node);
        });

        card.classList.toggle("has-warning", hasRouterDrift(state));
        card.classList.toggle("has-error", Boolean(state.lastError) && !progressResumable);
        card.classList.toggle("is-paused", progressResumable);
    }

    function renderLoadError(bundleId, error) {
        var card = cardFor(bundleId);
        var checkButton;
        if (!card) return;
        setStatus(card, {text: "Ошибка", className: "status-badge-danger", icon: "status"});
        setField(card, "presence-count", "—");
        setField(card, "message", error && error.message ? error.message : "Не удалось загрузить состояние набора.");
        card.classList.add("has-error");
        Array.prototype.forEach.call(card.querySelectorAll("button"), function (node) {
            node.disabled = node.getAttribute("data-action") !== "check" && node.getAttribute("data-action") !== "toggle-details";
        });
        checkButton = card.querySelector('[data-action="check"]');
        if (checkButton) {
            setButtonLabel(checkButton, "Повторить загрузку состояния", "refresh-clockwise");
            setButtonVariant(checkButton, true);
            checkButton.disabled = false;
        }
    }

    function activeOperationBundleId() {
        var effective = effectiveGlobalOperation();
        if (effective && effective.active && effective.bundleId) return effective.bundleId;
        if (operationRunning && typeof operationRunning === "string") return operationRunning;
        if (globalOperation && globalOperation.active && globalOperation.bundleId) return globalOperation.bundleId;
        var found = null;
        BUNDLES.concat(retiredBundles).some(function (bundle) {
            var progress = operationProgress(states[bundle.id]);
            if (progress && (progress.running || progress.resumable)) {
                found = bundle.id;
                return true;
            }
            return false;
        });
        return found;
    }

    function activeOperationProgress(bundleId) {
        if (peerOperation && peerOperation.active && peerOperation.bundleId === bundleId && peerOperation.progress) {
            return peerOperation.progress;
        }
        return bundleId ? operationProgress(states[bundleId]) : null;
    }

    function renderGlobalProgress() {
        if (window.BROrayRoutesOperationUI) {
            window.BROrayRoutesOperationUI.refresh();
        }
    }

    function refreshAllStatesAfterOperation() {
        // A shared read may have sampled the state before this mutation.
        // Let it settle, then start a read which can include the committed result.
        var pending = summaryRequest || Promise.resolve(null);
        return pending.catch(function () { return null; }).then(loadAllStates);
    }

    function renderSummary() {
        var totals = latestSummary && latestSummary.totals ? latestSummary.totals : {};
        var status = byId("routes-page-status");
        var message = byId("routes-summary-message");
        var operation = latestSummary && latestSummary.operation ? latestSummary.operation : null;
        var loaded = BUNDLES.filter(function (bundle) { return states[bundle.id]; }).length;
        var attention = Number(totals.attentionCount || 0);

        byId("routes-installed-count").textContent = Number.isSafeInteger(totals.installedCount) ? String(totals.installedCount) : "—";
        byId("routes-attention-count").textContent = Number.isSafeInteger(totals.attentionCount) ? String(attention) : "—";
        byId("routes-total-count").textContent = Number.isSafeInteger(totals.bundleCount) ? String(totals.bundleCount) : "—";
        var pending = byId("routes-catalog-pending");
        if (pending && latestSummary && Array.isArray(latestSummary.additionalServices)) {
            var pendingCount = latestSummary.additionalServices.filter(function (entry) { return entry.available !== true; }).length;
            pending.textContent = "IP-наборов в подготовке: " + pendingCount + ".";
            pending.hidden = pendingCount === 0;
        }

        if (message) {
            if (operation && operation.active) {
                message.textContent = "Выполняется операция с набором «" + (operation.bundleName || operation.bundleId || "маршрутов") + "». Прогресс показан в общем окне.";
            } else if (loaded < BUNDLES.length) {
                message.textContent = "Получено " + loaded + " из " + BUNDLES.length + " наборов.";
            } else if (attention > 0) {
                message.textContent = "Некоторые наборы требуют действия. Причина показана в соответствующей карточке.";
            } else if (window.BROrayRoutesSchedule && Number(window.BROrayRoutesSchedule.intervalHours || 0) > 0) {
                message.textContent = "Состояние готовых наборов получено. Обновления источника проверяются автоматически.";
            } else {
                message.textContent = "Состояние готовых наборов получено. Автоматическая проверка внешних источников не выполняется.";
            }
        }

        if (status) {
            if (operation && operation.active) {
                status.className = "status-badge " + (operation.resumable ? "status-warning" : "status-loading");
                status.textContent = operation.resumable ? "Можно продолжить" : "Операция выполняется";
            } else if (loaded < BUNDLES.length) {
                status.className = "status-badge status-loading";
                status.textContent = "Загрузка…";
            } else if (attention > 0) {
                status.className = "status-badge status-badge-warning";
                status.textContent = "Требуется действие";
            } else {
                status.className = "status-badge status-badge-success";
                status.textContent = "Состояние получено";
            }
            status.setAttribute("data-icon", "status");
            if (window.BROrayIcons) window.BROrayIcons.scan(status);
        }
    }

    function renderAll() {
        BUNDLES.concat(retiredBundles).forEach(function (bundle) {
            if (states[bundle.id]) renderCard(bundle.id, states[bundle.id]);
        });
        renderSummary();
        renderGlobalProgress();
        publishOperationState();
    }

    function loadProgress() {
        if (window.BROrayRoutesOperationUI) {
            return window.BROrayRoutesOperationUI.refresh();
        }
        return Promise.resolve(null);
    }

    function stopProgressWatcher() {
        return;
    }

    function watchProgress(bundleId) {
        if (window.BROrayRoutesOperationUI) {
            window.BROrayRoutesOperationUI.notifyStarted(bundleId);
        }
    }

    function loadState(bundleId) {
        if (states[bundleId]) return Promise.resolve(states[bundleId]);
        return loadAllStates().then(function () { return states[bundleId] || null; });
    }

    function appendAdditionalServices(services) {
        var root = byId("routes-bundles");
        if (!Array.isArray(services) || !services.length || root.querySelector(".route-catalog-divider")) return;
        var existing = new Map(Array.from(root.querySelectorAll("[data-route-card]"), function (card) {
            return [card.getAttribute("data-bundle-id"), card];
        }));
        [false, true].forEach(function (russian) {
            var group = services.filter(function (entry) { return entry.russian === russian; }).map(function (entry) {
                var bundle = {
                    id: entry.id, name: entry.name, source: entry.source,
                    description: entry.description || "Маршруты для " + entry.name + ".", pending: entry.available !== true,
                    domainAvailable: entry.domainAvailable === true
                };
                if (!bundle.pending) BUNDLES.push(bundle);
                return bundle;
            });
            if (!russian) group = group.concat(BUNDLES.filter(function (bundle) { return existing.has(bundle.id); }));
            if (russian && group.length) {
                root.append(create("h2", "route-catalog-divider", "Российские сервисы через VPN"));
            }
            group.sort(byServiceName).forEach(function (bundle) {
                root.append(existing.get(bundle.id) || createCard(bundle));
            });
        });
        window.BROrayRouteBundles = BUNDLES.slice();
    }

    function collectRetiredBundles(items, nextStates) {
        var root = byId("routes-retired-bundles");
        if (!root) return [];
        var bundles = (Array.isArray(items) ? items : []).map(function (state) {
            nextStates[state.id] = state;
            return {id: state.id, name: state.metadata.name, description: "Этот набор можно удалить из Keenetic."};
        });
        var ids = new Set(bundles.map(function (bundle) { return bundle.id; }));
        Array.from(root.children).forEach(function (card) {
            if (!ids.has(card.dataset.bundleId)) card.remove();
        });
        bundles.forEach(function (bundle) {
            if (!cardFor(bundle.id)) root.append(createCard(bundle));
        });
        byId("routes-retired").hidden = !bundles.length;
        return bundles;
    }

    function loadAllStates() {
        if (summaryRequest && summaryController && summaryController.signal.aborted) {
            return summaryRequest.then(function () { return document.hidden ? null : loadAllStates(); });
        }
        if (summaryRequest) return summaryRequest;
        summaryController = window.AbortController ? new AbortController() : null;
        var controller = summaryController;
        var signal = controller ? controller.signal : undefined;
        var deadline = controller && window.setTimeout(function () { controller.abort(); }, SUMMARY_TIMEOUT_MS);
        summaryRequest = request("/api/routes/catalog-summary.cgi", {
            method: "GET",
            credentials: "same-origin",
            signal: signal
        }).then(function (summary) {
            if (signal && signal.aborted) return null;
            var nextStates = Object.create(null);
            latestSummary = summary || null;
            appendAdditionalServices(summary && summary.additionalServices);
            (summary && Array.isArray(summary.bundles) ? summary.bundles : []).forEach(function (state) {
                if (state && state.id) nextStates[state.id] = state;
            });
            retiredBundles = collectRetiredBundles(summary && summary.retiredBundles, nextStates);
            states = nextStates;
            globalOperation = summary && summary.globalOperation && summary.globalOperation.active
                ? summary.globalOperation
                : null;
            renderAll();
            return summary;
        }).catch(function (error) {
            if ((signal && signal.aborted) || (error && error.name === "AbortError")) return null;
            throw error;
        }).finally(function () {
            if (deadline !== null) window.clearTimeout(deadline);
        }).then(function (value) {
            summaryRequest = null;
            summaryController = null;
            return value;
        }, function (error) {
            summaryRequest = null;
            summaryController = null;
            throw error;
        });
        return summaryRequest;
    }

    function operationText(action, bundleId) {
        if (action === "check") return "Проверка обновления…";
        if (action === "verify") return "Подготовка набора…";
        if (action === "download") return "Загрузка…";
        if (action === "export") {
            return hasRouterDrift(states[bundleId]) ? "Восстановление…" :
                states[bundleId] && states[bundleId].installedVersion ? "Обновление…" : "Установка…";
        }
        if (action === "delete") return "Удаление…";
        if (action === "resume") return "Продолжение…";
        return "Выполнение…";
    }

    function successMessage(action, bundle) {
        if (action === "check") return "Проверка обновления «" + bundle.name + "» завершена.";
        if (action === "verify") return "Набор «" + bundle.name + "» подготовлен к установке.";
        if (action === "download") return "Файлы маршрутов «" + bundle.name + "» загружены.";
        if (action === "export") return "Маршруты «" + bundle.name + "» применены в Keenetic.";
        if (action === "delete") return "Маршруты «" + bundle.name + "» удалены.";
        if (action === "resume") return "Операция «" + bundle.name + "» продолжена.";
        return "Операция завершена.";
    }

    function toggleDetails(bundleId, buttonNode) {
        var card = cardFor(bundleId);
        var details = card ? card.querySelector(".route-card-details") : null;
        var expanded;
        if (!details || !buttonNode) return;
        expanded = buttonNode.getAttribute("aria-expanded") === "true";
        expandedBundles[bundleId] = !expanded;
        details.hidden = expanded;
        buttonNode.setAttribute("aria-expanded", expanded ? "false" : "true");
        card.classList.toggle("is-expanded", !expanded);
    }

    function formatKilobytes(value) {
        var number = Number(value || 0);
        if (number >= 1024) return (number / 1024).toFixed(number >= 10240 ? 0 : 1) + " МБ";
        return number + " КБ";
    }

    function preflightTitle(bundle, preflight) {
        var operation = preflight && preflight.operation;
        if (operation === "delete") return "Удалить «" + bundle.name + "» из Keenetic";
        if (operation === "update") return "Обновить «" + bundle.name + "» в Keenetic";
        if (operation === "restore") return "Восстановить «" + bundle.name + "» в Keenetic";
        return "Установить «" + bundle.name + "» в Keenetic";
    }

    function preflightMessage(preflight) {
        var checks = preflight && preflight.checks ? preflight.checks : {};
        var summary = preflight && preflight.summary ? preflight.summary : {};
        var storage = checks.storage || {};
        var keenetic = checks.keenetic || {};
        var localSet = checks.localSet || {};
        var dnsOverTls = checks.dnsOverTls || {};
        var lines = [];
        lines.push(preflight && preflight.message ? preflight.message : "Предварительная проверка завершена.");
        lines.push("");
        lines.push((checks.operationLock && checks.operationLock.ok ? "✓" : "✕") + " Конфликтующих операций нет");
        lines.push((checks.ndmc && checks.ndmc.ok ? "✓" : "✕") + " Команда ndmc доступна");
        lines.push((keenetic.ok ? "✓" : "✕") + " Keenetic: " +
            (keenetic.ok ? String(keenetic.interface || "BROray") + " подключён и находится в состоянии up" : "интерфейс недоступен"));
        lines.push((storage.ok ? "✓" : "✕") + " Свободное место: " + formatKilobytes(storage.freeKb) +
            "; требуется не менее " + formatKilobytes(storage.requiredKb));
        lines.push((localSet.ok ? "✓" : "✕") + " Локальный набор: " + Number(localSet.routeCount || 0) +
            " маршрутов; ошибок " + Number(localSet.invalidRouteCount || 0) +
            ", дубликатов " + Number(localSet.duplicateRouteCount || 0));
        if (dnsOverTls.required === true) {
            lines.push((dnsOverTls.ok ? "✓" : "✕") + " DNS-over-TLS: " +
                (dnsOverTls.ok ? "выбранные серверы проверены и применены" : "требуется свежая проверка и применение"));
        }
        lines.push("");
        lines.push("Всего в наборе: " + Number(summary.total || 0));
        if (Number(summary.alreadyPresent || 0) > 0) lines.push("Уже присутствует в Keenetic: " + Number(summary.alreadyPresent || 0));
        if (Number(summary.toCreate || 0) > 0) lines.push("Будет добавлено: " + Number(summary.toCreate || 0));
        if (Number(summary.toDelete || 0) > 0) lines.push("Будет удалено: " + Number(summary.toDelete || 0));
        if (Number(summary.sharedKept || 0) > 0) lines.push("Общие маршруты будут сохранены: " + Number(summary.sharedKept || 0));
        if (Number(summary.alreadyAbsent || 0) > 0) lines.push("Уже отсутствует: " + Number(summary.alreadyAbsent || 0));
        if (Number(summary.externalKept || 0) > 0) lines.push("Внешние маршруты не затрагиваются: " + Number(summary.externalKept || 0));
        lines.push("Конфликты: " + Number(summary.conflicts || 0));
        if (preflight && preflight.requestedAction === "resume" && preflight.resume) {
            lines.push("Продолжение с позиции: " + Number(preflight.resume.current || 0) + " из " + Number(preflight.resume.total || 0));
        }
        return lines.join("\n");
    }

    function confirmPreflight(bundle, preflight) {
        var danger = preflight && preflight.operation === "delete";
        if (!preflight || preflight.ready !== true) {
            return Promise.reject(new Error(preflightMessage(preflight)));
        }
        if (!window.BROrayDialogs || typeof window.BROrayDialogs.confirm !== "function") {
            return Promise.reject(new Error("Фирменное окно подтверждения недоступно."));
        }
        return window.BROrayDialogs.confirm({
            eyebrow: "Предварительная проверка",
            title: preflightTitle(bundle, preflight),
            message: preflightMessage(preflight),
            confirmText: preflight.requestedAction === "resume" ? "Продолжить" :
                (danger ? "Удалить" : (preflight.operation === "update" ? "Обновить" :
                    (preflight.operation === "restore" ? "Восстановить" : "Установить"))),
            cancelText: "Отмена",
            variant: danger ? "danger" : "primary",
            icon: danger ? "delete" : "security"
        });
    }

    function executeOperation(bundle, action, buttonNode, preflightToken) {
        clearPreparationFeedback();
        var isLongOperation = action === "export" || action === "delete" || action === "resume";
        var timeout = isLongOperation ? LONG_OPERATION_TIMEOUT_MS : REQUEST_TIMEOUT_MS;
        var url = "/api/routes/" + action + ".cgi?bundleId=" + encodeURIComponent(bundle.id);

        if (isLongOperation) {
            url += "&preflightToken=" + encodeURIComponent(preflightToken || "");
        }
        busyBundles[bundle.id] = action;
        operationRunning = bundle.id;
        globalOperation = {active:true, bundleId:bundle.id, action:action};
        renderAll();
        setButtonLabel(buttonNode, operationText(action, bundle.id), buttonNode.getAttribute("data-icon"));
        buttonNode.setAttribute("aria-busy", "true");

        if (isLongOperation && window.BROrayRoutesOperationUI) {
            window.BROrayRoutesOperationUI.notifyStarted(bundle.id, bundle.name, "catalog", action);
        }

        var operationPromise = withTimeout(request(url, {
            method: "POST",
            credentials: "same-origin",
            headers: {"Accept": "application/json"},
            body: {}
        }), timeout);

        return operationPromise.then(function (newState) {
            if (newState && newState.bundleId) states[bundle.id] = newState;
            if (newState && newState.operationProgress && newState.operationProgress.resumable) {
                window.BROrayUI.toast(newState.operationProgress.message || "Операция приостановлена и может быть продолжена.", "warning");
            } else if (action === "verify" && newState && newState.verifyResult && newState.verifyResult.success === false) {
                showPreparationFeedback({code:newState.verifyResult.errorCode || newState.verifyResult.code,
                    message:newState.verifyResult.message, details:newState.verifyResult.details || newState.verifyResult}, "verify");
            } else {
                window.BROrayUI.toast(successMessage(action, bundle), "success");
            }
        }).catch(function (error) {
            if (error && (error.status === 401 || error.code === "AUTH_REQUIRED" || error.code === "SESSION_REQUIRED")) {
                window.BROrayUI.redirectToLogin();
                return;
            }
            showPreparationFeedback(error, action === "verify" ? "verify" : "mutation");
        }).then(function () {
            globalOperation = null;
            if (window.BROrayRoutesOperationUI) window.BROrayRoutesOperationUI.clearPending(true);
            return refreshAllStatesAfterOperation().catch(function (error) {
                if (!waitingForOperation) showPreparationFeedback(error, "mutation");
            }).then(function () {
                delete busyBundles[bundle.id];
                if (operationRunning === bundle.id) operationRunning = false;
                buttonNode.removeAttribute("aria-busy");
                renderAll();
            });
        });
    }

    function executeFirstDownload(bundle, buttonNode) {
        var urlOptions = {
            method: "POST",
            credentials: "same-origin",
            headers: {"Accept": "application/json"},
            body: {}
        };
        var current = states[bundle.id] || null;
        var discoverPromise;

        busyBundles[bundle.id] = "download";
        operationRunning = bundle.id;
        globalOperation = {active:true, bundleId:bundle.id, action:"download"};
        renderAll();
        setButtonLabel(buttonNode, "Поиск и загрузка…", "download");
        buttonNode.setAttribute("aria-busy", "true");

        discoverPromise = current && current.availableVersion
            ? Promise.resolve(current)
            : withTimeout(request("/api/routes/check.cgi?bundleId=" + encodeURIComponent(bundle.id), urlOptions), REQUEST_TIMEOUT_MS);

        return discoverPromise.then(function (checkedState) {
            if (checkedState && checkedState.bundleId) states[bundle.id] = checkedState;
            if (!checkedState || !checkedState.availableVersion) {
                throw new Error("Источник проверен, но версия маршрутов для загрузки не найдена.");
            }
            return withTimeout(request("/api/routes/download.cgi?bundleId=" + encodeURIComponent(bundle.id), urlOptions), REQUEST_TIMEOUT_MS);
        }).then(function (newState) {
            if (newState && newState.bundleId) states[bundle.id] = newState;
            window.BROrayUI.toast("Маршруты «" + bundle.name + "» скачаны.", "success");
        }).catch(function (error) {
            if (error && (error.status === 401 || error.code === "AUTH_REQUIRED" || error.code === "SESSION_REQUIRED")) {
                window.BROrayUI.redirectToLogin();
                return;
            }
            if (error && error.code === "ROUTES_OPERATION_BUSY") {
                waitForRouteOperation();
            } else {
                window.BROrayUI.toast(error && error.message ? error.message : "Не удалось скачать маршруты.", "error");
            }
        }).then(function () {
            globalOperation = null;
            if (window.BROrayRoutesOperationUI) window.BROrayRoutesOperationUI.clearPending(true);
            return refreshAllStatesAfterOperation().catch(function (error) {
                if (!waitingForOperation) showPreparationFeedback(error, "mutation");
            }).then(function () {
                delete busyBundles[bundle.id];
                if (operationRunning === bundle.id) operationRunning = false;
                buttonNode.removeAttribute("aria-busy");
                renderAll();
            });
        });
    }

    function prepareLongOperation(bundle, action, buttonNode) {
        var mutationStarted = false;
        clearPreparationFeedback();
        var originalIcon = buttonNode.getAttribute("data-icon");
        busyBundles[bundle.id] = "preflight";
        operationRunning = bundle.id;
        globalOperation = {active:true, bundleId:bundle.id, action:"preflight"};
        renderAll();
        setButtonLabel(buttonNode, "Предварительная проверка…", "route-check");
        buttonNode.setAttribute("aria-busy", "true");
        if (window.BROrayRoutesOperationUI) {
            window.BROrayRoutesOperationUI.showPending(
                bundle.id,
                bundle.name,
                "catalog",
                "preflight",
                "Выполняется предварительная проверка набора и состояния Keenetic…",
                "preflight",
                false
            );
        }

        return withTimeout(request("/api/routes/preflight.cgi?bundleId=" + encodeURIComponent(bundle.id) +
            "&action=" + encodeURIComponent(action), {
            method: "POST", credentials: "same-origin", headers: {"Accept": "application/json"}, body: {}
        }), REQUEST_TIMEOUT_MS).then(function (preflight) {
            delete busyBundles[bundle.id];
            if (operationRunning === bundle.id) operationRunning = false;
            globalOperation = null;
            buttonNode.removeAttribute("aria-busy");
            renderAll();
            if (window.BROrayRoutesOperationUI) {
                window.BROrayRoutesOperationUI.showPending(
                    bundle.id,
                    bundle.name,
                    "catalog",
                    "preflight",
                    "Предварительная проверка завершена. Подтвердите действие.",
                    "confirmation",
                    false
                );
            }
            return confirmPreflight(bundle, preflight).then(function (confirmed) {
                if (!confirmed) {
                    if (window.BROrayRoutesOperationUI) window.BROrayRoutesOperationUI.clearPending(false);
                    return null;
                }
                mutationStarted = true;
                return executeOperation(bundle, action, buttonNode, preflight.token);
            });
        }).catch(function (error) {
            delete busyBundles[bundle.id];
            if (operationRunning === bundle.id) operationRunning = false;
            globalOperation = null;
            buttonNode.removeAttribute("aria-busy");
            setButtonLabel(buttonNode, operationText(action, bundle.id).replace("…", ""), originalIcon);
            renderAll();
            if (window.BROrayRoutesOperationUI) window.BROrayRoutesOperationUI.clearPending(false);
            showPreparationFeedback(error, mutationStarted ? "mutation" : "preflight");
            return null;
        });
    }

    function requestStop(bundle, buttonNode) {
        if (!window.BROrayRoutesOperationUI) return Promise.resolve(null);
        buttonNode.disabled = true;
        return window.BROrayRoutesOperationUI.requestStop(bundle.id).then(function (result) {
            return loadAllStates().then(function () { return result; });
        });
    }

    function onAction(event) {
        var buttonNode = event.currentTarget;
        var bundleId = buttonNode.getAttribute("data-bundle-id");
        var action = buttonNode.getAttribute("data-action");
        var bundle = findBundle(bundleId);
        if (!bundle) return;
        if (action === "toggle-details") {
            toggleDetails(bundleId, buttonNode);
            return;
        }
        if (action === "stop") {
            requestStop(bundle, buttonNode);
            return;
        }
        if (busyBundles[bundleId]) return;
        if (action === "download" && (!states[bundleId] || !states[bundleId].availableVersion)) {
            executeFirstDownload(bundle, buttonNode);
            return;
        }
        if (action === "resume" || action === "delete" || action === "export") {
            prepareLongOperation(bundle, action, buttonNode);
            return;
        }
        executeOperation(bundle, action, buttonNode, null);
    }

    function startPassiveRefresh() {
        function schedule() {
            if (passiveRefreshTimer) window.clearTimeout(passiveRefreshTimer);
            passiveRefreshTimer = null;
            if (document.hidden) return;
            passiveRefreshTimer = window.setTimeout(function () {
                passiveRefreshTimer = null;
                if (operationRunning || Object.keys(busyBundles).length) {
                    schedule();
                    return;
                }
                loadAllStates().catch(function () { return null; }).then(schedule);
            }, PASSIVE_REFRESH_INTERVAL_MS);
        }
        schedule();
    }

    function onPeerOperation(event) {
        var detail = event && event.detail ? event.detail : null;
        var next;
        var signature;
        if (!detail || detail.source === "catalog") return;
        next = detail.active ? detail : null;
        signature = operationSignature(next);
        if (signature === lastPeerOperationSignature) return;
        lastPeerOperationSignature = signature;
        peerOperation = next;
        renderAll();
    }

    function onAuthoritativeOperation(event) {
        var detail = event && event.detail ? event.detail : {active:false};
        var authoritative = detail.globalOperation && detail.globalOperation.active
            ? detail.globalOperation
            : (detail.active ? detail : null);
        if (authoritative) {
            globalOperation = authoritative;
        } else if (!operationRunning && !Object.keys(busyBundles).length && !Object.keys(longOperationRequests).length) {
            globalOperation = null;
            peerOperation = null;
        }
        renderAll();
    }

    function dispatchPeerControl(action, bundleId) {
        document.dispatchEvent(new CustomEvent(CONTROL_EVENT, {
            detail: {source: "catalog", action: action, bundleId: bundleId}
        }));
    }

    function revealApplication(session) {
        var app = byId("app");
        var loader = byId("page-loader");
        var user = byId("current-user");
        if (user) user.textContent = session && session.user ? session.user : "admin";
        if (loader) loader.hidden = true;
        if (app) app.hidden = false;
    }

    function initialize() {
        var mount = byId("routes-bundles");
        var fragment = document.createDocumentFragment();
        var resumeId = new URLSearchParams(window.location.search).get("resume");
        BUNDLES.forEach(function (bundle) { fragment.appendChild(createCard(bundle)); });
        mount.replaceChildren(fragment);

        document.addEventListener("broray:routes-operation-resume", function (event) {
            var detail = event && event.detail ? event.detail : {};
            var bundle = findBundle(detail.bundleId);
            var card;
            var actionButton;
            if (!bundle || (detail.bundleType && detail.bundleType !== "catalog")) return;
            event.preventDefault();
            card = cardFor(bundle.id);
            actionButton = card ? card.querySelector('[data-action="export"]') : null;
            if (actionButton) prepareLongOperation(bundle, "resume", actionButton);
        });

        document.addEventListener("broray:routes-operation-finished", function () {
            loadAllStates().catch(function () { return null; });
        });
        document.addEventListener("broray:routes-operation-authoritative", onAuthoritativeOperation);
        // BROray 3.5.0: a scheduled check finished or its settings changed.
        document.addEventListener("broray:routes-catalog-refresh", function () {
            loadAllStates().catch(function () { return null; });
        });
        document.addEventListener("broray:routes-schedule", function () {
            if (latestSummary) renderSummary();
        });
        document.addEventListener("visibilitychange", function () {
            if (!document.hidden && waitingForOperation && operationWaitTimer === null) {
                waitingForOperation = false;
                waitForRouteOperation();
            }
            if (document.hidden) {
                if (passiveRefreshTimer) window.clearTimeout(passiveRefreshTimer);
                passiveRefreshTimer = null;
                if (summaryController) summaryController.abort();
            } else {
                loadAllStates().catch(function () { return null; }).then(startPassiveRefresh);
            }
        });
        window.addEventListener("pagehide", function () {
            if (passiveRefreshTimer) window.clearTimeout(passiveRefreshTimer);
            if (summaryController) summaryController.abort();
        });

        request("/api/session.cgi", {method: "GET", credentials: "same-origin"}).then(function (session) {
            revealApplication(session);
            return loadAllStates();
        }).then(function () {
            startPassiveRefresh();
            if (resumeId) {
                var bundle = findBundle(resumeId);
                var card = bundle ? cardFor(bundle.id) : null;
                var actionButton = card ? card.querySelector('[data-action="export"]') : null;
                if (bundle && actionButton) prepareLongOperation(bundle, "resume", actionButton);
            }
        }).catch(function (error) {
            if (error && error.status === 401) {
                window.BROrayUI.redirectToLogin();
                return;
            }
            revealApplication(null);
            window.BROrayUI.toast(error && error.message ? error.message : "Не удалось открыть готовые маршруты.", "error");
        });
    }

    if (window.BROrayTestMode === true) {
        window.BROrayRoutesCatalogTestHooks = {
            sameRouteVersion: sameRouteVersion,
            sameSourceVersion: sameSourceVersion,
            downloadRequired: downloadRequired,
            downloadActionRequired: downloadActionRequired,
            downloadStageRequired: downloadStageRequired,
            localSetInvalid: localSetInvalid,
            verificationCurrent: verificationCurrent,
            verificationRequired: verificationRequired,
            verificationConflict: verificationConflict,
            verificationRetryRequired: verificationRetryRequired,
            keeneticAction: keeneticAction,
            nextAction: nextAction,
            actionVisibility: actionVisibility,
            statusPresentation: statusPresentation,
            messageFor: messageFor,
            checkLabel: checkLabel,
            preflightMessage: preflightMessage,
            preflightTitle: preflightTitle,
            globalOperationMessage: globalOperationMessage
        };
    }

    if (document.readyState === "loading") {
        document.addEventListener("DOMContentLoaded", initialize, {once: true});
    } else {
        initialize();
    }
})();
