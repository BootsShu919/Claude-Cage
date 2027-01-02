import test from "node:test";
import assert from "node:assert/strict";
import { clientStorageKey, getClientContext, setClientContext } from "./client-context.mjs";
import { native } from "./api.js";
import { projectActionBody, projectCapacity, projectCatalogFor, privateNotification, projectPowerAction, projectStatus, rememberProjectOpen, takeProjectOpen, maskedMailbox } from "./project-tree-state.mjs";

const a = { mode: "local", project_id: "A", connection_id: "a1", instance_id: "vm1", name: "Cage01", project_management: true };
const b = { ...a, project_id: "B", connection_id: "b1" };
const again = { ...a, connection_id: "a2" };

test("empty project pool is available before setup and stale polls cannot replace it", () => {
  const view = { project_management: true, connection_id: "empty" };
  const result = { connection_id: "empty", revision: 0, projects: [] };
  assert.equal(projectCatalogFor(view, result), result);
  assert.equal(projectCatalogFor(a, result), null);
  assert.equal(projectCatalogFor(a, { ...result, connection_id: "a1", active_project_id: "B" }), null);
  assert.equal(projectStatus({ known: true, running: false, service_running: true }), "已停止");
  assert.equal(projectStatus({ known: false, running: false }), "连接状态待确认");
});

test("capacity counts only live guests and never deducts their memory twice", () => {
  const live = { known: true, running: true };
  const idle = { known: true, running: false, service_running: true };
  const budget = { remaining_memory_mib: 6144, overhead_mib: 512, guest_memory_gib: 5 };
  const rows = [idle, live, { ...live, locked: true }, { ...live, archived: true }, { archived: true }];
  assert.deepEqual(projectCapacity(rows, budget), {
    running: 2, unknown: false, pending: false, available: 6144, additional: 2,
  });
  assert.equal(projectCapacity([], budget).additional, 2);
  assert.equal(projectCapacity(rows, { ...budget, overhead_mib: 513 }).additional, 1);
  for (const [remaining, expected] of [[6143, 1], [3072, 1], [3071, 0], [0, 0], [-1, null], [null, null]]) {
    assert.equal(projectCapacity(rows, { ...budget, remaining_memory_mib: remaining }).additional, expected);
  }
  const partial = projectCapacity([...rows, { known: false, running: true }], budget);
  assert.equal(partial.running, 2);
  assert.equal(partial.unknown, true);
  assert.equal(partial.additional, null);
  assert.equal(projectCapacity([{ ...idle, job_running: true }], budget).additional, null);
  assert.equal(projectCapacity(rows, { guest_memory_gib: 8 }).additional, null);
  assert.equal(projectCapacity(rows, { remaining_memory_mib: 3072 }).additional, null);
});

test("power controls require known idle state and stopping requires a live controller", () => {
  const row = { known: true, running: false, service_running: false };
  assert.equal(projectPowerAction(row), "start");
  for (const patch of [{ known: false }, { archived: true }, { busy: true }, { job_running: true }, { running: true }])
    assert.equal(projectPowerAction({ ...row, ...patch }), "");
  const live = { ...row, running: true, service_running: true, controller_id: "A" };
  assert.equal(projectPowerAction(live), "stop");
  assert.equal(projectPowerAction({ ...live, controller_id: "" }), "");
});

test("power intents expire and never follow another view or survive setup", () => {
  const storage = new Map();
  storage.getItem = storage.get;
  storage.setItem = storage.set;
  storage.removeItem = storage.delete;
  for (const target of ["start", "confirm-stop"]) {
    for (const context of [again, b, { ...a, window_only: true }, { ...a, mode: "remote" }, { ...a, project_management: false }]) {
      rememberProjectOpen(storage, a, "A", target);
      assert.equal(takeProjectOpen(storage, context), "");
      assert.equal(takeProjectOpen(storage, a), "");
    }
    storage.set("cage-project-open", JSON.stringify(["A", "a1", target, Date.now() - 121000]));
    assert.equal(takeProjectOpen(storage, a), "");
    rememberProjectOpen(storage, a, "A", target);
    assert.equal(takeProjectOpen(storage, a, true), target);
    assert.equal(takeProjectOpen(storage, a), "");
  }
  rememberProjectOpen(storage, a, "A", "accounts");
  assert.equal(takeProjectOpen(storage, a, true), "");
  assert.equal(takeProjectOpen(storage, a), "accounts");
  rememberProjectOpen(storage, a, "A", "stop");
  assert.equal(takeProjectOpen(storage, a), "");
});

test("stop captures the controller, revision and original connection", () => {
  const row = { id: "B", generation: "a1", revision: 3, known: true, service_running: true, controller_id: "B-v1" };
  assert.deepEqual(projectActionBody(row, "stop", a), { connection_id: "a1", revision: 3, controller_id: "B-v1", action: "stop" });
  assert.throws(() => projectActionBody(row, "stop", again));
  assert.throws(() => projectActionBody({ ...row, busy: true }, "stop", a));
  assert.throws(() => projectActionBody({ ...row, controller_id: "" }, "stop", a));
  assert.deepEqual(projectActionBody(row, "rename", a, " New "), { action: "rename", name: "New", revision: 3, connection_id: "a1" });
});

test("opening a browser across reload is one-shot and bound to the committed generation", () => {
  const storage = { setItem(k, v) { this[k] = v; }, getItem(k) { return this[k]; }, removeItem(k) { delete this[k]; } };
  for (const wrong of [again, b]) {
    rememberProjectOpen(storage, a, "A", "browser");
    assert.equal(takeProjectOpen(storage, wrong), "");
  }
  rememberProjectOpen(storage, a, "A", "browser");
  assert.equal(takeProjectOpen(storage, a), "browser");
  assert.equal(takeProjectOpen(storage, a), "");
  rememberProjectOpen(storage, b, "A", "accounts");
  assert.equal(takeProjectOpen(storage, b), "");
});

test("layout and session preferences follow the project and VM, never the display name", () => {
  for (const key of ["cage-tab-layout", "cage-active", "cage.audio", "cage-hide-claude-account-names"]) {
    const original = clientStorageKey(key, a);
    assert.equal(original, clientStorageKey(key, { ...again, name: "renamed" }));
    assert.notEqual(original, clientStorageKey(key, b));
    assert.notEqual(original, clientStorageKey(key, { ...a, instance_id: "new" }));
    assert.notEqual(original, clientStorageKey(key, { mode: "local" }));
  }
  const event = { kind: "approval_requested", workspace_name: "private", terminal_title: "private", text: "private" };
  const safe = privateNotification(event, a);
  assert.equal(safe.workspace_name, a.name);
  assert.equal(JSON.stringify(safe).includes("private"), false);
  assert.equal(maskedMailbox("alice@example.org"), "a•••@…");
});

test("managed native paste reads only text and a stale clipboard promise never enters B", async t => {
  const previous = getClientContext(), saved = globalThis.window;
  t.after(() => { setClientContext(previous); if (saved) globalThis.window = saved; else delete globalThis.window; });
  setClientContext(a);
  let resolve;
  const calls = [];
  globalThis.window = { cageNativeBridge: { postMessage(req) {
    calls.push(req);
    return new Promise(done => { resolve = done; });
  } } };
  for (const name of ["clipboardSyncRead", "clipboardSyncWrite", "chooseUploadFiles", "chooseFolder", "uploadHostFiles", "shareLocalProject"]) {
    await assert.rejects(native(name));
  }
  const pending = native("clipboardReadContent");
  assert.deepEqual(calls, [{ action: "clipboardRead", connection_id: "a1" }]);
  setClientContext(b);
  resolve("A private text");
  await assert.rejects(pending, { code: "connection_changed" });
});
