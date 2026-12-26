import test from "node:test";
import assert from "node:assert/strict";
import { acceptsProjectView, projectAccountState, projectClaudeTerminal } from "./project-account-state.mjs";

test("correction is restricted to an unconfirmed registration on supported servers", () => {
  const pending = { expected: "typo@example.org", can_correct: true, mail_opened: 1 };
  assert.equal(projectAccountState(pending).canCorrect, true);
  for (const patch of [{ expected: "" }, { can_correct: undefined }, { confirmed: 3 }, { login: true }, { bound: true }]) {
    assert.equal(projectAccountState({ ...pending, ...patch }).canCorrect, false);
  }
  assert.equal(projectAccountState(null).canCorrect, false);
});

test("a delayed account reply cannot target another connection, project or Firefox", () => {
  const ctx = { project_id: "A", connection_id: "first" };
  const view = { project_id: "A", account_id: "one", browser_id: "browser" };
  assert.ok(acceptsProjectView(view, ctx, ctx, null));
  assert.ok(acceptsProjectView(view, ctx, ctx, view));
  for (const field of ["project_id", "account_id", "browser_id"]) {
    assert.equal(acceptsProjectView({ ...view, [field]: "other" }, ctx, ctx, view), false);
  }
  assert.equal(acceptsProjectView(view, ctx, { ...ctx, connection_id: "new" }, view), false);
});

test("mail confirmation and the last official Code identity are independent", () => {
  const view = { mail_opened: 1, confirmed: 0, status: "signed_out" };
  assert.equal(projectAccountState(view).canConfirm, true);
  assert.equal(projectAccountState(view).canAuthorize, false);
  view.confirmed = 2;
  assert.equal(projectAccountState(view).canConfirm, false);
  assert.equal(projectAccountState(view).canAuthorize, true);
  assert.equal(projectAccountState(view).verified, false);
  view.login = true;
  assert.equal(projectAccountState(view).canAuthorize, false);
  Object.assign(view, { login: false, checked: 3, bound: true, status: "ready" });
  assert.equal(projectAccountState(view).verified, true);
  assert.equal(projectAccountState(view, "background").verified, false);
  assert.equal(projectAccountState({ ...view, login: true }).verified, false);
  for (view.status of ["changed", "signed_out"]) {
    assert.equal(projectAccountState(view).verified, false);
    assert.equal(projectAccountState(view).needsRepair, true);
  }
});

test("open only a live Claude terminal for the verified project account, preferring the active one", () => {
  const tab = { id: "one", kind: "terminal", terminalKind: "claude", claude_account_id: "a" };
  const skip = [{ closed: true }, { paused: true }, { terminalKind: "claude-login" },
    { terminalKind: "shell" }, { claude_account_id: "b" }].map(change => ({ ...tab, ...change }));
  assert.equal(projectClaudeTerminal(skip, "a", "one"), undefined);
  const tabs = [...skip, tab, { ...tab, id: "two" }];
  assert.equal(projectClaudeTerminal(tabs, "a", "two").id, "two");
  assert.equal(projectClaudeTerminal(tabs, "a", ""), tab);
});
