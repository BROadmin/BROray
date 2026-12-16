(function () {
    "use strict";

    var card = document.getElementById("native-update-card");
    if (!card) return;

    var endpoint = "/api/routes/native-domain-update.cgi";
    var byId = function (id) { return document.getElementById("native-update-" + id); };
    var select = byId("interval");
    var auto = byId("auto");
    var state = null;
    var dirty = false;
    var editRevision;
    var renderedCandidates;
    var busy = false;
    var timer;
    var serial = 0;
    var messages = {
        ready: ["Есть обновления", "warning"],
        partial: ["Часть списков не проверена", "warning"],
        unchanged: ["Списки актуальны", "success"],
        applied: ["Обновлено", "success"],
        failed: ["Не удалось проверить", "error"]
    };

    function node(tag, label, cls) {
        var item = document.createElement(tag);
        if (label) item.textContent = label;
        if (cls) item.className = cls;
        return item;
    }

    function request(payload) {
        if (!payload) return window.BROrayUI.apiRequest(endpoint).then(unwrap);
        return window.BROrayUI.apiRequest(endpoint, {method: "POST",
            headers: {"X-BROray-Request": "operations", "X-BROray-Origin": window.location.origin},
            body: payload}).then(unwrap);
    }

    function unwrap(v) {
        return v && Object.prototype.hasOwnProperty.call(v, "data") ? v.data : v;
    }

    function timeLabel(time) {
        return time ? new Date(time).toLocaleString("ru-RU") : "—";
    }

    function renderDiff(title, values, count) {
        var detail = node("details");
        detail.appendChild(node("summary", title + " (" + count + ")"));
        var lines = node("pre", values.join("\n"), "policy-domain-text");
        detail.appendChild(lines);
        if (count > values.length) detail.appendChild(node("p", "Показаны первые " + values.length + " записей.", "policy-hint"));
        return detail;
    }

    function preview(row, id) {
        var pane = node("article", "", "policy-rule");
        var name = row.name || id;
        pane.appendChild(node("h3", name));
        if (row.failure) pane.appendChild(node("p", row.failure, "policy-hint"));
        if (row.addedCount) pane.appendChild(renderDiff("Добавятся", row.added, row.addedCount));
        if (row.removedCount) pane.appendChild(renderDiff("Будут удалены", row.removed, row.removedCount));

        var details = node("div", "", "policy-buttons");
        var apply = node("button", row.applying ? "Применяется…" : "Применить", "button button-primary");
        apply.type = "button";
        apply.setAttribute("data-icon", "accept");
        apply.disabled = busy || row.applying || !!state.recovery || state.checking;
        apply.addEventListener("click", async function () {
            if (busy) return;
            var confirm = await window.BROrayDialogs.confirm({title: "Обновить «" + name + "»?",
                message: "Добавятся записи: " + row.addedCount + ". Будут удалены: " + row.removedCount + ".",
                confirmText: "Применить", variant: "primary"});
            if (confirm) await submit({action: "apply", id: id, token: row.token});
        });
        details.appendChild(apply);
        pane.appendChild(details);
        return pane;
    }

    function render() {
        var status = byId("state");
        if (!state) return;
        var label = state.recovery ? ["Требуется восстановление", "error"] :
            state.checking ? ["Проверяется", "loading"] : messages[state.result] || ["Проверка не выполнялась", "neutral"];
        status.textContent = label[0];
        status.className = "status-badge status-" + label[1];
        if (!dirty) {
            select.value = String(state.intervalHours);
            auto.checked = state.autoApply;
        }
        select.disabled = busy;
        auto.disabled = busy || select.value === "0";
        byId("save").disabled = busy || !dirty;
        byId("check").disabled = busy || !!state.recovery || state.checking;
        byId("recover").hidden = !state.recovery || state.recovery === "unknown";
        byId("recover").disabled = busy;
        byId("timing").textContent = "Последняя проверка: " + timeLabel(state.lastCheck) +
            " · Следующая: " + (state.paused ? "автоматика на паузе" : timeLabel(state.nextCheck));
        var nextCandidates = JSON.stringify([state.candidates, state.recovery, state.checking, busy]);
        if (nextCandidates === renderedCandidates) return;
        renderedCandidates = nextCandidates;
        var container = byId("candidates");
        container.replaceChildren();
        Object.entries(state.candidates || {}).forEach(function (entry) {
            container.appendChild(preview(entry[1], entry[0]));
        });
        if (window.BROrayIcons) window.BROrayIcons.scan(container);
    }

    async function refresh() {
        var reading = ++serial;
        try {
            var next = await request();
            if (reading !== serial || busy) return;
            state = next;
            render();
        } catch (error) {
            if (reading !== serial) return;
            byId("message").textContent = error.message || "Не удалось получить состояние проверки.";
        }
    }

    async function submit(payload) {
        if (!state || busy) return;
        busy = true;
        serial++;
        byId("message").textContent = "";
        render();
        try {
            state = await request(payload);
            if (payload.action === "settings") {
                dirty = false;
                byId("message").textContent = "Настройки сохранены.";
            }
        } catch (error) {
            byId("message").textContent = error.message || "Действие не завершено.";
        } finally {
            busy = false;
            render();
            await refresh();
            poll();
        }
    }

    function poll() {
        window.clearTimeout(timer);
        if (document.hidden) return;
        timer = window.setTimeout(async function () {
            await refresh();
            poll();
        }, state && (state.checking || Object.values(state.candidates || {}).some(function (row) { return row.applying; })) ? 1800 : 15000);
    }

    function change() {
        if (!dirty && state) editRevision = state.revision;
        dirty = true;
        if (select.value === "0") auto.checked = false;
        render();
    }

    select.addEventListener("change", change);
    auto.addEventListener("change", change);
    byId("settings").addEventListener("submit", function (event) {
        event.preventDefault();
        if (state) submit({action: "settings", intervalHours: Number(select.value), autoApply: auto.checked,
            expectedRevision: editRevision});
    });
    byId("check").addEventListener("click", function () { submit({action: "check"}); });
    byId("recover").addEventListener("click", function () { submit({action: "recover"}); });
    document.addEventListener("visibilitychange", function () {
        if (document.hidden) window.clearTimeout(timer);
        else refresh().then(poll);
    });
    refresh().then(poll);
}());
