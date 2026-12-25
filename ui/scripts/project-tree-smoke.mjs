// Run against a temporary development server. All backend, native and
// WebSocket calls use the workbench fixture, never an installed controller.
import assert from "node:assert/strict";
import react from "@vitejs/plugin-react";
import { createServer } from "vite";
import { createWorkbench } from "./workbench-fixture.mjs";

const server = await createServer({ configFile: false, plugins: [react()], server: { host: "127.0.0.1", port: 0 }, logLevel: "error" });
let fixture;
const account = "a".repeat(24), display = "b".repeat(24);
const rows = [
  { id: "a".repeat(12), name: "Cage01", known: true, running: true, service_running: true, controller_id: "controller-A", live_terminals: 1 },
  { id: "b".repeat(12), name: "Cage02", known: true, running: false, service_running: false },
];
const view = { mode: "local", desktop_gateway: true, project_envs: true, project_management: true,
  project_id: rows[0].id, connection_id: "first", name: rows[0].name, client_platform: "windows",
  server_platform: "windows", connection: { state: "connected" }, instance_id: "one" };
let revision = 2, created, stopRequest, mail = "", refuse = true, candidate, generation = 0;
const calls = [];
try {
  await server.listen();
  fixture = await createWorkbench({
    url: server.resolvedUrls.local[0], waitForReady: false, clientContext: view,
    nativeRequest: body => {
      calls.push(body.action);
      return body.action === "chooseProjectFolder" ? { label: "private", folder_ref: "ref" } : true;
    },
    async clientRequest(route, path, body) {
      let json = {};
      if (path === "/client/context") json = view;
      if (path === "/client/local-status") json = { known: true };
      if (path === "/client/project-envs") {
        if (body) {
          created = body;
          rows.push({ id: "c".repeat(12), name: body.name, known: true });
          revision++;
          json = rows.at(-1);
        } else json = { projects: rows, revision, active_project_id: view.project_id, connection_id: view.connection_id,
          budget: { min_memory_gib: 2, min_disk_gib: 16, free_disk_gib: 48, guest_memory_gib: 6 } };
      }
      if (path.endsWith("/actions")) {
        stopRequest = body;
        Object.assign(rows[0], { running: false, service_running: false, controller_id: "" });
        Object.assign(view, { mode: "none", project_id: "", connection_id: "empty", connection: { state: "disconnected" } });
        json = view;
      }
      if (path === "/client/candidate") {
        candidate = rows.find(row => row.id === body.project_id);
        json = { mode: "local", id: "next", project_id: candidate.id, connection: {state:"connected"} };
      }
      if (path === "/client/commit") {
        if (refuse) {
          refuse = false;
          return route.fulfill({ status: 409, contentType: "text/plain; charset=utf-8", body: "切换失败" });
        }
        Object.assign(view, { mode: "local", name: candidate.name, project_id: candidate.id,
          instance_id: candidate.id === rows[0].id ? "one" : candidate.id, connection_id: "next-" + (++generation),
          connection: { state: "connected" } });
        if (generation === 1) await new Promise(resolve => setTimeout(resolve, 2200));
        json = view;
      }
      return route.fulfill({ json });
    },
    async beforeNavigate(page, state) {
      page.setDefaultTimeout(9000);
      state.status.ready = state.status.vm_running = state.status.account_desktops_supported = true;
      state.terminals = [{ id: "1234567890abcdef", title: "Hi", kind: "claude", workspace: state.settings.workspace }];
      await page.route("**/api/project-account", route => {
        if (route.request().method() === "POST") mail = route.request().postDataJSON().email;
        return route.fulfill({ json: { project_id: view.project_id, expected: view.project_id === rows[0].id ? "alpha@example.org" : view.project_id === rows[1].id ? "beta@example.org" : mail } });
      });
      await page.route("**/api/desktop-instances", route => route.fulfill({ json: {
        supported: true, default_removed: true, accounts: [{ id: account, label: "Claude", number: 1 }],
        instances: [{ id: display, account_id: account, browser_profile: true, label: "Claude", number: 1, generation: 1 }],
      } }));
      await page.route("**/api/desktop-instances/*/browser", route => route.fulfill({ json: { running: false } }));
    },
  });
  const { page, errors, state } = fixture;
  const button = name => page.getByRole("button", { name, exact: true });
  const child = page.locator(".sidebar-project .pool-browser");
  await child.waitFor();
  await page.locator(".pool-target", { hasText: "Cage02" }).waitFor();
  const tree = await page.locator(".sidebar-project").first().innerText();
  assert.ok(tree.includes("Cage01") && tree.includes("Hi") && tree.indexOf("Hi") < tree.indexOf("浏览器"), tree);
  assert.ok(!(await page.locator(".workspace-sidebar").innerText()).includes("alpha@example.org"));
  assert.equal(await page.locator(".pool-indicator small").innerText(), "a•••@…");
  if (process.env.CAGE_P5_SCREENSHOT) await page.screenshot({path:process.env.CAGE_P5_SCREENSHOT});
  await page.locator(".pool-target", { hasText: "Cage02" }).click();
  await page.locator(".ssh-sidebar [role=alert]").first().waitFor();
  assert.equal(calls.includes("resumeView"), true);
  assert.equal(view.project_id, rows[0].id);
  await button("返回工作台侧栏").click();
  await child.waitFor();
  const launch = page.waitForRequest(r => r.url().endsWith("/desktop-instances/" + display + "/browser"));
  await child.click();
  await launch;
  // The server switches before returning the commit. A context poll during
  // that delay must not consume the browser intent or resume the old view.
  await button("项目 Cage02").first().click();
  const intoB = page.waitForRequest(r => r.url().endsWith("/desktop-instances/" + display + "/browser") &&
    r.headers()["x-cage-connection"] === "next-1");
  await page.locator(".pool-entry .pool-browser").first().click();
  await intoB;
  assert.equal(await page.locator(".pool-indicator small").innerText(), "b•••@…");
  await page.locator(".pool-target", { hasText: "Cage01" }).click();
  await page.locator(".pool-indicator small", { hasText: "a•••@…" }).waitFor();
  assert.equal(view.project_id, rows[0].id);
  assert.equal(await page.title(), "Cage01 · Cage");
  await page.locator(".status-bar").getByRole("button", {name: "停止 Cage01"}).click();
  await page.getByRole("dialog").getByRole("button", {name:"取消"}).click();
  assert.equal(stopRequest, undefined);
  await button("Cage01 的操作").first().click();
  await page.getByRole("dialog").getByText("停止 Cage01").click();
  await page.getByRole("dialog").getByRole("button", { name: "停止环境" }).click();
  await page.locator(".ssh-sidebar .pool-target", { hasText: "Cage01" }).waitFor();
  assert.deepEqual(stopRequest, {action:"stop", revision:2, connection_id:"next-2", controller_id:"controller-A"});
  await button("新建隔离项目").first().click();
  await page.locator("#pool-edit input").fill("Cage03");
  await button("选择项目专属文件夹").click();
  await button("创建并进入").click();
  await page.locator(".initialization input[type=email]").fill("third@example.org");
  assert.equal(created.folder_ref,"ref");
  assert.equal(created.connection_id,"empty");
  assert.equal(created.request_id.length,32);
  assert.equal(Object.hasOwn(created,"workspace"),false);
  await page.locator(".initialization .pool-edit button").click();
  await page.locator(".project-account").waitFor();
  assert.equal(mail,"third@example.org");
  assert.equal(calls.filter(name => name === "suspendView").length,5);
  assert.equal(calls.includes("clipboardSyncRead"),false);
  assert.equal(state.requests.some(r => r.path === "/claude-account-browsers"),false);
  const beforeLock = state.requests.length;
  state.account.unlocked = false;
  await page.reload();
  await page.locator(".client-toolbar .ssh-fallback").waitFor();
  await page.locator(".client-toolbar .ssh-fallback").click();
  await page.locator(".ssh-sidebar .pool-target").first().waitFor();
  assert.equal(await page.locator(".project-account, .sidebar-project").count(), 0);
  assert.ok(!(await page.locator("body").innerText()).includes(mail));
  assert.ok(!state.requests.slice(beforeLock).some(req => ["/terminals", "/cli/sessions"].includes(req.path)));
  // A trusted Windows desktop with no catalog still needs an entry point
  // without requiring the shared account to be unlocked or installed.
  rows.length = 0;
  revision = 0;
  Object.assign(view, { name: "Local", project_id: "", project_envs: false, connection_id: "legacy" });
  await page.reload();
  await page.locator(".client-toolbar .pool-launch").click();
  await page.locator("#pool-edit input").waitFor();
  assert.equal(await page.locator(".sidebar-project").count(), 0);
  await page.getByRole("dialog").getByRole("button", { name: "取消" }).click();
  assert.deepEqual(errors, []);
  console.log("P5 project tree, browser, rollback, A-B-A, stop, first run, empty pool, picker, enrollment and view handoff passed");
} catch (e) {
  if (fixture) console.error(fixture.errors, (await fixture.page.locator("body").innerText()).slice(0,700));
  throw e;
} finally {
  await fixture?.browser.close();
  await server.close();
}
