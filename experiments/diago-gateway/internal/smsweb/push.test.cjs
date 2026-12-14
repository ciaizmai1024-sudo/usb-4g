'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname, 'assets/sw.js'), 'utf8');

function worker(windows = []) {
  const handlers = new Map(), notifications = [], badges = [], opened = [];
  const self = {
    addEventListener: (name, fn) => handlers.set(name, fn),
    location: {origin:'https://gateway.test'},
    registration: {async showNotification(title, payload) { notifications.push([title, payload.body, payload.tag]); }},
    navigator: {async setAppBadge(value) { badges.push(value); }},
    clients: {async matchAll() { return windows; }, async openWindow(url) { opened.push(url); }}
  };
  vm.runInNewContext(source, {self, URL});
  return {notifications, badges, opened, fire(name, data) {
    let pending; handlers.get(name)({...data, waitUntil(value) { pending = value; }});
    return pending;
  }};
}

test('push displays only fixed text, updates authorized badge, and handles malformed payload', async () => {
  const w = worker();
  await w.fire('push', {data:{json:()=>({unread:4, body:'DO NOT DISPLAY', phone:'PRIVATE'})}});
  await w.fire('push', {data:{json(){throw Error('invalid JSON');}}});
  assert.deepEqual(w.badges, [4]);
  assert.equal(w.notifications.length, 2);
  assert.equal(w.notifications[0][2], 'usb4g-sms');
  assert.deepEqual(w.notifications[0], w.notifications[1]);
  assert.equal(JSON.stringify(w.notifications).includes('PRIVATE'), false);
});

test('click opens only the gateway home, or focuses an already open home window', async () => {
  let closed = 0, focused = 0;
  const click = {notification:{close(){closed++;}, data:{url:'https://untrusted.test'}}};
  const w = worker([{url:'https://elsewhere.test/', focus(){throw Error('cross-origin');}}]);
  await w.fire('notificationclick', click);
  assert.deepEqual(w.opened,['https://gateway.test/']);
  const existing = worker([{url:'https://gateway.test/', async focus(){focused++;}}]);
  await existing.fire('notificationclick',click);
  assert.deepEqual(existing.opened,[]);
  assert.equal(closed,2);
  assert.equal(focused,1);
});

test('incoming and missed notifications stay generic, replace one tag, and never mutate SMS badges', async () => {
  const w = worker();
  const data = value => ({data:{json:()=>value}});
  await w.fire('push', data({kind:'call_ringing',expires_ms:Date.now()+5000,number:'PRIVATE',url:'https://untrusted.test'}));
  await w.fire('push', data({kind:'call_ringing',expires_ms:Date.now()-5000}));
  await w.fire('push', data({kind:'call_ringing',expires_ms:Date.now()+60000}));
  await w.fire('push', data({kind:'unknown_call'}));
  await w.fire('push', data({kind:'call_missed',body:'PRIVATE',unread:7}));
  assert.equal(w.notifications.length,2);
  assert.equal(w.notifications[0][2],'usb4g-call');
  assert.equal(w.notifications[1][2],'usb4g-call');
  assert.match(w.notifications[0][1],/检测到来电/);
  assert.match(w.notifications[1][1],/未接/);
  assert.deepEqual(w.badges,[]);
  assert.equal(JSON.stringify(w.notifications).includes('PRIVATE'),false);
});
