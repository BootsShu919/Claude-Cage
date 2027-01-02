export function projectStatus(row) {
  if (!row?.known) return "连接状态待确认";
  if (row.busy || row.job_running) return "正在处理";
  if (row.running) return "运行中";
  return "已停止";
}

// A common reference size, not a project setting or the automatic default.
// Never read another project's configuration to estimate host capacity.
export const referenceGuestMiB = 2560;

export function projectCapacity(rows, budget) {
  let running = 0, unknown = false, pending = false;
  for (const row of rows) {
    if (row.archived) continue;
    if (!row.known || typeof row.running !== "boolean") unknown = true;
    else if (row.running) running++;
    else if (row.job_running) pending = true;
  }
  const { remaining_memory_mib: remaining, overhead_mib: overhead } = budget;
  const available = Number.isSafeInteger(remaining) && remaining >= 0 ? remaining : null;
  const additional = !unknown && !pending && available !== null && Number.isSafeInteger(overhead) && overhead > 0
    ? Math.floor(available / (referenceGuestMiB + overhead)) : null;
  return { running, unknown, pending, available, additional };
}

export function projectPowerAction(row) {
  if (!row?.known || typeof row.running !== "boolean" || row.archived || row.busy || row.job_running) return "";
  if (row.running) return row.service_running && row.controller_id ? "stop" : "";
  return "start";
}

export function projectCatalogFor(context, result) {
  if (!context.project_management || !context.connection_id ||
      context.connection_id !== result?.connection_id ||
      (context.project_id || "") !== (result.active_project_id || "") ||
      !Array.isArray(result.projects)) return null;
  return result;
}

export function projectActionBody(row, action, context, name) {
  if (!row?.id || !context.connection_id || context.connection_id !== row.generation ||
      !Number.isSafeInteger(row.revision)) throw new Error("工作环境已切换，请在当前环境重新操作。");
  const body = { action, revision: row.revision, connection_id: row.generation };
  if (action === "rename") body.name = name.trim();
  if (action === "stop") {
    if (!row.known || !row.service_running || row.busy || row.job_running || !row.controller_id) throw new Error("连接状态待确认");
    body.controller_id = row.controller_id;
  }
  return body;
}

// Only the destination and a one-shot action cross the reload. No URL,
// terminal ID, email, file handle or browser identity is carried forward.
const intentKey = "cage-project-open";
const targets = ["browser", "accounts", "start", "confirm-stop"];
export function rememberProjectOpen(storage, next, project, target) {
  storage.removeItem(intentKey);
  if (!project || project !== next.project_id || !next.connection_id || !targets.includes(target)) return;
  storage.setItem(intentKey, JSON.stringify([project, next.connection_id, target, Date.now()]));
}
export function takeProjectOpen(storage, context, powerOnly = false) {
  const saved = storage.getItem(intentKey);
  if (!saved) return "";
  let value;
  try { value = JSON.parse(saved); } catch { /* discard invalid intent */ }
  if (!Array.isArray(value)) { storage.removeItem(intentKey); return ""; }
  const [id, generation, action, at] = value;
  if (powerOnly && action !== "start" && action !== "confirm-stop") return "";
  storage.removeItem(intentKey);
  if (!context.project_id) return "";
  if (id !== context.project_id || !generation || generation !== context.connection_id || !targets.includes(action)) return "";
  if (action === "start" || action === "confirm-stop") {
    const age = Date.now() - at;
    if (context.mode !== "local" || !context.project_management || context.window_only ||
        !Number.isSafeInteger(at) || age < 0 || age > 120000) return "";
  }
  return action;
}

export function privateNotification(event, context) {
  return context.project_id ? { id: event.id, kind: event.kind, terminal_id: event.terminal_id,
    tab_id: event.tab_id, workspace_name: context.name } : event;
}

export function maskedMailbox(address) {
  const i = address?.lastIndexOf("@") ?? -1;
  return i > 0 ? Array.from(address)[0] + "•••@…" : "";
}
