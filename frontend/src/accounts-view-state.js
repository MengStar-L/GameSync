export function reconcileKeyedChildren(container, items, options) {
  const current = new Map();
  for (const child of Array.from(container?.children || [])) {
    current.set(String(options.keyOfChild(child)), child);
  }

  const retained = new Set();
  for (const item of items || []) {
    const key = String(options.keyOf(item));
    let child = current.get(key);
    if (!child) child = options.create(item);
    options.update(child, item);
    retained.add(child);
    container.append(child);
  }

  for (const child of Array.from(container?.children || [])) {
    if (!retained.has(child)) container.removeChild(child);
  }
}

export function createDisposalToken() {
  let active = true;
  return {
    isActive: () => active,
    dispose: () => {
      active = false;
    },
    async wait(promise) {
      try {
        const value = await promise;
        return active ? { active: true, value } : { active: false };
      } catch (error) {
        if (!active) return { active: false };
        throw error;
      }
    },
  };
}

const unavailableItemName = (item) =>
  item?.name || item?.filename || item?.objectKey || item?.targetKey || item?.sourceKey || "未命名备份";

function unavailableItemsFromResult(result) {
  if (Array.isArray(result?.unavailableItems)) return result.unavailableItems;
  if (Array.isArray(result?.unavailableBackups)) return result.unavailableBackups;
  const items = result?.snapshot?.state?.storageMigration?.items;
  return (Array.isArray(items) ? items : []).filter(
    (item) => String(item?.status || "").toLowerCase() === "unavailable" && !item?.discarded,
  );
}

export function createMigrationViewController(options = {}) {
  const lifetime = createDisposalToken();
  const confirm = typeof options.confirm === "function" ? options.confirm : async () => false;

  async function handleResult(result = {}) {
    if (!lifetime.isActive()) return { ignored: true };
    const status = String(result.status || "").toLowerCase();

    if (status === "target_changed") {
      const checked = await lifetime.wait(confirm({
        message: result.message || "目标 WebDAV 在迁移期间发生变化。确认后将重新校验目标状态再继续。",
        confirmText: "重新校验并继续",
        cancelText: "暂不处理",
      }));
      if (!checked.active) return { ignored: true };
      return checked.value
        ? { action: "resume", request: { transactionId: result.transactionId, conflictChoice: "local" } }
        : { action: "none" };
    }

    if (status === "cancel_pending_cleanup") {
      return {
        action: "retry_cancel_cleanup",
        request: { transactionId: result.transactionId },
        message: result.message || "迁移已取消，目标端临时交接数据仍在等待清理。",
      };
    }

    if (status === "unavailable_backups") {
      const items = unavailableItemsFromResult(result);
      const names = items.map(unavailableItemName);
      const checked = await lifetime.wait(confirm({
        message: `以下历史备份无法从原连接读取：\n${names.map((name) => `• ${name}`).join("\n")}\n\n确认丢弃这些记录后继续迁移吗？`,
        confirmText: "丢弃记录并继续",
        cancelText: "保留并返回",
        tone: "danger",
      }));
      if (!checked.active) return { ignored: true };
      return checked.value
        ? {
            action: "discard_unavailable_backups",
            request: { transactionId: result.transactionId, discardUnavailableBackups: true },
          }
        : { action: "none" };
    }

    if (status === "connection_valid_catalog_failed") {
      return {
        action: "retry_catalog_restore",
        message: result.message || "连接验证通过，但远端目录恢复失败。可稍后重试目录恢复。",
      };
    }

    return { action: "none" };
  }

  return {
    dispose: lifetime.dispose,
    isActive: lifetime.isActive,
    wait: lifetime.wait,
    handleResult,
  };
}
