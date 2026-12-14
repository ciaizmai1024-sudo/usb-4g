'use strict';

(() => {
  if (!window.isSecureContext) return;
  const standalone = window.matchMedia('(display-mode: standalone)');
  const appleMobile = /iPhone|iPad|iPod/i.test(navigator.userAgent) ||
    (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
  const installButtons = ['pwa-install-login', 'pwa-install-menu'].map(id => document.getElementById(id));
  const help = ['pwa-help-login', 'pwa-help-menu'].map(id => document.getElementById(id));
  const loginControls = document.getElementById('pwa-login');
  let promptEvent = null;
  let installed = false;

  function render() {
    const inApp = installed || standalone.matches || navigator.standalone === true;
    const canPrompt = !inApp && promptEvent !== null;
    const showHelp = !inApp && !canPrompt && appleMobile;
    for (const button of installButtons) button.hidden = !canPrompt;
    for (const details of help) details.hidden = !showHelp;
    loginControls.hidden = !canPrompt && !showHelp;
  }

  window.addEventListener('beforeinstallprompt', event => {
    event.preventDefault();
    promptEvent = event;
    render();
  });
  window.addEventListener('appinstalled', () => {
    installed = true;
    promptEvent = null;
    render();
  });
  standalone.addEventListener?.('change', render);
  for (const button of installButtons) {
    button.addEventListener('click', async () => {
      const chosen = promptEvent;
      if (!chosen) return;
      promptEvent = null;
      render();
      try {
        await chosen.prompt();
      } catch {
        // The browser still controls installation. A consumed prompt cannot be reused.
      }
    });
  }
  render();

  // No permission prompts or push subscription in the install-only phase.
  if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register('/sw.js', { scope: '/', updateViaCache: 'none' }).catch(() => {
      // A blocked worker must not prevent the normal online gateway from loading.
    });
  }
})();
