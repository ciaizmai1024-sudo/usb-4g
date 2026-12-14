'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');
const read = name => fs.readFileSync(path.join(__dirname, 'assets', name), 'utf8');

function worker(onlineFetch) {
  let handler;
  const origin = 'https://gateway.test';
  vm.runInNewContext(read('sw.js'), {
    URL, Response, fetch: onlineFetch,
    self: {location: {origin}, addEventListener(type, fn) {
      if (type !== 'fetch') return;
      handler = fn;
    }}
  });
  return (pathname, mode = 'navigate', method = 'GET', host = origin) => {
    let response;
    handler({request: {url: host + pathname, mode, method}, respondWith: value => { response = value; }});
    return response;
  };
}

test('worker returns only an empty offline page for a root navigation', async () => {
  const dispatch = worker(async () => { throw Error('network offline'); });
  const res = await dispatch('/');
  assert.equal(res.status, 503);
  assert.equal(res.headers.get('cache-control'), 'no-store');
  assert.match(await res.text(), /未连接到 USB/);
  for (const api of ['/api/v1/session', '/api/v1/sms/messages', '/api/v1/calls', '/api/v1/contacts', '/api/v1/events']) {
    assert.equal(dispatch(api), undefined);
  }
  assert.equal(dispatch('/app.js', 'same-origin'), undefined);
  assert.equal(dispatch('/', 'navigate', 'POST'), undefined);
  assert.equal(dispatch('/?token=synthetic'), undefined);
  assert.equal(dispatch('/', 'navigate', 'GET', 'https://elsewhere.test'), undefined);
});

test('worker preserves a live response and explicitly avoids caching it', async () => {
  const live = new Response('live gateway', {status: 403});
  const dispatch = worker(async (request, init) => {
    assert.equal(request.url, 'https://gateway.test/');
    assert.equal(init.cache, 'no-store');
    return live;
  });
  assert.equal(await dispatch('/'), live);
});

function installUI({apple = false, standalone = false, secure = true} = {}) {
  const elements = new Map();
  const handlers = new Map();
  const requests = [];
  const display = {matches: standalone, addEventListener() {}};
  vm.runInNewContext(read('pwa.js'), {
    document: {getElementById(id) {
      const element = {hidden: true, addEventListener(type, fn) { element[type] = fn; }};
      elements.set(id, element);
      return element;
    }},
    navigator: {userAgent: apple ? 'iPhone' : 'Chromium', serviceWorker: {
      register(url, options) { requests.push([url, options.scope, options.updateViaCache]); return Promise.resolve(); }
    }},
    window: {isSecureContext: secure, matchMedia: () => display, addEventListener: (type, fn) => handlers.set(type, fn)}
  });
  return {elements, handlers, requests};
}

test('Chromium installs only through a user click and consumes the prompt once', async () => {
  const {elements, handlers, requests} = installUI();
  assert.deepEqual(requests, [['/sw.js', '/', 'none']]);
  const button = elements.get('pwa-install-login');
  assert.equal(button.hidden, true);
  let prevented = false;
  let prompts = 0;
  handlers.get('beforeinstallprompt')({
    preventDefault() { prevented = true; },
    async prompt() { prompts++; }
  });
  assert.equal(prevented, true);
  assert.equal(button.hidden, false);
  assert.equal(prompts, 0);
  await button.click();
  await button.click();
  assert.equal(prompts, 1);
  handlers.get('appinstalled')();
  assert.equal(elements.get('pwa-login').hidden, true);
});

test('iOS shows the manual route in a tab, hides it in standalone, skips insecure registration', () => {
  const tab = installUI({apple: true});
  assert.equal(tab.elements.get('pwa-help-login').hidden, false);
  const app = installUI({apple: true, standalone: true});
  assert.equal(app.elements.get('pwa-help-login').hidden, true);
  assert.deepEqual(installUI({secure: false}).requests, []);
});
