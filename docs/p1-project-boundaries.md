# P1 项目目录与文件边界

2026-12-24 · Windows x64 · 分支 `dev` · 改造前基线 `51ebd28e` · [总体计划](project-isolation-plan.md)

## 交付范围

在同一主配置根下，每个受管项目登记一个业务目录。挂载权限由本机持久化策略决定。传输目录、配置和 VM 存储分别管理。旧共享模式、原有分身继续使用原入口。本次提供内部 Go 接口及工作负载侧约束，暂未开放项目管理 HTTP 路由或侧栏，未迁移任何已有配置。

本次实验使用仓库外的便携工具链和随机临时配置根。双后台测试启动两个真实的 Go 控制进程，用临时本机账户完成连接并退出。没有启动已安装的 Cage、导入代理订阅、登录真实账号或重新启动两台完整 VM。[P0 的双虚拟机实测](p0-validation.md) 使用旧分身，受管环境的完整联网启动仍需后续集成验收。

## 存储与提交顺序

| 位置 | 用途 |
|---|---|
| `R/project-catalog.json` | 版本、修订号、根目录身份、项目随机 ID、名称、归档位、请求 ID 和策略摘要 |
| `R/project-claims.lock` | OS 文件锁。进程退出自动释放，文件留在原位 |
| `R/project-claims.json` | 供 P3 使用的 IPv4 排重索引，仅记录项目 ID 与地址摘要。摘要只供比较，保密依赖文件权限 |
| `R/project-pending.json` | 创建事务的下一版完整索引。恢复只接受与旧索引一致或严格追加一条的记录 |
| `R/p/<id>/managed-project.json` | 项目格式、池归属和固定 ID |
| `R/p/<id>/project-policy.json` | 唯一的真实工作目录和业务目录、传输目录、配置目录的文件系统身份 |
| `R/p/<id>/projects.json`、`environment.json` | 一个授权组和独立传输路径。首次后台启动生成默认工作台偏好 |
| `R/p/<id>/state/lima` | 本项目的 Lima 存储。冷迁移沿用原有迁移日志及状态目录链接 |
| `storagepath.ProjectTransfers(R)/<id>` | 独立传输目录。默认在配置根之外，不能选为业务目录 |

1. [Pool.Create](../internal/projectenv/catalog.go) 先验证主配置根及请求 ID，取得独占锁，恢复未完成事务，再核对修订号和重复请求。名称规范化只用于比较，不参与路径拼接。
2. 拒绝关联的旧授权、配置、传输、迁移目录及备份，检查真实路径、文件身份、目录树和 Lima 套接字长度。生成 12 位十六进制随机 ID，使用私有同卷暂存目录准备数据。不复制代理、密码库或客户端登录材料。
3. 写入待提交索引，原子改名发布目录，复核目录和文件记录，再原子替换正式索引，最后删除待提交记录。桌面网关启动发现未完成事务时重试恢复。异常版本、孤立目录、缺少标记或身份不符均阻止使用。写入日志之前发生进程崩溃可能留下未发布的空传输目录或暂存目录，不自动认领。
4. [Pool.List、Resolve、Update](../internal/projectenv/catalog.go) 分别用于只读枚举、按 ID 找到已验证配置、按修订号重命名或归档。归档检查控制器锁并保留目录和出口占用。后续 UI 只应返回必要的展示字段。项目切换、账号绑定及浏览器行分别由 P2、P4、P5 接入。

## 边界与兼容

- [目录检查](../internal/storagepath/projects.go) 绑定 Windows 卷和文件索引。受管后台在启动、恢复和挂载前复核 `projects.json`、`workbench.json` 和传输记录。任何额外路径都会阻断恢复。工作目录与内部传输路径使用不同校验入口。
- [文件共享](../internal/workbench/projects.go) 在新建传输时检查跨界链接、外部 Git 工作树、公共 Git 目录及硬链接，并保持 Windows 目录句柄至挂载确认。已有 SFTP 实现继续约束每次文件访问。首次登记和重新挂载要遍历目录，对大型仓库有额外成本。多硬链接文件会被保守拒绝。
- [私有存储枚举](../internal/storagepath/storage.go) 覆盖根环境、分身、受管项目、外置磁盘、迁移中目标、备份及恢复归档中记录的位置。受管存储迁移同时检查旧授权。[原生文件入口](../internal/desktopclient/project_files.go) 检查上传、保存、打开及剪贴板发送路径。
- [控制器入口](../internal/workbench/managed_routes.go) 在分发之前限制未接入的文件桥、插件、Agent、手机及其他路由。受管配置禁用独立 CLI 加目录、宿主工具和旧 volumes 附加挂载。[CLI 入口](../cmd/cage/managed_project.go) 区分控制器及其生命周期子进程和普通命令。
- 同一项目池内，旧模式的本机共享和云端临时共享在传输期间持有共享锁。为防止尚未记入项目清单的目录被抢占，即使路径无关，此时新登记、归档、改名、受管冷迁移和出口占用也可能返回忙，现有传输继续运行。独立主配置根之间没有全机排重。
- [ReserveExit](../internal/projectenv/claims.go) 只实现排重存储与并发保护。测试使用文档示例地址。真实地址采样、放行、续期、漂移及失效处置属于 P3。项目目录保护不能限制宿主管理员直接更改文件或其他版本的外部程序。

## 验收与复跑

在仓库根目录使用 [P0 工具链](p0-validation.md) 和 PowerShell 7.4 以上版本执行。

```powershell
./scripts/p0-windows.ps1 -Action Projects
./scripts/p0-windows.ps1 -Action Controllers
./scripts/p0-windows.ps1 -Action Build
./scripts/p0-windows.ps1 -Action Test
```

| 验证项 | 结果 |
|---|---|
| [目录及恢复测试](../internal/projectenv/catalog_test.go) | 11 项通过，覆盖重复请求、父子路径、Windows junction、外部 Git 路径、硬链接、目录替换、版本异常、三个事务中断点、并发抢占、冷迁移和出口占用 |
| [双后台](../internal/workbench/project_environment_test.go)、[共享恢复](../internal/workbench/managed_routes_test.go)、[直接 CLI](../cmd/cage/managed_project_test.go) | 3 项通过。独立控制器身份、锁定与接回、受限入口、附加目录及受损授权拒绝均有断言 |
| 构建与回归 | 后台及 36 个前端资源验证成功。ESLint、527 项前端测试、Windows 原生测试及选定 Go 包通过。前端仍有大文件体积提示 |
| 额外 CLI 回归 | `internal/cli` 中 `TestProjectEnvSymlink` 和 `TestInstall` 在当前 Windows 用户缺少创建符号链接权限时失败。用 Go overlay 将源代码还原到基线复测，出现相同结果。排除这两项后其余 CLI 测试通过。未修改系统权限或原测试断言 |

P1 只覆盖验收矩阵 T07、T11、T12 的目录与文件部分。尚未测试受管 VM 的实际安装和重连、大仓库性能、完整桌面文件切换、真实账号及真实数据迁移。不能以本阶段结果替代发布验收。
