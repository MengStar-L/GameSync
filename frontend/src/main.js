// ============================================================
// main.js —— 启动：窗控 / chrome 导航 / 路由注册 / Bootstrap / 事件
// ============================================================

import { api } from "./api.js";
import { store } from "./store.js";
import { router } from "./router.js";
import { ui, toast } from "./ui.js";
import { routeForSearchInput } from "./navigation-search.js";

import { mount as mountLibrary } from "./views/library.js";
import { mount as mountSteam } from "./views/steam.js";
import { mount as mountGame } from "./views/game.js";
import { mount as mountTags } from "./views/tags.js";
import { mount as mountAccounts } from "./views/accounts.js";
import { mount as mountActivity } from "./views/activity.js";
import { mount as mountSettings } from "./views/settings.js";
import { mount as mountWelcome } from "./views/welcome.js";

/* ---------------- 窗控 ---------------- */

function bindWindowControls() {
  document.getElementById("wc-min")?.addEventListener("click", () => api.window.minimise());
  const maximise = document.getElementById("wc-max");
  maximise?.addEventListener("click", async () => {
    try {
      await api.window.toggleMaximise();
    } finally {
      window.setTimeout(syncMaximized, 120);
    }
  });
  document.getElementById("wc-close")?.addEventListener("click", () => api.window.hide());

  function syncMaximized() {
    Promise.resolve(api.window.isMaximised())
      .then((m) => {
        document.body.classList.toggle("is-maximized", Boolean(m));
        if (maximise) {
          maximise.title = m ? "还原" : "最大化";
          maximise.setAttribute("aria-label", maximise.title);
        }
      })
      .catch(() => {});
  }
  let t = 0;
  window.addEventListener("resize", () => {
    window.clearTimeout(t);
    t = window.setTimeout(syncMaximized, 120);
  });
  syncMaximized();
}

/* ---------------- chrome：导航页签 + 墨条 ---------------- */

const NAV_PAGES = ["library", "steam", "tags", "accounts", "activity", "settings"];

function bindChromeNav() {
  const nav = document.getElementById("chrome-nav");
  const inkBar = document.getElementById("chrome-tab-ink");
  const settingsTab = nav.querySelector('.chrome-tab[data-page="settings"]');
  const updateDot = settingsTab?.querySelector(".chrome-update-dot");

  const updateUpdateBadge = () => {
    const visible = store.select.hasUpdateNotice();
    if (updateDot) updateDot.hidden = !visible;
    if (settingsTab) {
      settingsTab.setAttribute("aria-label", visible ? "设置，有新版本" : "设置");
      settingsTab.title = visible ? "发现新版本" : "";
    }
  };
  store.subscribe(updateUpdateBadge);
  updateUpdateBadge();

  nav.addEventListener("click", (e) => {
    const tab = e.target.closest(".chrome-tab");
    if (tab?.dataset.page) router.navigate(tab.dataset.page);
  });

  const updateInk = (page) => {
    const active = nav.querySelector(`.chrome-tab[data-page="${page}"]`);
    nav.querySelectorAll(".chrome-tab").forEach((t) => {
      t.classList.toggle("active", t === active);
      if (t === active) t.setAttribute("aria-current", "page");
      else t.removeAttribute("aria-current");
    });
    if (active) {
      inkBar.style.left = `${active.offsetLeft + 6}px`;
      inkBar.style.width = `${active.offsetWidth - 12}px`;
      inkBar.style.opacity = "1";
    } else {
      inkBar.style.opacity = "0";
    }
  };

  router.onChange(({ page }) => {
    // 详情页归属游戏库页签
    updateInk(page === "game" ? "library" : NAV_PAGES.includes(page) ? page : "");
  });
  window.addEventListener("resize", () => updateInk(router.current.page === "game" ? "library" : router.current.page));
}

/* ---------------- chrome：搜索 / 同步全部 / 状态 ---------------- */

function bindChromeTools() {
  const box = document.getElementById("chrome-search");
  const input = document.getElementById("chrome-search-input");
  const clearBtn = document.getElementById("chrome-search-clear");

  input.addEventListener("input", () => {
    box.classList.toggle("has-value", Boolean(input.value));
    store.actions.setSearch(input.value);
    const targetPage = routeForSearchInput(router.current.page, input.value);
    if (targetPage !== router.current.page) router.navigate(targetPage);
  });
  clearBtn.addEventListener("click", () => {
    input.value = "";
    box.classList.remove("has-value");
    store.actions.setSearch("");
    input.focus();
  });
  window.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === "f") {
      e.preventDefault();
      input.focus();
      input.select();
    }
  });

  const syncBtn = document.getElementById("chrome-sync-all");
  syncBtn.addEventListener("click", () => store.actions.syncAll());

  const net = document.getElementById("chrome-net");
  const netText = document.getElementById("chrome-net-text");
  store.subscribe(() => {
    const { state: netState, message } = store.select.netStatus();
    net.className = `chrome-net ${netState}`;
    net.title = message || "";
    netText.textContent =
      {
        online: "已连接",
        offline: "离线",
        syncing: "同步中",
        checking: "检测中",
        retrying: "重试中",
        pending: "等待中",
        degraded: "部分可用",
        // 后端 catalog:sync_state 词表：queued/syncing/retrying/succeeded
        queued: "排队中",
        succeeded: "已同步",
      }[netState] || "状态未知";
    syncBtn.classList.toggle("busy", store.select.syncingAll());
  });
}

/* ---------------- 启动 ---------------- */

async function boot() {
  bindWindowControls();
  bindChromeNav();
  bindChromeTools();

  const ctx = { store, api, ui, router };
  router.register(
    {
      library: mountLibrary,
      steam: mountSteam,
      game: mountGame,
      tags: mountTags,
      accounts: mountAccounts,
      activity: mountActivity,
      settings: mountSettings,
      welcome: mountWelcome,
    },
    ctx,
    document.getElementById("view"),
  );

  store.actions.bindBackendEvents();
  let prompts = Promise.resolve();
  function offerSetup(item) {
    if (!item?.appId) return;
    prompts = prompts.then(async () => {
      const setup = await ui.confirm({
        message: `《${item.name}》还没有在本机配置存档。要加入 GameSync 吗？`,
        confirmText: "立即配置",
        cancelText: "本次忽略",
      });
      if (setup) router.navigate("steam", { setupAppId: item.appId });
    }).catch(() => toast("请在 Steam 页面配置存档", "warn"));
  }
  api.onEvent("steam:unmanaged", offerSetup);
  let booted = false;
  let requestedSetup = "";
  api.onEvent("steam:configure", (item) => {
    if (!item?.appId) return;
    if (!booted) requestedSetup = item.appId;
    else router.navigate("steam", { setupAppId: item.appId });
  });

  if (api.isMock) {
    console.info("[GameSync] mock 模式：浏览器试驾，数据为演示样例");
    // 浏览器控制台调试钩子（仅 mock 模式暴露）
    if (Object.isExtensible(window)) window.__gs = { store, api, router };
  }

  try {
    const [first] = await Promise.all([
      api.IsFirstLaunch().catch(() => false),
      store.actions.boot(),
    ]);
    router.navigate(first ? "welcome" : "library", {}, { push: false });
    booted = true;
    if (requestedSetup) router.navigate("steam", { setupAppId: requestedSetup });
    for (const item of window.gamesyncPendingSetup || []) offerSetup(item);
    if (window.gamesyncLastSession) {
      const report = ui.h("aside", { class: "session-report", role: "status" },
        ui.h("strong", {}, "上次游戏"),
        ui.h("span", {}, window.gamesyncLastSession),
        ui.h("button", { onclick: () => router.navigate("activity") }, "查看动态"),
        ui.h("button", { onclick: () => report.remove() }, "关闭"),
      );
      document.getElementById("view").before(report);
      window.gamesyncReportShown?.();
    }
    if (window.gamesyncManualSession) {
      toast("本次启动已暂停定时同步，可从托盘菜单恢复。", "info");
    }
  } catch (e) {
    console.error(e);
    toast(`初始化失败：${e?.message || e}`, "err");
    router.navigate("library", {}, { push: false });
  }

  // rAF 在隐藏页签下会被冻结，用定时器兜底保证帷幕一定揭开
  let unveiled = false;
  const unveil = () => {
    if (!unveiled) {
      unveiled = true;
      document.body.classList.remove("booting");
    }
  };
  requestAnimationFrame(() => requestAnimationFrame(unveil));
  window.setTimeout(unveil, 400);
}

boot();
