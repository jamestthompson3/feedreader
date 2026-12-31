/* Calm Reader Service Worker — App Shell + Offline Vault + iOS Range Audio */

const SHELL_CACHE = "calm-shell-__VERSION__";
const API_CACHE = "calm-api-v1";
const OFFLINE_CACHE = "calm-offline-v1";

const SHELL_ASSETS = [
  "/",
  "/manifest.webmanifest",
  "/static/styles.css",
  "/static/app.js?ui=garden",
  "/static/icons/icon-192.png",
  "/static/icons/icon-512.png",
  "/static/icons/apple-touch-icon.png",
];

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches.open(SHELL_CACHE).then((cache) => cache.addAll(SHELL_ASSETS))
  );
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  const keep = new Set([SHELL_CACHE, API_CACHE, OFFLINE_CACHE]);
  event.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(keys.filter((k) => !keep.has(k)).map((k) => caches.delete(k)))
    )
  );
  self.clients.claim();
});

self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;

  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;

  // 1. Offline-downloaded audio (with iOS Safari 206 Partial Content Range slicing)
  if (/^\/api\/posts\/\d+\/audio$/.test(url.pathname) && !url.searchParams.has("download")) {
    event.respondWith(handleAudioRequest(req, url.pathname));
    return;
  }

  // 2. Individual post JSON: prefer Offline Vault if offline, or update cache when online
  if (/^\/api\/posts\/\d+$/.test(url.pathname)) {
    event.respondWith(handlePostRequest(req, url.pathname));
    return;
  }

  // 3. Feed icons: cache-first
  if (/^\/api\/feeds\/\d+\/icon$/.test(url.pathname)) {
    event.respondWith(cacheFirst(req, API_CACHE));
    return;
  }

  // 4. Other read-only API views: network-first with cache fallback
  if (url.pathname.startsWith("/api/")) {
    event.respondWith(networkFirst(req, API_CACHE));
    return;
  }

  // Keep the initial HTML and its message keys paired with the installed client.
  if (SHELL_ASSETS.includes(url.pathname + url.search)) {
    event.respondWith(cacheFirst(req, SHELL_CACHE));
    return;
  }

  // Other assets: stale-while-revalidate
  event.respondWith(staleWhileRevalidate(req, SHELL_CACHE));
});

async function handleAudioRequest(request, pathname) {
  const offlineCache = await caches.open(OFFLINE_CACHE);
  const cached = await offlineCache.match(pathname);
  if (!cached) {
    return fetch(request);
  }

  const rangeHeader = request.headers.get("range");
  if (!rangeHeader) {
    return cached;
  }

  // Slice cached ArrayBuffer to satisfy Range requests (required for iOS Safari <audio>)
  const buf = await cached.arrayBuffer();
  const total = buf.byteLength;
  const match = /bytes=(\d+)-(\d*)/.exec(rangeHeader);
  if (!match) {
    return new Response(buf, {
      status: 200,
      headers: {
        "Content-Type": cached.headers.get("Content-Type") || "audio/mpeg",
        "Content-Length": String(total),
        "Accept-Ranges": "bytes",
      },
    });
  }

  const start = Math.min(Number(match[1]), total - 1);
  const end = match[2] ? Math.min(Number(match[2]), total - 1) : total - 1;
  const slice = buf.slice(start, end + 1);

  return new Response(slice, {
    status: 206,
    statusText: "Partial Content",
    headers: {
      "Content-Type": cached.headers.get("Content-Type") || "audio/mpeg",
      "Content-Range": `bytes ${start}-${end}/${total}`,
      "Content-Length": String(slice.byteLength),
      "Accept-Ranges": "bytes",
    },
  });
}

async function handlePostRequest(request, pathname) {
  try {
    const netResp = await fetch(request);
    if (netResp.ok) {
      const apiCache = await caches.open(API_CACHE);
      apiCache.put(pathname, netResp.clone());
    }
    return netResp;
  } catch {
    const offlineCache = await caches.open(OFFLINE_CACHE);
    const saved = await offlineCache.match(pathname);
    if (saved) return saved;
    const apiCache = await caches.open(API_CACHE);
    const cached = await apiCache.match(pathname);
    if (cached) return cached;
    return new Response(JSON.stringify({ code: "offline_post" }), {
      status: 503,
      headers: { "Content-Type": "application/json" },
    });
  }
}

async function networkFirst(request, cacheName) {
  const cache = await caches.open(cacheName);
  try {
    const resp = await fetch(request);
    if (resp.ok) {
      cache.put(request, resp.clone());
    }
    return resp;
  } catch {
    const cached = await cache.match(request);
    if (cached) return cached;
    return new Response(JSON.stringify({ code: "offline_data" }), {
      status: 503,
      headers: { "Content-Type": "application/json" },
    });
  }
}

async function cacheFirst(request, cacheName) {
  const cache = await caches.open(cacheName);
  const cached = await cache.match(request);
  if (cached) return cached;
  try {
    const resp = await fetch(request);
    if (resp.ok) cache.put(request, resp.clone());
    return resp;
  } catch {
    return new Response("", { status: 404 });
  }
}

async function staleWhileRevalidate(request, cacheName) {
  const cache = await caches.open(cacheName);
  const cached = await cache.match(request);
  const fetchPromise = fetch(request)
    .then((resp) => {
      if (resp.ok) cache.put(request, resp.clone());
      return resp;
    })
    .catch(() => null);
  return cached || (await fetchPromise) || new Response(null, { status: 503 });
}
