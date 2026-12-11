// Service worker: makes Brick Tidy installable and lets the app shell open without
// network. App files are fetched network-first so updates show up immediately;
// API calls and photos are never cached.
const CACHE = "brick-tidy-v3";
const SHELL = [
  "./", "index.html", "app.js", "style.css", "icon.svg", "manifest.webmanifest",
  "theme/theme.css", "theme/theme-init.js", "theme/fonts/nunito-latin.woff2",
];

self.addEventListener("install", (event) => {
  event.waitUntil(caches.open(CACHE).then((cache) => cache.addAll(SHELL)).then(() => self.skipWaiting()));
});

self.addEventListener("activate", (event) => {
  event.waitUntil(caches.keys()
    .then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener("fetch", (event) => {
  const url = new URL(event.request.url);
  const isShell = event.request.method === "GET" && url.origin === self.location.origin
    && !url.pathname.startsWith("/api/") && !url.pathname.startsWith("/media/");
  if (!isShell) return;
  event.respondWith(
    fetch(event.request)
      .then((response) => {
        // Only a real answer: behind the family hub's gate an expired login answers 401 or a redirect to the hub,
        // which must not replace the copy the app opens with when offline
        if (response.ok) {
          const copy = response.clone();
          caches.open(CACHE).then((cache) => cache.put(event.request, copy));
        }
        return response;
      })
      .catch(() => caches.match(event.request).then((hit) => hit ?? caches.match("index.html"))),
  );
});
