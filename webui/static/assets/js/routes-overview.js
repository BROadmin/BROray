(function () {
    "use strict";

    var REFRESH_INTERVAL_MS = 60000;
    var timer = null;
    var inFlight = null;
    var controller = null;
    var hasSnapshot = false;

    function byId(id) { return document.getElementById(id); }

    function unwrap(payload) {
        var error;
        if (payload && payload.success === false) {
            error = new Error(payload.error && payload.error.message ? payload.error.message : "Не удалось получить обзор маршрутов.");
            error.status = payload.status || null;
            throw error;
        }
        return payload && Object.prototype.hasOwnProperty.call(payload, "data") ? payload.data : payload;
    }

    function request(url, options) {
        return window.BROrayUI.apiRequest(url, options || {}).then(unwrap);
    }

    function setText(id, value) {
        var node = byId(id);
        if (node) node.textContent = value === null || value === undefined || value === "" ? "—" : String(value);
    }

    function reportFailure() {
        setText("routes-overview-message", hasSnapshot
            ? "Данные устарели. Не удалось обновить состояние маршрутов."
            : "Не удалось получить обзор маршрутов.");
        setText("routes-overview-refresh-label", "Повторить запрос");
    }

    function operationText(operation) {
        if (!operation || !operation.active) return "Нет";
        if (operation.resumable) return "Приостановлена";
        if (operation.running) return "Выполняется";
        return "Подготовка";
    }

    function render(data) {
        var custom = data.custom || {};
        var catalog = data.catalog || {};
        var operation = data.operation || {};
        var message = byId("routes-overview-message");

        setText("routes-overview-interface", data.managedInterfaceDisplay || "BROray");
        setText("routes-overview-managed", Number(data.totalManagedRoutes || 0));
        setText("routes-overview-shared", Number(data.sharedRoutes || 0));
        setText("routes-overview-operation", operationText(operation));
        setText("routes-overview-custom-total", Number(custom.total || 0));
        setText("routes-overview-custom-installed", Number(custom.installed || 0));
        setText("routes-overview-custom-attention", Number(custom.attention || 0));
        setText("routes-overview-catalog-total", Number.isSafeInteger(catalog.total) ? catalog.total : null);
        setText("routes-overview-catalog-installed", Number(catalog.installed || 0));
        setText("routes-overview-catalog-attention", Number(catalog.attention || 0));

        if (message) {
            if (operation.active) {
                message.textContent = (operation.bundleName || "Набор маршрутов") + ": " + operationText(operation).toLowerCase() + ". Прогресс показан в общем окне операции.";
            } else if (Number(custom.attention || 0) + Number(catalog.attention || 0) > 0) {
                message.textContent = "Некоторые наборы требуют внимания. Откройте соответствующий раздел для подробностей.";
            } else if (data.vpnSelectionConfigured === false) {
                message.textContent = "Для выборочной маршрутизации установите хотя бы один готовый или свой IP-набор либо включите список в «По доменам и IP».";
            } else {
                message.textContent = "Состояние маршрутов получено.";
            }
        }
        renderIPv6(data.ipv6);
        if (window.BROrayIcons) window.BROrayIcons.scan(document);
    }

    // IPv6 (3.5.0): route sets are IPv4 only. A non-blocking notice, shown
    // only when the router has global IPv6; "none"/"unknown" show nothing.
    function renderIPv6(ipv6) {
        var notice = byId("routes-overview-ipv6");
        var text = byId("routes-overview-ipv6-text");
        if (!notice || !text) return;
        if (ipv6 && typeof ipv6 === "object" && ipv6.state === "global") {
            text.textContent = typeof ipv6.warning === "string" && ipv6.warning ? ipv6.warning
                : "На роутере включён IPv6: трафик вне настроенных IPv6-маршрутов может идти мимо BROray.";
            notice.title = Array.isArray(ipv6.wan) && ipv6.wan.length ? "Интерфейсы с IPv6: " + ipv6.wan.join(", ") : "";
            notice.hidden = false;
        } else {
            notice.hidden = true;
        }
    }

    function stopSchedule() {
        if (timer) window.clearTimeout(timer);
        timer = null;
    }

    function schedule() {
        stopSchedule();
        if (!document.hidden) timer = window.setTimeout(load, REFRESH_INTERVAL_MS);
    }

    function load(showToast) {
        var button = byId("routes-overview-refresh");
        if (inFlight && controller && controller.signal.aborted) {
            return inFlight.then(function () { return document.hidden ? null : load(showToast); });
        }
        if (inFlight) return inFlight;
        if (controller) controller.abort();
        controller = window.AbortController ? new AbortController() : null;
        var signal = controller ? controller.signal : undefined;
        if (button) button.setAttribute("aria-disabled", "true");
        inFlight = request("/api/routes/overview.cgi", {
            method: "GET",
            credentials: "same-origin",
            signal: signal
        }).then(function (data) {
            if (signal && signal.aborted) return null;
            render(data || {});
            hasSnapshot = true;
            setText("routes-overview-refresh-label", "Обновить состояние");
            if (showToast) window.BROrayUI.toast("Состояние маршрутов обновлено.", "success");
            return data;
        }).catch(function (error) {
            if ((signal && signal.aborted) || (error && error.name === "AbortError")) return null;
            if (error && error.status === 401) {
                window.BROrayUI.redirectToLogin();
                return null;
            }
            reportFailure();
            if (showToast && error && error.message) window.BROrayUI.toast(error.message, "error");
            return null;
        }).then(function (value) {
            inFlight = null;
            controller = null;
            if (button) button.removeAttribute("aria-disabled");
            schedule();
            return value;
        });
        return inFlight;
    }

    function reveal(session) {
        var app = byId("app");
        var loader = byId("page-loader");
        var user = byId("current-user");
        if (user) user.textContent = session && session.user ? session.user : "admin";
        if (loader) loader.hidden = true;
        if (app) app.hidden = false;
    }

    function initialize() {
        var refresh = byId("routes-overview-refresh");
        if (refresh) refresh.addEventListener("click", function () { load(true); });
        document.addEventListener("broray:routes-operation-finished", function () { load(false); });
        document.addEventListener("visibilitychange", function () {
            if (document.hidden) {
                stopSchedule();
                if (controller) controller.abort();
            } else {
                load(false);
            }
        });
        window.addEventListener("pagehide", function () {
            stopSchedule();
            if (controller) controller.abort();
        });
        request("/api/session.cgi", {method:"GET", credentials:"same-origin"}).then(function (session) {
            reveal(session);
            return load(false);
        }).catch(function (error) {
            if (error && error.status === 401) return window.BROrayUI.redirectToLogin();
            reveal(null);
            reportFailure();
        });
    }

    if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", initialize, {once:true});
    else initialize();
})();
