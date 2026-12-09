(function () {
    "use strict";
    var snapshot = null, busy = false, timer = null, refreshing = false, fingerprint = "", historyLimit = 10, renderStale = false;
    var types = {subscription_update:"Обновление подписок",server_operation:"Работа с серверами",auto_switch:"Автовыбор сервера",xray_maintenance:"Обслуживание Xray",dns_operation:"DNS-over-TLS",router_operation:"Настройка роутера",route_operation:"Маршруты"};
    var sources = {USER:"Вручную",SCHEDULER:"По расписанию",SUBSCRIPTION_AUTO:"Автообновление подписок",SERVER_CHECK_AUTO:"Автопроверка серверов",AUTO_SWITCH:"Автовыбор",RESERVE_MONITOR:"Проверка резервирования",SOURCE_RESERVE_REARM:"Восстановление резервирования после обновления подписки",UPDATER:"Обновление BROray",SYSTEM_RECOVERY:"Восстановление"};
    var phases = {starting:"Подготовка",working:"Выполняется",checking:"Проверка",fetching:"Загрузка",parsing:"Обработка",committing:"Сохранение изменений",switching:"Переключение",waiting:"Ожидание",recovering:"Восстановление",finished:"Завершено"};
    var messages = {started:"Операция запущена",lock_acquired:"Ресурсы зарезервированы",lock_conflict:"Действие отложено: выполняется другая операция",phase_changed:"Этап операции изменился",owner_transferred:"Операция передана фоновому исполнителю",cancel_requested:"Запрошена остановка",completed:"Операция завершена",failed:"Операция завершилась с ошибкой",aborted:"Операция прервана",recovered:"Незавершённая операция восстановлена",ambiguous_owner:"Владелец операции не подтверждён",heartbeat_problem:"Нет свежего сообщения о ходе операции",term:"Управляемому процессу отправлен сигнал завершения",kill:"Управляемый процесс принудительно завершён"};
    function byId(id) { return document.getElementById(id); }
    function node(tag, text, className) { var el = document.createElement(tag); if (text !== undefined) el.textContent = text; if (className) el.className = className; return el; }
    function text(id, value) { byId(id).textContent = value; }
    function date(value, timeOnly) { var d = new Date(value); return !value || isNaN(d.getTime()) ? "—" : timeOnly ? d.toLocaleTimeString("ru-RU") : d.toLocaleString("ru-RU"); }
    function badge(id, label, kind) { var el = byId(id); el.textContent = label; el.className = "status-badge status-" + kind; }
    function historyRows(data, queue) {
        var latest = new Map(), result = [], seen = new Set();
        var operations = data && Array.isArray(data.operations) ? data.operations : [];
        function stamp(op) { return Date.parse(op.finishedAt || op.updatedAt || op.startedAt) || 0; }
        operations.filter(function (op) { return op.running === false; }).forEach(function (op) {
            var key = op.requestId || op.operationId;
            if (key && (!latest.has(key) || stamp(op) > stamp(latest.get(key)))) latest.set(key,op);
        });
        queue.forEach(function (item) {
            if (item.requestId) seen.add(item.requestId);
            if (!["completed","cancelled","failed"].includes(item.state)) return;
            var op = latest.get(item.requestId) || {};
            result.push(Object.assign({},op,item,{
                type:types[item.type] ? item.type : op.type,
                source:sources[item.source] ? item.source : op.source
            }));
        });
        latest.forEach(function (op,key) {
            if (!seen.has(key)) result.push(Object.assign({},op,{state:op.state === "aborted" ? "cancelled" : op.state === "recovered" ? "failed" : op.state}));
        });
        return result.sort(function (a,b) { return stamp(b)-stamp(a); });
    }
    async function request(endpoint, payload) {
        // Coordinator admission alone may wait 30 seconds; allow the reply to finish.
        var controller = new AbortController(), timeout = setTimeout(function () { controller.abort(); }, 60000);
        try {
            var options = {method:payload === undefined ? "GET" : "POST",credentials:"same-origin",cache:"no-store",signal:controller.signal,headers:{Accept:"application/json"}};
            if (payload !== undefined) { options.headers["Content-Type"] = "application/json"; options.headers["X-BROray-Request"] = "operations"; options.headers["X-BROray-Origin"] = window.location.origin; options.body = JSON.stringify(payload); }
            var response = await fetch("/api/operations/" + endpoint + ".cgi", options), data = await response.json();
            if (!response.ok || data.ok === false || data.success === false) { var error = new Error("Состояние временно недоступно."); error.data = data; error.status = response.status; throw error; }
            return data;
        } finally { clearTimeout(timeout); }
    }
    function render(data, stale) {
        var active = data && Array.isArray(data.operations) ? data.operations.filter(function (op) { return op.running !== false; }) : [];
        var queue = data && Array.isArray(data.queue) ? data.queue : [];
        var waiting = queue.filter(function (item) { return item.state === "queued"; });
        var history = historyRows(data,queue);
        renderStale = !!stale;
        var unknown = stale || !data || data.complete !== true || data.globalFence === "ambiguous";
        badge("bg-badge", unknown ? "Нужно проверить состояние" : active.length ? "Выполняется: " + active.length : waiting.length ? "В очереди: " + waiting.length : "Нет операций", unknown ? "warning" : active.length || waiting.length ? "loading" : "success");
        var receiptProofMissing=data && Array.isArray(data.errors) && data.errors.includes("RESERVE_RECEIPTS_UNCONFIRMED");
        text("bg-summary", receiptProofMissing ? "Квитанции предыдущих запросов не подтверждены. Сохраните диагностику; повторное выполнение и автоматическая очистка недопустимы." : unknown ? (snapshot ? "Не удалось обновить состояние. Ниже — последние полученные данные; они могут быть устаревшими." : "Не удалось получить состояние операций.") : active.length || waiting.length ? "Текущие задания BROray. В очереди: " + waiting.length + "." : "Активных фоновых операций нет.");
        byId("bg-recover").hidden = !unknown && data.globalFence !== "managed_stale" && !active.some(function (op) { return op.ownerStatus !== "ACTIVE"; });
        var recovery = data && data.recovery;
        var restart = byId("bg-recovery-restart");
        restart.hidden = !!stale || !recovery || recovery.required !== true ||
            !["servers:reserve-mode", "servers:reserve-select", "servers:reserve-switch"].includes(recovery.action);
        byId("bg-history").hidden = !history.length;
        if (!history.length) { byId("bg-history").open=false; historyLimit=10; }
        text("bg-history-summary","Завершённые — " + history.length + " · С ошибками — " + history.filter(function (item) { return item.state === "failed"; }).length);
        byId("bg-history-more").hidden = history.length <= historyLimit;
        var nextFingerprint = JSON.stringify([active,waiting,history,historyLimit,unknown,busy]);
        if (nextFingerprint !== fingerprint) {
            var focused = document.activeElement && document.activeElement.dataset.operation;
            byId("bg-list").replaceChildren();
            byId("bg-history-list").replaceChildren();
            active.forEach(function (op) {
                var row = node("article",undefined,"bg-operation"), facts = node("dl",undefined,"bg-facts");
                row.appendChild(node("strong",types[op.type] || "Фоновая операция"));
                [["Источник",sources[op.source] || "Неизвестен"],["Этап",phases[op.phase] || "Неизвестен"],["Начало",date(op.startedAt)],["Владелец",op.ownerStatus === "ACTIVE" ? "Подтверждён" : "Требуется проверка"]].forEach(function (fact) { var div=node("div"); div.append(node("dt",fact[0]),node("dd",fact[1])); facts.append(div); });
                row.appendChild(facts);
                var blockedRequest = queue.find(function (item) {
                    return item.reason === "reserve_recovery_required" && item.state === "running" &&
                        ((item.operationId && item.operationId === op.operationId) || (item.requestId && item.requestId === op.requestId));
                });
                if (blockedRequest) row.appendChild(node("p",blockedRequest.message || "Изменения ожидают восстановления незавершённой операции. Откройте резервирование или диагностику.","section-note"));
                if (op.phase === "recovering") row.appendChild(node("p","Выполняется безопасное завершение или восстановление операции.","section-note"));
                if (op.type !== "route_operation" && op.cancelability === "cooperative" && op.operationId) {
                    var actions=node("div",undefined,"bg-actions"), button=node("button",op.cancelRequested ? "Остановка запрошена" : "Остановить операцию","button button-secondary");
                    button.type="button"; button.dataset.operation=op.operationId; button.disabled=busy || unknown || op.cancelRequested;
                    button.addEventListener("click",function () { mutate("cancel",{operationId:op.operationId}); }); actions.append(button); row.append(actions);
                } else row.appendChild(node("p",op.type === "route_operation" ? "Остановка операций с маршрутами недоступна. Дождитесь завершения операции." : "Выполняется защищённый этап. Остановка недоступна до его завершения.","section-note"));
                byId("bg-list").appendChild(row);
            });
            function renderQueueRow(item, container) {
                var row=node("article",undefined,"bg-operation"), facts=node("dl",undefined,"bg-facts");
                if (item.requestId) row.dataset.requestId=item.requestId;
                var uncertain=item.reason === "request_outcome_unconfirmed" || item.errorCode === "REQUEST_OUTCOME_UNCONFIRMED";
                var timedOut=item.errorCode === "QUEUE_WAIT_TIMEOUT" || item.errorCode === "OPERATION_TIMEOUT";
                var label=uncertain ? "Результат не подтверждён" : timedOut ? "Истекло время ожидания или выполнения" : item.state === "completed" ? "Завершено" : item.state === "cancelled" ? "Отменено" : item.state === "failed" ? "Ошибка" :
                    item.reason === "reserve_recovery_required" ? "Ожидает восстановления незавершённой операции" : item.reason === "automation_paused" ? "На паузе" : item.reason === "active_connection" ? "Отложено ради активного подключения" : "В очереди";
                row.appendChild(node("strong",types[item.type] || "Задание BROray"));
                [["Состояние",label],["Источник",sources[item.source] || "Неизвестен"],
                 ["Приоритет",["Активное подключение","Переключение сервера","Ручное задание","Проверка серверов","Обновление подписок","Проверка DoT"][item.priority] || "Неизвестен"]].forEach(function (fact) {
                    var div=node("div");div.append(node("dt",fact[0]),node("dd",fact[1]));facts.append(div);
                });
                if (container === byId("bg-history-list")) {
                    var ended=node("div");ended.append(node("dt","Завершение"),node("dd",date(item.finishedAt)));facts.append(ended);
                }
                row.appendChild(facts);
                if (uncertain) row.appendChild(node("p",item.message || "Предыдущий сеанс прерван. Запрос не повторяется; сохраните диагностику.","section-note"));
                if (timedOut && item.message) row.appendChild(node("p",item.message,"section-note"));
                if (item.state === "queued" && /^q-[0-9a-f]{32}$/.test(item.requestId)) {
                    var button=node("button","Отменить задание","button button-secondary");
                    button.type="button";button.dataset.operation=item.requestId;button.disabled=busy || unknown;
                    button.addEventListener("click",function () { mutate("cancel",{requestId:item.requestId}); });
                    row.appendChild(button);
                }
                container.appendChild(row);
            }
            waiting.forEach(function (item) { renderQueueRow(item,byId("bg-list")); });
            history.slice(0,historyLimit).forEach(function (item) { renderQueueRow(item,byId("bg-history-list")); });
            if (focused) { var restored=Array.from(byId("bg-list").querySelectorAll("button")).find(function (el) { return el.dataset.operation===focused; }); if (restored) restored.focus({preventScroll:true}); }
            fingerprint=nextFingerprint;
        }
        var paused=data && data.automationPaused;
        var automationUnknown = stale || typeof paused !== "boolean";
        badge("bg-automation-badge",automationUnknown ? "Состояние неизвестно" : paused ? "На паузе" : "Включена",
            automationUnknown ? "unknown" : paused ? "warning" : "success");
        byId("bg-resume").hidden=paused !== true;
        ["bg-stop-all","bg-resume","bg-recover"].forEach(function (id) { byId(id).disabled=busy; });
    }
    async function refresh() {
        if (refreshing) return; refreshing=true;
        try { var data=await request("status"); snapshot=data; render(snapshot,false); }
        catch (error) { if (error.data && Array.isArray(error.data.operations)) snapshot=error.data; render(snapshot,true); }
        finally { refreshing=false; }
    }
    async function journal() {
        try {
            var data=await request("events");
            if (!Array.isArray(data.events)) throw new Error("Invalid snapshot");
            byId("bg-journal-badge").hidden = data.complete === true;
            if (data.complete !== true) badge("bg-journal-badge","Журнал неполный","warning");
            byId("bg-events").replaceChildren();
            data.events.slice(-20).reverse().forEach(function (event) { var li=node("li");li.append(node("time",date(event.timestamp,true)),node("span",messages[event.event] || "Событие не распознано"));byId("bg-events").append(li); });
            if (!data.events.length) byId("bg-events").appendChild(node("li","Событий пока нет."));
        } catch (error) {
            badge("bg-journal-badge","Не удалось обновить журнал","warning");
            byId("bg-journal-badge").hidden = false;
        }
    }
    async function mutate(endpoint, payload) {
        if (busy) return; busy=true; render(snapshot,false); text("bg-feedback","Выполняется запрос…");
        try {
            var data, askedForRestart=false;
            for (var attempt=0; ; attempt++) {
                try { data=await request(endpoint,payload); break; }
                catch (pending) {
					if (endpoint === "recover" && !askedForRestart && pending.data && pending.data.result === "reserve_restart_confirmation_required" && /^[0-9a-f]{64}$/.test(pending.data.confirmRestartFor || "")) {
						askedForRestart=true;
						var accepted=await window.BROrayDialogs.confirm({title:"Восстановить предыдущие настройки",confirmText:"Восстановить",message:"Проверки требуют возврата к предыдущим настройкам. VPN может ненадолго прерваться. Продолжить?"});
						if (!accepted) { text("bg-feedback","Восстановление не запущено. Блокировка сохранена, автоматика на паузе."); return; }
						payload={confirmRestartFor:pending.data.confirmRestartFor};
						continue;
					}
                    if (endpoint !== "recover" || !pending.data || pending.data.errorCode !== "RECOVERY_BLOCKED" || pending.data.retryable !== true || attempt >= 5) throw pending;
                    text("bg-feedback","Автоматика на паузе. Ожидаем завершения фоновых задач; блокировка пока сохранена…");
                    await new Promise(function (resolve) { setTimeout(resolve,1000); });
                }
            }
            var message="Настройка автоматики сохранена.";
            if (endpoint === "cancel") message=data.state === "cancelled" ? "Задание отменено." : data.alreadyFinished ? "Операция уже завершена." : "Остановка запрошена. Ожидаем завершения текущего шага.";
            if (endpoint === "stop-background") message="Новые автоматические задачи поставлены на паузу. Для доступных операций запрошена остановка; операции с маршрутами и защищённые этапы продолжаются.";
            if (endpoint === "recover") message="Проверка завершена. Подтверждённые остаточные блокировки обработаны. Автоматика остаётся на паузе.";
            text("bg-feedback",message);
        } catch (error) {
            var reasons={reserve_receipts_unconfirmed:"Квитанции предыдущих запросов не подтверждены; автоматическое восстановление недоступно.",ACTIVE:"Операция ещё выполняется. Дождитесь её завершения и повторите проверку.",children_unconfirmed:"Завершение дочерних задач ещё не подтверждено. Повторите проверку после их завершения.",protected_recovery:"Осталось незавершённое изменение. Для маршрутов используйте существующие «Продолжить» или «Восстановить в Keenetic» после проверки блокировки.",legacy_owner_ambiguous:"У старой блокировки недостаточно сведений о владельце. Требуется восстановление совместимости с прежней версией.",updater_pending:"Есть незавершённое обновление BROray. Проверьте его состояние на странице обновления.",legacy_domain_pending:"Сохранилась блокировка прежнего механизма операций. Требуется проверка совместимости.",domain_pending:"Есть незавершённая операция. Проверьте состояние на соответствующей странице.",AMBIGUOUS:"Не удалось подтвердить владельца операции.",publication_unconfirmed:"Завершение сохранения данных не подтверждено.",orphan_unconfirmed:"Завершение одной из задач не подтверждено."};
            reasons.reserve_recovery_unconfirmed="Проверки владельца, журнала или состояния VPN не завершены. Откройте резервирование и сохраните диагностику; повторное выполнение исходного действия недопустимо.";
            var detail=error.data && reasons[error.data.result];
            if (endpoint === "cancel" && error.data && error.data.errorCode === "REQUEST_OUTCOME_UNCONFIRMED") {
                text("bg-feedback","Не удалось записать результат отмены на диск. Проверьте состояние резервирования и сохраните диагностику.");
                return;
            }
            text("bg-feedback",endpoint === "recover" ? (!error.data || (!detail && error.data.errorCode !== "RECOVERY_BLOCKED") ? "Ответ на запрос восстановления не получен. Обновите состояние, чтобы проверить результат." : (error.data && error.data.automationPaused === true ? "Автоматика на паузе. " : "")+"Блокировка сохранена. "+(detail || "Восстановление не подтверждено.")+" Скачайте диагностический отчёт.") : error.status === 409 ? "Операция перешла на защищённый этап или занята другой задачей. Обновите состояние." : "Запрос не подтверждён. Обновите состояние перед повторным действием.");
        } finally { busy=false; await refresh(); await journal(); }
    }
    async function report(copy) {
        text("bg-report-feedback","Подготовка отчёта…");
        try {
            var data=await request("report"), raw=JSON.stringify(data,null,2);
            if (data.reportKind !== "broray-diagnostics" || raw.length > 1048576) throw new Error("Invalid report");
            if (copy) {
                try { await navigator.clipboard.writeText(raw); }
                catch (error) { var area=byId("bg-report-copy");area.hidden=false;area.value=raw;area.focus();area.select();text("bg-report-feedback","Выделите и скопируйте отчёт из поля ниже.");return; }
            } else {
                var url=URL.createObjectURL(new Blob([raw+"\n"],{type:"application/json"})), link=node("a");link.href=url;link.download="BROray-diagnostics.json";link.click();setTimeout(function () { URL.revokeObjectURL(url); },1000);
            }
            text("bg-report-feedback",(copy ? "Отчёт скопирован." : "Отчёт скачан.")+(data.complete === false ? " Недоступные сведения отмечены в отчёте." : ""));
        } catch (error) { text("bg-report-feedback","Не удалось получить отчёт. Повторите после обновления состояния."); }
    }
    function schedule() { clearTimeout(timer); if (!document.hidden) timer=setTimeout(async function () { if (!busy) await refresh();schedule(); },10000); }
    function init() {
        if (!byId("bg-title")) return;
        byId("bg-refresh").addEventListener("click",refresh);
        byId("bg-history-more").addEventListener("click",function () {
            historyLimit+=10; render(snapshot,renderStale);
            if (byId("bg-history-more").hidden) byId("bg-history-summary").focus();
        });
        var journalToggle = byId("bg-journal-toggle"), panel = byId("bg-journal");
        function setJournalExpanded(expanded) {
            panel.hidden = !expanded;
            journalToggle.setAttribute("aria-expanded",String(expanded));
            journalToggle.textContent = expanded ? "Скрыть журнал" : "Показать журнал";
        }
        journalToggle.addEventListener("click",function () { setJournalExpanded(panel.hidden); });
        if (document.location && document.location.hash === "#bg-journal-title") setJournalExpanded(true);
        byId("bg-journal-refresh").addEventListener("click",journal);
        byId("bg-stop-all").addEventListener("click",function () { mutate("stop-background",{pauseAutomation:true}); });
        byId("bg-resume").addEventListener("click",function () { mutate("automation",{paused:false}); });
        byId("bg-recover").addEventListener("click",function () { mutate("recover",{}); });
        byId("bg-copy").addEventListener("click",function () { report(true); });
        byId("bg-download").addEventListener("click",function () { report(false); });
        document.addEventListener("visibilitychange",schedule);refresh();journal();schedule();
    }
    if (document.readyState === "loading") document.addEventListener("DOMContentLoaded",init,{once:true});else init();
})();
