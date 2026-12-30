(() => {
  "use strict";

  const OFFLINE_CACHE = "calm-offline-v1";
  const API_CACHE = "calm-api-v1";

  const state = {
    view: "menu", // 'menu' | 'saved' | 'shelf' | 'subscriptions' | 'settings' | 'blog'
    activeFeedId: null,
    activePost: null,
    audioPost: null,
    audioLastSavedAt: 0,
    audioSpeedIdx: 0,
    offlineIds: new Set(),
    bootstrap: null,
    bootstrapPromise: null,
    textBundle: new Map(), // post_id -> full post with content_html
    refreshTimer: null,
    readingSaveTimer: null,
    readingOpenedAt: 0,
    lastSavedSecondsAt: 0,
  };

  const AUDIO_SPEEDS = [1, 1.25, 1.5, 2];

  const $ = (sel) => document.querySelector(sel);
  const mainEl = $("#main-content");
  const refreshBanner = $("#refresh-banner");
  const offlineBanner = $("#offline-banner");
  const searchInput = $("#search-input");
  const searchResults = $("#search-results");
  const readerOverlay = $("#reader-overlay");
  const readerScroll = $("#reader-scroll");
  const footnotePopover = $("#footnote-popover");
  const toastEl = $("#toast");
  const audioBar = $("#audio-bar");
  const audioEl = $("#audio-el");

  // ---------- Helpers ----------

  async function api(path, opts = {}) {
    const res = await fetch(path, opts);
    if (!res.ok) {
      let msg = `Request failed (${res.status})`;
      try {
        const data = await res.json();
        if (data.detail) msg = data.detail;
      } catch {}
      throw new Error(msg);
    }
    return res.json();
  }

  function esc(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function relativeTime(iso) {
    if (!iso) return "never";
    const then = new Date(iso).getTime();
    if (Number.isNaN(then)) return "";
    const diffSec = Math.max(0, (Date.now() - then) / 1000);
    if (diffSec < 60) return "just now";
    if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`;
    if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
    const days = Math.floor(diffSec / 86400);
    if (days < 14) return `${days}d ago`;
    const d = new Date(then);
    const sameYear = d.getFullYear() === new Date().getFullYear();
    return d.toLocaleDateString(undefined, sameYear
      ? { month: "short", day: "numeric" }
      : { month: "short", day: "numeric", year: "numeric" });
  }

  function readTimeLabel(wordCount) {
    if (!wordCount || wordCount < 40) return "";
    const mins = Math.max(1, Math.round(wordCount / 230));
    return `${mins} min`;
  }

  function formatDuration(sec) {
    if (!sec || sec <= 0) return "";
    const h = Math.floor(sec / 3600);
    const m = Math.round((sec % 3600) / 60);
    if (h > 0) return `${h}h ${m}m`;
    return `${Math.max(1, m)}m`;
  }

  function truncate240(text) {
    const clean = String(text || "").replace(/\s+/g, " ").trim();
    if (!clean) return "";
    if (clean.length <= 240) return clean;
    return clean.slice(0, 240).replace(/\s+\S*$/, "").replace(/[.,;:\-–—]+$/, "") + "…";
  }

  const AVATAR_PALETTE = [
    "#b85d38", "#3e6b5c", "#4b5e8c", "#8c5368", "#7a633b",
    "#3d6d7a", "#6e5685", "#94523c", "#4c6e49", "#5c6473",
  ];

  function blogAvatarStyle(title) {
    let hash = 0;
    const s = String(title || "?");
    for (let i = 0; i < s.length; i++) hash = (hash * 31 + s.charCodeAt(i)) | 0;
    const bg = AVATAR_PALETTE[Math.abs(hash) % AVATAR_PALETTE.length];
    const words = s.replace(/[^a-zA-Z0-9\s]/g, " ").trim().split(/\s+/).filter(Boolean);
    const initials = words.length >= 2
      ? (words[0][0] + words[1][0]).toUpperCase()
      : s.slice(0, 2).toUpperCase();
    return { bg, initials };
  }

  function siteHandle(siteUrl, fallbackUrl) {
    const raw = siteUrl || fallbackUrl || "";
    try {
      const host = new URL(raw).hostname.replace(/^www\./, "");
      return `@${host}`;
    } catch {
      return "";
    }
  }

  const ICON_DISMISS = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M18 6L6 18M6 6l12 12"/></svg>`;
  const ICON_UNDO = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7v6h6"/><path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"/></svg>`;
  const ICON_BOOKMARK = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M19 21l-7-5-7 5V5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2z"/></svg>`;
  const ICON_BOOKMARK_FILLED = `<svg viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M19 21l-7-5-7 5V5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2z"/></svg>`;
  const ICON_MORE = `<svg viewBox="0 0 24 24" fill="currentColor"><circle cx="5" cy="12" r="1.8"/><circle cx="12" cy="12" r="1.8"/><circle cx="19" cy="12" r="1.8"/></svg>`;

  function renderTweetPost(post, opts = {}) {
    const {
      blogId = post.feed_id,
      blogTitle = post.feed_title || "",
      blogSiteUrl = post.feed_site_url || post.url || "",
      isThreadedChild = false,
      hasNextInThread = false,
      reason = "",
      filterPillsHtml = "",
      isFiltered = false,
    } = opts;

    const isDiscovery = Boolean(post.is_discovery);
    const postHost = siteHandle(post.url, "").replace(/^@/, "");
    const displayAuthor = isDiscovery && postHost ? postHost : blogTitle;
    const { bg, initials } = blogAvatarStyle(displayAuthor);
    const handle = isDiscovery ? "" : siteHandle(blogSiteUrl, post.url);
    const visited = post.opened_at ? "visited" : "";
    const snippet = truncate240(post.summary);
    const rt = readTimeLabel(post.word_count);
    const inProgress = post.read_progress >= 0.05 && post.read_progress < 0.90;
    const readMoreLabel = inProgress
      ? `Continue (${Math.round(post.read_progress * 100)}%)…`
      : "Read more…";

    const hasAudio = Boolean(post.audio_url);
    const isOffline = state.offlineIds.has(post.id);
    const durLabel = formatDuration(post.audio_duration);
    const listenLabel = inProgress
      ? `▶ Resume ${Math.round(post.read_progress * 100)}%`
      : "▶ Listen";

    const subscribeTarget = isDiscovery && post.url ? post.url : "";

    return `
      <article class="tweet-card ${visited} ${isFiltered ? "filtered" : ""} ${isDiscovery ? "is-discovery" : ""}">
        <div class="tweet-gutter">
          <button
            class="tweet-avatar ${isThreadedChild ? "tweet-avatar-sm" : ""}"
            style="background:${bg}"
            data-open-blog="${blogId}"
            title="${esc(blogTitle)}"
          >
            <span>${esc(initials)}</span>
            <img
              class="tweet-avatar-img"
              src="/api/feeds/${blogId}/icon"
              alt=""
              loading="lazy"
              onload="this.parentElement.classList.add('has-icon')"
              onerror="this.remove()"
            />
          </button>
          ${hasNextInThread ? `<div class="tweet-thread-line"></div>` : ""}
        </div>
        <div class="tweet-body">
          ${isDiscovery ? `
            <div class="discovery-banner-row">
              <span class="discovery-badge">✦ Suggested</span>
              <span class="discovery-source">via ${esc(post.discovery_source || blogTitle)}${reason ? ` · ${esc(reason)}` : ""}</span>
            </div>
          ` : ""}
          <div class="tweet-header">
            <button
              class="tweet-avatar tweet-mobile-avatar"
              style="background:${bg}"
              data-open-blog="${blogId}"
              title="${esc(blogTitle)}"
            >
              <span>${esc(initials)}</span>
              <img
                class="tweet-avatar-img"
                src="/api/feeds/${blogId}/icon"
                alt=""
                loading="lazy"
                onload="this.parentElement.classList.add('has-icon')"
                onerror="this.remove()"
              />
            </button>
            <button class="tweet-author" data-open-blog="${blogId}">${esc(displayAuthor)}</button>
            ${handle ? `<span class="tweet-handle">${esc(handle)}</span>` : ""}
            <span class="tweet-time">· ${relativeTime(post.published_at || post.fetched_at)}${durLabel ? ` · 🎧 ${durLabel}` : (rt ? ` · ${rt}` : "")}</span>
          </div>
          <div class="tweet-title" data-open-post="${post.id}">${esc(post.title)}</div>
          <p class="tweet-excerpt">
            ${snippet ? esc(snippet) : `<span class="muted-text">${hasAudio ? "Audio episode." : "No preview text available."}</span>`}
            <button class="read-more-link" data-open-post="${post.id}">${hasAudio ? "Show notes…" : readMoreLabel}</button>
          </p>
          ${post.tags && post.tags.length ? `<div class="tag-list">${post.tags.slice(0, 5).map((t) => `<span class="tag-pill">#${esc(t)}</span>`).join("")}</div>` : ""}
          ${filterPillsHtml ? `<div style="margin-bottom:6px;">${filterPillsHtml}</div>` : ""}
          <div class="tweet-actions">
            ${hasAudio ? `<button class="icon-action-btn listen-btn" data-play-audio="${post.id}" title="Play audio">${esc(listenLabel)}</button>` : ""}
            ${subscribeTarget ? `<button class="icon-action-btn subscribe-btn" data-quick-subscribe="${esc(subscribeTarget)}" title="Subscribe to this blog">+ Subscribe</button>` : ""}
            <button class="icon-action-btn dismiss-btn" data-dismiss-post="${post.id}" data-is-dismissed="${post.dismissed_at ? "1" : "0"}" aria-label="${post.dismissed_at ? "Restore post" : "Dismiss (not interested)"}" title="${post.dismissed_at ? "Restore post" : "Dismiss (not interested)"}">${post.dismissed_at ? ICON_UNDO : ICON_DISMISS}</button>
            <button class="icon-action-btn ${post.saved_at ? "active-save" : ""}" data-save-post="${post.id}" data-is-saved="${post.saved_at ? "1" : "0"}" aria-label="${post.saved_at ? "Remove from Saved" : "Save post"}" title="${post.saved_at ? "Remove from Saved" : "Save post"}">${post.saved_at ? ICON_BOOKMARK_FILLED : ICON_BOOKMARK}</button>
            ${post.dismissed_at ? `<span class="dismissed-tag">dismissed</span>` : ""}
            ${!isDiscovery && reason ? `<span class="tweet-reason-pill" style="margin-left:4px;">${esc(reason)}</span>` : ""}
            <div class="more-menu-wrap">
              <button class="icon-action-btn" data-more-toggle aria-label="More actions" title="More actions">${ICON_MORE}</button>
              <div class="more-menu hidden">
                <button class="more-menu-item ${isOffline ? "active-offline" : ""}" data-offline-post="${post.id}" data-has-audio="${hasAudio ? "1" : "0"}">${isOffline ? "✓ Remove offline copy" : (hasAudio ? "⬇ Download audio offline" : "⬇ Save offline")}</button>
                ${post.url ? `<a class="more-menu-item" href="${esc(post.url)}" target="_blank" rel="noopener noreferrer">↗ Open original</a>` : ""}
                <button class="more-menu-item" data-open-blog="${blogId}">View ${esc(blogTitle)}</button>
              </div>
            </div>
          </div>
        </div>
      </article>
    `;
  }

  let toastTimer = null;
  function showToast(msg, action = null) {
    toastEl.innerHTML = "";
    const span = document.createElement("span");
    span.textContent = msg;
    toastEl.appendChild(span);
    if (action && action.label && action.onClick) {
      const btn = document.createElement("button");
      btn.className = "toast-action";
      btn.textContent = action.label;
      btn.addEventListener("click", () => {
        toastEl.classList.add("hidden");
        action.onClick();
      });
      toastEl.appendChild(btn);
    }
    toastEl.classList.remove("hidden");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => toastEl.classList.add("hidden"), action ? 5000 : 2800);
  }

  function mountTagEditor(container, initialTags, onSave) {
    let tags = [...(initialTags || [])];
    const render = () => {
      container.innerHTML = `
        ${tags.map((t, idx) => `
          <span class="tag-pill">#${esc(t)}<button type="button" class="tag-pill-remove" data-rm-tag="${idx}" title="Remove tag">×</button></span>
        `).join("")}
        <input type="text" class="tag-input" placeholder="+ add tag" aria-label="Add tag" />
      `;
      container.querySelectorAll("[data-rm-tag]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          const idx = Number(btn.dataset.rmTag);
          tags = tags.filter((_, i) => i !== idx);
          tags = (await onSave(tags)) || tags;
          render();
        });
      });
      const input = container.querySelector(".tag-input");
      const commit = async () => {
        const raw = input.value.trim();
        if (!raw) return;
        const additions = raw.split(",").map((s) => s.trim().replace(/^#+/, "")).filter(Boolean);
        if (!additions.length) {
          input.value = "";
          return;
        }
        const existingLower = new Set(tags.map((t) => t.toLowerCase()));
        for (const a of additions) {
          if (!existingLower.has(a.toLowerCase())) {
            tags.push(a);
            existingLower.add(a.toLowerCase());
          }
        }
        input.value = "";
        tags = (await onSave(tags)) || tags;
        render();
        const nextInput = container.querySelector(".tag-input");
        if (nextInput) nextInput.focus();
      };
      input.addEventListener("keydown", (e) => {
        if (e.key === "Enter" || e.key === ",") {
          e.preventDefault();
          commit();
        }
      });
      input.addEventListener("blur", () => {
        if (input.value.trim()) commit();
      });
    };
    render();
  }

  function levelButtonsHtml(feedId, currentLevel) {
    const levels = [
      ["pinned", "Pinned"],
      ["regular", "Regular"],
      ["quiet", "Quiet"],
      ["bookmark", "Bookmark"],
      ["pool", "Pool"],
    ];
    return `<div class="level-segmented" data-feed-id="${feedId}">
      ${levels.map(([val, label]) =>
        `<button class="level-btn ${currentLevel === val ? "active" : ""}" data-level="${val}">${label}</button>`
      ).join("")}
    </div>`;
  }

  const THEMES = [
    { id: "paper", name: "Garden", bg: "#f7f9f7", surface: "#ffffff", accent: "#2c7a6b" },
    { id: "sepia", name: "Sepia", bg: "#f4ecd8", surface: "#fbf6e9", accent: "#2f6f5e" },
    { id: "eink", name: "E-Ink", bg: "#ffffff", surface: "#efefef", accent: "#111111" },
    { id: "eink-dark", name: "E-Ink Dark", bg: "#111111", surface: "#242424", accent: "#e5e5e5" },
    { id: "dusk", name: "Dusk", bg: "#141a19", surface: "#1c2422", accent: "#5fb3a1" },
    { id: "midnight", name: "Midnight", bg: "#0a0d0c", surface: "#121716", accent: "#57ad9c" },
  ];

  function applyTheme(themeId) {
    const valid = THEMES.find((t) => t.id === themeId) || THEMES[0];
    if (valid.id === "paper") {
      document.documentElement.removeAttribute("data-theme");
    } else {
      document.documentElement.setAttribute("data-theme", valid.id);
    }
    try {
      localStorage.setItem("calm-theme", valid.id);
    } catch {}
    const metaTheme = document.querySelector('meta[name="theme-color"]');
    if (metaTheme) metaTheme.setAttribute("content", valid.bg);
  }

  async function loadBootstrap(force = false) {
    if (state.bootstrap && !force) return state.bootstrap;
    if (state.bootstrapPromise && !force) return state.bootstrapPromise;
    state.bootstrapPromise = api("/api/bootstrap")
      .then((snap) => {
        state.bootstrap = snap;
        if (snap.settings && snap.settings.theme) {
          applyTheme(snap.settings.theme);
        }
        updateRefreshBanner(snap.refresh);
        scheduleTextPrecache(snap.visible_post_ids || []);
        return snap;
      })
      .finally(() => {
        state.bootstrapPromise = null;
      });
    return state.bootstrapPromise;
  }

  function syncBootstrapInBackground() {
    if (!navigator.onLine) return;
    loadBootstrap(true).catch(() => {});
  }

  async function evictPrecachedPost(postId) {
    state.textBundle.delete(postId);
    if (!("caches" in window)) return;
    try {
      const cache = await caches.open(API_CACHE);
      await cache.delete(`/api/posts/${postId}`);
    } catch {}
  }

  let precacheRunning = false;
  async function scheduleTextPrecache(ids) {
    if (precacheRunning || !navigator.onLine || !ids) return;
    const visibleSet = new Set(ids);

    // Prune stale / already-read articles from calm-api-v1 (leaves explicit calm-offline-v1 untouched)
    for (const cachedId of [...state.textBundle.keys()]) {
      if (!visibleSet.has(cachedId)) state.textBundle.delete(cachedId);
    }
    if ("caches" in window) {
      caches.open(API_CACHE).then(async (cache) => {
        const keys = await cache.keys();
        for (const req of keys) {
          const m = /\/api\/posts\/(\d+)$/.exec(new URL(req.url).pathname);
          if (m && !visibleSet.has(Number(m[1]))) {
            cache.delete(req).catch(() => {});
          }
        }
      }).catch(() => {});
    }

    const missing = ids.filter((id) => !state.textBundle.has(id));
    if (!missing.length) return;
    precacheRunning = true;
    try {
      const data = await api(`/api/offline/text-bundle?ids=${missing.join(",")}`);
      const cache = "caches" in window ? await caches.open(API_CACHE) : null;
      for (const post of data.posts || []) {
        state.textBundle.set(post.id, post);
        if (cache) {
          const resp = new Response(JSON.stringify({ post, suggestions: [] }), {
            headers: { "Content-Type": "application/json" },
          });
          cache.put(`/api/posts/${post.id}`, resp).catch(() => {});
        }
      }
    } catch {
      // Best-effort background precache
    } finally {
      precacheRunning = false;
    }
  }

  // ---------- Refresh polling ----------

  function updateRefreshBanner(refresh) {
    if (!refresh || !refresh.running) {
      refreshBanner.classList.add("hidden");
      if (state.refreshTimer) {
        clearInterval(state.refreshTimer);
        state.refreshTimer = null;
      }
      return;
    }
    const errPart = refresh.errors ? ` (${refresh.errors} unreachable)` : "";
    refreshBanner.textContent = `Fetching feeds… ${refresh.completed} / ${refresh.total}${errPart}`;
    refreshBanner.classList.remove("hidden");

    if (!state.refreshTimer) {
      state.refreshTimer = setInterval(async () => {
        try {
          const data = await api("/api/refresh/status");
          updateRefreshBanner(data.refresh);
          if (!data.refresh.running) {
            await loadBootstrap(true);
            renderCurrentView();
          }
        } catch {}
      }, 1000);
    }
  }

  // ---------- Views ----------

  function setActiveNav(view) {
    document.querySelectorAll(".nav-tab").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.view === view);
    });
  }

  function navigate(view, feedId = null) {
    state.view = view;
    state.activeFeedId = feedId;
    setActiveNav(view === "blog" ? "" : view);
    renderCurrentView();
    window.scrollTo({ top: 0 });
  }

  async function renderCurrentView() {
    mainEl.classList.toggle("wide", state.view === "shelf" || state.view === "subscriptions");
    try {
      if (state.view === "menu") await renderMenu();
      else if (state.view === "saved") await renderSaved();
      else if (state.view === "shelf") await renderShelf();
      else if (state.view === "chefs-choice") await renderChefsChoice();
      else if (state.view === "subscriptions") await renderSubscriptions();
      else if (state.view === "settings") await renderSettings();
      else if (state.view === "blog" && state.activeFeedId) await renderBlogDetail(state.activeFeedId);
    } catch (err) {
      mainEl.innerHTML = `<div class="empty-state"><h2>Something went wrong</h2><p>${esc(err.message)}</p></div>`;
    }
  }

  function renderEmptyState() {
    mainEl.innerHTML = `
      <div class="empty-state">
        <h2>A calm menu of blogs</h2>
        <p>No unread counts, no firehose dread. Import your existing OPML file or paste any blog URL to get started.</p>
        <div id="empty-dropzone" class="dropzone" style="margin-bottom: 16px;">
          Drop an <strong>.opml</strong> file here, or click to choose one
          <input type="file" id="empty-opml-input" accept=".opml,.xml,text/xml,application/xml" class="hidden" />
        </div>
        <form id="empty-url-form" class="add-url-form">
          <input type="text" id="empty-url-input" placeholder="Paste any blog or feed URL (e.g. dynomight.net)" />
          <button type="submit" class="btn btn-primary">Subscribe</button>
        </form>
        <p class="muted-text" style="margin-top: 12px; margin-bottom: 0;">
          You don't need to hunt for RSS URLs — pasting a normal blog homepage works automatically.
        </p>
      </div>
    `;
    wireOpmlDropzone($("#empty-dropzone"), $("#empty-opml-input"));
    $("#empty-url-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      await subscribeByUrl($("#empty-url-input"));
    });
  }

  function renderFeedModeBar(mode) {
    return `
      <div class="feed-mode-bar">
        <div class="feed-mode-toggle" role="tablist" aria-label="Feed order">
          <button class="feed-mode-btn ${mode === "chronological" ? "active" : ""}" data-feed-order="chronological">Chronological</button>
          <button class="feed-mode-btn ${mode === "chefs-choice" ? "active" : ""}" data-feed-order="chefs-choice">Chef's Choice</button>
        </div>
      </div>
    `;
  }

  function bindFeedModeToggle(root) {
    root.querySelectorAll("[data-feed-order]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const nextOrder = btn.dataset.feedOrder;
        if (state.bootstrap && state.bootstrap.settings) {
          state.bootstrap.settings.feed_order = nextOrder;
        }
        renderMenu();
        api("/api/settings", {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ feed_order: nextOrder }),
        }).catch(() => {});
      });
    });
  }

  // 1. Main Feed View — rendered instantaneously from server-assembled bootstrap snapshot
  async function renderMenu() {
    const snap = await loadBootstrap(false);
    updateRefreshBanner(snap.refresh);

    if (snap.total_feeds === 0) {
      renderEmptyState();
      return;
    }

    const feedOrder = (snap.settings && snap.settings.feed_order) || "chronological";

    let continueHtml = "";
    if (snap.continue_reading && snap.continue_reading.length) {
      continueHtml = `
        <div class="section-header">
          <h2 class="section-title">Continue</h2>
        </div>
        <div class="continue-strip">
          ${snap.continue_reading.map((p) => `
            <button class="continue-card" data-open-post="${p.id}">
              <div class="continue-blog">${esc(p.feed_title)} · ${Math.round(p.read_progress * 100)}%</div>
              <div class="continue-title">${esc(p.title)}</div>
              <div class="mini-progress"><span style="width:${Math.round(p.read_progress * 100)}%"></span></div>
            </button>
          `).join("")}
        </div>
      `;
    }

    if (feedOrder === "chefs-choice") {
      renderChefsChoice(continueHtml);
      return;
    }

    let html = renderFeedModeBar("chronological") + continueHtml;
    const chrono = snap.chronological || { pinned: [], regular: [], quiet: [] };

    const renderChronoGroup = (title, posts) => {
      if (!posts || !posts.length) return "";
      return `
        <div class="section-header">
          <h2 class="section-title">${esc(title)}</h2>
        </div>
        <div class="timeline">
          ${posts.map((post) => `
            <div class="timeline-group">
              ${renderTweetPost(post)}
            </div>
          `).join("")}
        </div>
      `;
    };

    html += renderChronoGroup("Pinned", chrono.pinned);
    html += renderChronoGroup("Recent", chrono.regular);
    html += renderChronoGroup("Quiet / Digest", chrono.quiet);

    const hasAnyUnread = (chrono.pinned.length + chrono.regular.length + chrono.quiet.length) > 0;
    if (!hasAnyUnread) {
      html += `<div class="empty-state"><h2>All caught up</h2><p>No unread posts right now. Refresh your feeds or browse any blog from the Shelf tab.</p></div>`;
    }

    mainEl.innerHTML = html;
    bindFeedModeToggle(mainEl);
    bindPostAndBlogClicks(mainEl);
  }

  // 1b. Saved & Offline Downloads View — instant from bootstrap + Cache Storage
  async function renderSaved() {
    const snap = await loadBootstrap(false).catch(() => null);
    const savedPosts = (snap && snap.saved) || [];
    const offlinePosts = await listOfflinePosts();

    if (!savedPosts.length && !offlinePosts.length) {
      mainEl.innerHTML = `
        <div class="empty-state">
          <h2>No saved or offline posts yet</h2>
          <p>Click <strong>Bookmark</strong> or <strong>••• → Save offline</strong> on any article or podcast — or sync your starred posts from Miniflux on the Subscriptions tab.</p>
        </div>
      `;
      return;
    }

    let html = "";
    if (offlinePosts.length) {
      html += `
        <div class="section-header">
          <h2 class="section-title">Downloaded for Offline (${offlinePosts.length})</h2>
          <span class="muted-text">Pinned in offline vault</span>
        </div>
        <div class="timeline" style="margin-bottom: 24px;">
          ${offlinePosts.map((p) => `<div class="timeline-group">${renderTweetPost(p)}</div>`).join("")}
        </div>
      `;
    }

    if (savedPosts.length) {
      html += `
        <div class="section-header">
          <h2 class="section-title">Saved Posts (${savedPosts.length})</h2>
        </div>
        <div class="timeline">
          ${savedPosts.map((p) => `<div class="timeline-group">${renderTweetPost(p)}</div>`).join("")}
        </div>
      `;
    }

    mainEl.innerHTML = html;
    bindPostAndBlogClicks(mainEl);
  }

  // 2. Shelf View — instant from bootstrap
  async function renderShelf() {
    const snap = await loadBootstrap(false);
    updateRefreshBanner(snap.refresh);

    if (snap.total_feeds === 0) {
      renderEmptyState();
      return;
    }

    mainEl.innerHTML = (snap.shelf || []).map((bucket) => `
      <div class="section-header">
        <h2 class="section-title">${esc(bucket.name)}</h2>
        <span class="muted-text">${bucket.feeds.length} blogs · alphabetical</span>
      </div>
      <div class="shelf-grid">
        ${bucket.feeds.map((f) => `
          <button class="shelf-item" data-open-blog="${f.id}">
            <span class="shelf-item-title">${esc(f.title)}</span>
            <span class="shelf-item-time">${f.last_published_at ? relativeTime(f.last_published_at) : "—"}</span>
          </button>
        `).join("")}
      </div>
    `).join("");

    bindPostAndBlogClicks(mainEl);
  }

  // 3. Chef's Choice View — instant from bootstrap
  async function renderChefsChoice(continueHtml = "") {
    const snap = await loadBootstrap(false);
    updateRefreshBanner(snap.refresh);

    if (snap.total_feeds === 0) {
      renderEmptyState();
      return;
    }

    const cc = snap.chefs_choice || { posts: [], discovery_posts: [], prolific_groups: [] };
    const prolificHtml = (cc.prolific_groups && cc.prolific_groups.length)
      ? `
        <div class="section-header">
          <h2 class="section-title">Grouped from High-Frequency Feeds</h2>
          <span class="muted-text">Bundled so prolific blogs don't take over</span>
        </div>
        <div class="prolific-groups">
          ${cc.prolific_groups.map((g) => {
            const { bg, initials } = blogAvatarStyle(g.feed_title);
            return `
              <section class="prolific-card">
                <div class="prolific-head">
                  <div class="prolific-head-left">
                    <button class="tweet-avatar prolific-avatar" style="background:${bg}" data-open-blog="${g.feed_id}">
                      <span>${esc(initials)}</span>
                      <img class="tweet-avatar-img" src="/api/feeds/${g.feed_id}/icon" alt="" loading="lazy" onload="this.parentElement.classList.add('has-icon')" onerror="this.remove()" />
                    </button>
                    <button class="tweet-author" data-open-blog="${g.feed_id}">${esc(g.feed_title)}</button>
                  </div>
                  <span class="muted-text">~${g.posts_per_week}/wk</span>
                </div>
                <div>
                  ${g.posts.map((p) => `
                    <div class="prolific-row" data-open-post="${p.id}">
                      <span class="prolific-row-title">${esc(p.title)}</span>
                      <span class="muted-text" style="white-space:nowrap;">${relativeTime(p.published_at || p.fetched_at)}</span>
                    </div>
                  `).join("")}
                </div>
              </section>
            `;
          }).join("")}
        </div>
      `
      : "";

    const discoveryPosts = cc.discovery_posts || [];
    const discBudget = Number((snap.settings && snap.settings.discovery_per_day) ?? 2);
    const discoveryHtml = discoveryPosts.length
      ? `
        <div class="section-header">
          <h2 class="section-title">Today's Discovery (${discoveryPosts.length} of ${discBudget})</h2>
          <span class="muted-text">Opt-in · bounded daily ration</span>
        </div>
        <div class="timeline" style="margin-bottom: 20px;">
          ${discoveryPosts.map((p) => `<div class="timeline-group">${renderTweetPost(p, { reason: p.pick_reason })}</div>`).join("")}
        </div>
      `
      : "";

    mainEl.innerHTML = `
      ${renderFeedModeBar("chefs-choice")}
      ${continueHtml}
      <div class="algo-explainer">
        <p>
          <strong>Chef's Choice</strong> is your personal RSS algorithm — a curated menu of posts you'll likely enjoy plus occasional pleasant surprises, not a chronological inbox to clear. High-frequency feeds are capped and grouped below so quieter blogs always have room to shine.
        </p>
        <button class="btn btn-sm" id="open-algo-settings">Tune algorithm ⚙</button>
      </div>
      ${discoveryHtml}
      <div class="timeline" id="chefs-choice-list">
        ${cc.posts.length
          ? cc.posts.map((p) => `<div class="timeline-group">${renderTweetPost(p, { reason: p.pick_reason })}</div>`).join("")
          : `<div class="empty-state" style="border:none; margin:0;"><h2>Nothing queued right now</h2><p>Read, save, or dismiss a few posts, or refresh your feeds.</p></div>`
        }
      </div>
      ${prolificHtml}
    `;

    $("#open-algo-settings").addEventListener("click", () => navigate("settings"));
    bindFeedModeToggle(mainEl);
    bindPostAndBlogClicks(mainEl);
  }

  // 3b. Bring-Your-Own-Algorithm & Settings View — instant from bootstrap
  async function renderSettings() {
    const snap = await loadBootstrap(false);
    const s = snap.settings || {};
    const engVal = Math.round(Number(s.engagement_slider || 0.55) * 100);
    const recVal = Math.round(Number(s.recency_weight || 0.45) * 100);
    const serVal = Math.round(Number(s.serendipity || 0.20) * 100);
    const maxPer = Number(s.max_per_blog || 2);
    const activeTheme = s.theme || localStorage.getItem("calm-theme") || "paper";
    const discPerDay = Number(s.discovery_per_day ?? 2);
    const interestTopics = s.interest_topics || "";
    const poolFeeds = snap.pool_feeds || [];
    const activePoolUrls = new Set(poolFeeds.map((f) => f.feed_url.toLowerCase()));
    const starterPools = [
      { title: "Lobsters", url: "https://lobste.rs/rss" },
      { title: "Hacker News (Best)", url: "https://hnrss.org/best" },
      { title: "Kagi Small Web", url: "https://kagi.com/api/v1/smallweb/feed/" },
      { title: "BearBlog Discover", url: "https://bearblog.dev/discover/feed/" },
    ];
    const lt = snap.learned_topics || { trained: false };

    const topicsHtml = lt.trained
      ? `
        <div class="topics-panel">
          <div style="display:flex; justify-content:space-between; align-items:baseline; gap:8px; flex-wrap:wrap;">
            <span class="slider-title">Learned Content Profile</span>
            <span class="muted-text">${lt.positive_docs} read/saved/★ · ${lt.negative_docs} dismissed</span>
          </div>
          <p class="muted-text" style="margin: 6px 0 8px;">
            Trained locally from your titles, tags, and excerpts (excluding blog identity, so dismissing one topic on a blog never penalizes the rest of that blog).
          </p>
          ${lt.interested.length ? `
            <div class="topics-row">
              <span class="muted-text">Interested in:</span>
              ${lt.interested.map((t) => `<span class="topic-chip topic-chip-pos">${esc(t)}</span>`).join("")}
            </div>
          ` : ""}
          ${lt.dismissed.length ? `
            <div class="topics-row">
              <span class="muted-text">Tends to dismiss:</span>
              ${lt.dismissed.map((t) => `<span class="topic-chip topic-chip-neg">${esc(t)}</span>`).join("")}
            </div>
          ` : ""}
        </div>
      `
      : `
        <div class="topics-panel muted-text">
          <strong>Content classifier warming up:</strong> read, save, or ★ at least 2 posts and dismiss at least 2 posts to start learning topic-level preferences (currently ${lt.positive_docs || 0} positive, ${lt.negative_docs || 0} dismissed).
        </div>
      `;

    mainEl.innerHTML = `
      <div class="section-header">
        <h2 class="section-title">Appearance & Algorithm</h2>
        <button class="btn btn-subtle btn-sm" id="settings-back-btn">← Back to Feed</button>
      </div>

      <div class="slider-panel">
        <div class="slider-title">Color Scheme</div>
        <div class="theme-grid">
          ${THEMES.map((t) => `
            <button class="theme-swatch-btn ${activeTheme === t.id ? "active" : ""}" data-theme-pick="${t.id}">
              <div class="theme-dots">
                <span class="theme-dot" style="background:${t.bg}"></span>
                <span class="theme-dot" style="background:${t.surface}"></span>
                <span class="theme-dot" style="background:${t.accent}"></span>
              </div>
              <span>${esc(t.name)}</span>
            </button>
          `).join("")}
        </div>
      </div>

      <div class="section-header">
        <h2 class="section-title">Bring Your Own Algorithm</h2>
      </div>

      <div class="preset-grid">
        <button class="preset-btn" data-preset="balanced">
          <div class="preset-name">Balanced Menu</div>
          <div class="preset-desc">Mix of reading habits, ratings, freshness, and light surprises</div>
        </button>
        <button class="preset-btn" data-preset="surprises">
          <div class="preset-name">Deep Cuts & Surprises</div>
          <div class="preset-desc">Boosts quiet, under-read blogs and timeless topics</div>
        </button>
        <button class="preset-btn" data-preset="fresh">
          <div class="preset-name">Fresh Favorites</div>
          <div class="preset-desc">Recent posts from topics and writers you reliably read</div>
        </button>
        <button class="preset-btn" data-preset="explicit">
          <div class="preset-name">Pure Explicit</div>
          <div class="preset-desc">Only trusts your explicit ★ / ☹ ratings and saves</div>
        </button>
      </div>

      <div class="slider-panel">
        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">Signal Blend (Engagement Slider)</span>
            <span class="muted-text" id="set-eng-val">${100 - engVal}% explicit ★/☹ · ${engVal}% reading behavior</span>
          </div>
          <input type="range" id="set-eng" min="0" max="100" value="${engVal}" />
          <div class="slider-labels">
            <span>Explicit ratings & saves</span>
            <span>Balanced</span>
            <span>Implicit reading depth</span>
          </div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">Freshness vs. Evergreen</span>
            <span class="muted-text" id="set-rec-val">${recVal}% freshness weight</span>
          </div>
          <input type="range" id="set-rec" min="0" max="100" value="${recVal}" />
          <div class="slider-labels">
            <span>Evergreen / topic-first</span>
            <span>Balanced</span>
            <span>Newest posts first</span>
          </div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">Serendipity (Pleasant Surprises)</span>
            <span class="muted-text" id="set-ser-val">${serVal}% surprise boost</span>
          </div>
          <input type="range" id="set-ser" min="0" max="60" value="${serVal}" />
          <div class="slider-labels">
            <span>Stick to known favorites</span>
            <span>Occasional wildcard</span>
            <span>Explore quiet blogs</span>
          </div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">Max main picks per blog</span>
            <div class="level-segmented" id="set-max-per">
              ${[1, 2, 3].map((n) => `<button class="level-btn ${maxPer === n ? "active" : ""}" data-max-n="${n}">${n}</button>`).join("")}
            </div>
          </div>
          <div class="muted-text">High-frequency blogs (3+/wk) are always capped at 1 main pick and grouped cleanly below.</div>
        </div>
      </div>

      <div class="slider-panel">
        <div class="slider-header">
          <span class="slider-title">Opt-In Discovery (Bounded Daily Ration)</span>
          <div class="level-segmented" id="set-disc-budget">
            ${[0, 1, 2, 3].map((n) => `<button class="level-btn ${discPerDay === n ? "active" : ""}" data-disc-n="${n}">${n === 0 ? "Off" : `${n}/day`}</button>`).join("")}
          </div>
        </div>
        <p class="muted-text" style="margin: 0 0 12px;">
          Discovery Pools are polled quietly in the background and never clutter your main feed. Your classifier picks at most ${discPerDay || "0"} standout articles per day and marks them clearly as <strong>✦ Suggested</strong>.
        </p>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">Interest Topics (Scour-style)</span>
          </div>
          <form id="interest-topics-form" class="add-url-form" style="margin-top:6px;">
            <input type="text" id="interest-topics-input" value="${esc(interestTopics)}" placeholder="e.g. sqlite indexes, handmade bikes, compilers, urban history" />
            <button type="submit" class="btn btn-sm btn-primary">Save</button>
          </form>
        </div>

        <div class="algo-control">
          <div class="slider-title" style="margin-bottom:4px;">Starter Discovery Pools (1-click opt-in)</div>
          <div class="pool-starter-grid">
            ${starterPools.map((sp) => {
              const added = activePoolUrls.has(sp.url.toLowerCase());
              return `<button class="btn btn-sm ${added ? "active-offline" : ""}" data-add-pool="${esc(sp.url)}" ${added ? "disabled" : ""}>${added ? `✓ ${esc(sp.title)}` : `+ ${esc(sp.title)}`}</button>`;
            }).join("")}
          </div>
          <form id="custom-pool-form" class="add-url-form">
            <input type="text" id="custom-pool-input" placeholder="e.g. r/bikepacking, Scour RSS, arXiv URL…" />
            <button type="submit" class="btn btn-sm">Add Pool</button>
          </form>
          ${poolFeeds.length ? `
            <div class="rule-pills" style="margin-top:10px;">
              ${poolFeeds.map((pf) => `
                <button class="rule-pill" data-remove-pool="${pf.id}" title="Click to remove this Discovery Pool">
                  <span>Pool: ${esc(pf.title)}</span> <strong>×</strong>
                </button>
              `).join("")}
            </div>
          ` : ""}
        </div>
      </div>

      ${topicsHtml}
    `;

    $("#settings-back-btn").addEventListener("click", () => navigate("menu"));

    mainEl.querySelectorAll("[data-theme-pick]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const nextTheme = btn.dataset.themePick;
        applyTheme(nextTheme);
        mainEl.querySelectorAll("[data-theme-pick]").forEach((b) => b.classList.toggle("active", b === btn));
        await saveAlgo({ theme: nextTheme });
      });
    });

    const saveAlgo = async (patch) => {
      await api("/api/settings", {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(patch),
      });
      await loadBootstrap(true);
    };

    const presets = {
      balanced: { engagement_slider: 0.55, recency_weight: 0.45, serendipity: 0.20, max_per_blog: 2 },
      surprises: { engagement_slider: 0.50, recency_weight: 0.20, serendipity: 0.50, max_per_blog: 1 },
      fresh: { engagement_slider: 0.70, recency_weight: 0.80, serendipity: 0.05, max_per_blog: 2 },
      explicit: { engagement_slider: 0.0, recency_weight: 0.40, serendipity: 0.15, max_per_blog: 2 },
    };

    mainEl.querySelectorAll("[data-preset]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await saveAlgo(presets[btn.dataset.preset]);
        showToast(`Applied "${btn.querySelector(".preset-name").textContent}" preset`);
        renderSettings();
      });
    });

    let debounce = null;
    const wireSlider = (id, labelId, fmt, key) => {
      const el = $(id);
      el.addEventListener("input", () => {
        const v = Number(el.value);
        $(labelId).textContent = fmt(v);
        clearTimeout(debounce);
        debounce = setTimeout(() => saveAlgo({ [key]: v / 100 }), 180);
      });
    };

    wireSlider("#set-eng", "#set-eng-val", (v) => `${100 - v}% explicit ★/☹ · ${v}% reading behavior`, "engagement_slider");
    wireSlider("#set-rec", "#set-rec-val", (v) => `${v}% freshness weight`, "recency_weight");
    wireSlider("#set-ser", "#set-ser-val", (v) => `${v}% surprise boost`, "serendipity");

    mainEl.querySelectorAll("[data-max-n]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const n = Number(btn.dataset.maxN);
        await saveAlgo({ max_per_blog: n });
        mainEl.querySelectorAll("[data-max-n]").forEach((b) => b.classList.toggle("active", b === btn));
        showToast(`Max ${n} pick${n > 1 ? "s" : ""} per blog`);
      });
    });

    mainEl.querySelectorAll("[data-disc-n]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const n = Number(btn.dataset.discN);
        await saveAlgo({ discovery_per_day: n });
        mainEl.querySelectorAll("[data-disc-n]").forEach((b) => b.classList.toggle("active", b === btn));
        showToast(n === 0 ? "Discovery turned off" : `Discovery set to ${n}/day`);
      });
    });

    $("#interest-topics-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      await saveAlgo({ interest_topics: $("#interest-topics-input").value.trim() });
      showToast("Interest topics saved");
      renderSettings();
    });

    const addPoolUrl = async (url) => {
      showToast("Adding Discovery Pool & fetching…");
      try {
        const resp = await api("/api/feeds", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ url, level: "pool" }),
        });
        showToast(`Added Discovery Pool: ${resp.feed.title}`);
        await loadBootstrap(true);
        renderSettings();
      } catch (err) {
        showToast(err.message);
      }
    };

    mainEl.querySelectorAll("[data-add-pool]").forEach((btn) => {
      btn.addEventListener("click", () => addPoolUrl(btn.dataset.addPool));
    });

    $("#custom-pool-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const url = $("#custom-pool-input").value.trim();
      if (!url) return;
      $("#custom-pool-input").value = "";
      await addPoolUrl(url);
    });

    mainEl.querySelectorAll("[data-remove-pool]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await api(`/api/feeds/${Number(btn.dataset.removePool)}`, { method: "DELETE" });
        showToast("Discovery Pool removed");
        await loadBootstrap(true);
        renderSettings();
      });
    });
  }

  // 4. Subscriptions Screen — instant from bootstrap
  async function renderSubscriptions() {
    const snap = await loadBootstrap(false);
    const data = { feeds: snap.feeds || [], refresh: snap.refresh };
    const mfConfig = snap.miniflux || { configured: false, url: "", push_read_state: false };
    updateRefreshBanner(data.refresh);

    mainEl.innerHTML = `
      <div class="sub-tools">
        <div class="tool-card">
          <h3>Import / Export OPML</h3>
          <p>Bring your existing subscriptions from any feed reader. Folder names are preserved.</p>
          <div id="sub-dropzone" class="dropzone">
            Drop an <strong>.opml</strong> file here, or click to choose
            <input type="file" id="sub-opml-input" accept=".opml,.xml,text/xml,application/xml" class="hidden" />
          </div>
          <div style="margin-top: 10px; display: flex; justify-content: flex-end;">
            <a href="/api/opml/export" class="btn btn-sm">Export OPML ↓</a>
          </div>
        </div>

        <div class="tool-card">
          <h3>Subscribe to a blog</h3>
          <p>Paste a blog homepage or RSS/Atom URL. Autodiscovery finds the feed automatically.</p>
          <form id="sub-url-form" class="add-url-form">
            <input type="text" id="sub-url-input" placeholder="https://dynomight.net" />
            <button type="submit" class="btn btn-primary">Add</button>
          </form>
        </div>
      </div>

      <div class="tool-card" style="margin-bottom: 20px;">
        <div style="display:flex; justify-content:space-between; align-items:baseline; gap:10px; flex-wrap:wrap;">
          <h3>Sync read/unread from Miniflux</h3>
          ${mfConfig.configured ? `<button id="mf-clear-btn" class="btn btn-subtle btn-sm">Disconnect</button>` : ""}
        </div>
        <p>Pull read/unread status (and ★ starred posts) from your Miniflux instance using an API key (Settings → API Keys).</p>
        <form id="mf-sync-form" style="display:flex; flex-direction:column; gap:10px;">
          <div style="display:flex; gap:8px; flex-wrap:wrap;">
            <input type="text" id="mf-url" placeholder="https://miniflux.example.com" value="${esc(mfConfig.url || "")}" style="flex:1; min-width:220px; padding:7px 10px; border:1px solid var(--border); border-radius:7px; font:inherit; font-size:13.5px;" />
            <input type="password" id="mf-key" placeholder="${mfConfig.configured ? "Saved API key (leave blank to reuse)" : "Miniflux API Key (X-Auth-Token)"}" style="flex:1; min-width:220px; padding:7px 10px; border:1px solid var(--border); border-radius:7px; font:inherit; font-size:13.5px;" />
            <button type="submit" id="mf-sync-btn" class="btn btn-primary">Sync now</button>
          </div>
          <div style="display:flex; gap:18px; flex-wrap:wrap; font-size:13px; color:var(--ink-secondary);">
            <label style="display:flex; align-items:center; gap:6px; cursor:pointer;">
              <input type="checkbox" id="mf-push" ${mfConfig.push_read_state ? "checked" : ""} />
              Also mark posts read in Miniflux when opened here
            </label>
            <label style="display:flex; align-items:center; gap:6px; cursor:pointer;">
              <input type="checkbox" id="mf-import-feeds" />
              Import any missing feeds from Miniflux
            </label>
          </div>
        </form>
        <div id="mf-sync-result" class="muted-text" style="margin-top:8px;"></div>
      </div>

      <div class="section-header">
        <h2 class="section-title">All Subscriptions (${data.feeds.length})</h2>
        <span class="muted-text">Adjust subscription levels without unsubscribing</span>
      </div>

      <div class="sub-table">
        ${data.feeds.length
          ? data.feeds.map((f) => `
              <div class="sub-row">
                <div class="sub-row-info">
                  <div class="sub-row-title" data-open-blog="${f.id}">${esc(f.title)}</div>
                  <div class="sub-row-meta">
                    ${f.folder ? `${esc(f.folder)} · ` : ""}Last published ${f.last_published_at ? relativeTime(f.last_published_at) : "never"}
                    ${f.rule_count ? ` · ${f.rule_count} filter rule${f.rule_count > 1 ? "s" : ""}` : ""}
                    ${f.fetch_error ? ` · <span style="color:#a1342a;">${esc(f.fetch_error)}</span>` : ""}
                  </div>
                  ${f.tags && f.tags.length ? `<div class="tag-list" style="margin-top:5px; margin-bottom:0;">${f.tags.map((t) => `<span class="tag-pill">#${esc(t)}</span>`).join("")}</div>` : ""}
                </div>
                <div style="display:flex; align-items:center; gap:8px;">
                  ${levelButtonsHtml(f.id, f.level)}
                  <button class="btn btn-subtle btn-sm btn-danger" data-delete-feed="${f.id}" title="Remove subscription">×</button>
                </div>
              </div>
            `).join("")
          : `<div style="padding: 20px; text-align:center;" class="muted-text">No subscriptions yet.</div>`
        }
      </div>
    `;

    wireOpmlDropzone($("#sub-dropzone"), $("#sub-opml-input"));
    $("#sub-url-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      await subscribeByUrl($("#sub-url-input"));
    });

    $("#mf-sync-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const btn = $("#mf-sync-btn");
      const resultEl = $("#mf-sync-result");
      btn.disabled = true;
      resultEl.textContent = "Syncing with Miniflux…";
      try {
        const body = {
          url: $("#mf-url").value.trim() || null,
          api_key: $("#mf-key").value.trim() || null,
          save_config: true,
          push_read_state: $("#mf-push").checked,
          import_missing_feeds: $("#mf-import-feeds").checked,
        };
        const resp = await api("/api/miniflux/sync", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        });
        const r = resp.result;
        const msg = `Synced ${r.posts_matched} posts across ${r.feeds_matched} feeds (${r.marked_read} marked read, ${r.marked_unread} marked unread, ${r.starred_synced} ★ starred${r.feeds_imported ? `, ${r.feeds_imported} feeds imported` : ""}).`;
        resultEl.textContent = msg;
        showToast("Miniflux sync complete");
        syncBootstrapInBackground();
      } catch (err) {
        resultEl.textContent = err.message;
        showToast(err.message);
      } finally {
        btn.disabled = false;
      }
    });

    const clearBtn = $("#mf-clear-btn");
    if (clearBtn) {
      clearBtn.addEventListener("click", async () => {
        await api("/api/miniflux/config", { method: "DELETE" });
        showToast("Miniflux disconnected");
        await loadBootstrap(true);
        renderSubscriptions();
      });
    }

    bindPostAndBlogClicks(mainEl);
    bindLevelButtons(mainEl);

    mainEl.querySelectorAll("[data-delete-feed]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const fid = Number(btn.dataset.deleteFeed);
        if (!confirm("Remove this blog and its saved posts?")) return;
        await api(`/api/feeds/${fid}`, { method: "DELETE" });
        showToast("Subscription removed");
        await loadBootstrap(true);
        renderSubscriptions();
      });
    });
  }

  // 5. Per-Blog Screen (all posts + transparent filtered posts + instant rule builder + suggestions)
  async function renderBlogDetail(feedId) {
    const data = await api(`/api/feeds/${feedId}`);
    const { feed, posts, rules, suggestions } = data;

    const suggestionsHtml = suggestions.map((s) => `
      <div class="suggestion-banner">
        <span>${esc(s.message)}</span>
        <div style="display:flex; gap:6px;">
          <button class="btn btn-primary btn-sm" data-accept-sugg='${esc(JSON.stringify(s))}'>Filter those</button>
          <button class="btn btn-sm" data-dismiss-sugg="${esc(s.signature)}">Dismiss</button>
        </div>
      </div>
    `).join("");

    mainEl.innerHTML = `
      <div style="margin-bottom: 12px;">
        <button class="btn btn-subtle btn-sm" id="back-to-menu">← Back to Menu</button>
      </div>

      ${suggestionsHtml}

      <div class="blog-detail-head">
        <div class="blog-detail-top">
          <div>
            <h1 class="blog-detail-title">${esc(feed.title)}</h1>
            <div class="muted-text">
              Last published ${feed.last_published_at ? relativeTime(feed.last_published_at) : "never"}
              ${feed.site_url ? ` · <a href="${esc(feed.site_url)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent);">Visit site ↗</a>` : ""}
            </div>
            <div id="blog-tags-slot" class="tag-editor" style="margin-top: 10px;"></div>
          </div>
          ${levelButtonsHtml(feed.id, feed.level)}
        </div>

        <div class="rules-box">
          <div class="section-title" style="margin-bottom: 4px;">Filter Rules (instant preview below)</div>
          <form id="rule-form" class="rule-form">
            <span class="muted-text">Hide posts where</span>
            <select id="rule-field">
              <option value="title">Title</option>
              <option value="word_count">Word count</option>
              <option value="tag">Tag</option>
              <option value="author">Author</option>
            </select>
            <select id="rule-op">
              <option value="contains">contains</option>
              <option value="not_contains">doesn't contain</option>
            </select>
            <input type="text" id="rule-val" placeholder='e.g. Open Thread' required />
            <button type="submit" class="btn btn-sm">Add rule</button>
          </form>
          ${rules.length ? `
            <div class="rule-pills">
              ${rules.map((r) => `
                <button class="rule-pill" data-delete-rule="${r.id}" title="Click to remove filter">
                  <span>${esc(r.label)}</span> <strong>×</strong>
                </button>
              `).join("")}
            </div>
          ` : ""}
        </div>
      </div>

      <div class="timeline">
        ${posts.length
          ? posts.map((p) => {
              const isFiltered = p.matched_rules && p.matched_rules.length > 0;
              const filterPills = isFiltered
                ? p.matched_rules.map((mr) =>
                    `<button class="rule-pill" data-delete-rule="${mr.id}" title="Click to remove this filter">filtered: ${esc(mr.label)} ×</button>`
                  ).join(" ")
                : "";
              return `<div class="timeline-group">${renderTweetPost(p, {
                blogId: feed.id,
                blogTitle: feed.title,
                blogSiteUrl: feed.site_url,
                isFiltered,
                filterPillsHtml: filterPills,
              })}</div>`;
            }).join("")
          : `<div class="muted-text" style="padding: 18px;">No posts fetched for this blog yet.</div>`
        }
      </div>
    `;

    $("#back-to-menu").addEventListener("click", () => navigate("menu"));
    mountTagEditor($("#blog-tags-slot"), feed.tags || [], async (nextTags) => {
      const resp = await api(`/api/feeds/${feedId}`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ tags: nextTags }),
      });
      return resp.feed.tags;
    });
    bindLevelButtons(mainEl);
    bindPostAndBlogClicks(mainEl);

    // Dynamic operator options for word_count vs text fields
    const fieldSel = $("#rule-field");
    const opSel = $("#rule-op");
    const valInput = $("#rule-val");
    fieldSel.addEventListener("change", () => {
      if (fieldSel.value === "word_count") {
        opSel.innerHTML = `<option value="lt">less than</option><option value="gt">more than</option>`;
        valInput.type = "number";
        valInput.placeholder = "e.g. 500";
      } else {
        opSel.innerHTML = `<option value="contains">contains</option><option value="not_contains">doesn't contain</option>`;
        valInput.type = "text";
        valInput.placeholder = 'e.g. Open Thread';
      }
    });

    $("#rule-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      try {
        await api(`/api/feeds/${feedId}/rules`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            field: fieldSel.value,
            operator: opSel.value,
            value: valInput.value.trim(),
          }),
        });
        renderBlogDetail(feedId);
      } catch (err) {
        showToast(err.message);
      }
    });

    mainEl.querySelectorAll("[data-delete-rule]").forEach((btn) => {
      btn.addEventListener("click", async (e) => {
        e.stopPropagation();
        await api(`/api/rules/${Number(btn.dataset.deleteRule)}`, { method: "DELETE" });
        renderBlogDetail(feedId);
      });
    });

    mainEl.querySelectorAll("[data-accept-sugg]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const s = JSON.parse(btn.dataset.acceptSugg);
        await api(`/api/feeds/${feedId}/rules`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ field: s.field, operator: s.operator, value: s.value }),
        });
        showToast("Filter rule added");
        renderBlogDetail(feedId);
      });
    });

    mainEl.querySelectorAll("[data-dismiss-sugg]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await api(`/api/feeds/${feedId}/suggestions/dismiss`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ signature: btn.dataset.dismissSugg }),
        });
        renderBlogDetail(feedId);
      });
    });
  }

  // ---------- Reader & Footnotes & Reading Position ----------

  async function openPost(postId) {
    hideFootnote();
    let post = state.textBundle.get(postId) || null;
    let suggestions = [];
    if (post) {
      // Instant 0ms open from precached text bundle; quietly mark opened on server in background
      if (navigator.onLine) {
        api(`/api/posts/${postId}`)
          .then((d) => {
            if (d && d.post) state.textBundle.set(postId, d.post);
            if (state.activePost && state.activePost.id === postId && d && d.suggestions) {
              renderReaderSuggestions(d.suggestions);
            }
          })
          .catch(() => {});
      }
    } else {
      const data = await api(`/api/posts/${postId}`);
      post = data.post;
      suggestions = data.suggestions || [];
      state.textBundle.set(postId, post);
    }
    state.activePost = post;
    state.readingOpenedAt = Date.now();
    state.lastSavedSecondsAt = Date.now();

    const postHost = siteHandle(post.url, "").replace(/^@/, "");
    $("#reader-blog-btn").textContent = post.feed_level === "pool" && postHost
      ? `${postHost} (via ${post.feed_title})`
      : post.feed_title;
    $("#reader-title").textContent = post.title;
    const rt = readTimeLabel(post.word_count);
    $("#reader-meta-pill").textContent = [
      rt,
      post.word_count ? `${post.word_count.toLocaleString()} words` : "",
    ].filter(Boolean).join(" · ");

    const bylineParts = [
      postHost && post.feed_level === "pool" ? postHost : "",
      post.author ? `By ${post.author}` : "",
      post.published_at ? new Date(post.published_at).toLocaleDateString(undefined, { year: "numeric", month: "long", day: "numeric" }) : "",
    ].filter(Boolean);
    $("#reader-byline").textContent = bylineParts.join(" · ");
    mountTagEditor($("#reader-tags-slot"), post.tags || [], async (nextTags) => {
      const resp = await api(`/api/posts/${post.id}/tags`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ tags: nextTags }),
      });
      if (state.activePost && state.activePost.id === post.id) {
        state.activePost.tags = resp.post.tags;
      }
      return resp.post.tags;
    });

    const origLink = $("#reader-original");
    if (post.url) {
      origLink.href = post.url;
      origLink.classList.remove("hidden");
    } else {
      origLink.classList.add("hidden");
    }

    $("#reader-body").innerHTML = post.content_html || `<p class="muted-text">This feed only provided a link. <a href="${esc(post.url)}" target="_blank" rel="noopener noreferrer">Open original post ↗</a></p>`;
    updateRatingButtons(post.rating);
    updateReaderSaveButton(Boolean(post.saved_at));
    updateReaderOfflineButton(state.offlineIds.has(post.id));
    $("#reader-listen").classList.toggle("hidden", !post.audio_url);
    const subBtn = $("#reader-subscribe");
    const canSubscribe = post.feed_level === "pool" && Boolean(post.url);
    subBtn.classList.toggle("hidden", !canSubscribe);
    subBtn.disabled = false;
    subBtn.textContent = "+ Subscribe";
    renderReaderSuggestions(suggestions);
    enhanceFootnotes($("#reader-body"));

    // For summary-only feeds (like Kagi Small Web, Lobsters, HN), automatically pull full article text
    const isShortStub = (post.word_count || 0) < 120 && post.url && post.audio_mime !== "audio/youtube";
    if (isShortStub && navigator.onLine) {
      const loadingNote = document.createElement("p");
      loadingNote.className = "muted-text";
      loadingNote.textContent = `Loading full article from ${postHost || "original site"}…`;
      $("#reader-body").appendChild(loadingNote);

      api(`/api/posts/${post.id}/fetch-full`, { method: "POST" })
        .then((res) => {
          if (!state.activePost || state.activePost.id !== post.id) return;
          loadingNote.remove();
          if (res.fetched && res.post && res.post.content_html) {
            state.activePost = res.post;
            $("#reader-body").innerHTML = res.post.content_html;
            const newRt = readTimeLabel(res.post.word_count);
            $("#reader-meta-pill").textContent = [
              newRt,
              res.post.word_count ? `${res.post.word_count.toLocaleString()} words` : "",
            ].filter(Boolean).join(" · ");
            enhanceFootnotes($("#reader-body"));
          }
        })
        .catch(() => {
          loadingNote.textContent = "Summary-only feed — use Original ↗ above to read on the site.";
        });
    }

    readerOverlay.classList.remove("hidden");
    document.body.style.overflow = "hidden";

    // Restore saved scroll position!
    requestAnimationFrame(() => {
      const maxScroll = Math.max(0, readerScroll.scrollHeight - readerScroll.clientHeight);
      const savedRatio = Number(post.read_progress || 0);
      readerScroll.scrollTop = savedRatio > 0.02 && savedRatio < 0.98 ? savedRatio * maxScroll : 0;
      updateReaderProgressBar();
    });
  }

  function closeReader() {
    if (!state.activePost) return;
    const closedId = state.activePost.id;
    const finished = currentScrollRatio() >= 0.85;
    flushReadingState(true);
    if (finished && !state.activePost.saved_at) {
      evictPrecachedPost(closedId);
    }
    hideFootnote();
    readerOverlay.classList.add("hidden");
    document.body.style.overflow = "";
    state.activePost = null;
    loadBootstrap(true).then(() => renderCurrentView()).catch(() => renderCurrentView());
  }

  function updateRatingButtons(rating) {
    $("#rate-like").classList.toggle("active-like", rating === 1);
    $("#rate-dislike").classList.toggle("active-dislike", rating === -1);
  }

  function updateReaderSaveButton(isSaved) {
    const btn = $("#reader-save");
    btn.classList.toggle("active-save", isSaved);
    btn.textContent = isSaved ? "🔖 Saved" : "🔖 Save";
  }

  function updateReaderOfflineButton(isOffline) {
    const btn = $("#reader-offline");
    btn.classList.toggle("active-offline", isOffline);
    btn.textContent = isOffline ? "✓ Offline" : "⬇ Offline";
  }

  function renderReaderSuggestions(suggestions) {
    const slot = $("#reader-suggestion-slot");
    if (!suggestions.length) {
      slot.innerHTML = "";
      return;
    }
    const s = suggestions[0];
    slot.innerHTML = `
      <div class="suggestion-banner" style="max-width:68ch; margin: 0 auto 20px;">
        <span>${esc(s.message)}</span>
        <div style="display:flex; gap:6px;">
          <button class="btn btn-primary btn-sm" id="reader-accept-sugg">Filter those</button>
          <button class="btn btn-sm" id="reader-dismiss-sugg">Dismiss</button>
        </div>
      </div>
    `;
    $("#reader-accept-sugg").addEventListener("click", async () => {
      await api(`/api/feeds/${s.feed_id}/rules`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ field: s.field, operator: s.operator, value: s.value }),
      });
      slot.innerHTML = "";
      showToast("Filter rule added");
    });
    $("#reader-dismiss-sugg").addEventListener("click", async () => {
      await api(`/api/feeds/${s.feed_id}/suggestions/dismiss`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ signature: s.signature }),
      });
      slot.innerHTML = "";
    });
  }

  function currentScrollRatio() {
    const maxScroll = readerScroll.scrollHeight - readerScroll.clientHeight;
    if (maxScroll <= 20) return 1.0;
    return Math.max(0, Math.min(1, readerScroll.scrollTop / maxScroll));
  }

  function updateReaderProgressBar() {
    const pct = Math.round(currentScrollRatio() * 100);
    $("#reader-progress-bar").style.width = `${pct}%`;
  }

  function flushReadingState(immediate = false) {
    if (!state.activePost) return;
    const postId = state.activePost.id;
    const progress = currentScrollRatio();
    const now = Date.now();
    const addSeconds = Math.min(120, Math.max(0, (now - state.lastSavedSecondsAt) / 1000));
    state.lastSavedSecondsAt = now;

    const payload = JSON.stringify({ read_progress: progress, add_seconds: addSeconds });
    if (immediate) {
      fetch(`/api/posts/${postId}/reading`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: payload,
        keepalive: true,
      }).catch(() => {});
    } else {
      api(`/api/posts/${postId}/reading`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: payload,
      }).catch(() => {});
    }
  }

  readerScroll.addEventListener("scroll", () => {
    updateReaderProgressBar();
    hideFootnote();
    clearTimeout(state.readingSaveTimer);
    state.readingSaveTimer = setTimeout(() => flushReadingState(false), 600);
  });

  // Inline Footnote Popovers (handles Markdown, Pandoc, Substack, Wikipedia, Littlefoot, generic #fn/#note)
  function enhanceFootnotes(container) {
    const anchors = container.querySelectorAll('a[href^="#"]');
    anchors.forEach((a) => {
      const href = a.getAttribute("href") || "";
      if (href.length < 2) return;
      const targetId = decodeURIComponent(href.slice(1));
      const isFnLink =
        a.getAttribute("epub:type") === "noteref" ||
        a.getAttribute("role") === "doc-noteref" ||
        a.closest("sup") !== null ||
        /^(fn|footnote|note|ref|endnote|bib|cite)/i.test(targetId) ||
        /^\[?\d+\]?$/.test(a.textContent.trim());

      if (!isFnLink) return;
      const target = container.querySelector(`[id="${CSS.escape(targetId)}"]`);
      if (!target) return;

      // Avoid treating back-reference arrows inside footnotes as footnote triggers
      if (/^[↩↵↑]/.test(a.textContent.trim()) || a.classList.contains("footnote-backref")) return;

      a.classList.add("fn-trigger");
      a.addEventListener("click", (e) => {
        e.preventDefault();
        e.stopPropagation();
        showFootnote(a, target);
      });
    });
  }

  function showFootnote(triggerEl, targetEl) {
    const clone = targetEl.cloneNode(true);
    // Strip back-reference links from popover
    clone.querySelectorAll('a[href^="#"]').forEach((link) => {
      if (/^[↩↵↑]/.test(link.textContent.trim()) || link.classList.contains("footnote-backref")) {
        link.remove();
      }
    });
    footnotePopover.innerHTML = clone.innerHTML || esc(clone.textContent);
    footnotePopover.classList.remove("hidden");

    const rect = triggerEl.getBoundingClientRect();
    const popRect = footnotePopover.getBoundingClientRect();
    let top = rect.bottom + 8;
    if (top + popRect.height > window.innerHeight - 16) {
      top = Math.max(12, rect.top - popRect.height - 8);
    }
    let left = Math.min(window.innerWidth - popRect.width - 16, Math.max(12, rect.left - 24));
    footnotePopover.style.top = `${top}px`;
    footnotePopover.style.left = `${left}px`;
  }

  function hideFootnote() {
    footnotePopover.classList.add("hidden");
  }

  // ---------- Persistent Podcast / YouTube Audio Player ----------

  async function playAudioPost(postId) {
    showToast("Loading audio…");
    const data = await api(`/api/posts/${postId}`);
    const post = data.post;
    if (!post.audio_url) {
      showToast("No audio stream found for this post");
      return;
    }

    if (state.audioPost && state.audioPost.id !== post.id) {
      flushAudioProgress(true);
    }

    state.audioPost = post;
    state.audioLastSavedAt = Date.now();

    $("#audio-title").textContent = post.title;
    $("#audio-sub").textContent = `${post.feed_title}${post.audio_mime === "audio/youtube" ? " · YouTube Audio" : " · Podcast"}`;
    audioBar.classList.remove("hidden");
    document.body.classList.add("has-audio-bar");

    const savedRatio = Number(post.read_progress || 0);
    audioEl.src = `/api/posts/${post.id}/audio`;
    audioEl.playbackRate = AUDIO_SPEEDS[state.audioSpeedIdx];

    const onMeta = () => {
      if (Number.isFinite(audioEl.duration) && audioEl.duration > 10 && savedRatio > 0.02 && savedRatio < 0.96) {
        audioEl.currentTime = savedRatio * audioEl.duration;
      }
      updateMediaSessionPosition();
      audioEl.removeEventListener("loadedmetadata", onMeta);
    };
    audioEl.addEventListener("loadedmetadata", onMeta);

    setupMediaSession(post);

    try {
      await audioEl.play();
    } catch {
      // Browser autoplay restriction or stream still buffering — native play button is ready
    }
  }

  function setupMediaSession(post) {
    if (!("mediaSession" in navigator)) return;
    try {
      navigator.mediaSession.metadata = new MediaMetadata({
        title: post.title || "Podcast Episode",
        artist: post.feed_title || "Calm Reader",
        album: "Calm Reader",
        artwork: [
          { src: `/api/feeds/${post.feed_id}/icon`, sizes: "192x192", type: "image/png" },
          { src: "/static/icons/icon-512.png", sizes: "512x512", type: "image/png" },
        ],
      });
      navigator.mediaSession.setActionHandler("play", () => audioEl.play());
      navigator.mediaSession.setActionHandler("pause", () => audioEl.pause());
      navigator.mediaSession.setActionHandler("seekbackward", (details) => {
        const step = (details && details.seekOffset) || 15;
        audioEl.currentTime = Math.max(0, audioEl.currentTime - step);
        updateMediaSessionPosition();
      });
      navigator.mediaSession.setActionHandler("seekforward", (details) => {
        const step = (details && details.seekOffset) || 30;
        if (Number.isFinite(audioEl.duration)) {
          audioEl.currentTime = Math.min(audioEl.duration, audioEl.currentTime + step);
          updateMediaSessionPosition();
        }
      });
      navigator.mediaSession.setActionHandler("seekto", (details) => {
        if (details && typeof details.seekTime === "number") {
          audioEl.currentTime = details.seekTime;
          updateMediaSessionPosition();
        }
      });
      navigator.mediaSession.setActionHandler("stop", () => {
        $("#audio-close").click();
      });
    } catch {}
  }

  function updateMediaSessionPosition() {
    if (!("mediaSession" in navigator) || !navigator.mediaSession.setPositionState) return;
    if (!Number.isFinite(audioEl.duration) || audioEl.duration <= 0) return;
    try {
      navigator.mediaSession.setPositionState({
        duration: audioEl.duration,
        playbackRate: audioEl.playbackRate || 1,
        position: Math.min(audioEl.duration, Math.max(0, audioEl.currentTime || 0)),
      });
    } catch {}
  }

  // ---------- Offline Vault (Articles & Podcasts via Cache Storage) ----------

  async function refreshOfflineIndex() {
    if (!("caches" in window)) return;
    try {
      const cache = await caches.open(OFFLINE_CACHE);
      const keys = await cache.keys();
      const ids = new Set();
      for (const req of keys) {
        const m = /\/api\/posts\/(\d+)$/.exec(new URL(req.url).pathname);
        if (m) ids.add(Number(m[1]));
      }
      state.offlineIds = ids;
    } catch {}
  }

  async function listOfflinePosts() {
    if (!("caches" in window)) return [];
    try {
      const cache = await caches.open(OFFLINE_CACHE);
      const keys = await cache.keys();
      const posts = [];
      for (const req of keys) {
        if (!/\/api\/posts\/\d+$/.test(new URL(req.url).pathname)) continue;
        const resp = await cache.match(req);
        if (!resp) continue;
        const data = await resp.json();
        if (data && data.post) posts.push(data.post);
      }
      posts.sort((a, b) => (b.published_at || b.fetched_at || "").localeCompare(a.published_at || a.fetched_at || ""));
      return posts;
    } catch {
      return [];
    }
  }

  async function downloadPostOffline(postId, hasAudio, btnEl = null) {
    if (!("caches" in window)) {
      showToast("Offline storage requires HTTPS or localhost");
      return;
    }
    const origText = btnEl ? btnEl.textContent : "";
    if (btnEl) {
      btnEl.disabled = true;
      btnEl.textContent = hasAudio ? "⬇ Fetching…" : "⬇ Saving…";
    }
    try {
      const cache = await caches.open(OFFLINE_CACHE);
      const postResp = await fetch(`/api/posts/${postId}`);
      if (!postResp.ok) throw new Error("Failed to fetch article");
      await cache.put(`/api/posts/${postId}`, postResp.clone());

      if (hasAudio) {
        showToast("Downloading audio for offline playback…");
        const audioResp = await fetch(`/api/posts/${postId}/audio?download=1`);
        if (!audioResp.ok) throw new Error("Failed to download audio");

        const total = Number(audioResp.headers.get("content-length") || 0);
        const contentType = audioResp.headers.get("content-type") || "audio/mpeg";
        let blob;
        if (audioResp.body && total > 0) {
          const reader = audioResp.body.getReader();
          const chunks = [];
          let received = 0;
          while (true) {
            const { done, value } = await reader.read();
            if (done) break;
            chunks.push(value);
            received += value.byteLength;
            if (btnEl) {
              btnEl.textContent = `⬇ ${Math.min(99, Math.round((received / total) * 100))}%`;
            }
          }
          blob = new Blob(chunks, { type: contentType });
        } else {
          blob = await audioResp.blob();
        }

        const storedResp = new Response(blob, {
          status: 200,
          headers: {
            "Content-Type": contentType,
            "Content-Length": String(blob.size),
            "Accept-Ranges": "bytes",
          },
        });
        await cache.put(`/api/posts/${postId}/audio`, storedResp);
      }

      state.offlineIds.add(postId);
      showToast(hasAudio ? "Podcast saved for offline playback" : "Article saved for offline reading");
    } catch (err) {
      showToast(`Offline download failed: ${err.message}`);
      if (btnEl) btnEl.textContent = origText;
    } finally {
      if (btnEl) btnEl.disabled = false;
    }
  }

  async function removePostOffline(postId) {
    if (!("caches" in window)) return;
    const cache = await caches.open(OFFLINE_CACHE);
    await cache.delete(`/api/posts/${postId}`);
    await cache.delete(`/api/posts/${postId}/audio`);
    state.offlineIds.delete(postId);
    showToast("Removed from offline storage");
  }

  function flushAudioProgress(immediate = false) {
    if (!state.audioPost) return;
    if (!Number.isFinite(audioEl.duration) || audioEl.duration <= 0) return;
    const progress = Math.max(0, Math.min(1, audioEl.currentTime / audioEl.duration));
    const now = Date.now();
    const addSeconds = Math.min(120, Math.max(0, (now - state.audioLastSavedAt) / 1000));
    state.audioLastSavedAt = now;

    const payload = JSON.stringify({ read_progress: progress, add_seconds: addSeconds });
    if (immediate) {
      fetch(`/api/posts/${state.audioPost.id}/reading`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: payload,
        keepalive: true,
      }).catch(() => {});
    } else {
      api(`/api/posts/${state.audioPost.id}/reading`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: payload,
      }).catch(() => {});
    }
  }

  audioEl.addEventListener("timeupdate", () => {
    if (!state.audioPost) return;
    if (Date.now() - state.audioLastSavedAt >= 5000) {
      flushAudioProgress(false);
      updateMediaSessionPosition();
    }
  });

  audioEl.addEventListener("play", () => {
    if ("mediaSession" in navigator) navigator.mediaSession.playbackState = "playing";
    updateMediaSessionPosition();
  });
  audioEl.addEventListener("pause", () => {
    if ("mediaSession" in navigator) navigator.mediaSession.playbackState = "paused";
    flushAudioProgress(false);
    updateMediaSessionPosition();
  });
  audioEl.addEventListener("seeked", () => updateMediaSessionPosition());
  audioEl.addEventListener("ratechange", () => updateMediaSessionPosition());
  audioEl.addEventListener("ended", () => flushAudioProgress(true));

  $("#audio-title").addEventListener("click", () => {
    if (state.audioPost) openPost(state.audioPost.id);
  });
  $("#audio-back").addEventListener("click", () => {
    audioEl.currentTime = Math.max(0, audioEl.currentTime - 15);
  });
  $("#audio-fwd").addEventListener("click", () => {
    if (Number.isFinite(audioEl.duration)) {
      audioEl.currentTime = Math.min(audioEl.duration, audioEl.currentTime + 30);
    }
  });
  $("#audio-speed").addEventListener("click", () => {
    state.audioSpeedIdx = (state.audioSpeedIdx + 1) % AUDIO_SPEEDS.length;
    const rate = AUDIO_SPEEDS[state.audioSpeedIdx];
    audioEl.playbackRate = rate;
    $("#audio-speed").textContent = `${rate}×`;
  });
  $("#audio-close").addEventListener("click", () => {
    flushAudioProgress(true);
    audioEl.pause();
    audioEl.removeAttribute("src");
    audioEl.load();
    state.audioPost = null;
    audioBar.classList.add("hidden");
    document.body.classList.remove("has-audio-bar");
    renderCurrentView();
  });

  // ---------- Shared Event Wiring ----------

  function bindPostAndBlogClicks(root) {
    root.querySelectorAll("[data-open-post]").forEach((el) => {
      el.addEventListener("click", () => openPost(Number(el.dataset.openPost)));
    });
    root.querySelectorAll("[data-open-blog]").forEach((el) => {
      el.addEventListener("click", (e) => {
        e.stopPropagation();
        navigate("blog", Number(el.dataset.openBlog));
      });
    });
    root.querySelectorAll("[data-dismiss-post]").forEach((btn) => {
      btn.addEventListener("click", async (e) => {
        e.stopPropagation();
        const postId = Number(btn.dataset.dismissPost);
        const currentlyDismissed = btn.dataset.isDismissed === "1";
        const nextDismissed = !currentlyDismissed;
        const groupEl = btn.closest(".timeline-group");

        if (nextDismissed && (state.view === "menu" || state.view === "chefs-choice") && groupEl) {
          groupEl.classList.add("dismissing");
          setTimeout(() => {
            const timelineEl = groupEl.parentElement;
            groupEl.remove();
            if (timelineEl && timelineEl.children.length === 0) {
              renderCurrentView();
            }
          }, 160);
        }

        const data = await api(`/api/posts/${postId}/dismiss`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ dismissed: nextDismissed }),
        });

        if (nextDismissed) {
          evictPrecachedPost(postId);
          const suggMsg = data.suggestions && data.suggestions.length
            ? `Dismissed · ${data.suggestions[0].message}`
            : "Dismissed (marked not interested)";
          showToast(suggMsg, {
            label: "Undo",
            onClick: async () => {
              await api(`/api/posts/${postId}/dismiss`, {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ dismissed: false }),
              });
              renderCurrentView();
            },
          });
        } else {
          showToast("Post restored");
        }

        if (state.view === "blog") {
          renderCurrentView();
        } else {
          syncBootstrapInBackground();
        }
      });
    });

    root.querySelectorAll("[data-quick-subscribe]").forEach((btn) => {
      btn.addEventListener("click", async (e) => {
        e.stopPropagation();
        const origin = btn.dataset.quickSubscribe;
        btn.disabled = true;
        btn.textContent = "Subscribing…";
        try {
          const resp = await api("/api/feeds", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ url: origin, level: "regular" }),
          });
          btn.textContent = "✓ Subscribed";
          showToast(`Subscribed to ${resp.feed.title}`);
        } catch (err) {
          btn.disabled = false;
          btn.textContent = "+ Subscribe";
          showToast(err.message);
        }
      });
    });

    root.querySelectorAll("[data-play-audio]").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        playAudioPost(Number(btn.dataset.playAudio));
      });
    });

    root.querySelectorAll("[data-more-toggle]").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        const menu = btn.nextElementSibling;
        const wasOpen = !menu.classList.contains("hidden");
        document.querySelectorAll(".more-menu").forEach((m) => m.classList.add("hidden"));
        if (!wasOpen) menu.classList.remove("hidden");
      });
    });

    root.querySelectorAll("[data-offline-post]").forEach((btn) => {
      btn.addEventListener("click", async (e) => {
        e.stopPropagation();
        document.querySelectorAll(".more-menu").forEach((m) => m.classList.add("hidden"));
        const postId = Number(btn.dataset.offlinePost);
        const hasAudio = btn.dataset.hasAudio === "1";
        if (state.offlineIds.has(postId)) {
          await removePostOffline(postId);
        } else {
          await downloadPostOffline(postId, hasAudio, btn);
        }
        renderCurrentView();
      });
    });

    root.querySelectorAll("[data-save-post]").forEach((btn) => {
      btn.addEventListener("click", async (e) => {
        e.stopPropagation();
        const postId = Number(btn.dataset.savePost);
        const nextSaved = btn.dataset.isSaved !== "1";
        await api(`/api/posts/${postId}/save`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ saved: nextSaved }),
        });
        showToast(nextSaved ? "Saved post" : "Removed from Saved");
        await loadBootstrap(true);
        renderCurrentView();
      });
    });

    root.querySelectorAll("[data-inline-rate]").forEach((btn) => {
      btn.addEventListener("click", async (e) => {
        e.stopPropagation();
        const postId = Number(btn.dataset.inlineRate);
        const val = Number(btn.dataset.rateVal);
        const isAlreadyActive = btn.classList.contains("active-like") || btn.classList.contains("active-dislike");
        const next = isAlreadyActive ? 0 : val;
        const data = await api(`/api/posts/${postId}/rating`, {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ rating: next }),
        });
        if (data.suggestions && data.suggestions.length) {
          showToast(data.suggestions[0].message + " (Open blog to filter)");
        }
        renderCurrentView();
      });
    });
  }

  function bindLevelButtons(root) {
    root.querySelectorAll(".level-segmented").forEach((group) => {
      const feedId = Number(group.dataset.feedId);
      group.querySelectorAll(".level-btn").forEach((btn) => {
        btn.addEventListener("click", async (e) => {
          e.stopPropagation();
          const level = btn.dataset.level;
          await api(`/api/feeds/${feedId}`, {
            method: "PATCH",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ level }),
          });
          group.querySelectorAll(".level-btn").forEach((b) => b.classList.toggle("active", b === btn));
          showToast(`Set to ${btn.textContent}`);
          syncBootstrapInBackground();
        });
      });
    });
  }

  function wireOpmlDropzone(zoneEl, inputEl) {
    if (!zoneEl || !inputEl) return;
    zoneEl.addEventListener("click", () => inputEl.click());
    zoneEl.addEventListener("dragover", (e) => {
      e.preventDefault();
      zoneEl.classList.add("dragover");
    });
    zoneEl.addEventListener("dragleave", () => zoneEl.classList.remove("dragover"));
    zoneEl.addEventListener("drop", async (e) => {
      e.preventDefault();
      zoneEl.classList.remove("dragover");
      const file = e.dataTransfer.files[0];
      if (file) await uploadOpml(file);
    });
    inputEl.addEventListener("change", async () => {
      const file = inputEl.files[0];
      if (file) await uploadOpml(file);
      inputEl.value = "";
    });
  }

  async function uploadOpml(file) {
    const form = new FormData();
    form.append("file", file);
    showToast("Importing OPML…");
    try {
      const data = await api("/api/opml/import", { method: "POST", body: form });
      showToast(`Imported ${data.imported} new feeds (${data.existing} already subscribed)`);
      updateRefreshBanner(data.refresh);
      await loadBootstrap(true);
      navigate("menu");
    } catch (err) {
      showToast(err.message);
    }
  }

  async function subscribeByUrl(inputEl) {
    const url = inputEl.value.trim();
    if (!url) return;
    inputEl.disabled = true;
    showToast("Discovering feed…");
    try {
      const data = await api("/api/feeds", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ url }),
      });
      inputEl.value = "";
      showToast(`Subscribed to ${data.feed.title}`);
      await loadBootstrap(true);
      renderCurrentView();
    } catch (err) {
      showToast(err.message);
    } finally {
      inputEl.disabled = false;
    }
  }

  // ---------- Global Topbar & Keyboard Events ----------

  $("#brand-btn").addEventListener("click", () => navigate("menu"));

  document.querySelectorAll(".nav-tab").forEach((btn) => {
    btn.addEventListener("click", () => navigate(btn.dataset.view));
  });

  $("#refresh-btn").addEventListener("click", async () => {
    const data = await api("/api/refresh", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
    updateRefreshBanner(data.refresh);
    showToast("Refreshing feeds in background…");
  });

  $("#settings-btn").addEventListener("click", () => navigate("settings"));

  $("#reader-close").addEventListener("click", closeReader);
  $("#reader-blog-btn").addEventListener("click", () => {
    if (!state.activePost) return;
    const fid = state.activePost.feed_id;
    closeReader();
    navigate("blog", fid);
  });

  async function toggleRating(targetRating) {
    if (!state.activePost) return;
    const next = state.activePost.rating === targetRating ? 0 : targetRating;
    const data = await api(`/api/posts/${state.activePost.id}/rating`, {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ rating: next }),
    });
    state.activePost.rating = data.post.rating;
    updateRatingButtons(data.post.rating);
    renderReaderSuggestions(data.suggestions || []);
  }

  $("#rate-like").addEventListener("click", () => toggleRating(1));
  $("#rate-dislike").addEventListener("click", () => toggleRating(-1));
  $("#reader-subscribe").addEventListener("click", async () => {
    if (!state.activePost || !state.activePost.url) return;
    const btn = $("#reader-subscribe");
    btn.disabled = true;
    btn.textContent = "Subscribing…";
    try {
      const resp = await api("/api/feeds", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ url: state.activePost.url, level: "regular" }),
      });
      btn.textContent = "✓ Subscribed";
      showToast(`Subscribed to ${resp.feed.title}`);
    } catch (err) {
      btn.disabled = false;
      btn.textContent = "+ Subscribe";
      showToast(err.message);
    }
  });
  $("#reader-listen").addEventListener("click", () => {
    if (state.activePost) playAudioPost(state.activePost.id);
  });
  $("#reader-offline").addEventListener("click", async () => {
    if (!state.activePost) return;
    const pid = state.activePost.id;
    const btn = $("#reader-offline");
    if (state.offlineIds.has(pid)) {
      await removePostOffline(pid);
    } else {
      await downloadPostOffline(pid, Boolean(state.activePost.audio_url), btn);
    }
    updateReaderOfflineButton(state.offlineIds.has(pid));
  });
  $("#reader-save").addEventListener("click", async () => {
    if (!state.activePost) return;
    const nextSaved = !state.activePost.saved_at;
    const data = await api(`/api/posts/${state.activePost.id}/save`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ saved: nextSaved }),
    });
    state.activePost.saved_at = data.post.saved_at;
    updateReaderSaveButton(Boolean(data.post.saved_at));
    showToast(nextSaved ? "Saved post" : "Removed from Saved");
  });

  // Instant Search
  let searchDebounce = null;
  searchInput.addEventListener("input", () => {
    const q = searchInput.value.trim();
    clearTimeout(searchDebounce);
    if (!q) {
      searchResults.classList.add("hidden");
      return;
    }
    searchDebounce = setTimeout(async () => {
      const data = await api(`/api/search?q=${encodeURIComponent(q)}`);
      if (!data.feeds.length && !data.posts.length) {
        searchResults.innerHTML = `<div class="muted-text" style="padding:10px;">No matches for "${esc(q)}"</div>`;
      } else {
        let html = "";
        if (data.feeds.length) {
          html += `<div class="search-group-title">Blogs</div>`;
          html += data.feeds.map((f) => `
            <button class="search-item" data-search-blog="${f.id}">
              <span class="search-item-title">${esc(f.title)}</span>
              <span class="search-item-meta">${f.last_published_at ? relativeTime(f.last_published_at) : ""}</span>
            </button>
          `).join("");
        }
        if (data.posts.length) {
          html += `<div class="search-group-title">Posts</div>`;
          html += data.posts.map((p) => `
            <button class="search-item" data-search-post="${p.id}">
              <span class="search-item-title">${esc(p.title)}</span>
              <span class="search-item-meta">${esc(p.feed_title)}</span>
            </button>
          `).join("");
        }
        searchResults.innerHTML = html;
        searchResults.querySelectorAll("[data-search-blog]").forEach((b) => {
          b.addEventListener("click", () => {
            searchResults.classList.add("hidden");
            searchInput.value = "";
            navigate("blog", Number(b.dataset.searchBlog));
          });
        });
        searchResults.querySelectorAll("[data-search-post]").forEach((b) => {
          b.addEventListener("click", () => {
            searchResults.classList.add("hidden");
            searchInput.value = "";
            openPost(Number(b.dataset.searchPost));
          });
        });
      }
      searchResults.classList.remove("hidden");
    }, 100);
  });

  document.addEventListener("click", (e) => {
    if (!e.target.closest(".search-wrap")) searchResults.classList.add("hidden");
    if (!e.target.closest(".more-menu-wrap")) {
      document.querySelectorAll(".more-menu").forEach((m) => m.classList.add("hidden"));
    }
    if (!e.target.closest(".footnote-popover") && !e.target.closest(".fn-trigger")) hideFootnote();
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      document.querySelectorAll(".more-menu").forEach((m) => m.classList.add("hidden"));
      if (!footnotePopover.classList.contains("hidden")) {
        hideFootnote();
      } else if (state.activePost) {
        closeReader();
      } else if (!searchResults.classList.contains("hidden")) {
        searchResults.classList.add("hidden");
        searchInput.blur();
      }
      return;
    }
    if (e.key === "/" && !state.activePost && document.activeElement.tagName !== "INPUT" && document.activeElement.tagName !== "TEXTAREA") {
      e.preventDefault();
      searchInput.focus();
    }
  });

  window.addEventListener("beforeunload", () => {
    if (state.activePost) flushReadingState(true);
    if (state.audioPost) flushAudioProgress(true);
  });

  // Online / Offline indicator
  function syncOnlineBanner() {
    offlineBanner.classList.toggle("hidden", navigator.onLine);
  }
  window.addEventListener("online", () => {
    syncOnlineBanner();
    showToast("Back online");
  });
  window.addEventListener("offline", () => {
    syncOnlineBanner();
    showToast("Offline mode — cached articles & downloaded podcasts ready");
  });

  // Boot: register Service Worker, index offline vault, and render
  syncOnlineBanner();
  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register("/sw.js").catch(() => {});
  }
  refreshOfflineIndex().then(() => renderCurrentView());
})();
