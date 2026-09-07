const ACTIVE_STATUSES = new Set(["queued", "syncing", "running"]);
const OFFLINE_STATUSES = new Set(["offline", "retrying"]);
const DEGRADED_STATUSES = new Set(["conflict", "failed", "pending", "blocked"]);
const SUCCESS_STATUSES = new Set(["success", "succeeded"]);

const asTimestamp = (value) => Number(value) || 0;

function mostRecent(tasks) {
  return tasks.reduce((latest, task) => {
    if (!latest) return task;
    const taskTime = Math.max(asTimestamp(task.startedAt), asTimestamp(task.endedAt));
    const latestTime = Math.max(asTimestamp(latest.startedAt), asTimestamp(latest.endedAt));
    return taskTime >= latestTime ? task : latest;
  }, null);
}

export function deriveOverallTaskStatus(input) {
  const tasks = Array.isArray(input) ? input : Object.values(input || {});
  const active = tasks.filter((task) => ACTIVE_STATUSES.has(task?.status));
  if (active.length) {
    const task = mostRecent(active);
    return { state: "syncing", message: task?.message || "正在同步" };
  }

  const offline = tasks.filter((task) => OFFLINE_STATUSES.has(task?.status));
  if (offline.length) {
    const task = mostRecent(offline);
    return { state: "offline", message: task?.message || "云端暂时无法连接，本地内容仍可使用" };
  }

  const degraded = tasks.filter((task) => DEGRADED_STATUSES.has(task?.status));
  if (degraded.length) {
    const task = mostRecent(degraded);
    return { state: "degraded", message: task?.message || "部分内容尚未同步" };
  }

  const succeeded = tasks.filter((task) => SUCCESS_STATUSES.has(task?.status));
  if (succeeded.length) {
    const task = mostRecent(succeeded);
    return { state: "succeeded", message: task?.message || "已同步" };
  }

  const waiting = tasks.filter((task) => task?.status === "waiting");
  if (waiting.length) {
    const task = mostRecent(waiting);
    return { state: "pending", message: task?.message || "等待同步" };
  }

  const checking = mostRecent(tasks.filter((task) => task?.status === "checking"));
  return { state: "checking", message: checking?.message || "检测中" };
}

export function createTaskCoordinator(options = {}) {
  const now = typeof options.now === "function" ? options.now : Date.now;
  const onChange = typeof options.onChange === "function" ? options.onChange : () => {};
  const tasks = new Map();
  const inflight = new Map();

  const snapshot = () => Object.fromEntries(
    [...tasks.entries()].map(([id, task]) => [id, { ...task }]),
  );
  const emit = () => onChange(snapshot());

  function start(task) {
    const id = String(task?.id || "").trim();
    if (!id) throw new Error("task id is required");
    const previous = tasks.get(id);
    const startedAt = previous && ACTIVE_STATUSES.has(previous.status)
      ? previous.startedAt
      : now();
    const next = {
      id,
      kind: task.kind || previous?.kind || "task",
      resourceId: task.resourceId || previous?.resourceId || "",
      status: task.status || "syncing",
      message: task.message || "",
      startedAt,
      endedAt: undefined,
    };
    tasks.set(id, next);
    emit();
    return { ...next };
  }

  function settle(id, status, message = "", metadata = {}) {
    const key = String(id || "").trim();
    if (!key) return undefined;
    for (const supersededId of metadata.supersede || []) tasks.delete(String(supersededId));
    const previous = tasks.get(key);
    const next = {
      id: key,
      kind: metadata.kind || previous?.kind || "task",
      resourceId: metadata.resourceId || previous?.resourceId || "",
      status: status || "succeeded",
      message: message || "",
      startedAt: previous?.startedAt ?? now(),
      endedAt: now(),
    };
    tasks.set(key, next);
    emit();
    return { ...next };
  }

  function clear(ids) {
    const values = Array.isArray(ids) ? ids : [ids];
    let changed = false;
    for (const id of values) changed = tasks.delete(String(id || "")) || changed;
    if (changed) emit();
  }

  function runOnce(id, operation, metadata = {}) {
    const key = String(id || "").trim();
    if (!key) throw new Error("task id is required");
    if (inflight.has(key)) return inflight.get(key);
    start({ id: key, ...metadata, status: metadata.status || "syncing" });

    let result;
    try {
      result = operation();
    } catch (error) {
      if (metadata.autoSettle !== false) settle(key, "failed", error?.message || String(error));
      throw error;
    }
    const promise = Promise.resolve(result).then(
      (value) => {
        if (metadata.autoSettle !== false) {
          settle(key, metadata.successStatus || "succeeded", metadata.successMessage || "已完成");
        }
        return value;
      },
      (error) => {
        if (metadata.autoSettle !== false) settle(key, "failed", error?.message || String(error));
        throw error;
      },
    ).finally(() => {
      if (inflight.get(key) === promise) inflight.delete(key);
    });
    inflight.set(key, promise);
    return promise;
  }

  return {
    start,
    settle,
    clear,
    runOnce,
    get: (id) => {
      const task = tasks.get(String(id || ""));
      return task ? { ...task } : undefined;
    },
    snapshot,
    isRunning: (id) => inflight.has(String(id || "")) || ACTIVE_STATUSES.has(tasks.get(String(id || ""))?.status),
    deriveOverallStatus: () => deriveOverallTaskStatus(snapshot()),
  };
}
