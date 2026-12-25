import React, { useSyncExternalStore } from "react";
import { Eye, EyeOff } from "lucide-react";
import { useTranslation } from "./interface-language.mjs";

import { clientStorageKey } from "./client-context.mjs";

const privacyKey = () => clientStorageKey("cage-hide-claude-account-names");
const listeners = new Set();
let temporary;

export function accountNamesHidden() {
  if (temporary !== undefined) return temporary;
  try { return localStorage.getItem(privacyKey()) === "1"; }
  catch { return false; }
}

function subscribe(listener) {
  listeners.add(listener);
  window.addEventListener("storage", listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
}

export function useAccountPrivacy() {
  return useSyncExternalStore(subscribe, accountNamesHidden, () => false);
}

function togglePrivacy() {
  const hidden = !accountNamesHidden();
  try {
    localStorage.setItem(privacyKey(), hidden ? "1" : "0");
    temporary = undefined;
  } catch {
    temporary = hidden;
  }
  for (const listener of listeners) listener();
}

export function AccountPrivacyToggle() {
  const tr = useTranslation();
  const hidden = useAccountPrivacy();
  const Icon = hidden ? EyeOff : Eye;
  const label = tr("隐藏 Claude 账号名和邮箱");
  return <button type="button" className={`claude-scheduling-trigger${hidden ? " open" : ""}`}
    aria-pressed={hidden} aria-label={label} title={label} onClick={togglePrivacy}>
    <Icon size={15} aria-hidden="true" />
  </button>;
}

export { accountCaption } from "./account-privacy-state.mjs";
