// Keeps the page itself on the device, so that it opens without a connection.
// The lists are in IndexedDB, see store.js. API calls are never answered here.
const SHELL = 'shell-VERSION', USER = 'user';
const FILES = ['/', '/static/app.js', '/static/store.js', '/static/style.css', '/static/icon.svg', '/static/icon-180.png', '/static/icon-192.png', '/static/app.webmanifest', '/static/ios-share.js'];

addEventListener('install', e => {
  e.waitUntil(caches.open(SHELL).then(c => c.addAll(FILES.map(f => new Request(f, { cache: 'no-cache' })))).then(() => skipWaiting()));
});
addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(ks => Promise.all(ks.filter(k => k.startsWith('shell-') && k !== SHELL).map(k => caches.delete(k)))).then(() => clients.claim()));
});

async function customCSS(url) {
  const c = await caches.open(USER);
  const load = fetch('/custom.css', { cache: 'no-store' }).then(async r => { if (r.ok) await c.put('/custom.css', r.clone()); return r; });
  const old = !url.search && await c.match('/custom.css'); // with ?: just changed, wait for the new one
  if (old) { load.catch(() => {}); return old; }
  return load.catch(() => new Response('', { headers: { 'Content-Type': 'text/css' } }));
}

// Pictures of link previews: the address changes with the picture.
async function picture(req) {
  const c = await caches.open(USER), old = await c.match(req);
  if (old) return old;
  const r = await fetch(req);
  if (r.ok && r.headers.get('Content-Type') === 'image/jpeg') await c.put(req, r.clone());
  return r;
}

addEventListener('fetch', e => {
  const url = new URL(e.request.url);
  if (e.request.method !== 'GET' || url.origin !== location.origin) return;
  if (url.pathname === '/custom.css') return e.respondWith(customCSS(url));
  if (/^\/previews\/[0-9a-f]+$/.test(url.pathname)) return e.respondWith(picture(e.request));
  const page = e.request.mode === 'navigate' && /^\/(due|checklists\/\d+|item\/\d+)?$/.test(url.pathname);
  const file = page ? '/' : url.pathname;
  if (page || url.pathname.startsWith('/static/')) e.respondWith(caches.open(SHELL).then(c => c.match(file)).then(r => r || fetch(e.request)));
});
