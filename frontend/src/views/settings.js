import { createSelectField } from "../settings-select.js";
import {
  GAME_CARD_MODE_CLASSIC,
  GAME_CARD_MODE_OVERLAY_HOVER,
  GAME_CARD_MODE_OVERLAY_PERSISTENT,
  normalizeGameCardMode,
} from "../game-card-mode.js";

// ============================================================
// views/settings.js —— 设置页（前缀 .set-）
// 左锚点目录 + 右分区卡片：本地路径 / 设备信息 / 软件更新 /
// 同步偏好 / 架构说明 / 备份与恢复。
// 页面只在挂载时整体构建一次（保护表单焦点）；
// store 变化时仅局部刷新只读 kv（数据目录/设备/云端目录状态）。
// ============================================================

const SECTIONS = [
  { key: "paths", label: "本地路径", icon: "folder" },
  { key: "device", label: "设备信息", icon: "monitor" },
  ...(globalThis.gamesyncLinux ? [{ key: "steam", label: "Steam 集成", icon: "gamepad" }] : []),
  { key: "update", label: "软件更新", icon: "rocket" },
  { key: "prefs", label: "同步偏好", icon: "sliders" },
  { key: "arch", label: "架构说明", icon: "database" },
  { key: "backup", label: "备份与恢复", icon: "archive" },
];

export function isUpdateAvailable(result) {
  return result?.status === "available";
}

export function mount(root, ctx) {
  const { store, api, ui } = ctx;
  const { h, icon, iconEl, fmtTime, toast, skeleton } = ui;

  let disposed = false;
  const errMsg = (e) => e?.message || String(e || "未知错误");
  const prefsInit = store.select.preferences();

  /* 异步按钮防重复：busy 期间禁点，结束后恢复 */
  async function withBusy(btn, fn) {
    if (btn.classList.contains("busy")) return;
    btn.classList.add("busy");
    btn.disabled = true;
    try {
      await fn();
    } finally {
      btn.classList.remove("busy");
      btn.disabled = false;
    }
  }

  function kvRow(label, valueNode, mono = false) {
    const v = h("span", { class: `kv-v${mono ? " mono" : ""}` });
    if (valueNode != null) v.append(valueNode.nodeType ? valueNode : document.createTextNode(String(valueNode)));
    return { row: h("div", { class: "kv" }, h("span", { class: "kv-k" }, label), v), value: v };
  }

  function section(key, title, ...content) {
    return h(
      "section",
      { class: "set-sec", id: `set-sec-${key}` },
      h("h2", { class: "set-sec-title" }, title),
      h("div", { class: "card set-card" }, ...content),
    );
  }

  /* ---------------- 1. 本地路径 ---------------- */

  const dataDirKv = kvRow("数据目录", store.select.dataDir() || "—", true);

  const openDirBtn = h(
    "button",
    {
      class: "btn",
      onClick: () => {
        const dir = store.select.dataDir();
        if (!dir) {
          toast("数据目录未知", "warn");
          return;
        }
        Promise.resolve(api.OpenPath(dir)).catch((e) => toast(`打开失败：${errMsg(e)}`, "err"));
      },
    },
    iconEl("folderOpen"),
    "打开数据目录",
  );

  function localPathField(label, value, dialogTitle) {
    const input = h("input", {
      class: "input",
      value: value || "",
      placeholder: "未设置",
      autocomplete: "off",
      spellcheck: "false",
    });
    const browseBtn = h(
      "button",
      {
        class: "btn",
        type: "button",
        onClick: () =>
          withBusy(browseBtn, async () => {
            try {
              const path = await api.PickFolder({ title: dialogTitle, defaultDirectory: input.value.trim() });
              if (path) input.value = path;
            } catch (e) {
              toast(`选择路径失败：${errMsg(e)}`, "err");
            }
          }),
      },
      iconEl("folderOpen"),
      "浏览",
    );
    return {
      field: h(
        "div",
        { class: "field" },
        h("span", { class: "field-label" }, label),
        h("div", { class: "input-row" }, input, browseBtn),
      ),
      input,
    };
  }

  const steamInstallPath = localPathField(
    "Steam 游戏路径",
    prefsInit.defaultSteamInstallDir,
    "选择 Steam 游戏路径",
  );
  const steamSavePath = localPathField(
    "Steam 游戏存档路径",
    prefsInit.defaultSteamSaveDir,
    "选择 Steam 游戏存档路径",
  );
  const thirdInstallPath = localPathField(
    "第三方游戏路径",
    prefsInit.defaultThirdInstallDir,
    "选择第三方游戏路径",
  );

  const savePathsBtn = h(
    "button",
    {
      class: "btn btn-primary",
      onClick: () =>
        withBusy(savePathsBtn, async () => {
          try {
            await store.actions.savePreferences({
              defaultSteamInstallDir: steamInstallPath.input.value.trim(),
              defaultSteamSaveDir: steamSavePath.input.value.trim(),
              defaultThirdInstallDir: thirdInstallPath.input.value.trim(),
            });
            toast("本地路径已保存", "ok");
          } catch (e) {
            toast(`保存失败：${errMsg(e)}`, "err");
          }
        }),
    },
    iconEl("check"),
    "保存路径",
  );

  const secPaths = section(
    "paths",
    "本地路径",
    h("div", { class: "set-kvs" }, dataDirKv.row),
    h("div", { class: "set-actions" }, openDirBtn),
    h(
      "div",
      { class: "set-local-path-list" },
      steamInstallPath.field,
      steamSavePath.field,
      thirdInstallPath.field,
    ),
    h("div", { class: "set-actions" }, savePathsBtn),
  );

  /* ---------------- 2. 设备信息 ---------------- */

  const devNameKv = kvRow("设备名", "—");
  const devPlatKv = kvRow("平台", "—");
  const devIdKv = kvRow("设备 ID", "—", true);
  const devStartKv = kvRow("最近启动", "—");

  const secDevice = section(
    "device",
    "设备信息",
    h("div", { class: "set-kvs" }, devNameKv.row, devPlatKv.row, devIdKv.row, devStartKv.row),
  );

  const steamSections = [];
  if (globalThis.gamesyncLinux) {
    const configure = h("button", {
      class: "btn",
      onClick: () => withBusy(configure, async () => {
        try {
          if (await ui.confirm({
            message: "将重启 GameSync 并重新选择 Steam 集成。若要关闭集成，请先完全退出 Steam，以便移除本程序写入的启动选项。",
            confirmText: "重启并设置",
            cancelText: "取消",
          })) await globalThis.gamesyncConfigureSteam();
        } catch (e) {
          toast(errMsg(e), "err");
        }
      }),
    }, "更改集成设置");
    steamSections.push(section("steam", "Steam 集成",
      h("p", { class: "set-note" }, globalThis.gamesyncSteamEnabled
        ? "已启用 · 登录桌面后自动运行，检测 Steam 游戏并按设置同步。启动选项会在 Steam 完全退出后自动更新。"
        : "未启用 · 可手动管理游戏和同步存档。启用后会自动检测 Steam 游戏并配置启动前同步。"),
      h("div", { class: "set-actions" }, configure)));
  }

  /* ---------------- 3. 软件更新 ---------------- */

  const verKv = kvRow("当前版本", skeleton("set-skel-line"));
  const chanKv = kvRow("更新渠道", skeleton("set-skel-line"));
  const buildKv = kvRow("构建时间", skeleton("set-skel-line"));

  const updateResult = h("div", { class: "set-update-result" });

  function renderUpdateAvailable(res) {
    updateResult.innerHTML = "";
    const dlBtn = h(
      "button",
      {
        class: "btn btn-primary",
        onClick: () =>
          withBusy(dlBtn, async () => {
            try {
              const dl = await api.DownloadUpdate({ version: res.latestVersion, asset: res.asset });
              const yes = await ui.confirm({
                message: "下载完成，立即重启安装？",
                confirmText: "重启安装",
                cancelText: "稍后再说",
              });
              if (yes) await api.ApplyUpdateAndRestart(dl);
            } catch (e) {
              toast(`更新失败：${errMsg(e)}`, "err");
            }
          }),
      },
      iconEl("download"),
      "下载并安装",
    );
    const notes = String(res.notes || "")
      .split("\n")
      .map((s) => s.trim())
      .filter(Boolean);
    updateResult.append(
      h(
        "div",
        { class: "set-update-avail" },
        h(
          "div",
          { class: "set-update-avail-head" },
          h("span", { class: "set-update-glyph", html: icon("sparkles") }),
          h(
            "div",
            { class: "set-update-avail-main" },
            h("div", { class: "set-update-ver" }, `发现新版本 ${res.latestVersion || ""}`),
            res.publishedAt ? h("div", { class: "set-update-date" }, `发布于 ${fmtTime(res.publishedAt)}`) : null,
          ),
        ),
        notes.length
          ? h("div", { class: "set-update-notes" }, notes.map((line) => h("div", { class: "set-update-note" }, line)))
          : null,
        h("div", { class: "set-update-dl" }, dlBtn),
      ),
    );
  }

  function renderUpdateBlocked(res) {
    updateResult.innerHTML = "";
    updateResult.append(
      h(
        "div",
        { class: "set-update-avail" },
        h(
          "div",
          { class: "set-update-avail-head" },
          h("span", { class: "set-update-glyph", html: icon("alert") }),
          h(
            "div",
            { class: "set-update-avail-main" },
            h("div", { class: "set-update-ver" }, `当前版本过旧，最新版本为 ${res.latestVersion || "未知"}`),
            h("div", { class: "set-update-date" }, res.message || "请手动下载并安装最新版本"),
          ),
        ),
      ),
    );
  }

  let renderedUpdateKey = "";
  function renderKnownUpdateState() {
    const res = store.select.updateCheck()?.result;
    const key = [res?.status, res?.latestVersion, res?.message, res?.notes, res?.asset?.url].join("|");
    if (key === renderedUpdateKey) return;
    renderedUpdateKey = key;
    if (isUpdateAvailable(res)) renderUpdateAvailable(res);
    else if (res?.status === "blocked") renderUpdateBlocked(res);
    else updateResult.innerHTML = "";
  }

  const checkBtn = h(
    "button",
    {
      class: "btn",
      onClick: () =>
        withBusy(checkBtn, async () => {
          try {
            const res = await store.actions.checkForUpdates();
            if (disposed) return;
            renderKnownUpdateState();
            if (!isUpdateAvailable(res) && res?.status !== "blocked") {
              toast(res?.message || "当前已是最新版本", "info");
            }
          } catch (e) {
            toast(`检查更新失败：${errMsg(e)}`, "err");
          }
        }),
    },
    iconEl("refresh"),
    "检查更新",
  );

  const secUpdate = section(
    "update",
    "软件更新",
    h("div", { class: "set-kvs" }, verKv.row, chanKv.row, buildKv.row),
    h("div", { class: "set-actions" }, checkBtn),
    updateResult,
  );

  Promise.resolve(api.GetAppInfo())
    .then((info) => {
      if (disposed) return;
      verKv.value.replaceChildren(document.createTextNode(info?.version || "未知"));
      chanKv.value.replaceChildren(document.createTextNode(info?.updateChannel || "stable"));
      const t = fmtTime(info?.buildDate);
      buildKv.value.replaceChildren(document.createTextNode(t === "从未" && info?.buildDate ? info.buildDate : t));
    })
    .catch(() => {
      if (disposed) return;
      verKv.value.replaceChildren(document.createTextNode("未知"));
      chanKv.value.replaceChildren(document.createTextNode("未知"));
      buildKv.value.replaceChildren(document.createTextNode("未知"));
    });

  /* ---------------- 4. 同步偏好（只建一次，防焦点丢失） ---------------- */

  const autoSyncChk = h("input", { type: "checkbox", checked: Boolean(prefsInit.autoSyncOnLaunch) });

  function createCardModeControl(initialValue) {
    let value = normalizeGameCardMode(initialValue);
    const options = [
      [GAME_CARD_MODE_CLASSIC, "经典卡片"],
      [GAME_CARD_MODE_OVERLAY_HOVER, "悬停显示"],
      [GAME_CARD_MODE_OVERLAY_PERSISTENT, "标题常显"],
    ];
    const buttons = new Map();

    const group = h("div", {
      class: "set-card-mode-options",
      role: "radiogroup",
      "aria-label": "游戏卡片样式",
    });

    function select(nextValue) {
      value = normalizeGameCardMode(nextValue);
      for (const [mode, button] of buttons) {
        const active = mode === value;
        button.classList.toggle("active", active);
        button.setAttribute("aria-checked", String(active));
      }
    }

    for (const [mode, label] of options) {
      const button = h(
        "button",
        {
          class: "set-card-mode-option",
          type: "button",
          role: "radio",
          "aria-checked": "false",
          onClick: () => select(mode),
        },
        label,
      );
      buttons.set(mode, button);
      group.append(button);
    }
    select(value);

    return {
      field: h(
        "div",
        { class: "field set-card-mode-field" },
        h("span", { class: "field-label" }, "游戏卡片样式"),
        group,
      ),
      get value() {
        return value;
      },
    };
  }

  const cardModeControl = createCardModeControl(prefsInit.gameCardMode);

  function secretField(label, value, help) {
    const input = h("input", {
      class: "input",
      type: "password",
      value: value || "",
      placeholder: "未设置",
      autocomplete: "off",
      spellcheck: "false",
    });
    const eyeBtn = h("button", {
      class: "set-eye",
      type: "button",
      "aria-label": "显示或隐藏密钥",
      html: icon("eye"),
      onClick: () => {
        const show = input.type === "password";
        input.type = show ? "text" : "password";
        eyeBtn.innerHTML = icon(show ? "eyeOff" : "eye");
      },
    });
    const field = h(
      "div",
      { class: "field" },
      h("span", { class: "field-label" }, label),
      h("div", { class: "set-secret" }, input, eyeBtn),
      help ? h("span", { class: "field-help" }, help) : null,
    );
    return { field, input };
  }

  const modeSelect = createSelectField({
    h,
    icon,
    label: "启动同步模式",
    options: [
      ["smart", "智能判断"],
      ["local-first", "优先本地"],
      ["cloud-first", "优先云端"],
    ],
    current: prefsInit.startupSyncMode || "smart",
  });

  const policySelect = createSelectField({
    h,
    icon,
    label: "冲突策略",
    options: [
      ["manual", "手动处理"],
      ["local", "优先本地"],
      ["remote", "优先云端"],
    ],
    current: prefsInit.conflictPolicy || "manual",
  });

  const backgroundSyncSelect = createSelectField({
    h,
    icon,
    label: "后台检查间隔",
    options: [
      ["0", "关闭"],
      ["30", "30 秒"],
      ["60", "60 秒"],
      ["300", "5 分钟"],
    ],
    current: String(prefsInit.backgroundSyncIntervalSeconds ?? 60),
  });

  const rawgField = secretField("RAWG API Key", prefsInit.rawgApiKey, "用于在详情页搜索游戏资料与封面");
  const sgdbField = secretField("SteamGridDB API Key", prefsInit.steamGridDbApiKey, "用于拉取更高质量的游戏封面");

  const savePrefsBtn = h(
    "button",
    {
      class: "btn btn-primary",
      onClick: () =>
        withBusy(savePrefsBtn, async () => {
          try {
            await store.actions.savePreferences({
              autoSyncOnLaunch: autoSyncChk.checked,
              startupSyncMode: modeSelect.value,
              conflictPolicy: policySelect.value,
              backgroundSyncIntervalSeconds: Number(backgroundSyncSelect.value),
              gameCardMode: cardModeControl.value,
              rawgApiKey: rawgField.input.value.trim(),
              steamGridDbApiKey: sgdbField.input.value.trim(),
            });
            toast("偏好已保存", "ok");
          } catch (e) {
            toast(`保存失败：${errMsg(e)}`, "err");
          }
        }),
    },
    iconEl("check"),
    "保存偏好",
  );

  const secPrefs = section(
    "prefs",
    "同步偏好",
    h(
      "label",
      { class: "check set-form-check" },
      autoSyncChk,
      h("span", {}, "启动游戏前自动同步存档"),
    ),
    cardModeControl.field,
    h("div", { class: "set-form-grid" }, modeSelect.field, policySelect.field, backgroundSyncSelect.field),
    rawgField.field,
    sgdbField.field,
    h("div", { class: "set-actions" }, savePrefsBtn),
  );

  /* ---------------- 5. 架构说明 ---------------- */

  function archRow(iconName, name, desc) {
    return h(
      "div",
      { class: "set-arch-row" },
      h("span", { class: "set-arch-glyph", html: icon(iconName) }),
      h(
        "div",
        { class: "set-arch-main" },
        h("div", { class: "set-arch-name" }, name),
        h("div", { class: "set-arch-desc" }, desc),
      ),
    );
  }

  const catalogKv = kvRow("云端目录", "—");
  const catalogSyncKv = kvRow("目录最近同步", "—");

  const secArch = section(
    "arch",
    "架构说明",
    archRow("cloud", "WebDAV · 主同步连接", "一个主连接承载目录和对象；可保存其他连接，并通过完整迁移切换服务器。"),
    archRow("database", "catalog/ · 目录状态", "游戏目录、连接、偏好和同步版本存放在 WebDAV 根目录的 catalog 区域。"),
    archRow("folder", "manifests/ · 文件清单", "每个游戏的文件版本与校验信息独立保存，用于多设备同步和冲突判断。"),
    archRow("hardDrive", "objects/ · 数据对象", "游戏存档、历史备份与封面统一写入 objects 区域。"),
    h("div", { class: "set-kvs set-arch-kvs" }, catalogKv.row, catalogSyncKv.row),
  );

  /* ---------------- 6. 备份与恢复 ---------------- */

  const exportBtn = h(
    "button",
    {
      class: "btn",
      onClick: () =>
        withBusy(exportBtn, async () => {
          try {
            await api.ExportAppBackup();
            toast("已导出配置备份", "ok");
          } catch (e) {
            toast(`导出失败：${errMsg(e)}`, "err");
          }
        }),
    },
    iconEl("upload"),
    "导出配置备份",
  );

  const importBtn = h(
    "button",
    {
      class: "btn",
      onClick: async () => {
        if (importBtn.classList.contains("busy")) return;
        const yes = await ui.confirm({
          message: "从备份恢复将覆盖当前 WebDAV 连接、游戏目录信息与同步偏好。当前设备身份会保留，本机游戏路径需要重新配置。\n确定继续吗？",
          confirmText: "继续恢复",
          cancelText: "取消",
          tone: "warn",
        });
        if (!yes) return;
        await withBusy(importBtn, async () => {
          try {
            await api.ImportAppBackup();
            await store.actions.boot();
            toast("恢复完成", "ok");
          } catch (e) {
            toast(`恢复失败：${errMsg(e)}`, "err");
          }
        });
      },
    },
    iconEl("history"),
    "从备份恢复",
  );

  const secBackup = section(
    "backup",
    "备份与恢复",
    h(
      "p",
      { class: "set-note" },
      "包含应用设置、WebDAV 连接与已配置的 API 密钥，不包含存档文件和本机游戏路径。",
    ),
    h("div", { class: "set-actions" }, exportBtn, importBtn),
  );

  /* ---------------- 目录导航 + 组装 ---------------- */

  const navItems = SECTIONS.map((s, i) =>
    h(
      "button",
      {
        class: `set-nav-item${i === 0 ? " active" : ""}`,
        onClick: (e) => {
          const btn = e.currentTarget;
          btn.parentElement.querySelectorAll(".set-nav-item").forEach((el) => el.classList.remove("active"));
          btn.classList.add("active");
          // #view 是滚动容器（非 window），scrollIntoView 会滚动最近的可滚祖先
          root.querySelector(`#set-sec-${s.key}`)?.scrollIntoView({ behavior: "smooth", block: "start" });
        },
      },
      iconEl(s.icon),
      s.label,
    ),
  );

  const page = h(
    "div",
    { class: "page set-page" },
    h(
      "header",
      { class: "set-head" },
      h("h1", { class: "set-title" }, "设置"),
      h("p", { class: "set-sub" }, "本地环境、软件更新与同步偏好"),
    ),
    h(
      "div",
      { class: "set-layout" },
      h("nav", { class: "set-nav" }, navItems),
      h("main", { class: "set-main stagger" }, secPaths, secDevice, ...steamSections, secUpdate, secPrefs, secArch, secBackup),
    ),
  );

  root.innerHTML = "";
  root.append(page);

  /* ---------------- 动态 kv 局部刷新（不触碰表单区） ---------------- */

  function refreshDynamic() {
    renderKnownUpdateState();
    dataDirKv.value.textContent = store.select.dataDir() || "—";

    const dev = store.select.device();
    devNameKv.value.textContent = dev.name || "—";
    devPlatKv.value.textContent = dev.platform || "—";
    devIdKv.value.textContent = dev.id || "—";
    devStartKv.value.textContent = fmtTime(dev.lastStartedAt);

    const rec = store.select.recoveryStatus();
    catalogKv.value.replaceChildren(
      rec.remoteCatalogAvailable
        ? h("span", { class: "badge ok" }, "云端目录可用")
        : h("span", { class: "badge warn" }, "云端目录不可用"),
    );
    catalogSyncKv.value.textContent = fmtTime(store.select.catalogSync().lastSuccessAt);
  }

  refreshDynamic();
  const off = store.subscribe(refreshDynamic);

  return () => {
    disposed = true;
    modeSelect.destroy();
    policySelect.destroy();
    backgroundSyncSelect.destroy();
    off();
  };
}
