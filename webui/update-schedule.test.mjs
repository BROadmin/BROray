import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {test} from "node:test";

const read = (path) => readFileSync(new URL("./static/" + path, import.meta.url), "utf8");

test("schedule uses three explicit modes and saves a router-time window with its revision", () => {
    const page = read("broray.html");
    const script = read("assets/js/broray.js");
    assert.match(page, /id="broray-update-schedule"/);
    for (const mode of ["off", "check", "install"]) assert.match(page, new RegExp(`option value="${mode}"`));
    assert.match(page, /по времени роутера/);
    assert.match(page, /type="time"[^>]+id="schedule-window-start"|id="schedule-window-start"[^>]+type="time"/);
    assert.match(page, /id="schedule-message"[^>]+aria-live="polite"/);
    assert.match(script, /\/api\/broray\/update-schedule\.cgi/);
    assert.match(script, /expectedRevision:\s*state\.schedule\.revision/);
});
