'use strict';

// No caches and no API interception. Never store or synthesize SMS, sessions,
// call records, contacts, or any other authenticated response.
const offlinePage = '<!doctype html><html lang="zh-CN"><meta charset="utf-8">' +
  '<meta name="viewport" content="width=device-width,initial-scale=1"><title>USB‑4G 未连接</title>' +
  '<h1>未连接到 USB‑4G</h1><p>请检查网关网络后重新打开。离线时不会显示短信或通话记录。</p>' +
  '<p><a href="/">重新连接</a></p></html>';

self.addEventListener('fetch', event => {
  const request = event.request;
  if (request.method !== 'GET' || request.mode !== 'navigate') return;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin || url.pathname !== '/' || url.search) return;
  event.respondWith(fetch(request, { cache: 'no-store' }).catch(() => new Response(offlinePage, {
    status: 503,
    headers: {
      'Content-Type': 'text/html; charset=utf-8',
      'Cache-Control': 'no-store',
      'X-Content-Type-Options': 'nosniff',
      'Content-Security-Policy': "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
    }
  })));
});

// Web Push content is generic by design. Never display a number, message
// body, arbitrary URL, or arbitrary text supplied by a push payload.
self.addEventListener('push', event => {
  let data;
  try { data = event.data?.json(); } catch {}
  event.waitUntil((async () => {
    const kind = data?.kind;
    if (kind === 'call_ringing' || kind === 'call_missed') {
      const remaining = data?.expires_ms - Date.now();
      if (kind === 'call_ringing' && (!Number.isSafeInteger(data?.expires_ms) || remaining <= 0 || remaining > 30000)) return;
      await self.registration.showNotification('USB‑4G', {
        body: kind === 'call_ringing' ? '网关检测到来电，打开查看线路状态。' : '有一通未接来电，打开网关查看。',
        icon: '/icon-192.png',
        tag: 'usb4g-call'
      });
      return; // Calls never change the SMS unread badge.
    }
    if (kind != null && kind !== 'sms') return;
    await self.registration.showNotification('USB‑4G', {
      body: '收到新短信，打开网关查看。',
      icon: '/icon-192.png',
      tag: 'usb4g-sms'
    });
    if (Number.isSafeInteger(data?.unread) && data.unread > 0) {
      try { await self.navigator.setAppBadge?.(data.unread); } catch {}
    }
  })());
});

self.addEventListener('notificationclick', event => {
  event.notification.close();
  event.waitUntil((async () => {
    const home = new URL('/', self.location.origin).href;
    const windows = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    const existing = windows.find(client => client.url === home);
    if (existing) return existing.focus();
    return self.clients.openWindow(home);
  })());
});
