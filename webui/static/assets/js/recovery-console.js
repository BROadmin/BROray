(function () {
    "use strict";
    const status = document.getElementById("recovery-state");
    const refreshButton = document.getElementById("recovery-refresh");
    const startButton = document.getElementById("recovery-start");
    const retryButton = document.getElementById("recovery-retry");
    const homeLink = document.getElementById("recovery-home");
    const reportLink = document.getElementById("recovery-report");
    if (window.location.search === "?from=servers") reportLink.href = "/api/operations/report.cgi";
    const storageKey = "broray.operator-recovery.nonce";
    const actions = {
        "servers:reserve-mode": "изменение режима резервирования",
        "servers:reserve-select": "изменение выбора сервера",
        "servers:reserve-switch": "переключение резервного сервера",
        "subscriptions:refresh": "обновление подписки"
    };
    let plan = null;
    let nonce = "";

    async function request(path, payload, readConflict = false) {
        const controller = new AbortController();
        const timer = setTimeout(() => controller.abort(), 15000);
        const options = {credentials: "same-origin", cache: "no-store", signal: controller.signal};
        if (payload !== undefined) {
            options.method = "POST";
            options.headers = {
                "Content-Type": "application/json",
                "X-BROray-Request": "operations",
                "X-BROray-Origin": window.location.origin
            };
            options.body = JSON.stringify(payload);
        }
        try {
            const response = await fetch(path, options);
            if (response.status === 401) {
                window.location.replace("/");
                return null;
            }
            if (!response.ok && !(readConflict && response.status === 409)) return null;
            return await response.json();
        } finally {
            clearTimeout(timer);
        }
    }

    function setBusy(busy) {
        retryButton.disabled = busy;
        refreshButton.disabled = busy;
        startButton.disabled = busy;
    }

    async function checkReceipt() {
        const deadline = Date.now() + 180000;
        do {
            let receipt = null;
            try {
                receipt = await request("/api/operations/recovery-status.cgi", {nonce});
            } catch (_) {
                // The service can be unavailable while it restarts.
            }
            if (receipt && receipt.ok === true && receipt.nonce === nonce && receipt.terminal === true) {
                if (receipt.phase === "confirmed" && receipt.operationConfirmed === true) {
                    status.textContent = "Восстановление операции подтверждено. Откройте BROray для проверки состояния службы.";
                    homeLink.hidden = false;
                    window.sessionStorage.removeItem(storageKey);
                } else if (receipt.phase === "worker_not_started") {
                    window.sessionStorage.removeItem(storageKey);
                    nonce = "";
                    status.textContent = "Рабочий процесс не запустился. Нажмите «Проверить состояние», чтобы получить новый план.";
                } else {
                    status.textContent = "Восстановление не подтверждено. Проверка состояния использует квитанцию этого запроса.";
                }
                return;
            }
            if (Date.now() + 3000 >= deadline) break;
            await new Promise(resolve => setTimeout(resolve, 3000));
        } while (Date.now() < deadline);
        status.textContent = "Итог пока не подтверждён. Нажмите «Проверить состояние», чтобы проверить квитанцию. Код запроса: " + nonce;
    }

    async function refresh() {
        setBusy(true);
        retryButton.hidden = true;
        startButton.hidden = true;
        homeLink.hidden = true;
        plan = null;
        try {
            nonce = window.sessionStorage.getItem(storageKey) || "";
            if (/^[0-9a-f]{32}$/.test(nonce)) {
                status.textContent = "Проверяем квитанцию восстановления…";
                await checkReceipt();
                return;
            }
            const checked = await request("/api/operations/recovery-plan.cgi");
            if (checked && checked.ok === true && checked.requiresInterruption === true &&
                Object.hasOwn(actions, checked.action) && /^[0-9a-f]{64}$/.test(checked.planHash)) {
                plan = checked;
                startButton.hidden = false;
                status.textContent = "BROray может восстановить операцию «" + actions[plan.action] +
                    "». Во время восстановления VPN может ненадолго прерваться.";
                return;
            }
            const diagnostics = await request("/api/recovery/status.cgi");
            if (diagnostics && diagnostics.success === true && diagnostics.data?.recoveryRequired === true) {
                reportLink.href = "/api/recovery/report.cgi";
                retryButton.hidden = diagnostics.data.canRetry !== true;
                status.textContent = diagnostics.data.nextStep || "BROray не смог подтвердить состояние операции.";
            } else {
                reportLink.href = "/api/operations/report.cgi";
                status.textContent = "BROray пока не может подтвердить безопасный перезапуск. Проверьте состояние ещё раз.";
            }
        } catch (_) {
            status.textContent = "Не удалось проверить состояние BROray. Нажмите «Проверить состояние».";
        } finally {
            setBusy(false);
        }
    }

    async function start() {
        if (!plan || startButton.disabled || nonce) return;
        const confirmed = window.confirm("Восстановить операцию «" + actions[plan.action] + "»? VPN может ненадолго прерваться.");
        if (!confirmed) return;
        let next;
        try {
            const bytes = window.crypto.getRandomValues(new Uint8Array(16));
            next = Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
            window.sessionStorage.setItem(storageKey, next);
        } catch (_) {
            status.textContent = "Не удалось сохранить код запроса в браузере. Восстановление не запущено.";
            return;
        }
        nonce = next;
        setBusy(true);
        startButton.hidden = true;
        status.textContent = "Проверяем квитанцию восстановления. Связь со службой может ненадолго прерваться.";
        try {
            try {
                const reply = await request("/api/operations/recovery-start.cgi", {
                    nonce, planHash: plan.planHash, confirmInterruption: true
                }, true);
                if (reply?.ok === false && reply.errorCode === "RECOVERY_PLAN_NOT_ADMITTED") {
                    const receipt = await request("/api/operations/recovery-status.cgi", {nonce}, true);
                    if (receipt?.ok === false && receipt.errorCode === "REQUEST_UNCONFIRMED") {
                        window.sessionStorage.removeItem(storageKey);
                        nonce = "";
                        status.textContent = "План изменился. Нажмите «Проверить состояние», чтобы получить новый план.";
                        return;
                    }
                }
            } catch (_) {
                // A missing response cannot tell whether the job was admitted.
            }
            await checkReceipt();
        } finally {
            setBusy(false);
        }
    }

    refreshButton.addEventListener("click", refresh);
    retryButton.addEventListener("click", async () => {
        setBusy(true);
        try {
            const result = await request("/api/recovery/retry.cgi", {});
            if (result?.accepted) {
                retryButton.hidden = true;
                homeLink.hidden = false;
                status.textContent = "Проверка запущена. Через несколько секунд откройте BROray, чтобы узнать результат.";
            } else {
                status.textContent = "Повторный запуск сейчас недоступен. Проверьте состояние операции.";
            }
        } catch (_) {
            status.textContent = "Связь со службой прервалась. Проверьте состояние ещё раз.";
        } finally {
            setBusy(false);
        }
    });
    startButton.addEventListener("click", start);
    refresh();
}());
