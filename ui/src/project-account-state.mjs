// A reply must still belong to the selected project and to the original
// account/display pair. Never use the foreground browser as a fallback.
export function acceptsProjectView(view, context, current, previous) {
  return Boolean(context.project_id && view?.project_id === context.project_id &&
    current.project_id === context.project_id && current.connection_id === context.connection_id &&
    (!previous?.account_id || (previous.account_id === view.account_id && previous.browser_id === view.browser_id)));
}

export function projectAccountState(view, enrollmentID) {
  const confirmed = view?.confirmed > 0;
  const authorizing = Boolean(view?.login || enrollmentID);
  return {
    confirmed,
    authorizing,
    canCorrect: Boolean(view?.can_correct && view.expected && !confirmed && !view.bound && !authorizing),
    canConfirm: !confirmed && view?.mail_opened > 0,
    canAuthorize: confirmed && !authorizing,
    verified: Boolean(confirmed && !authorizing && view.bound && view.status === "ready" && view.checked > 0),
    needsRepair: view?.status === "changed" || Boolean(view?.bound && view.status === "signed_out"),
  };
}

export function projectClaudeTerminal(tabs, account, active) {
  if (!account) return;
  const live = tabs.filter(tab => tab.kind === "terminal" && tab.terminalKind === "claude" &&
    tab.claude_account_id === account && !tab.closed && !tab.paused);
  return live.find(tab => tab.id === active) || live[0];
}
