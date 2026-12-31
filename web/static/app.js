(() => {
  "use strict";

  // The initial HTML supplies all UI copy, including offline messages.
  const copy = JSON.parse(document.getElementById("ui-copy").textContent);
  function format(pattern, ...values) {
    return pattern.replace(/\{(\d+)\}/g, (_, index) => values[index]);
  }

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
    bootstrapAt: 0,
    bootstrapPromise: null,
    textBundle: new Map(), // post_id -> full post with content_html
    refreshTimer: null,
    readingSaveTimer: null,
    readTicket: null,
    readSeconds: 0,
    audioTicket: null,
    audioSeconds: 0,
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
  const loginOverlay = $("#login-overlay");

  let authMode = "login"; // 'login' | 'register'

  function setAuthMode(mode) {
    authMode = mode;
    document.querySelectorAll("[data-auth-mode]").forEach((b) => {
      b.classList.toggle("active", b.dataset.authMode === mode);
    });
    const isReg = mode === "register";
    $("#login-confirm").classList.toggle("hidden", !isReg);
    $("#login-confirm").required = isReg;
    $("#login-password").autocomplete = isReg ? "new-password" : "current-password";
    $("#login-submit").textContent = isReg ? copy.createAccount : copy.signIn;
    $("#auth-subtitle").textContent = isReg
      ? copy.createsYourOwnPortableSQLite
      : copy.signInToYourPersonal;
    $("#login-error").textContent = "";
  }

  document.querySelectorAll("[data-auth-mode]").forEach((btn) => {
    btn.addEventListener("click", () => setAuthMode(btn.dataset.authMode));
  });

  function showLogin(msg = "") {
    $("#login-error").textContent = msg;
    loginOverlay.classList.remove("hidden");
    fetch("/api/auth/me")
      .then((r) => r.json())
      .then((d) => {
        if (d && d.allow_signup === false) {
          setAuthMode("login");
          $("#auth-mode-tabs").classList.add("hidden");
        } else {
          $("#auth-mode-tabs").classList.remove("hidden");
        }
      })
      .catch(() => {});
    setTimeout(() => $("#login-username").focus(), 50);
  }

  function hideLogin() {
    loginOverlay.classList.add("hidden");
    $("#login-error").textContent = "";
    $("#login-password").value = "";
    $("#login-confirm").value = "";
  }

  // ---------- Helpers ----------

  async function api(path, opts = {}) {
    const res = await fetch(path, opts);
    if (res.status === 401 && !path.startsWith("/api/auth/")) {
      showLogin();
      throw new Error(copy.pleaseSignIn);
    }
    if (!res.ok) {
      let msg = format(copy.requestFailed, res.status);
      try {
        const data = await res.json();
        if (data.detail) msg = data.detail;
        if (data.code === "offline_post") msg = copy.offlinePost;
        if (data.code === "offline_data") msg = copy.offlineData;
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
    if (!iso) return copy.never;
    const then = new Date(iso).getTime();
    if (Number.isNaN(then)) return "";
    const diffSec = Math.max(0, (Date.now() - then) / 1000);
    if (diffSec < 60) return copy.justNow;
    if (diffSec < 3600) return format(copy.minutesAgo, Math.floor(diffSec / 60));
    if (diffSec < 86400) return format(copy.hoursAgo, Math.floor(diffSec / 3600));
    const days = Math.floor(diffSec / 86400);
    if (days < 14) return format(copy.daysAgo, days);
    const d = new Date(then);
    const sameYear = d.getFullYear() === new Date().getFullYear();
    return d.toLocaleDateString(undefined, sameYear
      ? { month: "short", day: "numeric" }
      : { month: "short", day: "numeric", year: "numeric" });
  }

  function readTimeLabel(wordCount) {
    if (!wordCount || wordCount < 40) return "";
    const mins = Math.max(1, Math.round(wordCount / 230));
    return format(copy.min, mins);
  }

  function formatDuration(sec) {
    if (!sec || sec <= 0) return "";
    const h = Math.floor(sec / 3600);
    const m = Math.round((sec % 3600) / 60);
    if (h > 0) return format(copy.hoursMinutes, h, m);
    return format(copy.minutes, Math.max(1, m));
  }

  function truncate240(text) {
    const clean = String(text || "").replace(/\s+/g, " ").trim();
    if (!clean) return "";
    if (clean.length <= 240) return clean;
    return clean.slice(0, 240).replace(/\s+\S*$/, "").replace(/[.,;:\-–—]+$/, "") + copy.ellipsis;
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
      ? format(copy.continue, Math.round(post.read_progress * 100))
      : copy.readMore;

    const hasAudio = Boolean(post.audio_url);
    const isOffline = state.offlineIds.has(post.id);
    const durLabel = formatDuration(post.audio_duration);
    const listenLabel = inProgress
      ? format(copy.resume, Math.round(post.read_progress * 100))
      : copy.listen;

    const subscribeTarget = isDiscovery && post.url ? post.url : "";

    const iconSrc = isDiscovery
      ? `/api/discovery/feeds/${blogId}/icon`
      : `/api/feeds/${blogId}/icon`;
    const discAttr = isDiscovery ? `data-is-discovery="1"` : "";

    return `
      <article class="tweet-card ${visited} ${isFiltered ? "filtered" : ""} ${isDiscovery ? "is-discovery" : ""}">
        <div class="tweet-gutter">
          <button
            class="tweet-avatar ${isThreadedChild ? "tweet-avatar-sm" : ""}"
            style="background:${bg}"
            ${isDiscovery ? "" : `data-open-blog="${blogId}"`}
            title="${esc(blogTitle)}"
          >
            <span>${esc(initials)}</span>
            <img
              class="tweet-avatar-img"
              src="${iconSrc}"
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
              <span class="discovery-badge">${copy.suggested}</span>
              <span class="discovery-source">${format(copy.via, esc(post.discovery_source || blogTitle), reason ? ` · ${esc(reason)}` : "")}</span>
            </div>
          ` : ""}
          <div class="tweet-header">
            <button
              class="tweet-avatar tweet-mobile-avatar"
              style="background:${bg}"
              ${isDiscovery ? "" : `data-open-blog="${blogId}"`}
              title="${esc(blogTitle)}"
            >
              <span>${esc(initials)}</span>
              <img
                class="tweet-avatar-img"
                src="${iconSrc}"
                alt=""
                loading="lazy"
                onload="this.parentElement.classList.add('has-icon')"
                onerror="this.remove()"
              />
            </button>
            <button class="tweet-author" ${isDiscovery ? "" : `data-open-blog="${blogId}"`}>${esc(displayAuthor)}</button>
            ${handle ? `<span class="tweet-handle">${esc(handle)}</span>` : ""}
            <span class="tweet-time">· ${relativeTime(post.published_at || post.fetched_at)}${durLabel ? format(copy.audioDuration, durLabel) : (rt ? ` · ${rt}` : "")}</span>
          </div>
          <div class="tweet-title" data-open-post="${post.id}" ${discAttr}>${esc(post.title)}</div>
          <p class="tweet-excerpt">
            ${snippet ? esc(snippet) : `<span class="muted-text">${hasAudio ? copy.audioEpisode : copy.noPreviewTextAvailable}</span>`}
            <button class="read-more-link" data-open-post="${post.id}" ${discAttr}>${hasAudio ? copy.showNotes : readMoreLabel}</button>
          </p>
          ${post.tags && post.tags.length ? `<div class="tag-list">${post.tags.slice(0, 5).map((t) => `<span class="tag-pill">#${esc(t)}</span>`).join("")}</div>` : ""}
          ${filterPillsHtml ? `<div style="margin-bottom:6px;">${filterPillsHtml}</div>` : ""}
          <div class="tweet-actions">
            ${hasAudio && !isDiscovery ? `<button class="icon-action-btn listen-btn" data-play-audio="${post.id}" title="${copy.playAudio}">${esc(listenLabel)}</button>` : ""}
            ${subscribeTarget ? `<button class="icon-action-btn subscribe-btn" data-quick-subscribe="${esc(subscribeTarget)}" title="${copy.subscribeToThisBlog}">${copy.subscribe}</button>` : ""}
            <button class="icon-action-btn dismiss-btn" data-dismiss-post="${post.id}" ${discAttr} data-is-dismissed="${post.dismissed_at ? "1" : "0"}" aria-label="${post.dismissed_at ? copy.restorePost : copy.dismissNotInterested}" title="${post.dismissed_at ? copy.restorePost : copy.dismissNotInterested}">${post.dismissed_at ? ICON_UNDO : ICON_DISMISS}</button>
            <button class="icon-action-btn ${post.saved_at ? "active-save" : ""}" data-save-post="${post.id}" ${discAttr} data-is-saved="${post.saved_at ? "1" : "0"}" aria-label="${post.saved_at ? copy.removeFromSaved : copy.savePost}" title="${post.saved_at ? copy.removeFromSaved : copy.savePost}">${post.saved_at ? ICON_BOOKMARK_FILLED : ICON_BOOKMARK}</button>
            ${post.dismissed_at ? `<span class="dismissed-tag">${copy.dismissed}</span>` : ""}
            ${!isDiscovery && reason ? `<span class="tweet-reason-pill" style="margin-left:4px;">${esc(reason)}</span>` : ""}
            <div class="more-menu-wrap">
              <button class="icon-action-btn" data-more-toggle aria-label="${copy.moreActions}" title="${copy.moreActions}">${ICON_MORE}</button>
              <div class="more-menu hidden">
                ${!isDiscovery ? `<button class="more-menu-item ${isOffline ? "active-offline" : ""}" data-offline-post="${post.id}" data-has-audio="${hasAudio ? "1" : "0"}">${isOffline ? copy.removeOfflineCopy : (hasAudio ? copy.downloadAudioOffline : copy.saveOffline)}</button>` : ""}
                ${post.url ? `<a class="more-menu-item" href="${esc(post.url)}" target="_blank" rel="noopener noreferrer">${copy.openOriginal}</a>` : ""}
                ${!isDiscovery ? `<button class="more-menu-item" data-open-blog="${blogId}">${format(copy.view, esc(blogTitle))}</button>` : ""}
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
          <span class="tag-pill">#${esc(t)}<button type="button" class="tag-pill-remove" data-rm-tag="${idx}" title="${copy.removeTag}">${copy.removeIcon}</button></span>
        `).join("")}
        <input type="text" class="tag-input" placeholder="${copy.addTag}" aria-label="${copy.addTag2}" />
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
      ["pinned", copy.pinned],
      ["regular", copy.regular],
      ["quiet", copy.quiet],
      ["bookmark", copy.bookmark],
      ["pool", copy.pool],
    ];
    return `<div class="level-segmented" data-feed-id="${feedId}">
      ${levels.map(([val, label]) =>
        `<button class="level-btn ${currentLevel === val ? "active" : ""}" data-level="${val}">${label}</button>`
      ).join("")}
    </div>`;
  }

  const THEMES = [
    { id: "paper", name: copy.garden, bg: "#f7f9f7", surface: "#ffffff", accent: "#2c7a6b" },
    { id: "sepia", name: copy.sepia, bg: "#f4ecd8", surface: "#fbf6e9", accent: "#2f6f5e" },
    { id: "eink", name: copy.eInk, bg: "#ffffff", surface: "#efefef", accent: "#111111" },
    { id: "eink-dark", name: copy.eInkDark, bg: "#111111", surface: "#242424", accent: "#e5e5e5" },
    { id: "dusk", name: copy.dusk, bg: "#141a19", surface: "#1c2422", accent: "#5fb3a1" },
    { id: "midnight", name: copy.midnight, bg: "#0a0d0c", surface: "#121716", accent: "#57ad9c" },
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
    const now = Date.now();
    const fresh = now - state.bootstrapAt < 900000 && Math.floor(now / 86400000) === Math.floor(state.bootstrapAt / 86400000);
    if (state.bootstrap && !force && fresh) return state.bootstrap;
    if (state.bootstrapPromise && !force) return state.bootstrapPromise;
    state.bootstrapPromise = api("/api/bootstrap")
      .then((snap) => {
        state.bootstrap = snap;
        state.bootstrapAt = Date.now();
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
    const errPart = refresh.errors ? format(copy.unreachable, refresh.errors) : "";
    refreshBanner.textContent = format(copy.fetchingFeeds, refresh.completed, refresh.total, errPart);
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
    stopObservingPicks();
    mainEl.classList.toggle("wide", state.view === "shelf" || state.view === "subscriptions");
    try {
      if (state.view === "menu") await renderMenu();
      else if (state.view === "saved") await renderSaved();
      else if (state.view === "shelf") await renderShelf();
      else if (state.view === "chefs-choice") await renderReadingGarden();
      else if (state.view === "subscriptions") await renderSubscriptions();
      else if (state.view === "settings") await renderSettings();
      else if (state.view === "blog" && state.activeFeedId) await renderBlogDetail(state.activeFeedId);
    } catch (err) {
      mainEl.innerHTML = `<div class="empty-state"><h2>${copy.somethingWentWrong}</h2><p>${esc(err.message)}</p></div>`;
    }
  }

  function renderEmptyState() {
    mainEl.innerHTML = $("#start-page").innerHTML;
    wireOpmlDropzone($("#empty-dropzone"), $("#empty-opml-input"));
    $("#empty-url-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      await subscribeByUrl($("#empty-url-input"));
    });
    $("#start-miniflux-btn").addEventListener("click", () => navigate("subscriptions"));
    $("#start-discovery-btn").addEventListener("click", () => navigate("settings"));
  }

  function renderFeedModeBar(mode) {
    return `
      <div class="feed-mode-bar">
        <div class="feed-mode-toggle" role="tablist" aria-label="${copy.feedOrder}">
          <button class="feed-mode-btn ${mode === "chronological" ? "active" : ""}" data-feed-order="chronological">${copy.chronological}</button>
          <button class="feed-mode-btn ${mode === "chefs-choice" ? "active" : ""}" data-feed-order="chefs-choice">${copy.readingGarden}</button>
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
          <h2 class="section-title">${copy.continueReading}</h2>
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
      renderReadingGarden(continueHtml);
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

    html += renderChronoGroup(copy.pinned, chrono.pinned);
    html += renderChronoGroup(copy.recent, chrono.regular);
    html += renderChronoGroup(copy.quietDigest, chrono.quiet);

    const hasAnyUnread = (chrono.pinned.length + chrono.regular.length + chrono.quiet.length) > 0;
    if (!hasAnyUnread) {
      html += `<div class="empty-state"><h2>${copy.allCaughtUp}</h2><p>${copy.emptyFeedHint}</p></div>`;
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
          <h2>${copy.noSavedOrOfflinePosts}</h2>
          <p>${copy.click} <strong>${copy.bookmark}</strong> ${copy.or} <strong>${copy.saveOffline2}</strong> ${copy.onAnyArticleOrPodcast}</p>
        </div>
      `;
      return;
    }

    let html = "";
    if (offlinePosts.length) {
      html += `
        <div class="section-header">
          <h2 class="section-title">${format(copy.downloadedForOffline, offlinePosts.length)}</h2>
          <span class="muted-text">${copy.pinnedInOfflineVault}</span>
        </div>
        <div class="timeline" style="margin-bottom: 24px;">
          ${offlinePosts.map((p) => `<div class="timeline-group">${renderTweetPost(p)}</div>`).join("")}
        </div>
      `;
    }

    if (savedPosts.length) {
      html += `
        <div class="section-header">
          <h2 class="section-title">${format(copy.savedPosts, savedPosts.length)}</h2>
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
        <span class="muted-text">${format(copy.blogsAlphabetical, bucket.feeds.length)}</span>
      </div>
      <div class="shelf-grid">
        ${bucket.feeds.map((f) => `
          <button class="shelf-item" data-open-blog="${f.id}">
            <span class="shelf-item-title">${esc(f.title)}</span>
            <span class="shelf-item-time">${f.last_published_at ? relativeTime(f.last_published_at) : copy.noDate}</span>
          </button>
        `).join("")}
      </div>
    `).join("");

    bindPostAndBlogClicks(mainEl);
  }

  // 3. Reading Garden View — instant from bootstrap
  let observer;
  const timers = new Map();
  const pendingViews = new Map();

  function stopObservingPicks() {
    observer?.disconnect();
    for (const timer of timers.values()) clearTimeout(timer);
    timers.clear();
  }

  // Only opaque, server-issued tickets and fixed outcomes cross the wire.
  // Don't enqueue offline retries or report background/covered cards.
  function reportOutcome(ticket, action) {
    if (!ticket || !navigator.onLine) return;
    const send = () => fetch("/api/algorithm/outcome", {
      method: "POST", keepalive: true,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ticket, action }),
    }).catch(() => {});
    const request = (pendingViews.get(ticket) || Promise.resolve()).then(send);
    pendingViews.set(ticket, request);
    request.finally(() => {
      if (pendingViews.get(ticket) === request) pendingViews.delete(ticket);
    });
  }

  function cardTicket(el) {
    const card = el?.closest("[data-ticket]");
    if (!card) return;
    if (!card.dataset.seen) {
      card.dataset.seen = "1";
      reportOutcome(card.dataset.ticket, "visible");
    }
    return card.dataset.ticket;
  }

  function observePicks() {
    stopObservingPicks();
    if (document.hidden || state.activePost || !("IntersectionObserver" in window)) return;
    observer = new IntersectionObserver((entries) => {
      for (const entry of entries) {
        const card = entry.target;
        clearTimeout(timers.get(card));
        timers.delete(card);
        if (entry.intersectionRatio < 0.35 || card.dataset.seen) continue;
        timers.set(card, setTimeout(() => {
          timers.delete(card);
          if (card.isConnected && !document.hidden && !state.activePost) cardTicket(card);
        }, 750));
      }
    }, { threshold: 0.35 });
    mainEl.querySelectorAll("[data-ticket]").forEach((card) => observer.observe(card));
  }

  async function renderReadingGarden(continueHtml = "") {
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
          <h2 class="section-title">${copy.groupedFromHighFrequencyFeeds}</h2>
          <span class="muted-text">${copy.bundledSoProlificBlogsDon}</span>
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
                  <span class="muted-text">${format(copy.weeklyRate, g.posts_per_week)}</span>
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
    const discScope = (snap.settings && snap.settings.discovery_scope) || "shared";
    const discScopeLabel = discScope === "mine"
      ? copy.onlyFromPoolsYouAdded
      : copy.fromSiteWideSharedPools;
    const timeline = [...cc.posts, ...discoveryPosts].sort((a, b) => a.position - b.position);
    const discoveryHtml = discoveryPosts.length
      ? `<p class="muted-text">${format(copy.discoveryPicksMixedInUp, discoveryPosts.length, discBudget, discScopeLabel)}</p>` : "";

    mainEl.innerHTML = `
      ${renderFeedModeBar("chefs-choice")}
      ${continueHtml}
      <div class="algo-explainer">
        <p>
          <strong>${copy.readingGarden}</strong> ${copy.gardenPrivacy}
        </p>
        <button class="btn btn-sm" id="open-algo-settings">${copy.settingsAndPrivacy}</button>
      </div>
      ${discoveryHtml}
      <div class="timeline" id="chefs-choice-list">
        ${timeline.length
          ? timeline.map((p) => `<div class="timeline-group" ${p.ticket ? `data-ticket="${esc(p.ticket)}"` : ""}>${renderTweetPost(p, { reason: p.pick_reason })}</div>`).join("")
          : `<div class="empty-state" style="border:none; margin:0;"><h2>${copy.nothingQueuedRightNow}</h2><p>${copy.readSaveOrDismissA}</p></div>`}
      </div>
      ${prolificHtml}
    `;

    observePicks();
    if (snap.settings?.share_rank_stats === "true" && cc.posts.length && navigator.onLine) {
      api("/api/algorithm/sample", { method: "POST" }).catch(() => {});
    }
    $("#open-algo-settings").addEventListener("click", () => navigate("settings"));
    bindFeedModeToggle(mainEl);
    bindPostAndBlogClicks(mainEl);
  }

  const rankSignals = [copy.freshness, copy.topicMatch, copy.feedRatings, copy.feedReading, copy.explorationSlots, copy.subscriptionLevel, copy.author, copy.format, copy.recentTopics, copy.session, copy.relatedConcepts, copy.repeatExposure, copy.diversity];

  function personalRanking({ version, diagnostics: d }) {
    const f = d.funnel;
    const lines = [
      format(copy.rankingHeader, version, d.picks, d.sources, d.trained ? copy.trained : copy.warmingUp),
      format(copy.eligibilitySummary, f.eligible, f.hidden, f.history, f.rules),
      format(copy.explorationComparison, d.exploration, d.requested, d.shadow_changed, d.shadow_sources),
      format(copy.scoreSummary, d.saturated, Math.min(d.picks, 10)),
      ...d.signals.map((s, i) => format(copy.signalSummary, rankSignals[i], s.active, s.mean.toFixed(3), s.changed)),
    ];
    return lines.join("\n");
  }

  function systemHealth({ feeds, posts, unhealthy, stale, refresh, operations }) {
    const lines = [format(copy.poolInventory, feeds, posts, unhealthy, stale)];
    if (refresh.running) lines.push(format(copy.poolProgress, refresh.completed, refresh.total));
    let day;
    for (const row of operations) {
      if (day !== row.day) {
        day = row.day;
        lines.push("", format(copy.operationDay, day));
      }
      const mean = (row.total_us / row.runs / 1000).toFixed(2);
      const longest = (row.max_us / 1000).toFixed(2);
      const summary = format(copy.operationLine, copy[row.operation], row.runs, row.failures, mean, longest);
      lines.push(row.operation === "pool_index" ? summary + format(copy.poolWrites, row.items) : summary);
    }
    return lines.join("\n");
  }

  function weeklyRankings({ reports }) {
    return reports.map(({ week, version, rates }) => {
      const heading = format(copy.weekOfUTC, week, version);
      if (!rates) return format(copy.insufficientData, heading);
      const lines = [heading];
      if (!rates.outcomes_only) {
        lines.push(format(copy.rankingSummary, rates.trained, rates.eligible, rates.distinct, rates.saturated));
        if (version !== "baseline-1") lines.push(format(copy.weeklyExploration, rates.exploration, rates.requested, rates.shadow));
        const signals = version === "baseline-1" ? [...rankSignals.slice(0, 4), copy.surpriseBoost, copy.subscriptionLevel] : rankSignals;
        signals.forEach((name, i) => lines.push(format(copy.weeklySignalSummary, name, rates.active[i], rates.changed[i])));
      }
      for (const cell of rates.outcomes || []) {
        lines.push(format(copy.outcomeSummary, cell.label, cell.accounts_at_least, cell.views_at_least, cell.positive, cell.margin, cell.meaningful, cell.saved, cell.dismissed, cell.subscribed));
      }
      return lines.join("\n");
    }).join("\n\n");
  }

  function bindRankReport(button, path, format) {
    const output = button.nextElementSibling;
    button.addEventListener("click", async () => {
      button.disabled = true;
      output.textContent = copy.preparingReport;
      try {
        output.textContent = format(await api(path, { method: "POST" }));
      } catch (err) {
        output.textContent = err.message;
      } finally {
        button.disabled = false;
      }
    });
  }

  // 3b. Bring-Your-Own-Algorithm & Settings View — instant from bootstrap
  async function renderSettings() {
    const snap = await loadBootstrap(false);
    const s = snap.settings || {};
    const engVal = Math.round(Number(s.engagement_slider ?? 0.55) * 100);
    const recVal = Math.round(Number(s.recency_weight || 0.45) * 100);
    const serVal = Math.round(Number(s.serendipity ?? 0.35) * 100);
    const maxPer = Number(s.max_per_blog || 2);
    const activeTheme = s.theme || localStorage.getItem("calm-theme") || "paper";
    const discPerDay = Number(s.discovery_per_day ?? 2);
    const discScope = s.discovery_scope || "shared";
    const shareSubs = s.share_subscriptions === "true";
    const currentUsername = (snap.user && snap.user.username) || "";
    const isAdmin = Boolean(snap.user && snap.user.role === "admin");
    const interestTopics = s.interest_topics || "";
    const poolFeeds = snap.pool_feeds || [];
    const activePoolUrls = new Set(poolFeeds.map((f) => f.feed_url.toLowerCase()));
    const starterPools = [
      { title: copy.lobsters, url: "https://lobste.rs/rss" },
      { title: copy.hackerNewsBest, url: "https://hnrss.org/best" },
      { title: copy.kagiSmallWeb, url: "https://kagi.com/api/v1/smallweb/feed/" },
      { title: copy.bearblogDiscover, url: "https://bearblog.dev/discover/feed/" },
      { title: copy.substackTech, url: "substack:category:technology" },
      { title: copy.substackScience, url: "substack:category:science" },
      { title: copy.substackHistory, url: "substack:category:history" },
      { title: copy.substackCulture, url: "substack:category:culture" },
    ];
    const lt = snap.learned_topics || { trained: false };

    const topicsHtml = lt.trained
      ? `
        <div class="topics-panel">
          <div style="display:flex; justify-content:space-between; align-items:baseline; gap:8px; flex-wrap:wrap;">
            <span class="slider-title">${copy.learnedContentProfile}</span>
            <span class="muted-text">${format(copy.readSavedDismissed, lt.positive_docs, lt.negative_docs)}</span>
          </div>
          <p class="muted-text" style="margin: 6px 0 8px;">
            ${copy.profileDescription}
          </p>
          ${lt.interested.length ? `
            <div class="topics-row">
              <span class="muted-text">${copy.interestedIn}</span>
              ${lt.interested.map((t) => `<span class="topic-chip topic-chip-pos">${esc(t)}</span>`).join("")}
            </div>
          ` : ""}
          ${lt.dismissed.length ? `
            <div class="topics-row">
              <span class="muted-text">${copy.tendsToDismiss}</span>
              ${lt.dismissed.map((t) => `<span class="topic-chip topic-chip-neg">${esc(t)}</span>`).join("")}
            </div>
          ` : ""}
        </div>
      `
      : `
        <div class="topics-panel muted-text">
          <strong>${copy.startYourProfile}</strong> ${copy.addAnInterestSaveOr}
        </div>
      `;

    mainEl.innerHTML = `
      <div class="section-header">
        <h2 class="section-title">${copy.appearanceAlgorithm}</h2>
        <button class="btn btn-subtle btn-sm" id="settings-back-btn">${copy.backToFeed}</button>
      </div>

      <div class="slider-panel">
        <button class="btn btn-sm" id="data-settings-btn">${copy.dataSettings}</button>
      </div>
      <div class="slider-panel">
        <div class="slider-title">${copy.colorScheme}</div>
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
        <h2 class="section-title">${copy.bringYourOwnAlgorithm}</h2>
      </div>

      <div class="preset-grid">
        <button class="preset-btn" data-preset="balanced">
          <div class="preset-name">${copy.balancedPreset}</div>
          <div class="preset-desc">${copy.mixOfReadingHabitsRatings}</div>
        </button>
        <button class="preset-btn" data-preset="surprises">
          <div class="preset-name">${copy.deepCutsSurprises}</div>
          <div class="preset-desc">${copy.boostsQuietUnderReadBlogs}</div>
        </button>
        <button class="preset-btn" data-preset="fresh">
          <div class="preset-name">${copy.freshFavorites}</div>
          <div class="preset-desc">${copy.recentPostsFromTopicsAnd}</div>
        </button>
        <button class="preset-btn" data-preset="explicit">
          <div class="preset-name">${copy.pureExplicit}</div>
          <div class="preset-desc">${copy.onlyTrustsYourExplicitRatings}</div>
        </button>
      </div>

      <div class="slider-panel">
        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">${copy.signalBlendEngagementSlider}</span>
            <span class="muted-text" id="set-eng-val">${s.learn_reading === "true" ? format(copy.readingStrengthValue, engVal) : copy.readingOff}</span>
          </div>
          <input type="range" id="set-eng" min="0" max="100" value="${engVal}" ${s.learn_reading === "true" ? "" : "disabled"} />
          <div class="slider-labels">
            <span>${copy.explicitRatingsSaves}</span>
            <span>${copy.balanced}</span>
            <span>${copy.maximumReadingInfluence}</span>
          </div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">${copy.freshnessVsEvergreen}</span>
            <span class="muted-text" id="set-rec-val">${format(copy.freshnessWeight, recVal)}</span>
          </div>
          <input type="range" id="set-rec" min="0" max="100" value="${recVal}" />
          <div class="slider-labels">
            <span>${copy.evergreenTopicFirst}</span>
            <span>${copy.balanced}</span>
            <span>${copy.newestPostsFirst}</span>
          </div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">${copy.serendipityPleasantSurprises}</span>
            <span class="muted-text" id="set-ser-val">${format(copy.explorationTarget, serVal)}</span>
          </div>
          <input type="range" id="set-ser" min="0" max="60" value="${serVal}" />
          <p class="muted-text">${copy.reservesSpaceForAdjacentTopics}</p>
          <div class="slider-labels">
            <span>${copy.stickToKnownFavorites}</span>
            <span>${copy.occasionalWildcard}</span>
            <span>${copy.exploreQuietBlogs}</span>
          </div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">${copy.maxMainPicksPerBlog}</span>
            <div class="level-segmented" id="set-max-per">
              ${[1, 2, 3].map((n) => `<button class="level-btn ${maxPer === n ? "active" : ""}" data-max-n="${n}">${n}</button>`).join("")}
            </div>
          </div>
          <div class="muted-text">${copy.highFrequencyBlogs3Wk}</div>
        </div>
      </div>

      <div class="slider-panel">
        <div class="slider-header">
          <span class="slider-title">${copy.discoveryLimit}</span>
          <div class="level-segmented" id="set-disc-budget">
            ${[0, 1, 2, 3].map((n) => `<button class="level-btn ${discPerDay === n ? "active" : ""}" data-disc-n="${n}">${n === 0 ? copy.off : format(copy.day, n)}</button>`).join("")}
          </div>
        </div>
        <p class="muted-text" style="margin: 0 0 10px;">
          ${copy.discoveryPoolsAreSharedAcross}
        </p>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">${copy.discoverySourceScope}</span>
            <div class="level-segmented" id="set-disc-scope">
              <button class="level-btn ${discScope === "shared" ? "active" : ""}" data-disc-scope="shared">${copy.siteWideSharedPools}</button>
              <button class="level-btn ${discScope === "mine" ? "active" : ""}" data-disc-scope="mine">${copy.onlyPoolsIAdded}</button>
            </div>
          </div>
          <div class="muted-text">${discScope === "shared"
            ? copy.recommendationsCanDrawFromAny
            : copy.optedOutOfOtherMembers}</div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">${copy.shareSubscriptionsTitle}</span>
            <div class="level-segmented" id="set-share-subs">
              <button class="level-btn ${!shareSubs ? "active" : ""}" data-share-subs="false">${copy.shareSubscriptionsOff}</button>
              <button class="level-btn ${shareSubs ? "active" : ""}" data-share-subs="true">${copy.shareSubscriptionsOn}</button>
            </div>
          </div>
          <div class="muted-text">${copy.shareSubscriptionsDesc}</div>
        </div>

        <div class="algo-control">
          <div class="slider-header">
            <span class="slider-title">${copy.interestTopicsScourStyle}</span>
          </div>
          <form id="interest-topics-form" class="add-url-form" style="margin-top:6px;">
            <input type="text" id="interest-topics-input" value="${esc(interestTopics)}" placeholder="${copy.eGSqliteIndexesHandmade}" />
            <button type="submit" class="btn btn-sm btn-primary">${copy.save}</button>
          </form>
        </div>

        <div class="algo-control">
          <div class="slider-title" style="margin-bottom:4px;">${copy.starterDiscoveryPools1Click}</div>
          <div class="pool-starter-grid">
            ${starterPools.map((sp) => {
              const added = activePoolUrls.has(sp.url.toLowerCase());
              return `<button class="btn btn-sm ${added ? "active-offline" : ""}" data-add-pool="${esc(sp.url)}" ${added ? "disabled" : ""}>${added ? format(copy.poolAdded, esc(sp.title)) : `+ ${esc(sp.title)}`}</button>`;
            }).join("")}
          </div>
          <form id="custom-pool-form" class="add-url-form">
            <input type="text" id="custom-pool-input" placeholder="${copy.eGSubstackDesignSubstack}" />
            <button type="submit" class="btn btn-sm">${copy.addPool}</button>
          </form>
          <div style="margin-top: 10px; display:flex; align-items:center; justify-content:space-between; gap:10px; flex-wrap:wrap;">
            <span class="muted-text">${copy.pullWriterToWriterRecommendations}</span>
            <button type="button" id="import-ss-recs-btn" class="btn btn-sm">${copy.scanMySubstackRecommendations}</button>
          </div>
          ${poolFeeds.length ? `
            <div class="rule-pills" style="margin-top:10px;">
              ${poolFeeds.map((pf) => {
                const synced = pf.folder === "__subscriptions__";
                const mine = !synced && pf.added_by && pf.added_by.toLowerCase() === currentUsername.toLowerCase();
                const who = synced ? copy.shared : (mine ? copy.you : (pf.added_by ? format(copy.by, pf.added_by) : copy.shared));
                const canDelete = !synced && (isAdmin || mine || !pf.added_by);
                const titleAttr = synced ? copy.sharedPoolFromSubscriptions : format(copy.sharedPoolContributedBy, esc(pf.added_by));
                return canDelete
                  ? `<button class="rule-pill" data-remove-pool="${pf.id}" title="${copy.clickToRemoveThisDiscovery}"><span>${esc(pf.title)} (${esc(who)})</span> <strong>${copy.removeIcon}</strong></button>`
                  : `<span class="tag-pill" title="${titleAttr}">${esc(pf.title)} (${esc(who)})</span>`;
              }).join("")}
            </div>
          ` : ""}
        </div>
      </div>

      ${topicsHtml}

      <div class="section-header">
        <h2 class="section-title">${copy.accountPortableData}</h2>
      </div>
      <div class="slider-panel">
        <div style="display:flex; justify-content:space-between; align-items:center; gap:12px; flex-wrap:wrap;">
          <div>
            <div class="slider-title">${esc((snap.user && snap.user.username) || copy.account)} <span class="muted-text">(${esc((snap.user && snap.user.role) || "member")})</span></div>
            <div class="muted-text">${copy.yourFeedsTagsRulesAnd}</div>
          </div>
          <div style="display:flex; gap:8px; flex-wrap:wrap;">
            <a href="/api/account/export-db" class="btn btn-sm">${copy.downloadSQLiteDB}</a>
            <button id="logout-btn" class="btn btn-sm btn-danger">${copy.signOut}</button>
          </div>
        </div>
      </div>

      <div class="section-header">
        <h2 class="section-title">${copy.apiMCPAgents}</h2>
      </div>
      <div class="slider-panel">
        <p class="muted-text" style="margin: 0 0 10px;">
          ${copy.connectAIAgentsOrScripts} <code>${format(copy.mcp, esc(window.location.origin))}</code> ${copy.orAny} <code>${copy.api}</code> ${copy.endpointUsing} <code>${copy.authorizationBearerLtTokenGt}</code>.
          ${copy.fullApiReferenceAt} <a href="/docs/api">/docs/api</a> (${copy.plainTextVersion}: <a href="/docs/api.txt">/docs/api.txt</a>).
        </p>
        <form id="create-token-form" style="display:flex; gap:8px; flex-wrap:wrap; margin-bottom:10px;">
          <input type="text" id="new-token-name" placeholder="${copy.tokenNameEGPi}" required style="flex:1; min-width:140px; padding:6px 10px; border:1px solid var(--border); border-radius:7px; background:var(--bg); color:var(--ink); font:inherit; font-size:13px;" />
          <select id="new-token-scope" style="padding:6px 9px; border:1px solid var(--border); border-radius:7px; background:var(--bg); color:var(--ink); font:inherit; font-size:13px;">
            <option value="read">${copy.readOnly}</option>
            <option value="read_write">${copy.readWriteCurate}</option>
          </select>
          <button type="submit" class="btn btn-sm btn-primary">${copy.createToken}</button>
        </form>
        <div id="new-token-reveal" class="hidden" style="background:var(--accent-soft); border:1px solid var(--border-strong); border-radius:8px; padding:10px 12px; margin-bottom:10px; font-size:13px;"></div>
        <div id="tokens-list" class="muted-text">${copy.loadingTokens}</div>
      </div>

      ${$("#garden-settings").innerHTML}

      ${snap.user && snap.user.role === "admin" ? $("#admin-settings").innerHTML : ""}
    `;

    $("#data-settings-btn").addEventListener("click", () => $("#learning-options").focus());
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

    async function changeLearning(patch) {
      await api("/api/algorithm/learning", {
        method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify(patch),
      });
      await loadBootstrap(true);
      if (state.view === "settings") await renderSettings();
    }
    $("#rank-share").checked = s.share_rank_stats === "true";
    const learning = {
      reading: s.learn_reading === "true",
      session: s.learn_session === "true",
      semantic: s.local_semantics === "true",
      exposure: s.learn_exposure === "true",
      outcomes: s.share_outcomes === "true",
      experiment: Boolean(s.experiment && s.experiment !== "off"),
    };
    mainEl.querySelectorAll("[data-learning]").forEach((box) => {
      box.checked = learning[box.dataset.learning];
      if (box.dataset.learning === "experiment") {
        box.disabled = !learning.reading || !learning.exposure || !learning.outcomes;
      }
      box.addEventListener("change", async () => {
        box.disabled = true;
        try {
          await changeLearning({ [box.dataset.learning]: box.checked });
        } catch (err) {
          box.checked = !box.checked;
          box.disabled = false;
          showToast(err.message);
        }
      });
    });
    $("#learning-reset").addEventListener("click", async () => {
      if (!confirm(copy.confirmPreferenceReset)) return;
      try {
        await changeLearning({ reset: true });
        showToast(copy.learnedPreferencesReset);
      } catch (err) { showToast(err.message); }
    });
    bindRankReport($("#rank-preview"), "/api/algorithm/preview", personalRanking);
    if (isAdmin) {
      bindRankReport($("#system-health"), "/api/admin/system-health", systemHealth);
      bindRankReport($("#rank-health"), "/api/admin/algorithm-health", weeklyRankings);
    }
    $("#rank-share").addEventListener("change", async ({ target }) => {
      target.disabled = true;
      try {
        const result = await api("/api/settings", {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ share_rank_stats: target.checked }),
        });
        target.checked = result.settings.share_rank_stats === "true";
        s.share_rank_stats = result.settings.share_rank_stats;
        syncBootstrapInBackground();
      } catch (err) {
        target.checked = !target.checked;
        showToast(err.message);
      } finally {
        target.disabled = false;
      }
    });

    const presets = {
      balanced: { engagement_slider: 0.55, recency_weight: 0.45, serendipity: 0.35, max_per_blog: 2 },
      surprises: { engagement_slider: 0.50, recency_weight: 0.20, serendipity: 0.50, max_per_blog: 1 },
      fresh: { engagement_slider: 0.70, recency_weight: 0.80, serendipity: 0.05, max_per_blog: 2 },
      explicit: { engagement_slider: 0.0, recency_weight: 0.40, serendipity: 0.15, max_per_blog: 2 },
    };

    mainEl.querySelectorAll("[data-preset]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await saveAlgo(presets[btn.dataset.preset]);
        showToast(format(copy.appliedPreset, btn.querySelector(".preset-name").textContent));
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

    wireSlider("#set-eng", "#set-eng-val", (v) => format(copy.readingStrengthValue, v), "engagement_slider");
    wireSlider("#set-rec", "#set-rec-val", (v) => format(copy.freshnessWeight, v), "recency_weight");
    wireSlider("#set-ser", "#set-ser-val", (v) => format(copy.explorationTarget, v), "serendipity");

    mainEl.querySelectorAll("[data-max-n]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const n = Number(btn.dataset.maxN);
        await saveAlgo({ max_per_blog: n });
        mainEl.querySelectorAll("[data-max-n]").forEach((b) => b.classList.toggle("active", b === btn));
        showToast(format(copy.maxPickPerBlog, n, n > 1 ? copy.pluralSuffix : ""));
      });
    });

    mainEl.querySelectorAll("[data-disc-n]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const n = Number(btn.dataset.discN);
        await saveAlgo({ discovery_per_day: n });
        mainEl.querySelectorAll("[data-disc-n]").forEach((b) => b.classList.toggle("active", b === btn));
        showToast(n === 0 ? copy.discoveryTurnedOff : format(copy.discoverySetToDay, n));
      });
    });

    mainEl.querySelectorAll("[data-disc-scope]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const nextScope = btn.dataset.discScope;
        await saveAlgo({ discovery_scope: nextScope });
        showToast(nextScope === "mine" ? copy.usingOnlyPoolsYouAdded : copy.usingSiteWideSharedPools);
        renderSettings();
      });
    });

    mainEl.querySelectorAll("[data-share-subs]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const enabled = btn.dataset.shareSubs === "true";
        await saveAlgo({ share_subscriptions: enabled });
        showToast(enabled ? copy.shareSubscriptionsEnabled : copy.shareSubscriptionsDisabled);
        renderSettings();
      });
    });

    $("#interest-topics-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      await saveAlgo({ interest_topics: $("#interest-topics-input").value.trim() });
      showToast(copy.interestTopicsSaved);
      renderSettings();
    });

    const addPoolUrl = async (url) => {
      showToast(copy.addingDiscoveryPoolFetching);
      try {
        const resp = await api("/api/feeds", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ url, level: "pool" }),
        });
        showToast(format(copy.addedDiscoveryPool, resp.feed.title));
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

    $("#import-ss-recs-btn").addEventListener("click", async () => {
      const btn = $("#import-ss-recs-btn");
      btn.disabled = true;
      btn.textContent = copy.scanning;
      try {
        const res = await api("/api/discovery/substack-recs", { method: "POST" });
        if (res.added > 0) {
          showToast(format(copy.addedWriterRecommendationPoolFetching, res.added, res.added > 1 ? copy.pluralSuffix : ""));
          await loadBootstrap(true);
          renderSettings();
        } else {
          showToast(format(copy.checkedSubstackFeedsNoNew, res.checked));
        }
      } catch (err) {
        showToast(err.message);
      } finally {
        btn.disabled = false;
        btn.textContent = copy.scanMySubstackRecommendations;
      }
    });

    mainEl.querySelectorAll("[data-remove-pool]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await api(`/api/discovery/pools/${Number(btn.dataset.removePool)}`, { method: "DELETE" });
        showToast(copy.sharedDiscoveryPoolRemoved);
        await loadBootstrap(true);
        renderSettings();
      });
    });

    $("#logout-btn").addEventListener("click", async () => {
      await api("/api/auth/logout", { method: "POST" }).catch(() => {});
      state.bootstrap = null;
      state.textBundle.clear();
      showLogin();
    });

    const loadTokens = async () => {
      const listEl = $("#tokens-list");
      try {
        const data = await api("/api/account/tokens");
        const tokens = data.tokens || [];
        if (!tokens.length) {
          listEl.innerHTML = `<span class="muted-text">${copy.noAPITokensYet}</span>`;
          return;
        }
        listEl.innerHTML = tokens.map((t) => `
          <div style="display:flex; justify-content:space-between; align-items:center; gap:8px; padding:6px 0; border-bottom:1px solid var(--surface-muted); flex-wrap:wrap;">
            <span><strong>${esc(t.name)}</strong> · <span class="tag-pill">${esc(t.scope)}</span> · <span class="muted-text">${t.last_used_at ? format(copy.lastUsed, relativeTime(t.last_used_at)) : copy.neverUsed}</span></span>
            <button class="btn btn-subtle btn-sm btn-danger" data-revoke-token="${t.id}">${copy.revoke}</button>
          </div>
        `).join("");
        listEl.querySelectorAll("[data-revoke-token]").forEach((b) => {
          b.addEventListener("click", async () => {
            await api(`/api/account/tokens/${Number(b.dataset.revokeToken)}`, { method: "DELETE" });
            showToast(copy.tokenRevoked);
            loadTokens();
          });
        });
      } catch (err) {
        listEl.textContent = err.message;
      }
    };
    loadTokens();

    $("#create-token-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      try {
        const res = await api("/api/account/tokens", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            name: $("#new-token-name").value.trim(),
            scope: $("#new-token-scope").value,
          }),
        });
        $("#new-token-name").value = "";
        const rev = $("#new-token-reveal");
        rev.innerHTML = `
          <div style="margin-bottom:4px;"><strong>${copy.copyThisTokenNow}</strong> ${copy.tokenWarning}</div>
          <div style="display:flex; gap:8px; align-items:center; flex-wrap:wrap;">
            <code style="font-family:var(--font-mono); font-size:12.5px; word-break:break-all;">${esc(res.secret)}</code>
            <button type="button" class="btn btn-sm" id="copy-token-btn">${copy.copy}</button>
          </div>
        `;
        rev.classList.remove("hidden");
        $("#copy-token-btn").addEventListener("click", () => {
          navigator.clipboard.writeText(res.secret).then(() => showToast(copy.copiedToken));
        });
        loadTokens();
      } catch (err) {
        showToast(err.message);
      }
    });

    if (snap.user && snap.user.role === "admin") {
      const loadAdminUsers = async () => {
        const listEl = $("#admin-users-list");
        try {
          const data = await api("/api/admin/users");
          listEl.innerHTML = (data.users || []).map((u) => `
            <div style="display:flex; justify-content:space-between; align-items:center; gap:8px; padding:6px 0; border-bottom:1px solid var(--surface-muted); flex-wrap:wrap;">
              <span><strong>${esc(u.username)}</strong> · ${esc(u.role)} · <span class="muted-text">${esc(u.db_filename)}</span></span>
              <div style="display:flex; align-items:center; gap:6px;">
                <button class="btn btn-subtle btn-sm" data-reset-pw="${u.id}" data-reset-name="${esc(u.username)}">${copy.resetPassword}</button>
                ${u.id !== snap.user.id ? `<button class="btn btn-subtle btn-sm btn-danger" data-del-user="${u.id}">${copy.remove}</button>` : `<span class="muted-text">${copy.you}</span>`}
              </div>
            </div>
          `).join("");
          listEl.querySelectorAll("[data-reset-pw]").forEach((b) => {
            b.addEventListener("click", async () => {
              const name = b.dataset.resetName;
              const nextPw = prompt(format(copy.enterNewPasswordFor4, name));
              if (nextPw === null) return;
              try {
                await api(`/api/admin/users/${Number(b.dataset.resetPw)}/password`, {
                  method: "POST",
                  headers: { "Content-Type": "application/json" },
                  body: JSON.stringify({ password: nextPw }),
                });
                showToast(format(copy.passwordResetFor, name));
              } catch (err) {
                showToast(err.message);
              }
            });
          });
          listEl.querySelectorAll("[data-del-user]").forEach((b) => {
            b.addEventListener("click", async () => {
              if (!confirm(copy.deleteThisUserAccount)) return;
              await api(`/api/admin/users/${Number(b.dataset.delUser)}`, { method: "DELETE" });
              showToast(copy.userRemoved);
              loadAdminUsers();
            });
          });
        } catch (err) {
          listEl.textContent = err.message;
        }
      };
      loadAdminUsers();

      $("#admin-add-user-form").addEventListener("submit", async (e) => {
        e.preventDefault();
        try {
          await api("/api/admin/users", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
              username: $("#new-user-name").value.trim(),
              password: $("#new-user-pass").value,
              role: $("#new-user-role").value,
            }),
          });
          $("#new-user-name").value = "";
          $("#new-user-pass").value = "";
          showToast(copy.userCreated);
          loadAdminUsers();
        } catch (err) {
          showToast(err.message);
        }
      });
    }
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
          <h3>${copy.importExportOPML}</h3>
          <p>${copy.bringYourExistingSubscriptionsFrom}</p>
          <div id="sub-dropzone" class="dropzone">
            ${copy.dropAn} <strong>${copy.opml}</strong> ${copy.or} <strong>${copy.substackCsv}</strong> ${copy.fileHereOrClickTo}
            <input type="file" id="sub-opml-input" accept=".opml,.xml,.csv,text/xml,application/xml,text/csv" class="hidden" />
          </div>
          <div style="margin-top: 10px; display: flex; justify-content: flex-end;">
            <a href="/api/opml/export" class="btn btn-sm">${copy.exportOPML}</a>
          </div>
        </div>

        <div class="tool-card">
          <h3>${copy.subscribeToABlog}</h3>
          <p>${copy.pasteABlogHomepageOr}</p>
          <form id="sub-url-form" class="add-url-form">
            <input type="text" id="sub-url-input" placeholder="${copy.httpsDynomightNet}" />
            <button type="submit" class="btn btn-primary">${copy.add}</button>
          </form>
        </div>
      </div>

      <div class="tool-card" style="margin-bottom: 20px;">
        <div style="display:flex; justify-content:space-between; align-items:baseline; gap:10px; flex-wrap:wrap;">
          <h3>${copy.syncReadUnreadFromMiniflux}</h3>
          ${mfConfig.configured ? `<button id="mf-clear-btn" class="btn btn-subtle btn-sm">${copy.disconnect}</button>` : ""}
        </div>
        <p>${copy.pullReadUnreadStatusAnd}</p>
        <form id="mf-sync-form" style="display:flex; flex-direction:column; gap:10px;">
          <div style="display:flex; gap:8px; flex-wrap:wrap;">
            <input type="text" id="mf-url" placeholder="${copy.httpsMinifluxExampleCom}" value="${esc(mfConfig.url || "")}" style="flex:1; min-width:220px; padding:7px 10px; border:1px solid var(--border); border-radius:7px; font:inherit; font-size:13.5px;" />
            <input type="password" id="mf-key" placeholder="${mfConfig.configured ? copy.savedAPIKeyLeaveBlank : copy.minifluxAPIKeyXAuth}" style="flex:1; min-width:220px; padding:7px 10px; border:1px solid var(--border); border-radius:7px; font:inherit; font-size:13.5px;" />
            <button type="submit" id="mf-sync-btn" class="btn btn-primary">${copy.syncNow}</button>
          </div>
          <div style="display:flex; gap:18px; flex-wrap:wrap; font-size:13px; color:var(--ink-secondary);">
            <label style="display:flex; align-items:center; gap:6px; cursor:pointer;">
              <input type="checkbox" id="mf-push" ${mfConfig.push_read_state ? "checked" : ""} />
              ${copy.alsoMarkPostsReadIn}
            </label>
            <label style="display:flex; align-items:center; gap:6px; cursor:pointer;">
              <input type="checkbox" id="mf-import-feeds" />
              ${copy.importAnyMissingFeedsFrom}
            </label>
          </div>
        </form>
        <div id="mf-sync-result" class="muted-text" style="margin-top:8px;"></div>
      </div>

      <div class="section-header">
        <h2 class="section-title">${format(copy.allSubscriptions, data.feeds.length)}</h2>
        <span class="muted-text">${copy.adjustSubscriptionLevelsWithoutUnsubscribing}</span>
      </div>

      <div class="sub-table">
        ${data.feeds.length
          ? data.feeds.map((f) => `
              <div class="sub-row">
                <div class="sub-row-info">
                  <div class="sub-row-title" data-open-blog="${f.id}">${esc(f.title)}</div>
                  <div class="sub-row-meta">
                    ${format(copy.lastPublished, f.folder ? `${esc(f.folder)} · ` : "", f.last_published_at ? relativeTime(f.last_published_at) : copy.never, f.rule_count ? format(copy.filterRule, f.rule_count, f.rule_count > 1 ? copy.pluralSuffix : "") : "", f.fetch_error ? ` · <span style="color:#a1342a;">${esc(f.fetch_error)}</span>` : "")}
                  </div>
                  ${f.tags && f.tags.length ? `<div class="tag-list" style="margin-top:5px; margin-bottom:0;">${f.tags.map((t) => `<span class="tag-pill">#${esc(t)}</span>`).join("")}</div>` : ""}
                </div>
                <div style="display:flex; align-items:center; gap:8px;">
                  ${levelButtonsHtml(f.id, f.level)}
                  <button class="btn btn-subtle btn-sm btn-danger" data-delete-feed="${f.id}" title="${copy.removeSubscription}">${copy.removeIcon}</button>
                </div>
              </div>
            `).join("")
          : `<div style="padding: 20px; text-align:center;" class="muted-text">${copy.noSubscriptionsYet}</div>`}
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
      resultEl.textContent = copy.syncingWithMiniflux;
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
        const msg = format(copy.syncedPostsAcrossFeedsMarked, r.posts_matched, r.feeds_matched, r.marked_read, r.marked_unread, r.starred_synced, r.feeds_imported ? format(copy.feedsImported, r.feeds_imported) : "");
        resultEl.textContent = msg;
        showToast(copy.minifluxSyncComplete);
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
        showToast(copy.minifluxDisconnected);
        await loadBootstrap(true);
        renderSubscriptions();
      });
    }

    bindPostAndBlogClicks(mainEl);
    bindLevelButtons(mainEl);

    mainEl.querySelectorAll("[data-delete-feed]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const fid = Number(btn.dataset.deleteFeed);
        if (!confirm(copy.removeThisBlogAndIts)) return;
        await api(`/api/feeds/${fid}`, { method: "DELETE" });
        showToast(copy.subscriptionRemoved);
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
          <button class="btn btn-primary btn-sm" data-accept-sugg='${esc(JSON.stringify(s))}'>${copy.filterThose}</button>
          <button class="btn btn-sm" data-dismiss-sugg="${esc(s.signature)}">${copy.dismiss}</button>
        </div>
      </div>
    `).join("");

    mainEl.innerHTML = `
      <div style="margin-bottom: 12px;">
        <button class="btn btn-subtle btn-sm" id="back-to-menu">${copy.backToMenu}</button>
      </div>

      ${suggestionsHtml}

      <div class="blog-detail-head">
        <div class="blog-detail-top">
          <div>
            <h1 class="blog-detail-title">${esc(feed.title)}</h1>
            <div class="muted-text">
              ${format(copy.blogLastPublished, feed.last_published_at ? relativeTime(feed.last_published_at) : copy.never, feed.site_url ? ` · <a href="${esc(feed.site_url)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent);">${copy.visitSite}</a>` : "")}
            </div>
            <div id="blog-tags-slot" class="tag-editor" style="margin-top: 10px;"></div>
          </div>
          ${levelButtonsHtml(feed.id, feed.level)}
        </div>

        <div class="rules-box">
          <div class="section-title" style="margin-bottom: 4px;">${copy.filterRulesInstantPreviewBelow}</div>
          <form id="rule-form" class="rule-form">
            <span class="muted-text">${copy.hidePostsWhere}</span>
            <select id="rule-field">
              <option value="title">${copy.title}</option>
              <option value="word_count">${copy.wordCount}</option>
              <option value="tag">${copy.tag}</option>
              <option value="author">${copy.author}</option>
            </select>
            <select id="rule-op">
              <option value="contains">${copy.contains}</option>
              <option value="not_contains">${copy.doesnTContain}</option>
            </select>
            <input type="text" id="rule-val" placeholder='e.g. Open Thread' required />
            <button type="submit" class="btn btn-sm">${copy.addRule}</button>
          </form>
          ${rules.length ? `
            <div class="rule-pills">
              ${rules.map((r) => `
                <button class="rule-pill" data-delete-rule="${r.id}" title="${copy.clickToRemoveFilter}">
                  <span>${esc(r.label)}</span> <strong>${copy.removeIcon}</strong>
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
                    `<button class="rule-pill" data-delete-rule="${mr.id}" title="${copy.clickToRemoveThisFilter}">${format(copy.filtered, esc(mr.label))}</button>`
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
          : `<div class="muted-text" style="padding: 18px;">${copy.noPostsFetchedForThis}</div>`}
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
        opSel.innerHTML = `<option value="lt">${copy.lessThan}</option><option value="gt">${copy.moreThan}</option>`;
        valInput.type = "number";
        valInput.placeholder = copy.eG500;
      } else {
        opSel.innerHTML = `<option value="contains">${copy.contains}</option><option value="not_contains">${copy.doesnTContain}</option>`;
        valInput.type = "text";
        valInput.placeholder = copy.eGOpenThread;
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
        showToast(copy.filterRuleAdded);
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

  function feedbackPath(post, action) {
    const prefix = post.is_discovery ? "/api/discovery/posts" : "/api/posts";
    return `${prefix}/${post.id}/${action}`;
  }

  async function openPost(postId, isDiscovery = false, ticket = null) {
    hideFootnote();
    let post = !isDiscovery ? (state.textBundle.get(postId) || null) : null;
    let suggestions = [];
    const postEndpoint = isDiscovery ? `/api/discovery/posts/${postId}` : `/api/posts/${postId}`;

    if (post) {
      if (navigator.onLine) {
        api(postEndpoint)
          .then((d) => {
            if (d && d.post) state.textBundle.set(postId, d.post);
            if (state.activePost === post && d && d.suggestions) {
              renderReaderSuggestions(d.suggestions);
            }
          })
          .catch(() => {});
      }
    } else {
      const data = await api(postEndpoint);
      post = data.post;
      suggestions = data.suggestions || [];
      if (!isDiscovery) state.textBundle.set(postId, post);
    }
    state.activePost = post;
    stopObservingPicks();
    state.readTicket = ticket;
    state.readReported = false;
    state.readSeconds = 0;
    state.lastSavedSecondsAt = document.hidden ? 0 : Date.now();

    const postHost = siteHandle(post.url, "").replace(/^@/, "");
    $("#reader-blog-btn").textContent = post.feed_level === "pool" && postHost
      ? format(copy.viaSource, postHost, post.feed_title)
      : post.feed_title;
    $("#reader-title").textContent = post.title;
    const rt = readTimeLabel(post.word_count);
    $("#reader-meta-pill").textContent = [
      rt,
      post.word_count ? format(copy.words, post.word_count.toLocaleString()) : "",
    ].filter(Boolean).join(" · ");

    const bylineParts = [
      postHost && post.feed_level === "pool" ? postHost : "",
      post.author ? format(copy.authorByline, post.author) : "",
      post.published_at ? new Date(post.published_at).toLocaleDateString(undefined, { year: "numeric", month: "long", day: "numeric" }) : "",
    ].filter(Boolean);
    $("#reader-byline").textContent = bylineParts.join(" · ");
    $("#reader-blog-btn").disabled = isDiscovery;
    $("#reader-offline").classList.toggle("hidden", isDiscovery);
    $("#reader-tags-slot").replaceChildren();
    if (!isDiscovery) mountTagEditor($("#reader-tags-slot"), post.tags || [], async (nextTags) => {
      const resp = await api(`/api/posts/${post.id}/tags`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ tags: nextTags }),
      });
      if (state.activePost === post) {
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

    $("#reader-body").innerHTML = post.content_html || `<p class="muted-text">${copy.thisFeedOnlyProvidedA} <a href="${esc(post.url)}" target="_blank" rel="noopener noreferrer">${copy.openOriginalPost}</a></p>`;
    updateRatingButtons(post.rating);
    updateReaderSaveButton(Boolean(post.saved_at));
    updateReaderOfflineButton(state.offlineIds.has(post.id));
    $("#reader-listen").classList.toggle("hidden", isDiscovery || !post.audio_url);
    const subBtn = $("#reader-subscribe");
    const canSubscribe = post.feed_level === "pool" && Boolean(post.url);
    subBtn.classList.toggle("hidden", !canSubscribe);
    subBtn.disabled = false;
    subBtn.textContent = copy.subscribe;
    renderReaderSuggestions(suggestions);
    enhanceFootnotes($("#reader-body"));

    // For summary-only feeds (like Kagi Small Web, Lobsters, HN), automatically pull full article text
    const isShortStub = (post.word_count || 0) < 120 && post.url && post.audio_mime !== "audio/youtube";
    if (isShortStub && navigator.onLine) {
      const loadingNote = document.createElement("p");
      loadingNote.className = "muted-text";
      loadingNote.textContent = format(copy.loadingFullArticleFrom, postHost || copy.originalSite);
      $("#reader-body").appendChild(loadingNote);

      const fetchFullEndpoint = post.is_discovery
        ? `/api/discovery/posts/${post.id}/fetch-full`
        : `/api/posts/${post.id}/fetch-full`;
      api(fetchFullEndpoint, { method: "POST" })
        .then((res) => {
          if (state.activePost !== post) return;
          loadingNote.remove();
          if (res.fetched && res.post && res.post.content_html) {
            post.content_html = res.post.content_html;
            post.word_count = res.post.word_count;
            $("#reader-body").innerHTML = res.post.content_html;
            const newRt = readTimeLabel(res.post.word_count);
            $("#reader-meta-pill").textContent = [
              newRt,
              res.post.word_count ? format(copy.words, res.post.word_count.toLocaleString()) : "",
            ].filter(Boolean).join(" · ");
            enhanceFootnotes($("#reader-body"));
          }
        })
        .catch(() => {
          loadingNote.textContent = copy.summaryOnlyFeedUseOriginal;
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
    if (finished && !state.activePost.is_discovery && !state.activePost.saved_at) {
      evictPrecachedPost(closedId);
    }
    hideFootnote();
    readerOverlay.classList.add("hidden");
    document.body.style.overflow = "";
    state.activePost = null;
    state.readTicket = null;
    loadBootstrap(true).then(() => renderCurrentView()).catch(() => renderCurrentView());
  }

  function updateRatingButtons(rating) {
    $("#rate-like").classList.toggle("active-like", rating === 1);
    $("#rate-dislike").classList.toggle("active-dislike", rating === -1);
  }

  function updateReaderSaveButton(isSaved) {
    const btn = $("#reader-save");
    btn.classList.toggle("active-save", isSaved);
    btn.textContent = isSaved ? copy.saved : copy.saveBookmark;
  }

  function updateReaderOfflineButton(isOffline) {
    const btn = $("#reader-offline");
    btn.classList.toggle("active-offline", isOffline);
    btn.textContent = isOffline ? copy.offline : copy.downloadOffline;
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
          <button class="btn btn-primary btn-sm" id="reader-accept-sugg">${copy.filterThose}</button>
          <button class="btn btn-sm" id="reader-dismiss-sugg">${copy.dismiss}</button>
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
      showToast(copy.filterRuleAdded);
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
    const post = state.activePost;
    if (!post) return;
    const postId = post.id;
    const progress = currentScrollRatio();
    const now = Date.now();
    const addSeconds = state.lastSavedSecondsAt ? Math.min(120, Math.max(0, (now - state.lastSavedSecondsAt) / 1000)) : 0;
    state.lastSavedSecondsAt = document.hidden ? 0 : now;
    state.readSeconds += addSeconds;
    const expected = Math.max(20, (post.word_count || 0) / 4);
    if (state.readTicket && !state.readReported && progress >= 0.5 && state.readSeconds >= Math.max(5, expected * 0.225)) {
      reportOutcome(state.readTicket, "read");
      state.readReported = true;
    }
    if (post.is_discovery) return;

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

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      stopObservingPicks();
      if (state.activePost) flushReadingState(true);
    } else {
      state.lastSavedSecondsAt = Date.now();
      observePicks();
    }
  });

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

  async function playAudioPost(postId, ticket = null) {
    showToast(copy.loadingAudio);
    const data = await api(`/api/posts/${postId}`);
    const post = data.post;
    if (!post.audio_url) {
      showToast(copy.noAudioStreamFoundFor);
      return;
    }

    if (state.audioPost && state.audioPost.id !== post.id) {
      flushAudioProgress(true);
    }

    state.audioPost = post;
    state.audioTicket = ticket;
    state.audioSeconds = 0;
    state.audioLastSavedAt = Date.now();

    $("#audio-title").textContent = post.title;
    $("#audio-sub").textContent = `${post.feed_title}${post.audio_mime === "audio/youtube" ? copy.youtubeAudio : copy.podcast}`;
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
        title: post.title || copy.podcastEpisode,
        artist: post.feed_title || copy.calmReader,
        album: copy.calmReader,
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
      showToast(copy.offlineStorageRequiresHTTPSOr);
      return;
    }
    const origText = btnEl ? btnEl.textContent : "";
    if (btnEl) {
      btnEl.disabled = true;
      btnEl.textContent = hasAudio ? copy.fetching : copy.saving;
    }
    try {
      const cache = await caches.open(OFFLINE_CACHE);
      const postResp = await fetch(`/api/posts/${postId}`);
      if (!postResp.ok) throw new Error(copy.failedToFetchArticle);
      await cache.put(`/api/posts/${postId}`, postResp.clone());

      if (hasAudio) {
        showToast(copy.downloadingAudioForOfflinePlayback);
        const audioResp = await fetch(`/api/posts/${postId}/audio?download=1`);
        if (!audioResp.ok) throw new Error(copy.failedToDownloadAudio);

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
              btnEl.textContent = format(copy.downloadProgress, Math.min(99, Math.round((received / total) * 100)));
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
      showToast(hasAudio ? copy.podcastSavedForOfflinePlayback : copy.articleSavedForOfflineReading);
    } catch (err) {
      showToast(format(copy.offlineDownloadFailed, err.message));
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
    showToast(copy.removedFromOfflineStorage);
  }

  function flushAudioProgress(immediate = false) {
    if (!state.audioPost) return;
    if (!Number.isFinite(audioEl.duration) || audioEl.duration <= 0) return;
    const progress = Math.max(0, Math.min(1, audioEl.currentTime / audioEl.duration));
    const now = Date.now();
    const addSeconds = state.audioLastSavedAt ? Math.min(10, Math.max(0, (now - state.audioLastSavedAt) / 1000)) : 0;
    state.audioLastSavedAt = audioEl.paused ? 0 : now;
    state.audioSeconds += addSeconds;
    if (state.audioTicket && progress >= 0.5 && state.audioSeconds >= Math.max(5, audioEl.duration * 0.225)) {
      reportOutcome(state.audioTicket, "read");
      state.audioTicket = null;
    }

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
    state.audioLastSavedAt = Date.now();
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
    $("#audio-speed").textContent = format(copy.playbackSpeed, rate);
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
      el.addEventListener("click", () => openPost(Number(el.dataset.openPost), el.dataset.isDiscovery === "1", cardTicket(el)));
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
        const isDisc = btn.dataset.isDiscovery === "1";
        const currentlyDismissed = btn.dataset.isDismissed === "1";
        const nextDismissed = !currentlyDismissed;
        const ticket = cardTicket(btn);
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

        const ep = isDisc ? `/api/discovery/posts/${postId}/dismiss` : `/api/posts/${postId}/dismiss`;
        const data = await api(ep, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ dismissed: nextDismissed }),
        });

        reportOutcome(ticket, nextDismissed ? "dismiss" : "restore");
        if (nextDismissed) {
          if (!isDisc) evictPrecachedPost(postId);
          const suggMsg = data.suggestions && data.suggestions.length
            ? format(copy.dismissed2, data.suggestions[0].message)
            : copy.dismissedMarkedNotInterested;
          showToast(suggMsg, {
            label: copy.undo,
            onClick: async () => {
              await api(ep, {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ dismissed: false }),
              });
              reportOutcome(ticket, "restore");
              await loadBootstrap(true);
              renderCurrentView();
            },
          });
        } else {
          showToast(copy.postRestored);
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
        btn.textContent = copy.subscribing;
        try {
          const resp = await api("/api/feeds", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ url: origin, level: "regular" }),
          });
          reportOutcome(cardTicket(btn), "subscribe");
          btn.textContent = copy.subscribed;
          showToast(format(copy.subscribedTo, resp.feed.title));
        } catch (err) {
          btn.disabled = false;
          btn.textContent = copy.subscribe;
          showToast(err.message);
        }
      });
    });

    root.querySelectorAll("[data-play-audio]").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        playAudioPost(Number(btn.dataset.playAudio), cardTicket(btn));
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
        const isDisc = btn.dataset.isDiscovery === "1";
        const nextSaved = btn.dataset.isSaved !== "1";
        const ep = isDisc ? `/api/discovery/posts/${postId}/save` : `/api/posts/${postId}/save`;
        await api(ep, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ saved: nextSaved }),
        });
        reportOutcome(cardTicket(btn), nextSaved ? "save" : "unsave");
        showToast(nextSaved ? copy.savedPost : copy.removedFromSaved);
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
          showToast(data.suggestions[0].message + copy.openBlogToFilter);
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
          showToast(format(copy.setTo, btn.textContent));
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
    showToast(copy.importingOPML);
    try {
      const data = await api("/api/opml/import", { method: "POST", body: form });
      showToast(format(copy.importedNewFeedsAlreadySubscribed, data.imported, data.existing));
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
    showToast(copy.discoveringFeed);
    try {
      const data = await api("/api/feeds", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ url }),
      });
      inputEl.value = "";
      showToast(format(copy.subscribedTo, data.feed.title));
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
    showToast(copy.refreshingFeedsInBackground);
  });

  $("#settings-btn").addEventListener("click", () => navigate("settings"));

  // Feature-request footer dialog: composes a mailto in the user's own mail app.
  // Guardrails: 1500-char cap, non-empty message, 5-minute cooldown between sends.
  const FEATURE_REQ_MAX = 1500;
  const FEATURE_REQ_COOLDOWN_MS = 5 * 60 * 1000;
  const featureOverlay = $("#feature-request-overlay");
  const featureText = $("#feature-request-text");
  const featureCount = $("#feature-request-count");
  const featureError = $("#feature-request-error");
  const closeFeatureDialog = () => featureOverlay.classList.add("hidden");
  $("#feature-request-btn").addEventListener("click", () => {
    featureError.classList.add("hidden");
    featureOverlay.classList.remove("hidden");
    featureText.focus();
  });
  $("#feature-request-close").addEventListener("click", closeFeatureDialog);
  featureText.addEventListener("input", () => {
    featureCount.textContent = `${featureText.value.length}/${FEATURE_REQ_MAX}`;
  });
  $("#feature-request-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const msg = featureText.value.trim();
    if (!msg) {
      featureError.textContent = copy.featureRequestEmpty;
      featureError.classList.remove("hidden");
      return;
    }
    if (msg.length > FEATURE_REQ_MAX) {
      featureError.textContent = format(copy.featureRequestTooLong, FEATURE_REQ_MAX);
      featureError.classList.remove("hidden");
      return;
    }
    const last = parseInt(localStorage.getItem("featureRequestAt") || "0", 10);
    if (Date.now() - last < FEATURE_REQ_COOLDOWN_MS) {
      closeFeatureDialog();
      showToast(copy.featureRequestCooldown);
      return;
    }
    localStorage.setItem("featureRequestAt", String(Date.now()));
    const href = `mailto:taylor@teukka.tech?subject=${encodeURIComponent("Calm Reader Feature Request")}&body=${encodeURIComponent(msg)}`;
    closeFeatureDialog();
    featureText.value = "";
    featureCount.textContent = `0/${FEATURE_REQ_MAX}`;
    showToast(copy.featureRequestOpening);
    window.location.href = href;
  });

  $("#reader-close").addEventListener("click", closeReader);
  $("#reader-blog-btn").addEventListener("click", () => {
    if (!state.activePost) return;
    const fid = state.activePost.feed_id;
    closeReader();
    navigate("blog", fid);
  });

  async function toggleRating(targetRating) {
    const post = state.activePost;
    if (!post) return;
    const ticket = state.readTicket;
    const next = post.rating === targetRating ? 0 : targetRating;
    const data = await api(feedbackPath(post, "rating"), {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ rating: next }),
    });
    reportOutcome(ticket, next === 1 ? "like" : next === -1 ? "dislike" : "neutral");
    if (state.activePost !== post) return;
    post.rating = data.post.rating;
    updateRatingButtons(data.post.rating);
    renderReaderSuggestions(data.suggestions || []);
  }

  $("#rate-like").addEventListener("click", () => toggleRating(1));
  $("#rate-dislike").addEventListener("click", () => toggleRating(-1));
  $("#reader-subscribe").addEventListener("click", async () => {
    if (!state.activePost || !state.activePost.url) return;
    const ticket = state.readTicket;
    const btn = $("#reader-subscribe");
    btn.disabled = true;
    btn.textContent = copy.subscribing;
    try {
      const resp = await api("/api/feeds", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ url: state.activePost.url, level: "regular" }),
      });
      reportOutcome(ticket, "subscribe");
      btn.textContent = copy.subscribed;
      showToast(format(copy.subscribedTo, resp.feed.title));
    } catch (err) {
      btn.disabled = false;
      btn.textContent = copy.subscribe;
      showToast(err.message);
    }
  });
  $("#reader-listen").addEventListener("click", () => {
    if (state.activePost) playAudioPost(state.activePost.id, state.readTicket);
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
    const post = state.activePost;
    if (!post) return;
    const ticket = state.readTicket;
    const nextSaved = !post.saved_at;
    const data = await api(feedbackPath(post, "save"), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ saved: nextSaved }),
    });
    reportOutcome(ticket, nextSaved ? "save" : "unsave");
    if (state.activePost !== post) return;
    post.saved_at = data.post.saved_at;
    updateReaderSaveButton(Boolean(data.post.saved_at));
    showToast(nextSaved ? copy.savedPost : copy.removedFromSaved);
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
        searchResults.innerHTML = `<div class="muted-text" style="padding:10px;">${format(copy.noMatchesFor, esc(q))}</div>`;
      } else {
        let html = "";
        if (data.feeds.length) {
          html += `<div class="search-group-title">${copy.blogs}</div>`;
          html += data.feeds.map((f) => `
            <button class="search-item" data-search-blog="${f.id}">
              <span class="search-item-title">${esc(f.title)}</span>
              <span class="search-item-meta">${f.last_published_at ? relativeTime(f.last_published_at) : ""}</span>
            </button>
          `).join("");
        }
        if (data.posts.length) {
          html += `<div class="search-group-title">${copy.posts}</div>`;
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
    showToast(copy.backOnline);
  });
  window.addEventListener("offline", () => {
    syncOnlineBanner();
    showToast(copy.offlineModeCachedArticlesDownloaded);
  });

  $("#login-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = $("#login-submit");
    const username = $("#login-username").value.trim();
    const password = $("#login-password").value;
    if (authMode === "register" && password !== $("#login-confirm").value) {
      $("#login-error").textContent = copy.passwordsDoNotMatch;
      return;
    }
    btn.disabled = true;
    $("#login-error").textContent = "";
    const endpoint = authMode === "register" ? "/api/auth/register" : "/api/auth/login";
    try {
      await api(endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ username, password }),
      });
      hideLogin();
      await loadBootstrap(true);
      navigate("menu");
    } catch (err) {
      $("#login-error").textContent = err.message;
    } finally {
      btn.disabled = false;
    }
  });

  // Boot: register Service Worker, index offline vault, and render
  syncOnlineBanner();
  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register("/sw.js").catch(() => {});
  }
  refreshOfflineIndex().then(() => renderCurrentView().catch(() => {}));
})();
