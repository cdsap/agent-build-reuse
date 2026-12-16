const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const test = require('node:test');
const site = path.join(__dirname, '../../site');

test('quickstart buttons render the release examples and copy the selected command', () => {
  const html = fs.readFileSync(path.join(site, 'index.html'), 'utf8');
  const buttons = [...html.matchAll(/<button class="[^"]*qs-tab[^"]*" data-qs="([^"]+)"/g)].map((match) => ({
    dataset: { qs: match[1] },
    classList: { toggle() {} },
    addEventListener(event, callback) { this[event] = callback; }
  }));
  for (const filename of fs.readdirSync(path.join(site, 'storyboards'))) {
    const storyboard = fs.readFileSync(path.join(site, 'storyboards', filename), 'utf8');
    for (const [, key] of storyboard.matchAll(/button\.qs-tab\[data-qs='([^']+)'\]/g)) {
      assert.ok(buttons.some((button) => button.dataset.qs === key), `${filename}: missing tab ${key}`);
    }
  }
  const elements = {
    'qs-code': {},
    'qs-filename': {},
    'qs-copy-btn': { addEventListener(event, callback) { this[event] = callback; } }
  };
  let copied;
  vm.runInNewContext(fs.readFileSync(path.join(site, 'app.js'), 'utf8'), {
    document: {
      querySelectorAll: (selector) => selector === '.qs-tab' ? buttons : [],
      getElementById: (id) => elements[id] || null,
      addEventListener: (_event, callback) => callback()
    },
    window: {},
    performance: { now: () => 0 },
    requestAnimationFrame() {},
    setTimeout() {},
    navigator: { clipboard: { writeText(text) { copied = text; return Promise.resolve(); } } }
  });
  for (const [key, expected] of [
    ['xcode', /--include-compilation-cache/],
    ['rust', /--auto-discover-rust/],
    ['ninja', /--auto-discover-ninja/],
    ['ed25519', /--signing-public-key/],
    ['mcp', /"args": \["mcp"\]/]
  ]) {
    const button = buttons.find((candidate) => candidate.dataset.qs === key);
    assert.ok(button, `missing quickstart button: ${key}`);
    button.click();
    assert.match(elements['qs-code'].textContent, expected);
    elements['qs-copy-btn'].click();
    assert.equal(copied, elements['qs-code'].textContent);
    if (key === 'mcp') {
      assert.deepEqual(JSON.parse(copied).mcpServers['agent-build-reuse'], {
        command: 'agent-build-reuse', args: ['mcp']
      });
    }
  }
});
