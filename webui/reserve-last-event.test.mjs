import {readFileSync} from "node:fs";
import assert from "node:assert/strict";
import {test} from "node:test";

const read = (path) => readFileSync(new URL("./static/" + path, import.meta.url), "utf8");

test("reserve card displays a stored event independent of the current status", () => {
    assert.match(read("servers.html"), /id="reserve-last-event"[^>]*hidden/);
    const js = read("assets/js/servers-reserve.js");
    assert.match(js, /latest\.lastEvent/);
    assert.doesNotMatch(js, /LastSwitchAt/);
});
