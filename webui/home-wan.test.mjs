import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {test} from "node:test";

const read = (path) => readFileSync(new URL("./static/" + path, import.meta.url), "utf8");

test("Home can show both WAN rates and an explicit unavailable reading", () => {
    const page = read("home.html");
    const script = read("assets/js/home.js");
    assert.match(page, /id="home-resource-wan">Нет данных/);
    assert.match(page, /id="home-resource-wan-download"/);
    assert.match(page, /id="home-resource-wan-upload"/);
    assert.match(script, /resources\.wan/);
    assert.match(script, /Мбит\/с/);
});
