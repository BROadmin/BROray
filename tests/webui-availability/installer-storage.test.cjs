const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

test('R11 BROray shows both storage decisions and suggests cleanup only on refusal', () => {
    const source = fs.readFileSync(path.join(__dirname, '../../webui/static/assets/js/broray.js'), 'utf8');
    const nodes = {};
    const byId = id => nodes[id] ??= {};
    const render = vm.runInNewContext('(' + source.slice(source.indexOf('function renderUpdateSpace('),
        source.indexOf('function closestCard(')) + ')', {byId, formatBytes: String});
    const plan = storageMode => ({storageMode, status: 'available',
        filesystems: [{paths: ['/opt'], freeBytes: 150, requiredBytes: 100, shortfallBytes: 0}]});
    const info = {updateCheckFresh: true, updateSpace: plan('ram'), reinstallSpace: plan('disk')};
    render(info);
    assert.match(byId('broray-update-space-install').textContent, /в RAM/);
    assert.match(byId('broray-update-space-reinstall').textContent, /на накопителе/);
    assert.equal(byId('broray-update-space-cleanup').hidden, true);
    info.reinstallSpace.status = 'insufficient';
    render(info);
    assert.equal(byId('broray-update-space-cleanup').hidden, false);
});
