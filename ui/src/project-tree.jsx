import React, { useEffect, useState } from "react";
import { Archive, ArrowRight, ChevronDown, ChevronRight, Folder, FolderOpen, Globe2, LockKeyhole, MoreHorizontal, Play, Plus, Power, RotateCcw } from "lucide-react";
import { api, native } from "./api";
import { Modal } from "./modal";
import { useTranslation } from "./interface-language.mjs";
import { assertConnection, getClientContext } from "./client-context.mjs";
import { maskedMailbox, projectActionBody, projectCapacity, projectPowerAction, projectStatus, referenceGuestMiB } from "./project-tree-state.mjs";
import "./project-tree.css";

export function ProjectPower({ model, row, disabled }) {
  const tr = useTranslation();
  if (!row || model.windowOnly || !row.known) return null;
  const label = row.running ? tr("停止 {0}", row.name) : tr("启动环境") + " " + row.name;
  return <button className="icon-button" disabled={disabled || model.busy || !projectPowerAction(row)}
    aria-label={label} title={label} onClick={() => row.running ? model.stop(row) : model.select(row, "start")}>
    {row.running ? <Power size={14}/> : <Play size={14}/>}
  </button>;
}

// Round down so 3071 MiB never looks like enough for a 3 GiB start.
function memoryLabel(mib) {
  return mib < 1024 ? mib + " MiB" : Math.floor(mib * 100 / 1024) / 100 + " GiB";
}

export function ProjectCapacity({ model }) {
  const tr = useTranslation();
  if (!model?.budget) return null;
  const { running, unknown, pending, available, additional } = projectCapacity(model.rows, model.budget);
  const missing = tr("未知");
  return <div className="pool-capacity">
    <dl>
      <div><dt>{tr("运行中")}</dt><dd>{unknown ? (running ? "≥ " + running : missing) : running}</dd></div>
      <div><dt>{tr("剩余内存预算")}</dt><dd>{available === null ? missing : memoryLabel(available)}</dd></div>
      <div><dt>{tr("预计可再开")}</dt><dd>{additional ?? missing}</dd></div>
    </dl>
    <small>{unknown ? tr("连接状态待确认") : pending ? tr("正在处理") :
      additional !== null && tr("每台按 {0} 加 {1} 预留估算", memoryLabel(referenceGuestMiB), memoryLabel(model.budget.overhead_mib))}</small>
  </div>;
}

export function ProjectRows({ model, compact = false }) {
  const tr = useTranslation();
  const [expanded, setExpanded] = useState("");
  const [archive, setArchive] = useState(false);
  if (!model) return null;
  const { rows, current, busy, select, manage, canCreate, windowOnly } = model;
  const archived = rows.filter(row => row.archived);
  return <section className="pool-tree" aria-label={tr("Cage 隔离环境")}>
    {!compact && <div className="ssh-list-heading"><span>{tr("Cage 隔离环境")}</span>
      {canCreate && <button className="icon-button" disabled={busy} title={tr("新建隔离项目")} aria-label={tr("新建隔离项目")} onClick={() => manage()}><Plus size={16}/></button>}
    </div>}
    {(!compact || !current) && <ProjectCapacity model={model}/>}
    {rows.filter(row => !row.archived && (!compact || row.id !== current)).map(row => {
      const open = expanded === row.id;
      const active = row.id === current;
      const disabled = busy || !row.known || (windowOnly && !row.controller_id);
      return <div key={row.id} className="pool-entry">
        <div className="pool-heading">
          <button className="icon-button" aria-expanded={open} aria-label={tr("项目 {0}", row.name)} onClick={() => setExpanded(open ? "" : row.id)}>
            {open ? <ChevronDown size={14}/> : <ChevronRight size={14}/>}
          </button>
          <button className="pool-target" aria-current={active || undefined} disabled={disabled} onClick={() => select(row)}>
            <Folder size={15}/><strong>{row.name}</strong>
            {row.locked && <LockKeyhole size={12} aria-label={tr("Cage 已锁定，请先登录")}/>}
            <small data-live={row.running || undefined}>{tr(projectStatus(row))}</small>
          </button>
          <ProjectPower model={model} row={row}/>
          {!windowOnly && <button className="icon-button" disabled={busy} aria-label={tr("{0} 的操作", row.name)}
            onClick={() => manage(row)}><MoreHorizontal size={15}/></button>}
        </div>
        {!row.known && row.message && <small role="alert">{tr(row.message)}</small>}
        {open && <button className="pool-browser" disabled={disabled} onClick={() => select(row, "browser")}><Globe2 size={14}/>{tr("浏览器")}</button>}
      </div>;
    })}
    {!compact && !rows.length && canCreate && <button className="pool-create" disabled={busy} onClick={() => manage()}><Plus size={14}/>{tr("新建隔离项目")}</button>}
    {!compact && archived.length > 0 && <>
      <button className="pool-create" aria-expanded={archive} onClick={() => setArchive(!archive)}><Archive size={14}/>{tr("已归档")} · {archived.length}</button>
      {archive && archived.map(row => <button key={row.id} className="pool-create" disabled={busy || windowOnly} onClick={() => manage(row)}>
        <RotateCcw size={14}/>{tr("恢复")} · {row.name}</button>)}
    </>}
  </section>;
}

export function ProjectBudget({ budget }) {
  const tr = useTranslation();
  if (!budget) return null;
  const value = n => Number.isInteger(n) ? n + " GiB" : tr("未知");
  return <div className="pool-budget">
    <span>{tr("磁盘可用 / 最低")}<strong>{value(budget.free_disk_gib)} / {value(budget.min_disk_gib)}</strong></span>
    <span>{tr("虚拟机内存预算 / 最低")}<strong>{value(budget.guest_memory_gib)} / {value(budget.min_memory_gib)}</strong></span>
  </div>;
}

// Keep the revision and generation from when the user opened this dialog.
// Polls must never silently update the target of a pending action.
export function ProjectDialog({ snapshot, close, changed, stop }) {
  const tr = useTranslation();
  const [name, setName] = useState(snapshot.name || "");
  const [folder, setFolder] = useState(null);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const [archive, setArchive] = useState(false);
  const create = !snapshot.id;
  const action = create ? "create" : snapshot.archived ? "restore" : archive ? "archive" : "rename";
  const run = async operation => {
    if (pending) return;
    setPending(true);
    setError("");
    try {
      assertConnection(snapshot.generation);
      if (operation === "pick") {
        setFolder(null);
        const result = await native("chooseProjectFolder", { revision: snapshot.revision });
        if (result?.folder_ref) setFolder({ ...result, request_id: crypto.randomUUID().replaceAll("-", "") });
        return;
      }
      const result = create ? await api("/client/project-envs", {
        name: name.trim(), folder_ref: folder.folder_ref, request_id: folder.request_id,
        revision: snapshot.revision, connection_id: snapshot.generation,
      }) : await api("/client/project-envs/" + snapshot.id + "/actions",
        projectActionBody(snapshot, action, getClientContext(), name));
      assertConnection(snapshot.generation);
      await changed(create ? result.id : "");
    } catch (e) { setError(e.message); }
    finally { setPending(false); }
  };
  const title = create ? tr("新建隔离项目") : tr("{0} 的操作", snapshot.name);
  const canSave = !pending && (archive || snapshot.archived || (name.trim() && (!create || folder)));
  return <Modal title={title} onClose={pending ? undefined : close} footer={<>
    <button disabled={pending} onClick={close}>{tr("取消")}</button>
    <button className="primary" disabled={!canSave} form="pool-edit" type="submit">
      {create ? tr("创建并进入") : snapshot.archived ? tr("恢复") : archive ? tr("归档") : tr("保存")}
    </button>
  </>}>
    <form id="pool-edit" className="pool-edit" onSubmit={e => { e.preventDefault(); if (canSave) void run(action); }}>
      {create && <p className="pool-steps">{tr("项目")} <ArrowRight size={13}/> {tr("Claude 注册邮箱")} <ArrowRight size={13}/> {tr("网络代理")} <ArrowRight size={13}/> {tr("安装与检查")}</p>}
      {!snapshot.archived && !archive && <label>{tr("项目名称")}
        <input required maxLength={32} value={name} placeholder="Cage01" onChange={e => setName(e.target.value)}/>
      </label>}
      {create ? <>
        <button type="button" disabled={pending} onClick={() => run("pick")}><FolderOpen size={16}/>{folder?.label || tr("选择项目专属文件夹")}</button>
        <p>{tr("仅此文件夹会与 Cage 共享。请选择具体项目。")}</p>
        <ProjectBudget budget={snapshot.budget}/>
      </> : <div className="pool-controls">
        {!snapshot.archived && snapshot.controller_id && <button type="button" disabled={pending || snapshot.busy} onClick={() => stop(snapshot)}>
          <Power size={14}/>{tr("停止 {0}", snapshot.name)}</button>}
        {!snapshot.archived && !snapshot.service_running && snapshot.known && !snapshot.running && !snapshot.selected &&
          <button type="button" disabled={pending} onClick={() => setArchive(!archive)}><Archive size={14}/>{archive ? tr("取消") : tr("归档")}</button>}
        {(snapshot.archived || archive) && <p>{tr("归档保留项目文件、账号和出口登记。")}</p>}
      </div>}
      {error && <p role="alert">{tr(error)}</p>}
    </form>
  </Modal>;
}

export function ProjectIndicator({ context, onClick, revision }) {
  const tr = useTranslation();
  const [mail, setMail] = useState("");
  useEffect(() => {
    let live = true;
    void api("/project-account").then(view => {
      if (live && view.project_id === context.project_id) setMail(maskedMailbox(view.expected));
    }).catch(() => { if (live) setMail(""); });
    return () => { live = false; };
  }, [context.project_id, revision]);
  return <button className="pool-indicator" onClick={onClick} title={tr("Claude 账号管理")}>
    <Folder size={13}/><span>{context.name}</span>{mail && <small>{mail}</small>}
  </button>;
}
