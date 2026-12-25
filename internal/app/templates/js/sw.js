// Service worker for the installed app, served at /sw.js (pwa.go).
// Only design files and the public offline-entry shell are cached here.
// Signed-in pages and API answers are never cached by this worker.
const CACHE = 'spendly-__VERSION__';
const OFFLINE = '/offline';

self.addEventListener('install', (e) => {
    e.waitUntil(caches.open(CACHE)
        .then((c) => c.add(new Request(OFFLINE, { cache: 'reload' })))
        .then(() => self.skipWaiting()));
});

self.addEventListener('activate', (e) => {
    e.waitUntil(caches.keys()
        .then((keys) => Promise.all(keys.filter((k) => k.startsWith('spendly-') && k !== CACHE).map((k) => caches.delete(k))))
        .then(() => self.clients.claim()));
});

self.addEventListener('fetch', (e) => {
    const req = e.request;
    const url = new URL(req.url);
    if (req.method !== 'GET' || url.origin !== self.location.origin) return;
    if (req.mode === 'navigate') {
        e.respondWith(fetch(req).catch(async () => (await caches.match(OFFLINE)) || Response.error()));
    } else if (url.pathname.startsWith('/static/') && url.searchParams.has('v')) {
        e.respondWith(designFile(req, url));
    }
});

// A ?v= address always holds the same content, so the saved copy is never out of date.
async function designFile(req, url) {
    const cache = await caches.open(CACHE);
    const saved = await cache.match(req);
    if (saved) return saved;
    const res = await fetch(req);
    if (res.ok) {
        const copy = res.clone();
        const old = (await cache.keys()).filter((k) => new URL(k.url).pathname === url.pathname);
        await Promise.all(old.map((k) => cache.delete(k)));
        await cache.put(req, copy).catch(() => {}); // a full disk must not break the page
    }
    return res;
}
