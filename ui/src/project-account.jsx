import React, { useEffect, useState } from "react";
import { Globe2, Mail, ShieldCheck, TerminalSquare } from "lucide-react";
import { api } from "./api";
import { assertConnection, getClientContext } from "./client-context.mjs";
import { useTranslation } from "./interface-language.mjs";
import { acceptsProjectView, projectAccountState, projectClaudeTerminal } from "./project-account-state.mjs";
import "./project-account.css";

const services = [
  ["Gmail", "https://mail.google.com/"],
  ["Outlook", "https://outlook.live.com/"],
  ["Microsoft 365", "https://outlook.office.com/"],
  ["Proton Mail", "https://mail.proton.me/"],
  ["iCloud", "https://www.icloud.com/mail/"],
  ["Yahoo Mail", "https://mail.yahoo.com/"],
];

export function ProjectAccount({ ready, busy, paused, onSafety, login, enrollmentID, cancelLogin, focus, open, refresh,
  tabs, active, select, create }) {
  const tr = useTranslation();
  const context = getClientContext();
  const { connection_id: connection, project_id: project } = context;
  const [state, setState] = useState(null);
  const [email, setEmail] = useState("");
  const [editing, setEditing] = useState("");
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
        if (live && acceptsProjectView(view, context, getClientContext())) {
          setState(view);
          setEditing(old => old === view.expected ? old : "");
        }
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
      if (action === "terminal") return terminal ? select(terminal.id) : await create(state.account_id);
      if (action === "login") return await login(state.account_id, true);
      if (action === "cancel") return await cancelLogin();
      if (action === "browser" || action === "web") return await open(action === "web" ? "https://claude.ai/" : undefined);
      const view = await api("/project-account", {
        action, account_id: state.account_id, browser_id: state.browser_id,
        ...(action === "register" && { email }),
        ...(action === "correct" && { email, previous_email: editing }),
        ...(action === "mail" && { url }),
        ...(action === "confirm" && { email: state.expected }),
      });
      assertConnection(connection);
      if (!acceptsProjectView(view, context, getClientContext(), state)) return;
      setState(view);
      if (action === "correct") {
        setEditing("");
        setEmail("");
        setURL("");
      }
      if (action === "mail") await focus({ desktop_instance_id: view.browser_id });
      else await refresh();
    } catch (e) {
      setError(e.message);
    } finally {
      setPending(false);
    }
  };
  const { confirmed, verified, authorizing, canConfirm, canAuthorize, needsRepair, canCorrect } = projectAccountState(state, enrollmentID);
  const terminal = verified && projectClaudeTerminal(tabs, state.account_id, active);
  const correcting = canCorrect && editing === state.expected;
  return <section className="project-account" aria-busy={pending}>
    {paused && <button onClick={onSafety}>{tr("恢复联网")} · {tr("网络与隔离检查")}</button>}
    {error && <p role="alert">{error}</p>}
    {state && <>
      <section>
        <h2><Globe2 size={18} />{tr("账号浏览器")} · Firefox</h2>
        {state.expected && !correcting ? <>
          <p dir="auto">{state.expected}</p>
          <button disabled={unavailable} onClick={() => run("browser")}>{tr("打开浏览器")}</button>
          {canCorrect && <button disabled={disabled} onClick={() => {
            setEmail(state.expected);
            setEditing(state.expected);
            setError("");
          }}>{tr("更正邮箱")}</button>}
        </> : <form onSubmit={e => { e.preventDefault(); void run(correcting ? "correct" : "register"); }}>
          <label>{tr("Claude 注册邮箱")}<input type="email" required autoComplete="off" value={email}
            disabled={disabled} placeholder="name@example.com" onChange={e => setEmail(e.target.value)} /></label>
          <p>{correcting ? tr("Firefox 会保留登录状态。保存后请重新打开邮箱，核对当前账号。")
            : tr("首次确认前，可在「Claude 账号管理」更正邮箱。确认后如需更换账号，请新建项目。")}</p>
          <button className="primary" disabled={disabled || !email.trim() || (correcting && email.trim() === editing)}>
            {tr("保存")}
          </button>
          {correcting && <button type="button" disabled={disabled} onClick={() => {
            setEditing("");
            setEmail("");
            setError("");
          }}>{tr("取消")}</button>}
        </form>}
      </section>
      {state.expected && !correcting && <>
        <section>
          <h2><Mail size={18} />{tr("邮箱登录")}</h2>
          <p>{confirmed ? tr("用户已确认邮箱") + " · " + new Date(state.confirmed).toLocaleString() : tr("等待登录")}</p>
          {!confirmed && <form onSubmit={e => { e.preventDefault(); void run("mail"); }}>
            <p>{tr("请在 Firefox 中登录并自行核对。Cage 不读取邮件或验证码。")}</p>
            <label>{tr("邮箱服务网址")}<input type="url" list="project-webmail" required value={url} autoComplete="off"
              placeholder="https://mail.google.com/" onChange={e => setURL(e.target.value)} /></label>
            <datalist id="project-webmail">{services.map(([name, address]) => <option key={address} value={address}>{name}</option>)}</datalist>
            <div><button disabled={unavailable || !url}>{tr("打开浏览器")}</button>
            <button type="button" disabled={unavailable || !canConfirm} onClick={() => run("confirm")}>
              {tr("我已登录并核对邮箱")} · {state.expected}
            </button></div>
          </form>}
        </section>
        <section>
          <h2>{verified ? <ShieldCheck size={18}/> : <TerminalSquare size={18}/>}Claude Code</h2>
          <p role="status" className={verified ? "verified" : undefined}>{authorizing ? tr("正在等待 Claude 授权…") :
            needsRepair ? (state.status === "changed" ? tr("登录身份已改变") + " " : "") + tr("请用原账号重新登录。") :
            verified ? tr("已验证") + " · " + state.expected : tr("Code 待授权")}</p>
          {state.checked > 0 && <p>{tr("检测于")} {new Date(state.checked * 1000).toLocaleString()}</p>}
          {authorizing ? enrollmentID && <button disabled={disabled} onClick={() => run("cancel")}>{tr("取消授权")}</button> :
            verified ? <button className="primary" disabled={unavailable || paused || (!terminal && !create)} onClick={() => run("terminal")}>
              {terminal ? tr("打开 {0}", tr("Claude 终端")) : tr("新建 Claude Code 终端")}
            </button> :
            <button className="primary" disabled={unavailable || paused || !canAuthorize} onClick={() => run("login")}>
              {needsRepair ? tr("重新授权 Code") : tr("授权 Code")}
            </button>}
          <button disabled={unavailable || !canAuthorize} onClick={() => run("verify")}>{tr("重新核验 Code 身份")}</button>
          <button disabled={unavailable} onClick={() => run("web")}>claude.ai</button>
          {verified && <details>
            <summary>{tr("扩展选项")}</summary>
            {state.organization && <p dir="auto">Organization ID · {state.organization}</p>}
            <button disabled={unavailable || paused} onClick={() => run("login")}>{tr("重新授权 Code")}</button>
          </details>}
        </section>
      </>}
    </>}
  </section>;
}
