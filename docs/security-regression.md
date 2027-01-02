# Windows 隔离项目安全回归

2027-01-02，`feature/security-regression`。S1、S2 验收代码截至 `6a443ef3`，S3 在该版本上补测并修复。范围为 Windows x64、WHPX、独立 Linux 虚拟机和随包 Mihomo 1.19.35。以下结论对应开发分支，未更新用户正在运行的客户端。

## S1 与 S2 结论

| 阶段 | 结论 | 关键证据 |
|---|---|---|
| S1 文件与权限 | 通过 | 普通权限与管理员分开验证 NTFS 联接、符号链接、硬链接和所有者权限。管理员专项 23 项顶层、35 个子项通过。修复隔离共享文件、诊断日志、控制锁和只读清理对多链接文件的处理。提交 `2c89e8a5`。 |
| S2.0–S2.1 独立环境与真实内核 | 通过 | 使用独立配置、回环上游和临时端口。14 项专项通过，覆盖候选配置、内核认证、导入刷新、协议校验、中继切换及清理。候选配置测试用替身，另有真实内核验收。提交 `12fb2eb8`。 |
| S2.2 双项目代理及 DNS | 通过 | 两个内核分别解析相同测试域名，交叉凭据被拒，单侧解析失败未影响另一侧。节点解析缓存按控制通道和引导解析器区分。提交 `660a4c44`。 |
| S2.3 断网和恢复 | 通过 | 配置凭据后拒绝匿名 SOCKS5 协商。内核失效时撤销旧连接，旧报告和错误出口不能重新放行。单次上游 502 单独验证。提交 `079bdfb7`。 |
| S2.4 核心网络隔离 | **已通过** | 两台独立虚拟机使用不同的真实公网出口，互换故障侧后均通过。阻断客机外部 TCP 53、853，保留网关解析。提交 `6a443ef3`。 |

### S2.4 双机验收口径

两台测试机各 2 GiB，分别使用独立完整磁盘和测试订阅。启动与恢复共四份报告，每份 11 项必检均通过，第三方信誉评分为可选项，未采集。两侧分别在正常、断网和恢复后验证系统解析、HTTPS、临时无头 Firefox 和匿名 Claude CLI 更新检查。停止一侧内核期间，还在正常侧单独复查上述四条路径。

| 停止的测试代理 | 观测到关闸 | 对侧网关、解析、HTTPS 与出口采样 | 重启内核至自动重检放行 |
|---|---:|---:|---:|
| A | 0.823 秒 | B 14/14 | 约 25 秒 |
| B | 3.233 秒 | A 14/14 | 约 25 秒 |

故障侧未观测到借用对侧出口。对侧运行标识和授权轮次保持不变。恢复后故障侧须取得新报告，仍使用原批准出口。测试程序负责重启代理进程，Cage 负责自动重检和放行。轮询结果不保证每个瞬间的行为，未验证代理进程自启动。

**后续补测，不阻塞 S2.4 核心结论。** 使用可查日志的独立权威 DNS 测试域名，为每台虚拟机、每个阶段生成不同的查询名。核对正常及恢复后的递归来源、故障期对照查询和网关拒绝计数。权威日志记录递归解析器来源，需与项目侧证据交叉核对。已验证外部 UDP 53、TCP 53/853 直连受阻，未覆盖经 HTTPS 443 的任意应用自带 DoH。Claude 账号登录及模型对话继续暂缓。

## S3 客机安全与项目身份隔离

**已通过。** 在 WSL Ubuntu 的独立临时用户目录下，以普通用户运行 Linux 测试程序。原四项基线均通过，新增重定向和残留挂载用例暴露两个问题。修复后四项各连续通过三轮。

| 原编号 | 结果与边界 |
|---|---|
| 050 | 模拟浏览器服务重定向时，原脚本向另一回环服务转发了测试认证头并采信其就绪响应。现在拒绝重定向，只有指定服务直接返回 HTTP 200 且 JSON 对象中 `ready` 为真才报就绪。同步启用 Windows Python 测试。 |
| 196 | 在 Bash 中核对默认、自定义及旧版目录布局的配置路径、账号 ID 和主体。双项目模拟会话验证其中一方身份失效不会结束另一方会话。 |
| 203 | 模拟卸载返回成功但路径仍挂载时，原逻辑继续调用目录创建和属主修改。现在先复核挂载状态，残留挂载或找不到检查工具时拒绝继续。覆盖正常卸载、备用卸载、挂载消失竞态和卸载失败。 |
| 210 | 用受控 Linux 探测脚本核对主机、代理、IPv6、解析器及共享文件证据。新增本地存根与外部 DNS 同时出现的拒绝用例。 |

复跑时在隔离的 Linux 普通用户环境准备 Bash、Python 3 和仓库要求的 Go 版本。只使用模拟身份、临时目录和回环服务，核对以下四个顶层用例均实际执行且无跳过。

```sh
go test -count=3 -v ./internal/cage ./internal/workbench -run '^Test(GuestReadinessWaitsForAuthenticatedBrowser|ManagedTerminalPreservesTheSelectedProfileInTheGuestShell|PrepareProjectMountCommandUnmountsStaleFuse|SafetyProbeBoundaryReportsLinuxEvidence)$'
```

S3 没有切换真实账号、执行实际 FUSE 卸载或启停用户虚拟机。实际重挂载与切换后的项目标记检查留给候选包短测。

## S4 敏感信息与软件安装完整性

基于 `3537bc0b`，在独立 WSL 普通用户临时目录中跑完以下 6 项，每项 3 次，18 次通过，零跳过。另跑 15 项安装与客机组件检查和全部 29 项诊断检查，均通过。扩展检查与专项有重叠。

| 原编号 | 验证结果 |
|---|---|
| 099、100 | 修复带日志前缀的多字段 Cookie 和代理认证头脱敏不完整。主机与客机输出一致，保留后续正常行和退出码 7。扩展测试同时检查旧日志和客机日志导出的 ZIP 内容。 |
| 021、022 | 最新版本只接受单个三段数字版本字符串，拒绝额外 JSON 值和内嵌换行，保留更新版本。模拟 amd64、arm64 选包，拒绝不支持的架构，损坏缓存重新校验下载，SHA-512 不符不进入 npm 缓存。 |
| 061、073 | 固定版本工具校验失败时显式返回，防止 Bash 条件调用抑制自动退出后继续安装。回环 HTTPS 验证分段、回退与损坏包拒绝。最后一次尝试遇到镜像摘要错误也返回失败。 |

复跑需 Bash、Python 3、jq、curl、flock 和常用 Linux 校验工具。在仓库根目录运行，检查每个顶层用例及子项都实际执行。

```sh
go test -count=3 -v ./internal/cage ./internal/diagnostics -run '^Test(ClaudeLatestResolutionPreservesNewerInstallAndRejectsBadMetadata|ClaudeNativeCacheUsesGuestArchitectureAndIntegrity|PinnedToolInstallerRejectsWrongHashBeforeInstalling|ToolParallelDownloadFallbackAndHash|GuestRunnerRedactsProxyAddresses|GuestRunnerSharesRedactionAndExitStatus)$'
```

Windows 两个相关包常规回归 199 项通过、70 项跳过、零失败，与上次逐名对照未新增跳过。S4 使用合成凭据、模拟软件包和本地服务。Claude Code 继续按需安装，原生包摘要仍由 npm 注册表提供，测试不能证明上游发布者或注册表可信。没有读取现用日志、修改旧日志或更新已安装的客户端。

## S5 候选版本综合验收

基于 `9e03cbb8` 的 Windows x64 候选程序，在独立配置、临时项目池和 WHPX 客机中分层验收。未覆盖安装现用客户端，未登录真实账号。

| 环节 | 结果和边界 |
|---|---|
| 项目切换 | 候选程序运行桌面网关与两个控制服务。100 次切换均生成新连接，100 次旧连接读取均返回 409。停止并重新打开 A 后，四个历史连接均无法读取终端或请求停机，A 保留原账号且重新锁定。另测双项目各两个模拟终端的归属。 |
| 桌面入口 | Edge 项目树使用模拟后端验证 A → B → A、回滚、启停及解锁。真实 WebView2 桥在独立配置中通过 8 项检查，含文档过期、权限收回与文件引用。网关拒绝通用剪贴板、浏览器文件和其他受限入口。前端 545 项通过。 |
| 冷构建与复用 | 测试传输层复用公共缓存，补齐已过期的 Debian 安全索引与缺失的公共包。保留 APT 签名、时效、摘要与独立审计。A 构建并克隆约 128 秒，B 禁止重新下载后复用约 6 秒。移开模板库后两盘分别启动、重启，身份互异且各自稳定。时间仅指本机模板准备环节。 |
| 客机升级 | 在新克隆盘运行 `p8-stable` 的真实项目初始化和启动脚本。B 携带未完成标记重启，候选脚本刷新安装器、诊断程序、浏览器就绪检查并发布新组件清单。项目和浏览器标记保留，未安装 Claude Code。A 在 B 停机和重启期间持续发送心跳。 |
| 文件边界 | 两台隔离客机内用本机 SFTP 进程与真实 SSHFS 检查两次挂载、读标记、卸载和重挂。Windows 侧另用正式项目 SFTP 服务检查读写边界。客机无外网和宿主目录挂载，未接入用户工作目录。 |

在 Windows 上对 11 个 Go 包回归，1,412 项通过、155 项跳过、零失败。另跑 Linux 专项 18 项和上述实机测试，专项与常规测试有重叠。常规跳过中包含须显式启用的双机测试和平台相关测试。客机启动时出现过 `en_US.UTF-8` 的 `setlocale` 警告，后续服务就绪。另补测语言环境生成与加载失败处理，5 个子项通过，未单独确认警告的成因。

复跑时沿用 [独立测试目录](p0-validation.md)、[冷构建](p7-desktop.md) 和 [双机条件](p8-acceptance.md)。将 `CAGE_P2_TEST_EXE` 指向本次编译的完整候选程序，`CAGE_P6_SOAK=0s` 触发最少 100 次切换。仅使用与当前配方匹配的专用实验模板。仓库双机测试以未完成标记重放更新，旧版真实脚本对照和客机内 SSHFS 实测为本次额外专项。

```powershell
go test -p 1 -v -count=1 -timeout 6m -run '^TestProjectGatewayExecutable$' ./internal/workbench
go test -p 1 -v -count=1 -timeout 13m -run '^TestP85OfflinePair$' ./internal/workbench
```

## 验收范围

初次 Windows 审计的 15 项 A 类和 8 项 B 类均已有专项通过证据。编号沿用初次审计，按测试名及专项执行证据核对。不同运行的总数不能直接相减。

本轮复用 [P6 跨项目访问证据](p6-validation.md) 与 [P8 双机与启停证据](p8-acceptance.md)。未对正式安装包执行跨机覆盖升级。真实账号对话、权威 DNS 观测和长时间压力测试仍不计入本次结论。

以上是 Windows 隔离项目的验收范围。启用共享环境、插件、其他宿主平台或通用文件传输之前，需另行补其专属边界测试。

## S6.1 Windows hostagent 动态 UDP 端口

基于 `155aef0a`，在独立用户目录用封存模板分别启动修改前后的测试虚拟机。仅测试构建记录 UDP 创建调用栈，修复后另记本地地址和对端。按进程号、端口和时间与 Windows 端点表比对，未在发布代码加入跟踪。

- **来源**。客机 LIMADNS 将项目 DNS 请求送到网关。Lima 的 [hostagent](../third_party/lima/pkg/hostagent/hostagent.go) 在 `127.0.0.1` 注册项目 DNS 服务，[usernet](../third_party/lima/pkg/networks/usernet/gvproxy.go) 按地址、协议和端口放行。gVisor 为不同来源建立已连接的 UDP 套接字，连接跟踪的空闲超时为 90 秒。改动前观察到的 47 个通配地址端口全部匹配这一转发调用栈。
- **收紧绑定**。[转发器](../third_party/gvisor-tap-vsock/pkg/services/forwarder/udp.go) 对目标为 `127.0.0.1` 的 UDP 拨号显式绑定本地回环，保留动态端口、对端约束和拨号前后的策略检查。修改后 45 个临时端口全部匹配本进程 DNS 的回环地址与端口，Windows 采样未见通配绑定。未修改宿主防火墙、代理和项目配置。
- **复测方法**。客机开 4 个不同源端口向项目 DNS 查询。仅对已核对归属的新端口，从回环其他端口、宿主虚拟网卡和 WSL2 NAT 独立地址发送无敏感内容的标记。用独立对照套接字确认入站路径，另核对正常回环 DNS 有应答。两版均未观察到标记进入客机，外部 DNS 查询未获应答，4 条流复查均正常。修改后跟踪的 4 个端口在首次观察后约 90–98 秒消失，停止后测试进程及其 UDP 端点归零。
- **回归**。从仓库根目录显式运行下列命令以覆盖两个嵌套模块。Windows 五个包通过，顶层用例 192 通过、68 跳过、0 失败。另用独立 Mihomo 和代理夹具补跑 `TestProjectProxyDNSIsolation`、`TestPublicDNSProxyOutage`，在 WSL2 补跑 Windows 跳过的 `TestDNSRecords`、`TestNamesAnswered`，均通过。
- **范围**。外部视角为 WSL2 NAT 独立 IPv4 网络。未从另一台物理电脑或公网发包。回环端口仍能由宿主本地程序访问。本项不覆盖权威 DNS 泄漏验证。

```sh
go test -count=1 github.com/containers/gvisor-tap-vsock/pkg/services/forwarder github.com/lima-vm/lima/v2/pkg/networks/usernet github.com/lima-vm/lima/v2/pkg/hostagent/dns ./internal/limaembed ./internal/cage
```
