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
const budget = { min_memory_gib: 2, min_disk_gib: 16, free_disk_gib: 48, guest_memory_gib: 5,
  remaining_memory_mib: 6144, overhead_mib: 512 };
const calls = [];
const identity = { account_id: account, browser_id: display, mail_opened: 1 };
const starts = [];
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
          rows.push({ id: "c".repeat(12), name: body.name, known: true, running: false });
          revision++;
          json = rows.at(-1);
        } else json = { projects: rows, revision, active_project_id: view.project_id, connection_id: view.connection_id, budget };
      }
      if (path.endsWith("/actions")) {
        stopRequest = body;
        budget.remaining_memory_mib = 9216;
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
        if (candidate.locked) state.account.unlocked = false;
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
        if (route.request().method() === "POST") {
          const body = route.request().postDataJSON();
          if (body.action === "confirm") identity.confirmed = Date.now();
          else mail = body.email;
        }
        return route.fulfill({ json: { ...identity, project_id: view.project_id, expected: view.project_id === rows[0].id ? "alpha@example.org" : view.project_id === rows[1].id ? "beta@example.org" : mail } });
      });
      await page.route("**/api/terminals", route => {
        if (route.request().method() !== "POST") return route.fallback();
        const body = route.request().postDataJSON();
        starts.push(body);
        const tab = { ...body, id: "test-" + starts.length, title: "Test", browser_instance_id: body.background_login ? display : "" };
        state.terminals.push(tab);
        return route.fulfill({ json: tab });
      });
      await page.route("**/api/desktop-instances", route => route.fulfill({ json: {
        supported: true, default_removed: true, accounts: [{ id: account, label: "Claude", number: 1 }],
        instances: [{ id: display, account_id: account, browser_profile: true, running: !!identity.confirmed,
          browser_only: !!identity.confirmed, label: "Claude", number: 1, generation: 1 }],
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
  const capacity = page.locator(".sidebar-scroll .pool-capacity");
  assert.deepEqual(await capacity.locator("dd").allTextContents(), ["1", "6 GiB", "2"]);
  assert.match(await capacity.innerText(), /2\.5 GiB.*512 MiB/);
  rows[1].known = false;
  budget.remaining_memory_mib = 3071;
  await capacity.getByText("2.99 GiB").waitFor();
  assert.deepEqual(await capacity.locator("dd").allTextContents(), ["≥ 1", "2.99 GiB", "未知"]);
  rows[1].known = true;
  await capacity.locator("dd").last().filter({ hasText: /^0$/ }).waitFor();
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
  assert.deepEqual(await page.locator(".ssh-sidebar .pool-capacity dd").allTextContents(), ["0", "9 GiB", "3"]);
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
  const panel = page.locator(".project-account");
  await panel.getByText(/我已登录并核对邮箱/).click();
  await panel.getByText(/用户已确认邮箱/).waitFor();
  assert.equal(await panel.locator("form").count(), 0);
  await button("授权 Code").click();
  await page.locator("#desktop-pane-" + display).waitFor();
  assert.deepEqual(starts, [{ kind: "claude-login", background_login: true, claude_account_id: account }]);
  // The PTY exits before the backend finishes its identity check.
  state.terminals.at(-1).closed = true;
  await page.waitForResponse(res => res.url().endsWith("/api/terminals"));
  await page.locator("#desktop-pane-" + display).waitFor();
  Object.assign(identity, { bound: true, checked: 100, status: "ready" });
  state.terminals.pop();
  await panel.getByRole("status").filter({ hasText: "已验证" }).waitFor();
  assert.equal(await button("授权 Code").count(), 0);
  await button("新建 Claude Code 终端").click();
  const livePane = page.locator('[data-terminal-pane="terminal:test-2"]');
  await livePane.waitFor();
  assert.deepEqual(starts[1], { workspace: state.settings.workspace, kind: "claude", claude_account_id: account, auto_handoff: false });
  await page.locator(".pool-indicator").click();
  await button("打开 Claude 终端").click();
  await livePane.waitFor();
  assert.equal(starts.length, 2);
  // A login completing under Settings must not interrupt it or lose the return.
  await page.locator(".pool-indicator").click();
  await panel.locator("summary").click();
  await button("重新授权 Code").click();
  await page.locator("#desktop-pane-" + display).waitFor();
  await button("设置").click();
  await page.locator("#settings-back").waitFor();
  state.terminals.pop();
  await page.waitForResponse(res => res.url().endsWith("/api/terminals"));
  await page.waitForResponse(res => res.url().endsWith("/api/terminals"));
  await page.locator("#settings-back").click();
  await button("打开 Claude 终端").waitFor();
  assert.equal(starts.length, 3);
  const beforeLock = state.requests.length;
  state.account.unlocked = false;
  await page.reload();
  await page.locator(".client-toolbar .ssh-fallback").waitFor();
  await page.locator(".client-toolbar .ssh-fallback").click();
  await page.locator(".ssh-sidebar .pool-target").first().waitFor();
  assert.equal(await page.locator(".project-account, .sidebar-project").count(), 0);
  assert.ok(!(await page.locator("body").innerText()).includes(mail));
  assert.ok(!state.requests.slice(beforeLock).some(req => ["/terminals", "/cli/sessions"].includes(req.path)));
  // Only an explicit start, once unlocked, may launch the selected guest.
  assert.equal(state.requests.filter(r => r.path === "/start").length, 0);
  state.initialization = { required: false, prepared: true };
  state.status.ready = state.status.vm_running = false;
  state.terminals = [];
  Object.assign(rows[0], { running: true, locked: true, service_running: true, controller_id: "A2" });
  const unlock = async () => {
    await page.getByRole("region", { name: "解锁 Cage", exact: true }).locator('input[type="password"]').fill(state.accountPassword);
    await button("解锁 Cage").click();
  };
  await button("启动环境 Cage02").first().click();
  await page.getByRole("region", { name: "解锁 Cage", exact: true }).waitFor();
  assert.equal(view.project_id, rows[1].id);
  assert.equal(state.requests.filter(r => r.path === "/start").length, 0);
  Object.assign(rows[1], { service_running: true, controller_id: "B" });
  const started = page.waitForRequest(r => r.url().endsWith("/api/start"));
  await unlock();
  assert.equal((await started).headers()["x-cage-connection"], view.connection_id);
  await page.locator(".status-bar").waitFor();
  rows[1].running = true;
  await page.reload();
  await page.locator(".pool-entry").getByRole("button", { name: "停止 Cage01" }).click();
  // A locked target must be selected and freshly confirmed, never stopped on unlock.
  await page.getByRole("region", { name: "解锁 Cage", exact: true }).waitFor();
  Object.assign(rows[0], { locked: false, live_terminals: 2, controller_id: "A3" });
  await unlock();
  await page.getByRole("dialog").getByText("2 个活动终端", { exact: false }).waitFor();
  assert.equal(view.project_id, rows[0].id);
  assert.equal(stopRequest.controller_id, "controller-A");
  await page.getByRole("dialog").getByRole("button", {name:"取消"}).click();
  assert.equal(state.requests.filter(r => r.path === "/start").length, 1);
  assert.equal(rows[1].running, true);

  // An already selected project must respect refusal without retrying or evicting B.
  Object.assign(rows[0], { running: false, live_terminals: 0 });
  state.status.vm_running = state.status.ready = false;
  let refusals = 0;
  await page.route("**/api/start", route => {
    refusals++;
    return route.fulfill({ status: 409, contentType: "text/plain; charset=utf-8", body: "Windows 系统提交余量不足 3 GiB" });
  });
  await page.reload();
  await button("启动环境 Cage01").first().click();
  await page.getByText(/Windows 系统提交余量不足/).first().waitFor();
  await page.reload();
  await button("启动环境 Cage01").first().waitFor();
  assert.equal(refusals, 1);
  assert.equal(stopRequest.controller_id, "controller-A");
  assert.equal(rows[1].running, true);
  state.account.unlocked = false;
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
  console.log("Project tree, browser, rollback, A-B-A, stop, first run, empty pool, enrollment, unlock, one-shot start and fresh stop confirmation passed");
} catch (e) {
  if (fixture) console.error(fixture.errors, (await fixture.page.locator("body").innerText()).slice(0,700));
  throw e;
} finally {
  await fixture?.browser.close();
  await server.close();
}
