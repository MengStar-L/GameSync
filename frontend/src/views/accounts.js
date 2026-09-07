// ============================================================
// views/accounts.js —— WebDAV 连接票券墙（前缀 .acc-）
// 票券卡（撕票齿孔分隔线）+ 右侧抽屉编辑表单。
// ============================================================

import { createCustomSelect } from "../custom-select.js";
import {
  createMigrationViewController,
  reconcileKeyedChildren,
} from "../accounts-view-state.js";
import {
  firstMissingWebdavField,
  sameWebdavNamespace,
  webdavAccountPayload,
  webdavMigrationCandidates,
  webdavMigrationNeedsRecoveryPassword,
  webdavMigrationPresentation,
} from "../webdav-storage.js";

export function mount(root, ctx) {
  const { store, ui, api } = ctx;
  const { h, icon, iconEl, fmtTime, fmtBytes, toast } = ui;

  const verifying = new Set(); // 验证中的账号 id
  let activeDrawer = null;
  const lifetime = createMigrationViewController({ confirm: ui.confirm });

  /* ---------------- 工具 ---------------- */

  const errMsg = (e) => e?.message || String(e || "未知错误");

  function webdavHost(url) {
    const s = String(url || "");
    if (!s) return "未填写";
    try {
      return new URL(s).host || s;
    } catch {
      return s;
    }
  }

  const isValid = (acc) => acc.verificationState === "valid";
  const isInvalid = (acc) => acc.verificationState === "invalid";

  function verifyBadge(acc) {
    if (verifying.has(acc.id)) {
      return h("span", { class: "badge info acc-badge-busy" }, iconEl("refresh"), "验证中…");
    }
    if (isValid(acc)) return h("span", { class: "badge ok" }, iconEl("check"), "已验证");
    if (isInvalid(acc)) return h("span", { class: "badge err" }, iconEl("alert"), "验证失败");
    return h("span", { class: "badge mute" }, iconEl("clock"), "未验证");
  }

  /* ---------------- 动作 ---------------- */

  async function onVerify(acc) {
    if (verifying.has(acc.id)) return;
    verifying.add(acc.id);
    render();
    try {
      const verified = await lifetime.wait(store.actions.verifyAccount(acc.id));
      if (!verified.active) return;
      const next = store.select.accounts().find((a) => a.id === acc.id);
      if (next) {
        const recoveryError = next.isPrimary ? store.select.recoveryStatus()?.lastRecoveryError : "";
        if (isValid(next) && recoveryError) toast(`连接验证通过，但目录恢复失败：${recoveryError}`, "warn");
        else if (isValid(next)) toast(`「${next.name}」验证通过`, "ok");
        else toast(next.lastError || `「${next.name}」验证失败`, "err");
      }
    } catch (e) {
      if (lifetime.isActive()) toast(`验证失败：${errMsg(e)}`, "err");
    } finally {
      verifying.delete(acc.id);
      if (lifetime.isActive()) render();
    }
  }

  /* ---------------- 表单构件（抽屉表单与切换对话框共用） ---------------- */

  // 输入控件工厂：refs 收集输入引用、dirty 记录用户实际改过的字段
  // （新建/切换表单整包提交，dirty 仅占位不参与判断）
  function formControls(refs, dirty) {
    const textInput = (key, value, placeholder, mono) => {
      const input = h("input", {
        class: `input${mono ? " acc-mono" : ""}`,
        type: "text",
        value: value || "",
        placeholder: placeholder || "",
        spellcheck: "false",
        autocomplete: "off",
        onInput: () => dirty.add(key),
      });
      refs[key] = input;
      return input;
    };

    const secretInput = (key, value, placeholder) => {
      const input = h("input", {
        class: "input",
        type: "password",
        value: value || "",
        placeholder: placeholder || "",
        spellcheck: "false",
        autocomplete: "new-password",
        onInput: () => dirty.add(key),
      });
      refs[key] = input;
      let shown = false;
      const eye = h("button", {
        type: "button",
        class: "acc-eye",
        "aria-label": "显示或隐藏",
        html: icon("eye"),
        onClick: () => {
          shown = !shown;
          input.type = shown ? "text" : "password";
          eye.innerHTML = icon(shown ? "eyeOff" : "eye");
        },
      });
      return h("div", { class: "acc-secret" }, input, eye);
    };

    const field = (label, required, control, help) =>
      h(
        "div",
        { class: "field" },
        h("label", { class: "field-label" }, label, required ? h("span", { class: "acc-req" }, " *") : null),
        control,
        help ? h("div", { class: "field-help" }, help) : null,
      );

    return { textInput, secretInput, field };
  }

  // WebDAV 字段组（服务器地址/用户名/密码必填，根目录选填）
  function buildWdFields({ field, textInput, secretInput }, acc) {
    const group = h("div", { class: "acc-fgroup" });
    group.append(
      field(
        "服务器地址",
        true,
        textInput("webdavUrl", acc?.webdavUrl, "https://dav.example.com/remote.php/dav/files/user", true),
        "WebDAV 服务器完整地址，Nextcloud / 坚果云 / NAS 均可",
      ),
      field("用户名", true, textInput("webdavUsername", acc?.webdavUsername, "WebDAV 登录用户名")),
      field("密码", true, secretInput("webdavPassword", acc?.webdavPassword, "建议使用应用专用密码")),
      field(
        "根目录",
        false,
        textInput("webdavRoot", acc?.webdavRoot, "GameSync", true),
        "存放同步数据的服务器目录，留空使用 GameSync",
      ),
    );
    return group;
  }

  /* ---------------- 抽屉表单（新建/编辑共用） ---------------- */

  function openForm(acc) {
    if (activeDrawer) return;
    const isNew = !acc;

    activeDrawer = ui.drawer({
      title: isNew ? "添加 WebDAV 连接" : `编辑「${acc.name}」`,
      width: 560,
      onClose: () => {
        activeDrawer = null;
      },
      render(body, close) {
        const refs = {};
        // 脏字段集合：只提交用户实际改过的字段，保存时与 store 最新账号合并，
        // 抽屉长开期间他机的改动不会被打开时刻的快照回滚
        const dirty = new Set();
        const controls = formControls(refs, dirty);

        // 说明横幅 + 角色只读提示（账号名与主副角色由后端自动分配）
        body.append(
          h(
            "div",
            { class: "acc-banner info acc-banner-form" },
            iconEl("info"),
            h("span", {}, "目录、清单、存档、历史备份与封面都会写入此 WebDAV 连接的指定根目录。"),
          ),
          h(
            "div",
            { class: "acc-form-role" },
            iconEl(acc?.isPrimary ? "cloud" : "hardDrive"),
            h(
              "div",
              {},
              h("div", { class: "acc-form-role-name" }, acc ? acc.name : "连接名称将由系统自动分配"),
              h(
                "div",
                { class: "acc-form-role-sub" },
                acc?.isPrimary ? "当前主连接" : isNew ? "保存后可在迁移流程中选为目标" : "已保存的备用连接",
              ),
            ),
            h("span", { class: "badge info" }, "WebDAV"),
          ),
        );

        const form = h("div", { class: "acc-form" });
        form.append(buildWdFields(controls, acc));

        const saveBtn = h("button", { class: "btn btn-primary", html: `${icon("check")}<span>保存</span>` });
        saveBtn.addEventListener("click", async () => {
          if (saveBtn.classList.contains("busy")) return;
          const latest = isNew ? null : store.select.accounts().find((a) => a.id === acc.id);
          if (!isNew && !latest) {
            toast("该账号已在其他设备被删除", "err");
            close();
            return;
          }
          if (!isNew && !dirty.size) {
            toast("没有修改", "info");
            return;
          }
          const patch = {};
          for (const key of ["webdavUrl", "webdavUsername", "webdavPassword", "webdavRoot"]) {
            if (isNew || dirty.has(key)) patch[key] = refs[key].value;
          }
          const payload = webdavAccountPayload(latest || {}, patch);
          const missing = firstMissingWebdavField(payload);
          if (missing) {
            const [key, label] = missing;
            toast(`请填写 ${label}`, "warn");
            refs[key]?.focus();
            return;
          }
          saveBtn.classList.add("busy");
          saveBtn.innerHTML = `${icon("refresh")}<span>保存中…</span>`;
          try {
            const saved = await lifetime.wait(store.actions.saveAccount(payload));
            if (!saved.active) return;
            const recoveryError = store.select.recoveryStatus()?.lastRecoveryError || "";
            if (recoveryError) toast(`连接已验证并保存，但目录恢复失败：${recoveryError}`, "warn");
            else toast(isNew ? "WebDAV 连接已验证并添加" : "WebDAV 连接已验证并保存", "ok");
            close();
          } catch (e) {
            if (!lifetime.isActive()) return;
            toast(`保存失败：${errMsg(e)}`, "err");
            saveBtn.classList.remove("busy");
            saveBtn.innerHTML = `${icon("check")}<span>保存</span>`;
          }
        });

        body.append(
          form,
          h(
            "div",
            { class: "acc-form-foot" },
            h("button", { class: "btn btn-ghost", onClick: () => close() }, "取消"),
            saveBtn,
          ),
        );
      },
    });
  }

  /* ---------------- WebDAV 迁移 ---------------- */

  let switchFlowBusy = false; // 确认/预同步阶段防重入
  let activeSwitchDialog = null; // 凭据或进度对话框（同一时间至多一个）

  function promptRecoveryPassword() {
    return new Promise((resolve) => {
      let settled = false;
      const settle = (value, close) => {
        if (!settled) {
          settled = true;
          resolve(value);
        }
        close?.();
      };
      ui.dialog({
        title: "设置恢复密码",
        width: 420,
        onClose: () => settle(false),
        render(body, close) {
          const passwordInput = h("input", {
            class: "input",
            type: "password",
            autocomplete: "new-password",
            placeholder: "输入恢复密码",
          });
          const errText = h("span");
          const errBanner = h("div", { class: "acc-banner err acc-switch-err" }, iconEl("alert"), errText);
          const saveBtn = h("button", { class: "btn btn-primary" }, iconEl("check"), "保存并继续");
          const save = async () => {
            if (saveBtn.disabled) return;
            const password = passwordInput.value.trim();
            if (!password) {
              errText.textContent = "恢复密码不能为空";
              errBanner.classList.add("show");
              passwordInput.focus();
              return;
            }
            saveBtn.disabled = true;
            errBanner.classList.remove("show");
            try {
              const saved = await lifetime.wait(store.actions.setRecoveryPassword(password));
              if (!saved.active) {
                settle(false, close);
                return;
              }
              toast("恢复密码已设置", "ok");
              settle(true, close);
            } catch (e) {
              errText.textContent = errMsg(e);
              errBanner.classList.add("show");
              saveBtn.disabled = false;
            }
          };
          saveBtn.addEventListener("click", save);
          passwordInput.addEventListener("keydown", (event) => {
            if (event.key === "Enter") save();
          });
          body.append(
            h("label", { class: "field-label" }, "恢复密码"),
            passwordInput,
            errBanner,
            h(
              "div",
              { class: "acc-form-foot" },
              h("button", { class: "btn btn-ghost", onClick: () => settle(false, close) }, "取消"),
              saveBtn,
            ),
          );
          window.setTimeout(() => passwordInput.focus(), 0);
        },
      });
    });
  }

  function startSwitch() {
    if (switchFlowBusy || activeSwitchDialog) return;
    if (store.select.syncingAll()) {
      toast("正在执行全部同步，请稍候再试", "warn");
      return;
    }
    openSwitchDialog();
  }

  async function prepareSwitch(request) {
    if (switchFlowBusy || !lifetime.isActive()) return;
    switchFlowBusy = true;
    try {
      const confirmedResult = await lifetime.wait(ui.confirm({
        message: "迁移前将先同步当前 WebDAV。目标连接完整校验通过后，旧连接会停用但保留，是否继续？",
        confirmText: "同步并迁移",
        cancelText: "取消",
      }));
      if (!confirmedResult.active || !confirmedResult.value) return;

      const summaryResult = await lifetime.wait(store.actions.syncAll());
      if (!summaryResult.active) return;
      const summary = summaryResult.value;
      if (summary.busy) return;
      let useLocalData = false;
      if (summary.incomplete.length) {
        const names = summary.incomplete.map((result) => `「${result.gameName}」`).join("、");
        const useLocalResult = await lifetime.wait(ui.confirm({
          message: `以下游戏未完成同步：${names}。是否使用当前本地数据继续迁移？`,
          confirmText: "使用本地数据",
          cancelText: "取消迁移",
        }));
        if (!useLocalResult.active || !useLocalResult.value) return;
        useLocalData = true;
      }
      runSwitch(() => store.actions.switchStorage({ ...request, useLocalData }));
    } finally {
      switchFlowBusy = false;
    }
  }

  function openSwitchDialog() {
    if (activeSwitchDialog) return;
    const current = store.select.accounts().find((a) => a.isPrimary);
    const candidates = webdavMigrationCandidates(store.select.accounts(), current, store.select.tombstones());
    let selection = candidates.length === 1 ? candidates[0].id : candidates.length ? "" : "new";
    let targetControl = null;

    activeSwitchDialog = ui.dialog({
      title: "迁移 WebDAV",
      width: 560,
      onClose: () => {
        targetControl?.destroy();
        activeSwitchDialog = null;
      },
      render(body, close) {
        const refs = {};
        const controls = formControls(refs, new Set());

        const bannerText = h("span");
        const newFields = buildWdFields(controls, null);
        const form = h("div", { class: "acc-form acc-switch-new-fields" }, newFields);

        function syncSelectionUI() {
          const adding = selection === "new";
          form.classList.toggle("acc-fgroup-off", !adding);
          if (!selection) {
            bannerText.textContent = "请选择要复用的连接，或添加一个新连接。";
          } else {
            bannerText.textContent = adding
              ? "填写新的 WebDAV 连接。验证与完整迁移成功后才会保存为主连接。"
              : "将复用该 WebDAV 已保存的连接信息。旧连接会停用但保留，可在以后迁回。";
          }
        }

        const targetOptions = [
          ...candidates.map((account) => [
            account.id,
            `${account.name} · ${webdavHost(account.webdavUrl)}${account.enabled ? "" : "（已停用）"}`,
          ]),
          ["new", "添加新的 WebDAV 连接"],
        ];
        targetControl = createCustomSelect({
          h,
          icon,
          label: "目标 WebDAV 连接",
          options: targetOptions,
          value: selection,
          placeholder: candidates.length > 1 ? "请选择连接" : "",
          onChange: (value) => {
            selection = value;
            syncSelectionUI();
          },
        });
        targetControl.root.classList.add("acc-switch-select");

        const goBtn = h("button", { class: "btn btn-primary", html: `${icon("refresh")}<span>开始迁移</span>` });
        goBtn.addEventListener("click", () => {
          if (!selection) {
            toast("请选择目标连接", "warn");
            targetControl.trigger.focus();
            return;
          }

          let request;
          if (selection === "new") {
            const account = webdavAccountPayload({}, {
              webdavUrl: refs.webdavUrl.value,
              webdavUsername: refs.webdavUsername.value,
              webdavPassword: refs.webdavPassword.value,
              webdavRoot: refs.webdavRoot.value,
              enabled: true,
            });
            const missing = firstMissingWebdavField(account);
            if (missing) {
              const [key, label] = missing;
              toast(`请填写 ${label}`, "warn");
              refs[key]?.focus();
              return;
            }
            if (sameWebdavNamespace(account, current)) {
              toast("目标 WebDAV 与当前连接是同一个同步空间", "warn");
              refs.webdavUrl.focus();
              return;
            }
            request = { newAccount: account };
          } else {
            request = { existingAccountId: selection };
          }
          close();
          prepareSwitch(request);
        });

        syncSelectionUI();

        body.append(
          h(
            "div",
            { class: "acc-switch-target" },
            h(
              "div",
              {},
              h("div", { class: "field-label" }, "迁移目标"),
              h("div", { class: "acc-switch-kind" }, "WebDAV 连接"),
            ),
            h("span", { class: "badge info" }, iconEl("cloud"), "目标"),
          ),
          h("span", { class: "field-label" }, "目标连接"),
          targetControl.root,
          h("div", { class: "acc-banner info acc-banner-form" }, iconEl("info"), bannerText),
          form,
          h(
            "div",
            { class: "acc-form-foot" },
            h("button", { class: "btn btn-ghost", onClick: () => close() }, "取消"),
            goBtn,
          ),
        );
      },
    });
  }

  // 进度对话框关闭即退订事件，迁移任务仍由后端继续执行。
  function runSwitch(operation) {
    const stageDefs = [
      ["verify", "验证目标连接"],
      ["source_sync", "同步当前连接"],
      ["inventory", "生成迁移清单"],
      ["copy", "校验并复制数据"],
      ["target", "发布目标目录"],
      ["handoff", "提交连接交接"],
      ["commit", "切换本地连接"],
      ["sync", "首次正常同步"],
    ];
    const stageIndex = new Map(stageDefs.map(([key], i) => [key, i]));
    let offEvent = () => {};

    activeSwitchDialog = ui.dialog({
      title: "正在迁移 WebDAV",
      width: 460,
      onClose: () => {
        offEvent();
        activeSwitchDialog = null;
      },
      render(body, close) {
        const rows = stageDefs.map(([key, label]) => {
          const ico = h("span", { class: "acc-switch-ico", html: icon("clock") });
          const count = h("span", { class: "acc-switch-count" });
          const el = h("div", { class: "acc-switch-step" }, ico, h("span", { class: "acc-switch-label" }, label), count);
          return { key, el, ico, count };
        });
        const msgLine = h("div", { class: "acc-switch-msg" }, "正在准备迁移…");
        const errText = h("span", {});
        const errBanner = h("div", { class: "acc-banner err acc-switch-err" }, iconEl("alert"), errText);
        const cancelBtn = h("button", { class: "btn btn-ghost", hidden: true }, "取消迁移");
        const doneBtn = h("button", { class: "btn btn-primary", disabled: true, onClick: () => close() }, "完成");

        const setRowState = (row, stateName) => {
          row.el.classList.remove("active", "done", "fail");
          if (stateName !== "pending") row.el.classList.add(stateName);
          row.ico.innerHTML = icon({ active: "refresh", done: "check", fail: "alert" }[stateName] || "clock");
        };

        // 失败时把最后活跃的阶段标红，用户能看清停在哪一步
        let lastActiveIdx = -1;
        const onProgress = (p) => {
          if (!lifetime.isActive()) return;
          const stage = p?.stage;
          const idx = stage === "done" ? stageDefs.length : stageIndex.get(stage);
          if (idx == null) return;
          lastActiveIdx = Math.min(idx, stageDefs.length - 1);
          rows.forEach((row, i) => setRowState(row, i < idx ? "done" : i === idx ? "active" : "pending"));
          if (Number(p.total) > 0 && idx < rows.length) rows[idx].count.textContent = `${p.current}/${p.total}`;
          if (p.message) msgLine.textContent = p.message;
          if (stage === "done") {
            errBanner.classList.remove("show");
            cancelBtn.hidden = true;
            doneBtn.disabled = false;
            doneBtn.textContent = "完成";
            doneBtn.classList.add("btn-primary");
            doneBtn.onclick = () => close();
          }
        };
        offEvent = api.onEvent("storage:switch_progress", onProgress) || (() => {});

        body.append(
          h("div", { class: "acc-switch-steps" }, rows.map((r) => r.el)),
          msgLine,
          errBanner,
          h("div", { class: "acc-switch-note" }, "提交交接前可以取消；提交后中断会保留进度并继续恢复。"),
          h("div", { class: "acc-form-foot" }, cancelBtn, doneBtn),
        );

        const showRetry = (result) => {
          if (lastActiveIdx >= 0) setRowState(rows[lastActiveIdx], "fail");
          errText.textContent = result?.message || "迁移暂未完成，可以从已保存的进度重试。";
          errBanner.classList.add("show");
          doneBtn.disabled = false;
          doneBtn.textContent = "重试";
          doneBtn.classList.add("btn-primary");
          cancelBtn.hidden = !result?.transactionId;
          cancelBtn.disabled = false;
          cancelBtn.onclick = async () => {
            const cancelled = await cancelPersistedMigration(result.transactionId);
            if (cancelled) close();
          };
          doneBtn.onclick = async () => {
            doneBtn.disabled = true;
            cancelBtn.disabled = true;
            errBanner.classList.remove("show");
            await runAttempt(() => store.actions.resumeStorageMigration(result.transactionId));
          };
        };

        const showCancelCleanupRetry = (result) => {
          if (lastActiveIdx >= 0) setRowState(rows[lastActiveIdx], "fail");
          errText.textContent = result?.message || "迁移已取消，但目标端临时交接标记仍在等待清理。";
          errBanner.classList.add("show");
          cancelBtn.hidden = true;
          doneBtn.disabled = false;
          doneBtn.textContent = "重试清理";
          doneBtn.classList.add("btn-primary");
          doneBtn.onclick = async () => {
            doneBtn.disabled = true;
            errBanner.classList.remove("show");
            try {
              const cleaned = await lifetime.wait(store.actions.cancelStorageMigration(result.transactionId));
              if (!cleaned.active) return;
              close();
              toast("迁移取消收尾已完成", "ok");
            } catch (e) {
              if (!lifetime.isActive()) return;
              errText.textContent = errMsg(e);
              errBanner.classList.add("show");
              doneBtn.disabled = false;
            }
          };
        };

        const runAttempt = async (operation) => {
          try {
            const operationResult = await lifetime.wait(operation());
            if (!operationResult.active) return;
            const result = operationResult.value;
            if (["target_changed", "unavailable_backups", "unavailable_items", "cancel_pending_cleanup"].includes(result?.status)) {
              const decision = await lifetime.handleResult({
                ...result,
                status: result.status === "unavailable_items" ? "unavailable_backups" : result.status,
              });
              if (decision.ignored) return;
              if (decision.action === "resume" || decision.action === "discard_unavailable_backups") {
                await runAttempt(() => store.actions.resumeStorageMigration(
                  result.transactionId,
                  "",
                  decision.request,
                ));
                return;
              }
              if (decision.action === "retry_cancel_cleanup") {
                showCancelCleanupRetry({ ...result, message: decision.message });
                return;
              }
              showRetry(result);
              return;
            }
            if (result?.status === "paused") {
              const useLocalResult = await lifetime.wait(ui.confirm({
                message: result.message || "目标 WebDAV 已有数据。请选择取消迁移，或明确使用本地数据继续。",
                confirmText: "使用本地数据",
                cancelText: "取消迁移",
              }));
              if (!useLocalResult.active) return;
              if (!useLocalResult.value) {
                const cancelled = await lifetime.wait(store.actions.cancelStorageMigration(result.transactionId));
                if (!cancelled.active) return;
                close();
                toast("已取消 WebDAV 迁移", "info");
                return;
              }
              await runAttempt(() => store.actions.resumeStorageMigration(result.transactionId, "local"));
              return;
            }
            if (result?.status === "retryable") {
              if (webdavMigrationNeedsRecoveryPassword(result.message)) {
                const migration = result?.snapshot?.state?.storageMigration || store.select.storageMigration();
                const configured = await promptRecoveryPassword();
                if (!lifetime.isActive()) return;
                if (configured) {
                  errBanner.classList.remove("show");
                  msgLine.textContent = "恢复密码已设置，正在从已保存的进度继续迁移…";
                  await runAttempt(() => store.actions.resumeStorageMigration(
                    migration?.transactionId || result.transactionId,
                    migration?.conflictGameId ? "local" : "",
                  ));
                  return;
                }
              }
              showRetry(result);
              return;
            }
            if (!lifetime.isActive()) return;
            rows.forEach((row) => setRowState(row, "done"));
            cancelBtn.hidden = true;
            doneBtn.disabled = false;
            doneBtn.textContent = "完成";
            doneBtn.onclick = () => close();
            toast("WebDAV 迁移完成", "ok");
          } catch (e) {
            if (!lifetime.isActive()) return;
            if (webdavMigrationNeedsRecoveryPassword(errMsg(e))) {
              const migration = store.select.storageMigration();
              const configured = await promptRecoveryPassword();
              if (configured && lifetime.isActive()) {
                await runAttempt(
                  migration
                    ? () => store.actions.resumeStorageMigration(
                        migration.transactionId,
                        migration.conflictGameId ? "local" : "",
                      )
                    : operation,
                );
                return;
              }
            }
            if (lastActiveIdx >= 0) setRowState(rows[lastActiveIdx], "fail");
            errText.textContent = errMsg(e);
            errBanner.classList.add("show");
            doneBtn.disabled = false;
            doneBtn.textContent = "关闭";
            doneBtn.classList.remove("btn-primary");
            toast(`迁移失败：${errMsg(e)}`, "err");
          }
        };

        runAttempt(operation);
      },
    });
  }

  async function cancelPersistedMigration(transactionId) {
    if (!transactionId || switchFlowBusy || !lifetime.isActive()) return false;
    switchFlowBusy = true;
    try {
      const confirmedResult = await lifetime.wait(ui.confirm({
        message: "确定取消这次 WebDAV 迁移吗？当前主连接会保持不变，已复制到目标端的临时数据不会启用。",
        confirmText: "取消迁移",
        cancelText: "返回",
        tone: "danger",
      }));
      if (!confirmedResult.active || !confirmedResult.value) return false;
      const cancelled = await lifetime.wait(store.actions.cancelStorageMigration(transactionId));
      if (!cancelled.active) return false;
      toast("已取消 WebDAV 迁移", "info");
      return true;
    } catch (e) {
      if (lifetime.isActive()) toast(`取消迁移失败：${errMsg(e)}`, "err");
      return false;
    } finally {
      switchFlowBusy = false;
    }
  }

  async function continuePersistedMigration(migration) {
    const view = webdavMigrationPresentation(migration);
    if (!view || switchFlowBusy || activeSwitchDialog || !lifetime.isActive()) return;
    switchFlowBusy = true;
    try {
      if (view.status === "cancel_pending_cleanup") {
        const cleaned = await lifetime.wait(store.actions.cancelStorageMigration(view.transactionId));
        if (!cleaned.active) return;
        toast("迁移取消收尾已完成", "ok");
        return;
      }

      if (view.status === "awaiting_credentials") {
        const configured = await promptRecoveryPassword();
        if (!configured || !lifetime.isActive()) return;
      }

      if (view.status === "paused") {
        const useLocalResult = await lifetime.wait(ui.confirm({
          message: view.message || "目标 WebDAV 已有数据。只能取消迁移，或明确使用本地数据覆盖后继续。",
          confirmText: "使用本地数据继续",
          cancelText: "返回",
        }));
        if (!useLocalResult.active || !useLocalResult.value) return;
      }

      if (view.status === "target_changed" || view.status === "unavailable_backups") {
        const decision = await lifetime.handleResult({
          status: view.status,
          transactionId: view.transactionId,
          message: view.message,
          unavailableItems: view.unavailableItems,
          snapshot: { state: { storageMigration: migration } },
        });
        if (decision.ignored || decision.action === "none") return;
        runSwitch(() => store.actions.resumeStorageMigration(
          view.transactionId,
          "",
          decision.request,
        ));
        return;
      }

      runSwitch(() => store.actions.resumeStorageMigration(
        view.transactionId,
        view.status === "paused" ? "local" : "",
      ));
    } catch (e) {
      if (lifetime.isActive()) toast(`继续迁移失败：${errMsg(e)}`, "err");
    } finally {
      switchFlowBusy = false;
    }
  }

  function migrationNotice(migration) {
    const view = webdavMigrationPresentation(migration);
    if (!view) return null;
    const source = store.select.accounts().find((account) => account.id === migration.sourceAccountId);
    const target = store.select.accounts().find((account) => account.id === migration.targetAccountId);
    const route = source || target
      ? `${source?.name || "当前连接"} → ${target?.name || "目标连接"}`
      : "已保存的 WebDAV 迁移";
    const continueLabel = view.status === "paused" ? "使用本地数据继续" : view.continueLabel;

    return h(
      "section",
      { class: "acc-switch-target", "aria-live": "polite" },
      h(
        "div",
        {},
        h("div", { class: "field-label" }, view.title),
        h("div", { class: "acc-switch-kind" }, route),
        h("div", { class: "field-help" }, view.message),
      ),
      h(
        "div",
        { class: "acc-head-actions" },
        view.canCancel
          ? h("button", { class: "btn btn-sm btn-danger", onClick: () => cancelPersistedMigration(view.transactionId) }, "取消迁移")
          : null,
        h("button", { class: "btn btn-sm btn-primary", onClick: () => continuePersistedMigration(migration) }, continueLabel),
      ),
    );
  }

  /* ---------------- 票券卡 ---------------- */

  function ticket(acc) {
    const refs = {
      name: h("h3", { class: "acc-name" }),
      badges: h("div", { class: "acc-badges" }),
      server: h("span", { class: "acc-cid-v" }),
      root: h("span", { class: "kv-v mono" }),
      username: h("span", { class: "kv-v mono" }),
      used: h("span", { class: "kv-v" }),
      verifiedAt: h("span", { class: "kv-v" }),
      issueText: h("span"),
      footBadge: h("span"),
      verifyText: h("span"),
    };
    refs.issue = h("div", { class: "acc-banner err" }, iconEl("alert"), refs.issueText);
    const card = h(
      "article",
      { class: "card card-hover acc-card", dataset: { accountId: acc.id } },
      h(
        "div",
        { class: "acc-top" },
        h("div", { class: "acc-name-row" }, refs.name, refs.badges),
        h("div", { class: "acc-cid" }, h("span", { class: "acc-cid-k" }, "服务器"), refs.server),
      ),
      h("div", { class: "acc-perf", "aria-hidden": "true" }),
      h(
        "div",
        { class: "acc-body" },
        h("div", { class: "kv" }, h("span", { class: "kv-k" }, "根目录"), refs.root),
        h("div", { class: "kv" }, h("span", { class: "kv-k" }, "用户名"), refs.username),
        h("div", { class: "kv" }, h("span", { class: "kv-k" }, "已用空间"), refs.used),
        h("div", { class: "kv" }, h("span", { class: "kv-k" }, "上次验证"), refs.verifiedAt),
        refs.issue,
      ),
      h(
        "div",
        { class: "acc-foot" },
        refs.footBadge,
        h(
          "div",
          { class: "acc-actions" },
          (refs.verifyBtn = h(
            "button",
            { class: "btn btn-sm", onClick: () => onVerify(card.__account) },
            iconEl("refresh"),
            refs.verifyText,
          )),
          h("button", { class: "btn btn-sm", onClick: () => openForm(card.__account) }, iconEl("pencil"), "编辑"),
          h(
            "button",
            { class: "btn btn-sm btn-danger", onClick: () => store.actions.deleteAccount(card.__account?.id) },
            iconEl("trash"),
            "删除",
          ),
        ),
      ),
    );
    card.__accountRefs = refs;
    updateTicket(card, acc);
    return card;
  }

  function updateTicket(card, acc) {
    const refs = card.__accountRefs;
    const busyVerify = verifying.has(acc.id);
    const validWithWarning = isValid(acc) && Boolean(acc.lastError);
    const issue = acc.lastError || "";
    card.__account = acc;
    card.dataset.accountId = acc.id;
    card.className = `card card-hover acc-card${acc.isPrimary ? "" : " off"}${busyVerify ? " verifying" : ""}`;
    refs.name.textContent = acc.name || (acc.isPrimary ? "主连接" : "备用连接");
    refs.badges.replaceChildren(
      acc.isPrimary
        ? h("span", { class: "badge ok" }, iconEl("cloud"), "主连接")
        : h("span", { class: "badge mute" }, iconEl("hardDrive"), "备用连接"),
      verifyBadge(acc),
    );
    refs.server.textContent = webdavHost(acc.webdavUrl);
    refs.root.textContent = acc.webdavRoot || "GameSync";
    refs.username.textContent = acc.webdavUsername || "未配置";
    refs.used.textContent = fmtBytes(Math.max(Number(acc.usedBytes) || 0, 0));
    refs.verifiedAt.textContent = fmtTime(acc.lastVerifiedAt);
    refs.issue.hidden = !issue;
    refs.issue.className = `acc-banner ${validWithWarning ? "warn" : "err"}`;
    refs.issueText.textContent = validWithWarning ? `连接有效，但目录恢复失败：${issue}` : issue;
    refs.footBadge.className = `badge ${acc.isPrimary ? "ok" : "mute"}`;
    refs.footBadge.textContent = acc.isPrimary ? "当前主连接" : "已停用";
    refs.verifyBtn.className = `btn btn-sm${busyVerify ? " busy" : ""}`;
    refs.verifyBtn.disabled = busyVerify;
    refs.verifyText.textContent = busyVerify ? "验证中" : validWithWarning ? "重试恢复" : "验证";
  }

  /* ---------------- 页面渲染 ---------------- */

  const currentHostText = h("span");
  const currentHostBadge = h("span", { class: "badge info" }, iconEl("cloud"), currentHostText);
  const migrateButton = h("button", { class: "btn", onClick: () => startSwitch() }, iconEl("refresh"), "迁移 WebDAV");
  const migrationHost = h("div", { class: "acc-migration-host" });
  const recoveryHost = h("div", { class: "acc-recovery-host" });
  const empty = h(
    "div",
    { class: "empty" },
    h("div", { class: "empty-icon", html: icon("cloud") }),
    h("div", { class: "empty-title" }, "还没有 WebDAV 连接"),
    h("div", { class: "empty-text" }, "填写 WebDAV 服务器、用户名和密码后即可建立首个主连接。"),
    h("button", { class: "btn btn-primary", onClick: () => openForm(null) }, iconEl("plus"), "添加 WebDAV"),
  );
  const grid = h("div", { class: "acc-grid stagger" });
  const page = h(
    "div",
    { class: "page acc-page" },
    h(
      "header",
      { class: "acc-head" },
      h(
        "div",
        {},
        h("h1", { class: "acc-title" }, "WebDAV"),
        h("p", { class: "acc-sub" }, "保存多个 WebDAV 连接；当前主连接负责目录与对象同步，迁移成功后旧连接会保留并停用。"),
      ),
      h(
        "div",
        { class: "acc-head-actions" },
        currentHostBadge,
        migrateButton,
        h("button", { class: "btn btn-primary", onClick: () => openForm(null) }, iconEl("plus"), "添加连接"),
      ),
    ),
    recoveryHost,
    migrationHost,
    empty,
    grid,
  );
  root.append(page);

  let renderedMigrationSig = "";
  let renderedRecoverySig = "";
  function render() {
    const accounts = store.select.accounts();
    const primary = accounts.find((account) => account.isPrimary);
    const migration = store.select.storageMigration();
    const recovery = store.select.recoveryStatus();
    currentHostBadge.hidden = !primary;
    currentHostText.textContent = primary ? `当前：${webdavHost(primary.webdavUrl)}` : "";
    migrateButton.hidden = !primary || Boolean(migration);
    empty.hidden = accounts.length > 0;
    grid.hidden = accounts.length === 0;

    reconcileKeyedChildren(grid, accounts, {
      keyOf: (account) => account.id,
      keyOfChild: (card) => card.dataset.accountId,
      create: ticket,
      update: updateTicket,
    });

    const migrationSig = JSON.stringify(migration || null);
    if (migrationSig !== renderedMigrationSig) {
      renderedMigrationSig = migrationSig;
      const notice = migrationNotice(migration);
      migrationHost.replaceChildren(...(notice ? [notice] : []));
    }

    const recoveryError = recovery?.lastRecoveryError || "";
    const recoverySig = JSON.stringify([primary?.id || "", recoveryError]);
    if (recoverySig !== renderedRecoverySig) {
      renderedRecoverySig = recoverySig;
      recoveryHost.replaceChildren(...(recoveryError && primary
        ? [h(
            "div",
            { class: "acc-banner warn", role: "status" },
            iconEl("alert"),
            h("span", {}, `WebDAV 连接有效，但目录恢复失败：${recoveryError}`),
            h("button", { class: "btn btn-sm", onClick: () => onVerify(primary) }, "重试恢复"),
          )]
        : []));
    }
  }

  render();
  // 渲染签名：账号数据没变时跳过重建（避免无关通知引发闪烁）
  let renderedSig = JSON.stringify([
    store.select.accounts(),
    store.select.storageMigration(),
    store.select.recoveryStatus(),
  ]);
  const off = store.subscribe(() => {
    const sig = JSON.stringify([
      store.select.accounts(),
      store.select.storageMigration(),
      store.select.recoveryStatus(),
    ]);
    if (sig === renderedSig) return;
    renderedSig = sig;
    render();
  });

  // 欢迎页直达 WebDAV 配置时自动打开新建抽屉。
  if (ctx.params?.openNew) {
    window.setTimeout(() => {
      if (lifetime.isActive()) openForm(null);
    }, 60);
  }

  return () => {
    lifetime.dispose();
    off();
    activeDrawer?.close();
    activeSwitchDialog?.close();
  };
}
