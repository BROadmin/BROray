import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {test} from "node:test";

const read = (path) => readFileSync(new URL("./static/" + path, import.meta.url), "utf8");

test("removing the previous version is explicitly selected before preview", () => {
    const page = read("broray.html");
    const script = read("assets/js/broray.js");
    const option = page.match(/<input[^>]+id="cleanup-previous-version"[^>]*>/);
    assert(option);
    assert.doesNotMatch(option[0], /\bchecked\b/);
    assert(page.indexOf('id="cleanup-logs"') < option.index && option.index < page.indexOf('id="cleanup-plan"'));
    assert.match(script, /previousVersion:\s*Boolean\(byId\("cleanup-previous-version"\)\?\.checked\)/);
    assert.match(script, /понадобится установочный пакет/i);
});
