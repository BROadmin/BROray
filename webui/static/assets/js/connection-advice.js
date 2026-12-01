(function () {
    "use strict";

    const actions = {
        wan: {
            message: "Keenetic подтвердил сбой интернет-подключения. Проверьте связь роутера с интернетом.",
            label: "К обновлению сводки", href: "#refresh-status"
        },
        config: {
            message: "Конфигурация Xray отсутствует или не прошла проверку.",
            label: "Открыть проверку конфигурации", href: "/xray.html#xray-config-title"
        },
        reserve: {
            message: "Операция резервирования требует восстановления.",
            label: "Открыть резервирование", href: "/servers.html#server-reserve-section"
        },
        vpn: {
            message: "Проверка VPN через активный сервер не прошла.",
            label: "К проверке активного сервера", href: "/servers.html#check-active-server"
        },
        missing: {
            message: "Активный сервер ещё не выбран.",
            label: "Открыть список серверов", href: "/servers.html#servers-page-title"
        },
        retry: {
            message: "Состояние подключения пока не подтверждено.",
            label: "К обновлению сводки", href: "#refresh-status"
        }
    };

    function hasReason(value, code) {
        const reasons = value?.health?.reasons;
        return Array.isArray(reasons) && reasons.some(reason => reason?.code === code);
    }

    function resolve({servers, xray, targetId, snapshot = false, wizard = false}) {
        let kind;
        const serversFresh = servers && (!snapshot || servers._snapshot?.freshness === "fresh");
        const xrayFresh = xray && (snapshot ? xray._snapshot?.freshness === "fresh" : xray.health?.freshness?.state === "fresh");
        const connection = servers?.activeConnection;
        const current = Boolean(servers?.activeServer?.id && (!targetId || servers.activeServer.id === targetId));
        if (serversFresh && hasReason(servers, "WAN_UNAVAILABLE")) {
            kind = "wan";
        } else if (serversFresh && servers.reserveRecovery?.required === true &&
                hasReason(servers, "RESERVE_TRANSACTION_RECOVERY_REQUIRED")) {
            kind = "reserve";
        } else if ((!targetId || current) && xrayFresh &&
                (hasReason(xray, "XRAY_CONFIG_INVALID") || hasReason(xray, "XRAY_CONFIG_MISSING"))) {
            kind = "config";
        } else if (serversFresh && current && servers.socksActive === true && connection?.available === true &&
                connection.method === "current-socks-https" && connection.freshness === "fresh" &&
                connection.up === false && hasReason(servers, "CONNECTION_DOWN")) {
            kind = "vpn";
        } else if (serversFresh && !targetId && hasReason(servers, "ACTIVE_SERVER_MISSING")) {
            kind = "missing";
        } else if (wizard || (servers && (!serversFresh || hasReason(servers, "ACTIVE_PROXY_HEALTH_UNAVAILABLE") ||
                hasReason(servers, "CONNECTION_STATUS_STALE") || hasReason(servers, "CONNECTION_DOWN")))) {
            kind = "retry";
        }
        if (!kind) return null;
        if (wizard && (kind === "retry" || kind === "wan")) {
            return {kind, message: actions[kind].message, label: "К обновлению состояния", href: "#setup-refresh"};
        }
        if (wizard && kind === "vpn") {
            return {kind, message: actions.vpn.message, label: "К повторной проверке", href: "#setup-check"};
        }
        return {kind, ...actions[kind]};
    }

    window.BROrayConnectionAdvice = {resolve, hasReason};
}());
