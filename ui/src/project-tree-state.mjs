export function projectStatus(row) {
  if (!row?.known) return "连接状态待确认";
  if (row.busy || row.job_running) return "正在处理";
  if (row.running) return "运行中";
  return row.service_running ? "已连接" : "已停止";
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
    if (!row.known || !row.service_running || row.busy || !row.controller_id) throw new Error("连接状态待确认");
    body.controller_id = row.controller_id;
  }
  return body;
}

// Only the destination and a one-shot action cross the reload. No URL,
// terminal ID, email, file handle or browser identity is carried forward.
const intentKey = "cage-project-open";
export function rememberProjectOpen(storage, next, project, target) {
  storage.removeItem(intentKey);
  if (!project || project !== next.project_id || !next.connection_id || !["browser", "accounts"].includes(target)) return;
  storage.setItem(intentKey, JSON.stringify([project, next.connection_id, target]));
}
export function takeProjectOpen(storage, context) {
  const saved = storage.getItem(intentKey);
  storage.removeItem(intentKey);
  if (!saved || !context.project_id) return "";
  const [id, generation, action] = JSON.parse(saved);
  return id === context.project_id && generation === context.connection_id && ["browser", "accounts"].includes(action) ? action : "";
}

export function privateNotification(event, context) {
  return context.project_id ? { id: event.id, kind: event.kind, terminal_id: event.terminal_id,
    tab_id: event.tab_id, workspace_name: context.name } : event;
}

export function maskedMailbox(address) {
  const i = address?.lastIndexOf("@") ?? -1;
  return i > 0 ? Array.from(address)[0] + "•••@…" : "";
}
