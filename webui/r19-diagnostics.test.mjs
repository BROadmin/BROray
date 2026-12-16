import fs from 'node:fs';
import assert from 'node:assert/strict';
import test from 'node:test';

const read = path => fs.readFileSync(new URL(path, import.meta.url), 'utf8');

test('reserve recovery links to the visible diagnostics panel', () => {
    const servers = read('./static/servers.html');
    const broray = read('./static/broray.html');
    assert.match(servers, /id="reserve-operator-recovery"[^>]*href="\/recovery\.html\?from=servers"[^>]*>Восстановить работу/);
    assert.match(read('./static/recovery.html'), /id="recovery-start"[^>]*>Восстановить работу/);
    const link = servers.match(/id="reserve-diagnostics-link"[^>]*><a href="([^"]+)"/);
    assert.ok(link);
    const target = new URL(link[1], 'http://router.test');
    assert.equal(target.pathname, '/broray.html');
    assert.match(broray, new RegExp('id="' + target.hash.slice(1) + '"'));
    assert.match(broray, /<section[^>]*id="bg-journal-title"[^>]*aria-labelledby="bg-title"/);
    assert.match(broray, /id="bg-copy"/);
    assert.match(broray, /id="bg-download"/);
});
