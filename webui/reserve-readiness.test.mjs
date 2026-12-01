import {readFileSync} from "node:fs";
import assert from "node:assert/strict";
import {test} from "node:test";

const read = (path) => readFileSync(new URL("./static/" + path, import.meta.url), "utf8");

test("reserve readiness has a distinct action from reading reserve status", () => {
    const page = read("servers.html");
    const client = read("assets/js/servers-reserve.js");
    assert.match(page, /id="reserve-readiness-check"/);
    assert.match(client, /\/api\/servers\/reserve-readiness\.cgi/);
    assert.match(client, /\/api\/servers\/reserve-status\.cgi/);
});
