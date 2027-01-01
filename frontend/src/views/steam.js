import {
  filterSteamItems,
  resolveSteamExecutablePath,
  steamManagedGameNeedsSetup,
  steamManagementMeta,
  steamSaveDialogDefault,
  summarizeSteamItems,
  validateSteamManageForm,
} from "../steam-library.js";
import { createCustomSelect } from "../custom-select.js";
import { normalizeGameCardMode } from "../game-card-mode.js";

const CONFLICT_OPTIONS = [
  ["manual", "发生冲突时询问"],
  ["local", "始终保留本地存档"],
  ["remote", "始终保留云端存档"],
];

const APP_TYPE_LABELS = {
  game: "游戏",
  demo: "试玩",
  tool: "工具",
  config: "配置",
  application: "应用",
  video: "视频",
  music: "音乐",
  dlc: "DLC",
  unknown: "类型未知",
};

const errMsg = (error) => error?.message || String(error || "未知错误");

function safeId(value) {
  return String(value || "steam").replace(/[^a-z0-9_-]/gi, "-");
}

export function mount(root, ctx) {
  const { store, api, ui, router } = ctx;
  const { h, icon, iconEl, fmtBytes, fmtTime, toast } = ui;
  const installSize = item => globalThis.gamesyncLinux && !item.sizeOnDisk ? "大小未知" : fmtBytes(item.sizeOnDisk);

  let alive = true;
  let result = null;
  let scanPromise = null;
  let scanError = "";
  let scannedAt = "";
  let management = "all";
  let animateNextGrid = true;
  let showTools = false;
  let sortBy = "name";
  let activeDrawer = null;
  const busyAppIds = new Set();

  const summaryText = h("p", { class: "steam-summary" }, "正在读取本机 Steam 库…");
  const scannedText = h("span", { class: "steam-scanned" });
  const refreshButton = h("button", {
    class: "btn steam-refresh",
    type: "button",
    title: "重新扫描 Steam 游戏",
    "aria-label": "重新扫描 Steam 游戏",
    html: icon("refresh"),
    onClick: () => {
      activeDrawer?.close();
      scan();
    },
  });

  const allButton = filterButton("all", "全部");
  const managedButton = filterButton("managed", "已加入");
  const unmanagedButton = filterButton("unmanaged", "未加入");
  const toolsInput = h("input", {
    type: "checkbox",
    onChange: (event) => {
      showTools = event.currentTarget.checked;
      render();
    },
  });
  const sortSelect = createCustomSelect({
    h,
    icon,
    label: "Steam 游戏排序",
    options: [
      ["name", "按名称"],
      ["size", "按大小"],
    ],
    value: sortBy,
    onChange: (value) => {
      sortBy = value;
      render();
    },
  });
  const warningBox = h("div", {
    class: "steam-warnings",
    role: "status",
    "aria-live": "polite",
  });
  const contentBox = h("div", { class: "steam-content" });

  const page = h(
    "div",
    { class: "page steam-page" },
    h(
      "header",
      { class: "steam-head" },
      h(
        "div",
        { class: "steam-head-copy" },
        h("div", { class: "steam-title-line" }, iconEl("steam"), h("h1", {}, "Steam 游戏")),
        summaryText,
      ),
      h("div", { class: "steam-head-actions" }, scannedText, refreshButton),
    ),
    h(
      "div",
      { class: "steam-toolbar-scroll" },
      h(
        "div",
        { class: "steam-toolbar" },
        h(
          "div",
          { class: "seg steam-management-filter", role: "group", "aria-label": "管理状态筛选" },
          allButton,
          managedButton,
          unmanagedButton,
        ),
        h(
          "label",
          { class: "steam-tool-toggle" },
          h("span", { class: "switch" }, toolsInput),
          h("span", {}, "显示工具与应用"),
        ),
        h("div", { class: "steam-sort" }, h("span", {}, "排序"), sortSelect.root),
      ),
    ),
    warningBox,
    contentBox,
  );
  root.append(page);

  function filterButton(value, label) {
    return h(
      "button",
      {
        class: `seg-item${management === value ? " active" : ""}`,
        type: "button",
        "aria-pressed": String(management === value),
        onClick: () => {
          if (management === value) return;
          management = value;
          animateNextGrid = true;
          render();
        },
      },
      label,
    );
  }

  function updateFilterControls() {
    for (const [button, value] of [
      [allButton, "all"],
      [managedButton, "managed"],
      [unmanagedButton, "unmanaged"],
    ]) {
      const selected = management === value;
      button.classList.toggle("active", selected);
      button.setAttribute("aria-pressed", String(selected));
    }
  }

  function renderWarnings() {
    const warnings = [...(result?.warnings || [])];
    if (Number(result?.skippedManifests) > 0) {
      warnings.push(`有 ${result.skippedManifests} 个游戏清单无法读取，未显示在列表中。`);
    }
    if (result?.found && result.classificationAvailable === false) {
      warnings.push("应用类型识别不可用，列表中可能包含工具或组件。");
    }
    const unique = [...new Set(warnings.filter(Boolean))];
    warningBox.innerHTML = "";
    warningBox.hidden = unique.length === 0;
    for (const warning of unique) {
      warningBox.append(h("div", { class: "steam-warning" }, iconEl("alert"), h("span", {}, warning)));
    }
  }

  function renderSkeleton() {
    const grid = h("div", { class: "steam-grid steam-grid-loading", "aria-label": "正在扫描 Steam 游戏" });
    for (let i = 0; i < 8; i += 1) {
      grid.append(
        h(
          "div",
          { class: "steam-card steam-card-skeleton" },
          ui.skeleton("steam-card-cover"),
          h("div", { class: "steam-card-body" }, ui.skeleton("steam-skel-title"), ui.skeleton("steam-skel-meta")),
        ),
      );
    }
    return grid;
  }

  function emptyState(iconName, title, text, actionLabel = "", action = null) {
    return h(
      "div",
      { class: "empty steam-empty" },
      h("div", { class: "empty-icon", html: icon(iconName) }),
      h("div", { class: "empty-title" }, title),
      h("div", { class: "empty-text" }, text),
      actionLabel ? h("button", { class: "btn btn-primary", type: "button", onClick: action }, actionLabel) : null,
    );
  }

  function renderCard(item) {
    const meta = steamManagementMeta(item.managementState);
    const busy = busyAppIds.has(item.appId);
    const card = h(
      "article",
      {
        class: `lib-card steam-card ${meta.managed ? "is-managed" : "is-unmanaged"}${busy ? " is-busy" : ""}`,
        tabindex: "0",
        role: "button",
        dataset: { appId: item.appId },
        "aria-label": `${meta.managed ? "管理" : "加入"}${item.name}`,
        onClick: () => {
          card.focus();
          openGameDrawer(item);
        },
        onKeydown: (event) => {
          if (event.key !== "Enter" && event.key !== " ") return;
          event.preventDefault();
          openGameDrawer(item);
        },
      },
      h(
        "div",
        { class: "lib-card-cover steam-card-cover" },
        ui.coverImg(item.coverPath, "steam-card-img"),
        h("span", { class: "steam-platform-mark", title: "Steam", "aria-label": "Steam" }, iconEl("steam")),
        h(
          "span",
          {
            class: `steam-management-mark ${meta.badgeTone}`,
            title: meta.badgeLabel,
          },
          iconEl(meta.badgeIcon),
          h("span", {}, meta.badgeLabel),
        ),
      ),
      h(
        "div",
        { class: "lib-card-body steam-card-body" },
        h("h2", { class: "lib-card-name-text steam-card-name", title: item.name }, item.name),
        h(
          "div",
          { class: "lib-card-sub steam-card-meta" },
          h("span", {}, installSize(item)),
          h("span", { "aria-hidden": "true" }, "·"),
          h("span", {}, APP_TYPE_LABELS[item.appType] || APP_TYPE_LABELS.unknown),
        ),
        meta.historical
          ? h("span", { class: "lib-card-sub steam-history-note" }, iconEl("history"), "可恢复原有管理数据")
          : null,
      ),
    );
    return card;
  }

  function render() {
    if (!alive) return;
    updateFilterControls();
    refreshButton.disabled = Boolean(scanPromise);
    refreshButton.classList.toggle("busy", Boolean(scanPromise));
    scannedText.textContent = scannedAt ? `上次扫描 ${fmtTime(scannedAt)}` : "";
    renderWarnings();
    contentBox.innerHTML = "";

    if (scanPromise && !result) {
      summaryText.textContent = "正在读取本机 Steam 库…";
      contentBox.append(renderSkeleton());
      return;
    }
    if (scanError) {
      summaryText.textContent = "Steam 游戏扫描失败";
      contentBox.append(emptyState("alert", "无法读取 Steam 游戏", scanError, "重新扫描", scan));
      return;
    }
    if (!result?.found) {
      summaryText.textContent = "未在此电脑上找到 Steam";
      contentBox.append(
        emptyState("steam", "未检测到 Steam", "安装或启动 Steam 后重新扫描，即可读取本机游戏库。", "重新扫描", scan),
      );
      return;
    }

    const items = Array.isArray(result.items) ? result.items : [];
    const counts = summarizeSteamItems(items, { showTools });
    summaryText.textContent = `已安装 ${counts.installed} 项 · 已加入 ${counts.managed} 项`;
    if (!items.length) {
      contentBox.append(
        emptyState("gamepad", "Steam 库中没有已安装游戏", "完成游戏下载后重新扫描，这里会显示可管理的游戏。", "重新扫描", scan),
      );
      return;
    }

    const query = store.select.search();
    const visible = filterSteamItems(items, { query, management, showTools, sortBy });
    if (!visible.length) {
      const hasFilters = Boolean(String(query || "").trim()) || management !== "all" || !showTools;
      contentBox.append(
        emptyState(
          "search",
          "没有符合条件的游戏",
          hasFilters ? "清除搜索或调整筛选条件后再试。" : "当前 Steam 库中没有可显示的项目。",
        ),
      );
      return;
    }

    const cardMode = normalizeGameCardMode(store.select.preferences().gameCardMode);
    const grid = h("div", {
      class: `steam-grid lib-mode-${cardMode}${animateNextGrid ? " stagger" : ""}`,
      "aria-label": "本机 Steam 游戏",
    });
    for (const item of visible) grid.append(renderCard(item));
    contentBox.append(grid);
    animateNextGrid = false;
  }

  function scan() {
    if (!alive || scanPromise) return scanPromise;
    scanError = "";
    result = null;
    scanPromise = (async () => {
      try {
        const next = await api.DiscoverSteamGames();
        if (!alive) return;
        result = { ...next, items: Array.isArray(next?.items) ? next.items : [] };
        scannedAt = new Date().toISOString();
      } catch (error) {
        if (!alive) return;
        scanError = errMsg(error);
      } finally {
        scanPromise = null;
        render();
      }
    })();
    render();
    return scanPromise;
  }

  function openGameDrawer(item) {
    if (activeDrawer || busyAppIds.has(item.appId)) return;
    const game =
      item.managementState === "managed" ? store.select.gameRecord(item.managedGameId) : null;
    if (steamManagedGameNeedsSetup(item, game)) openManageForm(item);
    else if (item.managementState === "managed") openManagedDrawer(item);
    else openManageForm(item);
  }

  function openManagedDrawer(item) {
    let drawerAlive = true;
    const game = store.select.game(item.managedGameId);
    const drawer = ui.drawer({
      title: item.name,
      width: 520,
      onClose: () => {
        drawerAlive = false;
        if (activeDrawer === drawer) activeDrawer = null;
      },
      render(body, close) {
        if (!game) {
          body.append(
            emptyState("refresh", "管理状态已变化", "重新扫描 Steam 库以获取最新状态。", "重新扫描", () => {
              close();
              scan();
            }),
          );
          return;
        }

        const runtime = store.select.runtimeStatus(game.id);
        const runtimeActive = runtime?.tone === "playing" || runtime?.tone === "syncing";
        body.append(
          h(
            "div",
            { class: "steam-managed-hero" },
            h("div", { class: "steam-managed-cover" }, ui.coverImg(item.coverPath, "steam-drawer-cover")),
            h(
              "div",
              { class: "steam-managed-copy" },
              h("span", { class: "badge success" }, iconEl("check"), "已加入管理"),
              h("p", {}, runtime?.text || "可从游戏库启动和同步"),
            ),
          ),
          h(
            "div",
            { class: "steam-details" },
            detailRow("Steam App ID", item.appId, true),
            detailRow("启动文件", game.installPath || "未设置", true),
            detailRow("存档目录", game.savePath || "未设置", true),
            detailRow("存档同步", game.sync?.enabled === false ? "已关闭" : "已开启"),
            detailRow("最近同步", game.lastSync?.syncedAt ? fmtTime(game.lastSync.syncedAt) : "从未"),
            detailRow("历史备份", `${Number(game.backupCount) || 0} 份`),
          ),
        );

        const launchButton = h("button", { class: "btn btn-primary" }, iconEl("play"), "启动游戏");
        const syncButton = h("button", { class: "btn" }, iconEl("refresh"), "立即同步");
        const detailButton = h("button", { class: "btn" }, iconEl("eye"), "游戏详情");
        const folderButton = h("button", { class: "btn" }, iconEl("folderOpen"), "打开安装目录");
        const saveFolderButton = h("button", { class: "btn" }, iconEl("folderOpen"), "打开存档目录");
        saveFolderButton.disabled = !game.savePath;
        const unmanageButton = h(
          "button",
          {
            class: "btn btn-ghost steam-unmanage",
            disabled: runtimeActive,
            title: runtimeActive ? "游戏运行或同步期间不能退出管理" : "",
          },
          iconEl("archive"),
          "退出本程序管理",
        );

        const runAction = async (button, iconName, busyLabel, idleLabel, action) => {
          if (busyAppIds.has(item.appId)) return;
          busyAppIds.add(item.appId);
          button.disabled = true;
          button.classList.add("busy");
          button.innerHTML = `${icon("refresh")}<span>${busyLabel}</span>`;
          try {
            await action();
          } catch (error) {
            toast(errMsg(error), "err");
          } finally {
            busyAppIds.delete(item.appId);
            if (drawerAlive) {
              button.disabled = false;
              button.classList.remove("busy");
              button.innerHTML = `${icon(iconName)}<span>${idleLabel}</span>`;
            }
            render();
          }
        };

        launchButton.addEventListener("click", () =>
          runAction(launchButton, "play", "启动中…", "启动游戏", () => store.actions.launchGame(game.id)),
        );
        syncButton.addEventListener("click", () =>
          runAction(syncButton, "refresh", "同步中…", "立即同步", () => store.actions.syncGame(game.id)),
        );
        detailButton.addEventListener("click", () => {
          close();
          router.navigate("game", { id: game.id });
        });
        folderButton.addEventListener("click", () =>
          Promise.resolve(api.OpenPath(item.installDir)).catch((error) => toast(`打开失败：${errMsg(error)}`, "err")),
        );
        saveFolderButton.addEventListener("click", () =>
          Promise.resolve(api.OpenPath(game.savePath)).catch((error) => toast(`打开失败：${errMsg(error)}`, "err")),
        );
        unmanageButton.addEventListener("click", async () => {
          if (busyAppIds.has(item.appId)) return;
          const confirmed = await ui.confirm({
            message: `退出后，所有设备将停止管理「${item.name}」；云端存档、备份、封面与历史记录都会保留。`,
            confirmText: "退出管理",
          });
          if (!confirmed || !drawerAlive) return;
          busyAppIds.add(item.appId);
          unmanageButton.disabled = true;
          unmanageButton.classList.add("busy");
          unmanageButton.innerHTML = `${icon("refresh")}<span>正在退出…</span>`;
          try {
            await store.actions.unmanageSteamGame({ gameId: game.id, appId: item.appId });
            toast("已退出管理，历史数据仍然保留", "ok");
            close();
            await scan();
            const updated = result?.items?.find((candidate) => candidate.appId === item.appId);
            busyAppIds.delete(item.appId);
            if (alive && updated) openGameDrawer(updated);
          } catch (error) {
            toast(`退出管理失败：${errMsg(error)}`, "err");
          } finally {
            busyAppIds.delete(item.appId);
            if (drawerAlive) {
              unmanageButton.disabled = runtimeActive;
              unmanageButton.classList.remove("busy");
              unmanageButton.innerHTML = `${icon("archive")}<span>退出本程序管理</span>`;
            }
            render();
          }
        });

        body.append(
          h(
            "div",
            { class: "steam-managed-actions" },
            launchButton,
            syncButton,
            detailButton,
            folderButton,
            saveFolderButton,
          ),
          h("div", { class: "steam-managed-foot" }, unmanageButton),
        );
      },
    });
    activeDrawer = drawer;

    function detailRow(label, value, mono = false) {
      return h(
        "div",
        { class: "kv" },
        h("span", { class: "kv-k" }, label),
        h("span", { class: `kv-v${mono ? " steam-mono" : ""}`, title: value }, value),
      );
    }
  }

  function openManageForm(item) {
    let drawerAlive = true;
    const drawerCleanups = [];
    const enabledAccounts = store.select.accounts().filter((account) => account.enabled);
    const enabledAccountIds = enabledAccounts.map((account) => account.id);
    const preferredStrategy = store.select.preferences().conflictPolicy;
    const formMode =
      item.managementState === "managed"
        ? "complete"
        : item.managementState === "historical"
          ? "restore"
          : "join";
    const linkedGame =
      formMode === "join" ? null : store.select.gameRecord(item.managedGameId);
    const linkedAccount = enabledAccounts.find(
      (account) => account.id === linkedGame?.storageAccountId,
    );
    const formCopy = {
      complete: {
        title: `完善「${item.name}」Steam 配置`,
        banner: "已关联到游戏库记录；保存后会补全 Steam App ID 和本机路径，不会创建重复游戏。",
        bannerIcon: "info",
        submitIcon: "check",
        submit: "保存配置",
        busy: "正在保存…",
        success: "Steam 配置已完善",
      },
      restore: {
        title: `重新加入「${item.name}」`,
        banner: "会恢复已有的备份、同步历史和游玩记录；不会创建重复游戏。",
        bannerIcon: "history",
        submitIcon: "history",
        submit: "重新加入",
        busy: "正在恢复…",
        success: "已重新加入，原有历史数据保持不变",
      },
      join: {
        title: `加入「${item.name}」`,
        banner: "加入后可从游戏库启动，并按所选策略同步存档。",
        bannerIcon: "info",
        submitIcon: "plus",
        submit: "加入管理",
        busy: "正在加入…",
        success: "已加入 GameSync 管理",
      },
    }[formMode];
    const formState = {
      executablePath: linkedGame?.installPath || "",
      savePath: linkedGame?.savePath || "",
      syncEnabled: linkedGame
        ? linkedGame.sync?.enabled !== false && enabledAccounts.length > 0
        : enabledAccounts.length > 0,
      storageAccountId:
        linkedAccount?.id ||
        enabledAccounts.find((account) => account.isPrimary)?.id ||
        enabledAccounts[0]?.id ||
        "",
      conflictStrategy: CONFLICT_OPTIONS.some(
        ([value]) => value === (linkedGame?.sync?.conflictStrategy || preferredStrategy),
      )
        ? linkedGame?.sync?.conflictStrategy || preferredStrategy
        : "manual",
    };
    const saveHintPromise = Promise.resolve()
      .then(() => api.ResolveSteamSaveDirectoryHint(item.appId))
      .then((path) => ({ path: String(path || "").trim(), error: null }))
      .catch((error) => ({ path: "", error }));
    const drawer = ui.drawer({
      title: formCopy.title,
      width: 560,
      onClose: () => {
        drawerAlive = false;
        for (const cleanup of drawerCleanups.splice(0)) cleanup();
        if (activeDrawer === drawer) activeDrawer = null;
      },
      render(body, close) {
        const fieldErrors = {};
        let backendErrors = {};
        let executableCandidates = [];
        const executableOptions = (selectedPath = formState.executablePath) => {
          const options = executableCandidates.map((candidate) => [
            candidate.path,
            candidate.relativePath || candidate.path,
          ]);
          const selected = String(selectedPath || "").trim();
          if (
            selected &&
            !options.some(([value]) => String(value) === selected)
          ) {
            const filename = selected.split(/[\\/]/).pop() || selected;
            options.unshift([selected, `手动选择 · ${filename}`]);
          }
          return options;
        };
        const candidateSelect = createCustomSelect({
          h,
          icon,
          label: "启动文件候选",
          options: executableOptions(),
          value: formState.executablePath,
          placeholder: "正在查找启动文件…",
          disabled: true,
          onChange: (value) => {
            if (value) formState.executablePath = value;
            clearBackendErrors();
            updateForm();
          },
        });
        const executableText = h("span", { class: "steam-path-value" }, "尚未选择启动文件");
        const savePathText = h(
          "span",
          { class: `steam-path-value${formState.savePath ? " has-value" : ""}` },
          formState.savePath || "尚未选择存档目录",
        );
        const browseExecutable = h("button", { class: "btn", type: "button" }, iconEl("file"), "浏览");
        const browseSave = h("button", { class: "btn", type: "button" }, iconEl("folderOpen"), "选择目录");
        const copyAppID = h("button", {
          class: "btn steam-app-id-copy",
          type: "button",
          title: "复制 Steam App ID",
          "aria-label": "复制 Steam App ID",
          onClick: async () => {
            try {
              await api.copyText(item.appId);
              toast("Steam App ID 已复制", "ok");
            } catch (error) {
              toast(`复制 Steam App ID 失败：${errMsg(error)}`, "err");
            }
          },
          html: icon("copy"),
        });
        const syncInput = h("input", {
          type: "checkbox",
          checked: formState.syncEnabled,
          onChange: () => {
            formState.syncEnabled = syncInput.checked;
            clearBackendErrors();
            updateForm();
          },
        });
        const accountSelect = createCustomSelect({
          h,
          icon,
          label: "WebDAV 连接",
          options: [
            ["", enabledAccounts.length ? "请选择 WebDAV" : "没有可用 WebDAV"],
            ...enabledAccounts.map((account) => [account.id, account.name]),
          ],
          value: formState.storageAccountId,
          disabled: !formState.syncEnabled || !enabledAccounts.length,
          onChange: (value) => {
            formState.storageAccountId = value;
            clearBackendErrors();
            updateForm();
          },
        });
        const conflictSelect = createCustomSelect({
          h,
          icon,
          label: "冲突策略",
          options: CONFLICT_OPTIONS,
          value: formState.conflictStrategy,
          disabled: !formState.syncEnabled,
          onChange: (value) => {
            formState.conflictStrategy = value;
            clearBackendErrors();
            updateForm();
          },
        });
        drawerCleanups.push(
          () => candidateSelect.destroy(),
          () => accountSelect.destroy(),
          () => conflictSelect.destroy(),
        );
        const actionError = h("div", { class: "steam-action-error", role: "alert", hidden: true });
        const submitButton = h(
          "button",
          { class: "btn btn-primary", type: "submit" },
          iconEl(formCopy.submitIcon),
          formCopy.submit,
        );

        const field = (key, label, control, help = "", selectControl = null) => {
          const error = h("span", { class: "steam-field-error", id: `steam-error-${safeId(item.appId)}-${key}` });
          fieldErrors[key] = { error, control, selectControl };
          return h(
            "div",
            { class: "field" },
            h("span", { class: "field-label" }, label),
            control,
            help ? h("span", { class: "field-help" }, help) : null,
            error,
          );
        };

        const executableControl = h(
          "div",
          { class: "steam-path-control" },
          h("div", { class: "input-row steam-executable-picker" }, candidateSelect.root, browseExecutable),
          executableText,
        );
        const saveControl = h(
          "div",
          { class: "steam-path-control" },
          h("div", { class: "input-row steam-path-picker" }, savePathText, browseSave),
        );
        const accountControl = h("div", { class: "steam-account-control" }, accountSelect.root);
        const executableField = field(
          "executablePath",
          "启动文件",
          executableControl,
          globalThis.gamesyncLinux ? "选择 Linux 启动文件或 Proton 游戏的 .exe，启动时将通过 Steam 运行。" : "请选择一个候选项，或手动浏览安装目录中的 .exe 文件。",
          candidateSelect,
        );
        const saveField = field(
          "savePath",
          "存档目录",
          saveControl,
          "请选择游戏实际写入存档的目录。",
        );
        const accountField = field("storageAccountId", "WebDAV 连接", accountControl, "", accountSelect);
        const conflictField = field("conflictStrategy", "冲突策略", conflictSelect.root, "", conflictSelect);
        const form = h(
          "form",
          { class: "steam-manage-form" },
          h(
            "div",
            { class: `steam-form-banner${formMode === "restore" ? "" : " info"}` },
            iconEl(formCopy.bannerIcon),
            h("span", {}, formCopy.banner),
          ),
          h(
            "div",
            { class: "steam-install-summary" },
            h("span", { class: "steam-install-icon" }, iconEl("hardDrive")),
            h(
              "div",
              { class: "steam-install-details" },
              h("strong", {}, item.name),
              h("span", { class: "steam-install-meta" }, `${installSize(item)} · ${item.installDir}`),
              h(
                "div",
                { class: "steam-app-id-row" },
                h("span", { class: "steam-app-id-label" }, "Steam App ID"),
                h("span", { class: "steam-app-id-value" }, item.appId),
                copyAppID,
              ),
            ),
          ),
          executableField,
          saveField,
          h(
            "div",
            { class: "steam-sync-row" },
            h("div", {}, h("span", { class: "field-label" }, "启用存档同步"), h("span", { class: "field-help" }, "关闭后仍可由 GameSync 启动游戏。")),
            h("label", { class: "switch", "aria-label": "启用存档同步" }, syncInput),
          ),
          accountField,
          conflictField,
          actionError,
          h(
            "div",
            { class: "steam-form-foot" },
            h("button", { class: "btn btn-ghost", type: "button", onClick: () => close() }, "取消"),
            submitButton,
          ),
        );

        function clearBackendErrors() {
          backendErrors = {};
          actionError.hidden = true;
        }

        function updateForm() {
          executableText.textContent = formState.executablePath || "尚未选择启动文件";
          executableText.classList.toggle("has-value", Boolean(formState.executablePath));
          savePathText.textContent = formState.savePath || "尚未选择存档目录";
          savePathText.classList.toggle("has-value", Boolean(formState.savePath));
          accountSelect.setDisabled(!formState.syncEnabled || !enabledAccounts.length);
          conflictSelect.setDisabled(!formState.syncEnabled);
          accountField.hidden = !formState.syncEnabled;
          conflictField.hidden = !formState.syncEnabled;
          const errors = { ...validateSteamManageForm(formState, enabledAccountIds), ...backendErrors };
          for (const [key, refs] of Object.entries(fieldErrors)) {
            const message = errors[key] || "";
            refs.error.textContent = message;
            refs.error.hidden = !message;
            if (refs.selectControl) {
              refs.selectControl.setInvalid(Boolean(message), message ? refs.error.id : "");
            } else {
              const input = refs.control.matches?.("input, textarea, button")
                ? refs.control
                : refs.control.querySelector?.("input, textarea, button");
              if (input) {
                input.setAttribute("aria-invalid", String(Boolean(message)));
                if (message) input.setAttribute("aria-describedby", refs.error.id);
                else input.removeAttribute("aria-describedby");
              }
            }
          }
          submitButton.disabled = Object.keys(errors).length > 0 || busyAppIds.has(item.appId);
        }

        function showBackendError(error) {
          const message = errMsg(error);
          const fieldKey = /启动|可执行|\.exe/i.test(message)
            ? "executablePath"
            : /存档目录|save path/i.test(message)
              ? "savePath"
              : /账号|account/i.test(message)
                ? "storageAccountId"
                : /冲突策略|conflict/i.test(message)
                  ? "conflictStrategy"
                  : "";
          if (fieldKey) {
            backendErrors = { [fieldKey]: message };
            actionError.hidden = true;
            updateForm();
            const refs = fieldErrors[fieldKey];
            const control = refs?.selectControl?.trigger ||
              (refs?.control.matches?.("input, textarea, button")
                ? refs.control
                : refs?.control.querySelector?.("input, textarea, button"));
            control?.focus();
          } else {
            actionError.textContent = message;
            actionError.hidden = false;
          }
        }

        browseExecutable.addEventListener("click", async () => {
          if (browseExecutable.disabled) return;
          browseExecutable.disabled = true;
          try {
            const path = await api.PickFile({
              title: `选择「${item.name}」Steam 游戏启动文件`,
              defaultDirectory: item.installDir,
            });
            if (path && drawerAlive) {
              formState.executablePath = path;
              const options = executableOptions(path);
              candidateSelect.setOptions(options, { value: path, placeholder: "请选择启动文件" });
              candidateSelect.setDisabled(options.length === 0);
              clearBackendErrors();
              updateForm();
            }
          } catch (error) {
            toast(`选择启动文件失败：${errMsg(error)}`, "err");
          } finally {
            if (drawerAlive) browseExecutable.disabled = false;
          }
        });

        browseSave.addEventListener("click", async () => {
          if (browseSave.disabled) return;
          browseSave.disabled = true;
          try {
            const saveHint = await saveHintPromise;
            if (!drawerAlive) return;
            if (saveHint.error) {
              toast(`未能自动定位 Steam 存档目录：${errMsg(saveHint.error)}`, "warn");
            }
            const path = await api.PickFolder({
              title: `选择「${item.name}」Steam 游戏存档目录`,
              defaultDirectory: steamSaveDialogDefault({
                savePath: formState.savePath,
                hintPath: saveHint.path,
                defaultSavePath: store.select.preferences().defaultSteamSaveDir,
                installDir: item.installDir,
              }),
            });
            if (path && drawerAlive) {
              formState.savePath = path;
              clearBackendErrors();
              updateForm();
            }
          } catch (error) {
            toast(`选择存档目录失败：${errMsg(error)}`, "err");
          } finally {
            if (drawerAlive) browseSave.disabled = false;
          }
        });

        form.addEventListener("submit", async (event) => {
          event.preventDefault();
          const errors = validateSteamManageForm(formState, enabledAccountIds);
          updateForm();
          if (Object.keys(errors).length || busyAppIds.has(item.appId)) {
            const first = Object.keys(errors)[0];
            const refs = fieldErrors[first];
            const control = refs?.selectControl?.trigger ||
              (refs?.control.matches?.("input, textarea, button")
                ? refs.control
                : refs?.control.querySelector?.("input, textarea, button"));
            control?.focus();
            return;
          }
          busyAppIds.add(item.appId);
          actionError.hidden = true;
          submitButton.disabled = true;
          submitButton.classList.add("busy");
          submitButton.innerHTML = `${icon("refresh")}<span>${formCopy.busy}</span>`;
          try {
            await store.actions.manageSteamGame({
              appId: item.appId,
              expectedManagedGameId: item.managedGameId,
              expectedManagementState: item.managementState,
              expectedAssociationSource: item.associationSource,
              executablePath: formState.executablePath.trim(),
              savePath: formState.savePath.trim(),
              syncEnabled: Boolean(formState.syncEnabled),
              storageAccountId: formState.syncEnabled ? formState.storageAccountId : "",
              conflictStrategy: formState.conflictStrategy,
            });
            toast(formCopy.success, "ok");
            const shouldOpenDetails = drawerAlive;
            if (drawerAlive) close();
            await scan();
            const updated = result?.items?.find((candidate) => candidate.appId === item.appId);
            busyAppIds.delete(item.appId);
            if (shouldOpenDetails && alive && updated) openGameDrawer(updated);
          } catch (error) {
            if (drawerAlive) showBackendError(error);
          } finally {
            busyAppIds.delete(item.appId);
            if (drawerAlive) {
              submitButton.classList.remove("busy");
              submitButton.innerHTML = `${icon(formCopy.submitIcon)}<span>${formCopy.submit}</span>`;
              updateForm();
            }
            render();
          }
        });

        body.append(form);
        updateForm();

        Promise.resolve(api.ListSteamExecutableCandidates(item.appId))
          .then((candidates) => {
            if (!drawerAlive) return;
            executableCandidates = (Array.isArray(candidates) ? candidates : []).filter((candidate) =>
              String(candidate?.path || "").trim(),
            );
            formState.executablePath = resolveSteamExecutablePath(
              formState.executablePath,
              executableCandidates,
            );
            const options = executableOptions();
            candidateSelect.setOptions(options, {
              value: formState.executablePath,
              placeholder: executableCandidates.length
                ? "请选择启动文件"
                : "未找到候选，请手动浏览",
            });
            candidateSelect.setDisabled(options.length === 0);
            clearBackendErrors();
            updateForm();
          })
          .catch((error) => {
            if (!drawerAlive) return;
            executableCandidates = [];
            const options = executableOptions();
            candidateSelect.setOptions(options, {
              value: formState.executablePath,
              placeholder: "候选读取失败，请手动浏览",
            });
            candidateSelect.setDisabled(options.length === 0);
            actionError.textContent = errMsg(error);
            actionError.hidden = false;
            updateForm();
          });
      },
    });
    activeDrawer = drawer;
  }

  let lastSearch = store.select.search();
  let lastCardMode = normalizeGameCardMode(store.select.preferences().gameCardMode);
  const unsubscribe = store.subscribe(() => {
    const search = store.select.search();
    const cardMode = normalizeGameCardMode(store.select.preferences().gameCardMode);
    // Sync progress and other background updates must not reload the cover images.
    if (search === lastSearch && cardMode === lastCardMode) return;
    lastSearch = search;
    lastCardMode = cardMode;
    render();
  });
  scan().then(() => {
    if (!alive || !ctx.params?.setupAppId) return;
    const item = result?.items.find(i => i.appId === ctx.params.setupAppId);
    if (item) openGameDrawer(item);
    else toast("未找到对应的 Steam 游戏，请重新扫描", "warn");
  });

  return () => {
    alive = false;
    unsubscribe();
    activeDrawer?.close();
    activeDrawer = null;
    sortSelect.destroy();
  };
}
