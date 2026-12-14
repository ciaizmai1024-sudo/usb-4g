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
