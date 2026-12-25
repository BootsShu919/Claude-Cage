import React, { useEffect, useState } from "react";
import { Globe2, Mail, ShieldCheck, TerminalSquare } from "lucide-react";
import { api } from "./api";
import { assertConnection, getClientContext } from "./client-context.mjs";
import { useTranslation } from "./interface-language.mjs";
import { acceptsProjectView, projectAccountState } from "./project-account-state.mjs";
import "./project-account.css";

const services = [
  ["Gmail", "https://mail.google.com/"],
  ["Outlook", "https://outlook.live.com/"],
  ["Microsoft 365", "https://outlook.office.com/"],
  ["Proton Mail", "https://mail.proton.me/"],
  ["iCloud", "https://www.icloud.com/mail/"],
  ["Yahoo Mail", "https://mail.yahoo.com/"],
];

export function ProjectAccount({ ready, busy, paused, onSafety, login, enrollmentID, cancelLogin, focus, open, refresh }) {
  const tr = useTranslation();
  const context = getClientContext();
  const { connection_id: connection, project_id: project } = context;
  const [state, setState] = useState(null);
  const [email, setEmail] = useState("");
  const [url, setURL] = useState("");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true, reading = false;
    const read = async () => {
      if (!live || reading) return;
      reading = true;
      try {
        assertConnection(connection);
        const view = await api("/project-account");
        if (live && acceptsProjectView(view, context, getClientContext())) setState(view);
      } catch (e) {
        if (live) {
          setState(null);
          setError(e.message);
        }
      } finally {
        reading = false;
      }
    };
    if (!pending) void read();
    const timer = setInterval(() => { if (!pending && !document.hidden) void read(); }, 5000);
    return () => { live = false; clearInterval(timer); };
  }, [connection, project, enrollmentID, pending]);
  const disabled = busy || pending;
  const unavailable = disabled || !ready;
  const run = async (action) => {
    if (disabled || !state) return;
    setPending(true);
    setError("");
    try {
      assertConnection(connection);
      if (action === "login") return await login(state.account_id, true);
      if (action === "cancel") return await cancelLogin();
      if (action === "browser" || action === "web") return await open(action === "web" ? "https://claude.ai/" : undefined);
      const view = await api("/project-account", {
        action, account_id: state.account_id, browser_id: state.browser_id,
        ...(action === "register" && { email }),
        ...(action === "mail" && { url }),
        ...(action === "confirm" && { email: state.expected }),
      });
      assertConnection(connection);
      if (!acceptsProjectView(view, context, getClientContext(), state)) return;
      setState(view);
      if (action === "mail") await focus({ desktop_instance_id: view.browser_id });
      else await refresh();
    } catch (e) {
      setError(e.message);
    } finally {
      setPending(false);
    }
  };
  const { confirmed, verified, canConfirm, canAuthorize, needsRepair } = projectAccountState(state);
  return <section className="project-account" aria-busy={pending}>
    {paused && <button onClick={onSafety}>{tr("恢复联网")} · {tr("网络与隔离检查")}</button>}
    {error && <p role="alert">{error}</p>}
    {state && <>
      <section>
        <h2><Globe2 size={18} />{tr("账号浏览器")} · Firefox</h2>
        {state.expected ? <>
          <p dir="auto">{state.expected}</p>
          <button disabled={unavailable} onClick={() => run("browser")}>{tr("打开浏览器")}</button>
        </> : <form onSubmit={e => { e.preventDefault(); void run("register"); }}>
          <label>{tr("Claude 注册邮箱")}<input type="email" required autoComplete="off" value={email}
            placeholder="name@example.com" onChange={e => setEmail(e.target.value)} /></label>
          <p>{tr("每个项目仅绑定一个邮箱。更换账号请新建项目。")}</p>
          <button className="primary" disabled={disabled || !email.trim()}>{tr("保存")}</button>
        </form>}
      </section>
      {state.expected && <>
        <section>
          <h2><Mail size={18} />{tr("邮箱登录")}</h2>
          <p>{confirmed ? tr("用户已确认邮箱") + " · " + new Date(state.confirmed).toLocaleString() : tr("等待登录")}</p>
          <p>{tr("请在 Firefox 中登录并自行核对。Cage 不读取邮件或验证码。")}</p>
          <form onSubmit={e => { e.preventDefault(); void run("mail"); }}>
            <label>{tr("邮箱服务网址")}<input type="url" list="project-webmail" required value={url} autoComplete="off"
              placeholder="https://mail.google.com/" onChange={e => setURL(e.target.value)} /></label>
            <datalist id="project-webmail">{services.map(([name, address]) => <option key={address} value={address}>{name}</option>)}</datalist>
            <div><button disabled={unavailable || !url}>{tr("打开浏览器")}</button>
            <button type="button" disabled={unavailable || !canConfirm} onClick={() => run("confirm")}>
              {tr("我已登录并核对邮箱")} · {state.expected}
            </button></div>
          </form>
        </section>
        <section>
          <h2>{verified ? <ShieldCheck size={18}/> : <TerminalSquare size={18}/>}Claude Code</h2>
          <p role="status">{needsRepair ? (state.status === "changed" ? tr("登录身份已改变") + " " : "") + tr("请用原账号重新登录。") :
            verified ? tr("已验证") + " · " + state.expected : tr("Code 待授权")}</p>
          {state.organization && <p dir="auto">{state.organization}</p>}
          {state.checked > 0 && <p>{tr("检测于")} {new Date(state.checked * 1000).toLocaleString()}</p>}
          <button disabled={unavailable} onClick={() => run("web")}>claude.ai</button>
          {enrollmentID ? <button disabled={disabled} onClick={() => run("cancel")}>{tr("取消授权")}</button> :
            <button className="primary" disabled={unavailable || paused || !canAuthorize} onClick={() => run("login")}>{tr("授权 Code")}</button>}
          <button disabled={unavailable || !canAuthorize} onClick={() => run("verify")}>{tr("重新核验 Code 身份")}</button>
        </section>
      </>}
    </>}
  </section>;
}
