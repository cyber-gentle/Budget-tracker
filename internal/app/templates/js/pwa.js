// Lets Spendly be installed like an app. The "Install app" item in the account
// menu appears only where installing is possible and has not been done yet.
(function () {
    if ('serviceWorker' in navigator) {
        window.addEventListener('load', () => navigator.serviceWorker.register('/sw.js').catch(() => {}));
    }
    const installed = window.matchMedia('(display-mode: standalone)').matches || navigator.standalone === true;
    const apple = /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
    let ask = null;
    const button = () => document.getElementById('btn-install-app');
    const show = (on) => { const b = button(); if (b) b.classList.toggle('hidden', !on); };

    window.addEventListener('beforeinstallprompt', (e) => {
        if (!button()) return; // pages without the menu keep the browser's own offer
        e.preventDefault();
        ask = e;
        show(true);
    });
    window.addEventListener('appinstalled', () => { ask = null; show(false); });
    document.addEventListener('DOMContentLoaded', () => {
        const b = button();
        if (!b) return;
        if (apple && !installed) show(true);
        b.addEventListener('click', async () => {
            if (!ask) {
                showToast('Tap the Share button in your browser, then "Add to Home Screen".', 'info');
                return;
            }
            const offer = ask;
            ask = null; // a browser lets each offer be used once
            show(false);
            await offer.prompt();
        });
    });
})();
