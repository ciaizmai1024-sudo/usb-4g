'use strict';

const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const { mkdtemp, rm, writeFile } = require('node:fs/promises');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { chromium } = require('playwright-core');

const binary = process.env.RTC_LAB_BINARY;
const chrome = process.env.RTC_CHROME;
if (!binary || !chrome) throw Error('RTC_LAB_BINARY and RTC_CHROME must name the local test executables');

async function unusedLoopbackPort() {
  const srv = net.createServer();
  try {
    await new Promise((resolve, reject) => {
      srv.once('error', reject);
      srv.listen(0, '127.0.0.1', resolve);
    });
    return srv.address().port;
  } finally {
    if (srv.listening) await new Promise(resolve => srv.close(resolve));
  }
}

async function runLab(browser, scenario) {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'usb4g-rtc-chrome-'));
  const password = randomBytes(24).toString('hex');
  const file = path.join(dir, 'lab-auth');
  let child, childDone, context, page, stage = 'start lab';
  try {
    await writeFile(file, password + '\n', { mode: 0o600, flag: 'wx' });
    const port = await unusedLoopbackPort();
    const origin = 'http://127.0.0.1:' + port;
    child = spawn(binary, ['-mock-sip', '-listen', '127.0.0.1:' + port, '-password-file', file], {
      stdio: 'ignore',
    });
    let exited = false;
    childDone = new Promise(resolve => {
      const exit = () => { exited = true; resolve(); };
      child.once('exit', exit);
      child.once('error', exit);
    });
    let ready = false;
    for (let attempt = 0; attempt < 35 && !exited; attempt++) {
      try {
        const response = await fetch(origin + '/', { signal: AbortSignal.timeout(500), redirect: 'error' });
        if (response.status === 401) { ready = true; break; }
      } catch {}
      await delay(150);
    }
    assert(ready, 'built-in loopback fixture did not expose its sign-in page');
    stage = 'HTTP authenticated UI';
    context = await browser.newContext({ httpCredentials: { username: 'lab', password, origin } });
    // All HTTP requests in this test stay within this single ephemeral origin.
    await context.route('**/*', route =>
      new URL(route.request().url()).origin === origin ? route.continue() : route.abort()
    );
    await context.addInitScript(() => {
      window.testRTC = { micRequests: 0, pc: null };
      if (navigator.mediaDevices) {
        const real = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
        navigator.mediaDevices.getUserMedia = (...args) => {
          window.testRTC.micRequests++;
          return real(...args);
        };
      }
      const NativeRTC = window.RTCPeerConnection;
      if (!NativeRTC) return;
      window.RTCPeerConnection = class extends NativeRTC {
        constructor(...args) {
          super(...args);
          window.testRTC.pc = this;
        }
      };
    });
    page = await context.newPage();
    page.setDefaultTimeout(9000);
    const response = await page.goto(origin, { waitUntil: 'domcontentloaded' });
    assert.equal(response?.status(), 200);
    await page.waitForFunction(() => !document.getElementById('start').disabled);
    assert.match(await page.locator('#mode').textContent(), /模拟 SIP/);
    assert.equal(await page.evaluate(() => window.testRTC.micRequests), 0);

    if (scenario === 'incoming') {
      stage = 'registered synthetic incoming alert';
      await page.locator('#ring').click();
      await page.waitForFunction(() => !document.getElementById('answer').disabled);
      assert.equal(await page.evaluate(() => window.testRTC.micRequests), 0, 'ring must not activate a microphone');
    }
    stage = 'intentional gesture and loopback ICE / SDP';
    const endpoint = scenario === 'incoming' ? '/api/answer' : '/api/offer';
    const [signaling] = await Promise.all([
      page.waitForResponse(res =>
        new URL(res.url()).pathname === endpoint && res.request().method() === 'POST', { timeout: 8000 }
      ),
      page.locator(scenario === 'incoming' ? '#answer' : '#start').click(),
    ]);
    assert.equal(signaling.status(), 200);
    const { id: mediaID } = await signaling.json();
    assert.match(mediaID, /^[a-f0-9]{32}$/);
    assert.equal(await page.evaluate(() => window.testRTC.micRequests), 1);
    stage = 'browser DTLS and actual PCMU packet exchange';
    await page.waitForFunction(async () => {
      const pc = window.testRTC?.pc;
      if (pc?.connectionState !== 'connected') return false;
      const all = await pc.getStats();
      const stats = [...all.values()];
      const codecIsPCMU = row => all.get(row.codecId)?.mimeType?.toLowerCase() === 'audio/pcmu';
      return stats.some(row => row.type === 'transport' && row.dtlsState === 'connected')
        && stats.some(row => row.type === 'inbound-rtp' && row.kind === 'audio' && row.packetsReceived >= 5 && codecIsPCMU(row))
        && stats.some(row => row.type === 'outbound-rtp' && row.kind === 'audio' && row.packetsSent >= 5 && codecIsPCMU(row));
    }, undefined, { timeout: 11000 });
    stage = 'user stop and server cleanup';
    const [end] = await Promise.all([
      page.waitForResponse(res =>
        new URL(res.url()).pathname === '/api/end' && res.request().method() === 'POST', { timeout: 5000 }
      ),
      page.locator('#stop').click(),
    ]);
    assert.equal(end.request().postDataJSON().id, mediaID);
    if (end.status() === 404) {
      // Closing the peer can release the exact session before this request.
      // Prove the server released the line below rather than trusting the 404.
      assert.equal((await end.json()).error, 'not_found');
    } else {
      assert.equal(end.status(), 200);
    }
    await page.waitForFunction(() => window.testRTC.pc.connectionState === 'closed');
    stage = 'server line is available after browser stop';
    // Drive the cleanup probe through authenticated HTTP, independently
    // of the just-ended call UI and of Playwright's click actionability.
    const reopened = await page.evaluate(async () => {
      const session = await fetch('/api/session', { cache: 'no-store', signal: AbortSignal.timeout(4000) });
      if (session.status !== 200) return { stage: 'session', status: session.status };
      const { csrf } = await session.json();
      const post = async (endpoint, body) => {
        const r = await fetch('/api/' + endpoint, {
          method: 'POST', cache: 'no-store', signal: AbortSignal.timeout(9000),
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify(body),
        });
        return { status: r.status, data: await r.json() };
      };
      let next;
      for (let attempt = 0; attempt < 24; attempt++) {
        next = await post('ring', {});
        if (next.status === 200) break;
        // Retry only explicit, side-effect-free busy responses.
        if (next.status !== 409 || next.data.error !== 'busy') return { stage: 'ring', status: next.status };
        await new Promise(resolve => setTimeout(resolve, 150));
      }
      if (next.status !== 200 || !/^[a-f0-9]{32}$/.test(next.data.id)) return { stage: 'ring', status: next.status };
      const rejection = await post('reject', { id: next.data.id });
      return { stage: 'rejected', status: rejection.status, ok: rejection.data.ok };
    });
    assert.deepEqual(reopened, { stage: 'rejected', status: 200, ok: true });
    assert.equal(await page.evaluate(() => window.testRTC.micRequests), 1, 'reject must not reacquire mic');
    console.log(scenario + ': real Chrome negotiated DTLS/SRTP, sent and received >=5 PCMU RTP packets, and freed the mock line');
  } catch (err) {
    let details = {};
    if (page && !page.isClosed()) {
      details = await page.evaluate(() => ({
        micRequests: window.testRTC?.micRequests,
        iceGathering: window.testRTC?.pc?.iceGatheringState,
        ice: window.testRTC?.pc?.iceConnectionState,
        connection: window.testRTC?.pc?.connectionState,
        status: document.getElementById('status')?.textContent,
      })).catch(() => ({}));
    }
    // Do not log credentials, cookies, SDP, candidate addresses, or streams.
    console.error(scenario + ' failed at ' + stage + ': ' + err.name + ' ' + JSON.stringify(details));
    throw Error(scenario + ' smoke failed at ' + stage);
  } finally {
    if (context) await context.close();
    if (child) {
      child.kill('SIGTERM');
      await Promise.race([childDone, delay(2000)]);
      if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
      await Promise.race([childDone, delay(1000)]);
    }
    await rm(dir, { recursive: true, force: true });
  }
}

(async () => {
  const browser = await chromium.launch({
    executablePath: chrome,
    headless: true,
    args: [
      '--use-fake-device-for-media-stream',
      '--use-fake-ui-for-media-stream',
      // Chromium uses this switch in its own localhost WebRTC tests.
      '--allow-loopback-in-peer-connection',
    ],
  });
  try {
    const errors = [];
    for (const scenario of ['incoming', 'outgoing']) {
      try { await runLab(browser, scenario); } catch (err) { errors.push(err.message); }
    }
    if (errors.length) throw Error(errors.join('; '));
  } finally {
    await browser.close();
  }
})().catch(err => {
  console.error(err.message);
  process.exitCode = 1;
});
