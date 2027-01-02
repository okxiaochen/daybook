// Keeps what is in progress readable without a connection: the page itself,
// the home page's data, and the briefs with their attachments. Online, every
// request still goes to the network first and behaves as it did without this;
// only when the network fails is the last copy handed back, marked so that
// the page can say it is showing a copy.
const CACHE = 'daybook-1';
const OFFLINE = 'X-Daybook-Offline';

// The page that is open when this is installed was loaded without it, so the
// page and what it is drawn with are fetched once more here to have a copy.
const SHELL = ['/', '/theme.css', '/favicon.png', '/apple-touch-icon.png'];
self.addEventListener('install', e => e.waitUntil(caches.open(CACHE)
  .then(cache => Promise.allSettled(SHELL.map(async path => {
    const res = await fetch(path);
    if (res.status === 200) await cache.put(path, res);
  })))
  .then(() => self.skipWaiting())));
self.addEventListener('activate', e => e.waitUntil(self.clients.claim()));

const kept = url => url.pathname === '/theme.css' || url.pathname === '/theme/scene' || url.pathname === '/favicon.png' || url.pathname === '/apple-touch-icon.png' ||
  url.pathname === '/api/days' || url.pathname === '/api/home' || url.pathname === '/api/briefs' || (url.pathname.startsWith('/api/briefs/') && !url.pathname.endsWith('.zip'));

async function marked(res) {
  const headers = new Headers(res.headers);
  headers.set(OFFLINE, '1');
  return new Response(await res.blob(), { status: res.status, statusText: res.statusText, headers });
}

self.addEventListener('fetch', e => {
  const req = e.request, url = new URL(req.url);
  if (req.method !== 'GET' || url.origin !== location.origin) return;
  // The addresses that all serve the one page, as serve.go lists them.
  const page = req.mode === 'navigate' && /^\/($|day\/|project\/|review\/|brief\/|board\/|boards\/|journal\/|(status|settings|search|analysis|inbox|boards|journal)$)/.test(url.pathname);
  // An attachment never changes under its id, so the copy is as good as the
  // file. One copy serves both ways of asking: to look at it, and to save it.
  if (url.pathname.startsWith('/api/attachments/')) {
    const asked = res => {
      if (!url.searchParams.has('download') || res.status !== 200) return res;
      const headers = new Headers(res.headers);
      headers.set('Content-Disposition', (headers.get('Content-Disposition') || 'attachment').replace(/^inline/, 'attachment'));
      return new Response(res.body, { status: res.status, statusText: res.statusText, headers });
    };
    e.respondWith(caches.open(CACHE).then(async cache => {
      const key = url.pathname;
      const hit = await cache.match(key);
      if (hit) return asked(hit);
      const res = await fetch(key);
      if (res.status === 200) cache.put(key, res.clone());
      return asked(res);
    }));
    return;
  }
  if (!page && !kept(url)) return;
  e.respondWith(caches.open(CACHE).then(async cache => {
    // Every page address serves the same page.
    const key = page ? '/' : url.pathname + url.search;
    try {
      const res = await fetch(req);
      if (res.status === 200) cache.put(key, res.clone());
      // Access taken back from this device: nothing stays behind on it.
      if (res.status === 401) await caches.delete(CACHE);
      return res;
    } catch (err) {
      const hit = await cache.match(key);
      if (!hit) throw err;
      return page ? hit : marked(hit);
    }
  }));
});
