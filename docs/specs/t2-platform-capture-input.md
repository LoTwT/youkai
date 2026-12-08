# T2：平台采集与输入评估

更新日期：2026-12-01。本文维护平台采集、输入与预检。首版开放 Windows 本地客户端的 1920×1080 实际客户区，预检见 §3.2，范围与运行状态见[架构 §6](scanner-architecture.md#6-首版功能范围)。Windows 三轮整仓证据见 [M4](scanner-implementation-plan.md#m4双平台交付验收)。macOS 云客户端的采集与输入证据保留供后续版本使用，见[实测轮 ①](../reports/2026-10-18-m2-macos-field-round1.md)。

## 1. 已有约束与当前问题

沿用 [T1 已确认的产品选择](t1-mygo-ui-distribution.md#已确认的产品选择)：MyGo 原生 UI；首版只支持 Windows x64 本地客户端（2026-11-03），Windows 云客户端与 Apple Silicon macOS 云客户端移出首版、保留为后续版本；macOS 目标是 App Store《云·绝区零》。扫描时游戏保持前台，扫描器可隐藏到托盘或菜单栏，但不能因此放宽游戏前台、未最小化与未遮挡的要求。

T2 负责目标窗口身份、采集、坐标、短输入、平台故障和原生资源释放。T5 负责视频内的页面/布局、动作效果、导航及库存结束证据；T3 负责识别；架构（T4）负责会话、记账、结果与导出。T2 不决定实体、稀有度或字段范围。

### 平台与客户端范围（2026-11-03 调整）

用户于 2026-10-15 确认原两平台、三种客户端范围；2026-11-03 调整为首版只支持 Windows 本地客户端。具体窗口身份和显示配置仍需核对。

| 平台 | 目标客户端（首版 / 后续版本） |
| --- | --- |
| Windows x64 | 《绝区零》完整客户端（Windows 本地客户端）。 |
| Windows x64（后续版本） | 安装在本机的官方《云·绝区零》Windows 客户端。 |
| Apple Silicon macOS（后续版本） | 从 App Store 下载并直接打开的《云·绝区零》客户端。 |

以下统一用“完整客户端”和“云客户端”区分两种运行方式；云客户端同样安装在本机。首版只要求 Windows 本地客户端完成真实扫描闭环；Windows 云客户端与 macOS 云客户端保留原要求，由后续版本分别验收。

官方事实补充：[《云·绝区零》官网](https://zzz.mihoyo.com/cloud-feat/)的页面脚本提供 Windows 桌面端下载与安装包入口文案；[2025-06-06 上线公告](https://www.taptap.cn/moment/679782441631616889)说明 Windows 与 macOS PC 端已上线。两种 Windows 场景（云客户端为后续版本）都有本机客户端窗口，差别在于完整游戏由本机运行渲染，还是由云端运行、客户端接收视频并传递操作。youkai 均采集和操作本机窗口；云视频的延迟、画质与断流约束仍需验证。

| 入口 | 可以共用的部分 | 增加或保留的成本 |
| --- | --- | --- |
| Windows《绝区零》完整客户端 | Windows 窗口核验、GDI、SendInput、停止与分发。 | 需验证本地渲染画面可采集、游戏权限与输入可用；与 Mac 云端分别验证布局和输入效果。没有云视频传输这一层，仍不能把截图完成当作页面就绪。 |
| Windows《云·绝区零》客户端（后续版本） | 同一 Windows 平台能力，不因此新增截图后端。 | 需记录官方客户端版本、实际进程与游戏窗口；核对客户端外壳、视频黑边、画质变化、输入往返延迟、断流/重连。Mac 云端经验可能复用，布局和输入行为不能直接假定一致。 |
| 双入口合计（首版只要求本地客户端） | 共用 Windows 平台实现与统一的证据/停止语义。 | 增加一套入口身份、页面配置、样本及完整扫描回归；属于双入口支持成本，不是加一个选择按钮。是否能共用 T5 布局须用样本证明。首版只要求 Windows 本地客户端完成真实扫描闭环；Windows 云客户端随后续版本完成同一验收。 |

## 2. 双平台最小方案与依据

本节保留两平台技术方案：首版只交付 Windows 本地客户端，macOS 方案作为开发平台与后续版本基础，技术细节与实测记录不删除。

### 2.1 Windows：GDI 客户区裁剪与 SendInput

Windows 核定目标窗口及其客户区在桌面的物理像素矩形。全客户区采集从桌面 DC 用 GDI 复制画面，区域采集优先使用 DXGI Desktop Duplication。两条路径都读取可见桌面像素，扫描仍按既有规则核验前台、最小化和遮挡。

| 能力 | 官方事实与源码依据 | 最小方案建议及限制 |
| --- | --- | --- |
| 窗口身份 | `EnumWindows` 枚举顶层窗口，`GetWindowThreadProcessId` 给出所属进程。[枚举](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-enumwindows) · [进程](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-getwindowthreadprocessid) | 会话锁定 HWND、进程实例及可执行文件身份，窗口类/标题只作筛选线索；确认是游戏画面而非启动器、登录窗或同名窗口。进程重启或窗口替换需重新预检，不沿用旧 HWND；实际名称与类名留待实机记录。 |
| 前台与可见性 | `SetForegroundWindow` 受系统限制，即使满足文档条件仍可能被拒绝；`IsWindowVisible` 为真也可能完全被遮挡。[前台限制](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-setforegroundwindow) · [可见性](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-iswindowvisible) | 在输入前检查实际前台窗口、最小化状态和几何；焦点移交失败保持准备/失败状态，不靠一次激活请求宣告就绪。已知遮挡、模态窗口或不确定的目标点命中均拒绝输入。 |
| 客户区与 DPI | `GetClientRect` 不含窗口边框；`ClientToScreen` 转为设备坐标。PMv2 下应用看到显示器的原始像素。[客户区](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-getclientrect) · [转换](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-clienttoscreen) · [DPI](https://learn.microsoft.com/en-us/windows/win32/hidpi/high-dpi-desktop-application-development-on-windows) | 与 MyGo 的进程/线程 DPI 配置统一，优先核对 PMv2；客户区两个角转换后形成物理像素矩形。不得在窗口创建后由截图依赖随意修改进程 DPI 模式，或把 UI 逻辑尺寸直接当屏幕像素。 |
| 截图 | Microsoft 示例说明 DC、位图与 `BitBlt` 路径；既有参考的固定 Go 源码从桌面 DC 采集并将 BGRA 转为 RGBA。[GDI 示例](https://learn.microsoft.com/en-us/windows/win32/gdi/capturing-an-image) · [固定源码](https://github.com/kbinani/screenshot/blob/089614a940181bba6e846e21ff436ea652a5b374/windows.go) | 平台输出带尺寸、步长、颜色约定的自有图像与几何版本；正确释放 DC/位图。不照抄示例的缩放显示步骤，不把 GDI 成功、非黑图或函数返回时间当作游戏新帧的保证。 |
| 短输入 | `SendInput` 返回插入系统输入流的事件数量；受 UIPI 限制，错误信息不一定指出 UIPI。它也不会重置已按下的键。[SendInput](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-sendinput) | 一个串行执行者派发有界的单次点击、短按或小步滚动；核对完整/部分投递，记录自身按下的键鼠并清理。权限不匹配时停止并说明，不默认提权、不反复盲发；返回成功仍需 T5 验证动作效果。2026-11-02 的 Windows 本地客户端决定补充：程序清单不要求管理员权限，游戏完整性高于扫描器时拒绝开始并中文提示提权；见[决策 §5](../decisions/2026-10-28-scanner-rearchitecture.md#2026-11-02-windows-本地客户端决定)。 |

额外两个坐标陷阱必须保留：

- `GetWindowRect` 会受 DPI 虚拟化影响，且可能包含不可见调整边框；它不是游戏内容矩形。`GetDpiForWindow` 的值又取决于目标窗口自身的 DPI awareness，DPI-unaware 窗口会返回 96，不能拿这个数统一乘整张图。[窗口边界](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-getwindowrect) · [窗口 DPI](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-getdpiforwindow)
- `MOUSEINPUT` 绝对坐标为 0–65535，默认映射主屏，带 `MOUSEEVENTF_VIRTUALDESK` 才映射整个虚拟桌面。平台负责从屏幕物理像素转换、舍入与边界检查，不能直接传图像像素或丢掉负屏幕坐标。相对移动受鼠标速度等设置影响，不作为定位基准。[MOUSEINPUT](https://learn.microsoft.com/en-us/windows/win32/api/winuser/ns-winuser-mouseinput)

**Go 路径建议：**用 `golang.org/x/sys/windows` 的系统 DLL 调用能力接入少量 user32/gdi32 API，固定 x64 结构布局和句柄生命周期；截图参考源码只证明路径可表达，不视为已选依赖或游戏兼容证明。[Go Windows 包](https://pkg.go.dev/golang.org/x/sys/windows#NewLazySystemDLL)

若采用 `SetWinEventHook` 辅助观察前台、移动与销毁，使用进程外通知，回调只更新观测和请求停止，保留所在线程的消息循环；输入前仍重新核验。前台通知不能过滤掉扫描器自身激活，否则可能漏掉用户打开主窗口造成的失焦。窗口通知是异步的，不能消除“核验后、投递前”焦点改变的竞争。[SetWinEventHook](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-setwineventhook)

Windows 区域帧沿用当前会话的帧序号与几何版本。调用方通过 `FrameRegion` 或 `FrameRegions` 提交客户区相对坐标，`Frame.Content` 描述整个客户区，`Image.Bounds()` 描述请求的最小包围矩形。多区域 DXGI 帧从同一次桌面更新复制各块像素，间隙像素不可用。读取图像前调用 `CoversRegion`，稀疏帧要求待读取矩形完全落在同一块已捕获区域内。

DXGI 按单显示器物理像素定位输出，只在桌面呈现时间晚于请求的 `After` 时接受更新，并跳过仅移动鼠标指针的通知。短时等待结束仍无新帧，或输出不支持、暂时无法开启 Desktop Duplication 时，同步用 `BitBlt` 将包围矩形复制到会话复用的顶向下 DIB，提供包围矩形内的全部像素。遇到保护内容、访问被拒或失去复制访问时上报采集故障。关闭会话时释放复制接口与 DIB。[桌面复制 API](https://learn.microsoft.com/en-us/windows/win32/direct3ddxgi/desktop-dup-api) · [帧信息](https://learn.microsoft.com/windows/win32/api/dxgi1_2/ns-dxgi1_2-dxgi_outdupl_frame_info) · [CreateDIBSection](https://learn.microsoft.com/en-us/windows/win32/api/wingdi/nf-wingdi-createdibsection)

Windows cgo 构建通过系统自带的 D3D11 和 DXGI 启用区域复制。无 cgo 的 Windows 构建直接使用区域 DIB。安装包自检要求 `dxgiRegionCapture` 为 JSON 布尔值 `true`，采集行为由 Windows 实机验证。

**Windows 平台底座（2026-10-18）：** 普通包 `internal/platform/windows` 实现窗口、采集与输入的基础能力。该包不依赖 UI、内核、适配器或识别包，也不定义跨平台接口。GDI、窗口与输入调用经 `golang.org/x/sys/windows` 系统调用与少量 user32/gdi32/shcore 过程声明，SendInput 结构布局固定 amd64。已实现并有任意平台可运行的纯逻辑测试（API 替身）：窗口枚举与进程身份核验（窗口替换、PID 复用与进程重启均拒绝沿用旧 HWND）、客户区几何与 DPI 核对（进程 PMv2 核验、目标窗口与显示器 DPI 不一致即拒绝，不用任何 DPI 数乘整张图，几何按版本化并拒绝旧帧坐标）、GDI 客户区裁剪（BGRA→RGBA 自有图像类型、DC/位图逆序释放并逐项记账）、SendInput 串行短输入（0–65535 绝对坐标域转换含虚拟桌面映射与舍入、投递计数、自身按键记账与停止时释放；零投递且系统报拒绝时停发不盲发，但它只是一种兜底，不能用来判定权限——2026-11-02 的 A 轮证据表明 Medium 扫描器向 High 游戏发送时 SendInput 报告 inserted=3、GetLastError=0，输入仍被 UIPI 静默丢弃，因此 UIPI 只能靠开始前的完整性级别预检发现，见 3.2 节）、输入前重查实际前台/最小化/几何版本/落点遮挡、`RegisterHotKey` 停止热键（专用线程消息循环、注册冲突开始前报告、干净注销）。PR 4a（2026-10-19）又为端口词汇扩展了点击按住时长（两批 SendInput：[move, down]、停顿、[up]）、拖拽（按下→逐步绝对移动→抬起，首批与后续插值共用发送前保证：每次复核重新测量客户区并对实际将投递的落点做命中检查，预检后、发送前再次确认输入许可；首批前提失败为 notDispatched、零事件且不补抬起；此后许可关闭或前台/目标/几何/落点前提失效时立即停止后续移动、尝试补抬起并标 Aborted，拒绝原因与补抬起失败分别保留在输入结果诊断中，未插入的键/按钮留在台账由停止时重试）与最后投递时间记账，并由 `internal/platform` 的 Windows 适配器接入统一端口（观测重测几何、故障分类、停止序列，见 2.1 与第 7 节的 fake 覆盖）。未采用可选的 `SetWinEventHook` 通知路径：输入前仍直接重查实际前台，通知的异步性并不能消除“核验后、投递前”的竞争。实机行为——DPI 虚拟化实际表现、前台限制、遮挡、热键真实触发、句柄生命周期与 SendInput 实际计数——按第 7 节留实测轮 ② 验证。

**2026-11-01 真机探针修正：** 平台曾声明并不存在的 `GetCurrentDpiAwarenessContext`，并把 DPI 上下文句柄直接与伪句柄常量比较；自检改为 `GetThreadDpiAwarenessContext` + `GetAwarenessFromDpiAwarenessContext`，PMv1/PMv2 用 `AreDpiAwarenessContextsEqual` 作语义比较。`GetDC`/`ReleaseDC` 是 user32 导出而非 gdi32，已改归 user32。新增仅在 Windows 编译的 `TestDeclaredLazyProcsExist`：解析本包每条 `NewLazySystemDLL`/`NewProc` 声明并在运行机器上逐一解析，避免不存在的函数或错误的 DLL 只在真机首次使用时才暴露。目标选择同时在类名、标题提示缩小范围之后去掉隐藏或 cloaked 的窗口：只剩一个可见候选时选中它（包括一个可见游戏窗口加两个隐藏 IME 辅助窗口），可见候选不止一个时仍判歧义且歧义清单只列可见窗口，没有可见候选时保留原候选集；与旧实现相比选中结果不变，差别只在歧义错误的候选清单不再包含隐藏或 cloaked 窗口。同一轮确认 `WindowFromPoint` 按值接收 `POINT`：原实现传入结构地址，Windows x64 把 8 字节结构放在一个参数寄存器里，结果地址被当成坐标、命中测试恒为 0，输入前遮挡检查因此拒绝所有点击。现由 `packPoint` 以低 32 位 X、高 32 位 Y（负坐标保留 int32 位模式）打包后按值传入；同层 `ClientToScreen` 的 `LPPOINT` 指针写法保持正确。新增任意平台可运行的 `TestPackPoint` 覆盖正负坐标与 int32 边界，并新增仅在 Windows 编译的 `TestHitWindowFindsOwnedWindow`，用测试自建的可见顶层窗口中心点断言命中非零。Windows 实机行为仍留实测轮 ② 验证。

**2026-11-22 驱动仓库滚轮输入：** 统一端口新增 `platform.InputScroll`（携带 `WheelSteps`），Windows 适配器映射到既有串行 `OpScroll` 的滚轮事件；点击与拖拽语义不变。Windows 驱动仓库正常前进用 `WheelSteps=-3`，回顶用 `+3`，末尾独立复检用 `-1`。原生 1920×1080 样本中一个滚轮格约一行（约 174 px），实际位移仍由 T5 §8.5 的滑块行程与卡片徽标重叠验证。滚轮进入串行 actor 后与拖拽首批一样重新测量客户区、复核前台/身份/几何/落点，适配器入口测量与 actor 发送之间的 1 px 窗口移动会被拒绝为 `staleGeometry`，不会把旧坐标的滚轮发到新窗口位置。该标定只属于此页面/档位，不外推为通用 Windows 滚轮行为，也不改变 Windows 旧仓库入口的拖拽或 macOS 云客户端（其合成滚轮被忽略，必须拖拽）的路径。驱动仓库始终走带滑块与徽标证据的滚动匹配器；`YOUKAI_SCROLL_MATCHER=legacy` 只保留给旧仓库入口，不再能绕过驱动仓库的独立位移/末端证据。

**Windows 端口接入（2026-11-02）：** Windows 本地客户端会话实现可选 `Activator`：开始扫描时对预检锁定的目标 HWND 调用一次 `SetForegroundWindow`，并以观察到的实际前台窗口作为结果，而不是信任函数返回值。2026-11-02 Windows 真机首次运行发现，旧实现未实现该能力：游戏窗口可见、未最小化且与 Youkai 不重叠，用户点开始后准备阶段等满 30 秒以 `prepareTimeout`（`focusLost`）结束，日志只记录 `another window is the actual foreground window`（操作者记录当时前台是 Youkai），且没有激活失败行，因为根本没有发起激活。成功只表示前台已切换，前台/可见/未最小化、遮挡、独占全屏、画面与页面仍由准备循环核验；扫描期间失焦仍是停止条件。`SetForegroundWindow` 受系统前台限制：用户点开始时 Youkai 是前台进程，通常满足调用前提；`YOUKAI_DEV_AUTOSTART` 自动启动的进程刚启动，可能没有该权限。激活后的复查已改为有界等待切换落定：每 25 ms 观察实际前台，最多 500 ms；成功记录 `accepted after N ms`，到上限记录 `not foreground after 500 ms` 并回落到准备等待。2026-11-02 两次自动启动运行约 0.24 s 后就绪检查通过，正属于旧实现无法区分的异步切换；原始轮次见[当日真机报告](../reports/2026-11-02-windows-local-field-acceptance.md)。2026-11-03 的手动开始真机复验（Windows 11，dev `48dec0f`）确认了该路径：请求后 26 ms 记录 `accepted after 26 ms`，游戏切到前台。`YOUKAI_DEV_AUTOSTART` 自动开始路径下 #113 的激活结果尚未复验。最小化窗口在预检即被拒绝，因此不先 `ShowWindow(SW_RESTORE)`；不采用模拟按键、`AttachThreadInput` 或修改系统前台锁超时等绕过手段。

### 2.2 macOS：ScreenCaptureKit 窗口流与 Quartz 输入

**建议**使用 `SCShareableContent` 找到目标 `SCWindow`，以 `SCContentFilter(desktopIndependentWindow:)` 创建单窗口 `SCStream`；只取图像，不采音频或麦克风。输入使用 Quartz 的鼠标、键盘、滚轮事件创建函数及 `CGEventPost`。不通过 AppleScript/System Events，也不依赖游戏暴露完整的辅助功能控件树。

| 能力 | 已核实事实 | 对方案的约束 |
| --- | --- | --- |
| 窗口身份 | `SCWindow` 提供 windowID、frame、owningApplication、isOnScreen；所属应用提供 bundleIdentifier 与 processID。[SCWindow](https://developer.apple.com/documentation/screencapturekit/scwindow) | 锁定 bundle 身份、进程实例与 windowID；名称只作显示。App Store 包装、真正渲染进程、登录窗与游戏窗的关系须实机记录，不预填猜测的 bundle ID。 |
| 前台 | `NSWorkspace.frontmostApplication` 表示接收键事件的应用；SDK 特别说明 Stage Manager 下 `SCWindow.isActive` 可在窗口不在屏幕上时仍为真。[前台应用](https://developer.apple.com/documentation/appkit/nsworkspace/frontmostapplication) · [isActive](https://developer.apple.com/documentation/screencapturekit/scwindow/isactive) | 前台 PID 相符不等于目标游戏窗就绪。检查屏幕内可见性与窗口歧义；必要时读取 AXFocusedWindow 的角色、位置、尺寸，不能仅用应用名称或 isActive 放行。AX 查询失败/超时或无法唯一对应目标时拒绝输入，不用私有窗口 ID API 补洞。 |
| 采集 | 单窗口过滤、流回调与帧附件均有官方示例；帧可携带状态、显示时间、contentRect、contentScale、scaleFactor。[示例](https://developer.apple.com/documentation/screencapturekit/capturing-screen-content-in-macos) · [帧信息](https://developer.apple.com/documentation/screencapturekit/scstreamframeinfo) | 配置明确的小型原生帧队列和有界交接；只把有效状态及图像交给内核。窗口流能取得图像不证明窗口可点击，更不表示云视频内容在前进。 |
| 输入 | `CGEventCreateMouseEvent` 接受全局坐标；键盘和滚轮有独立创建函数，`CGEventPost` 投递到事件流且无游戏确认返回值。SDK 提供 `CGPreflightPostEventAccess` 查询事件合成权限。[Quartz 投递](https://developer.apple.com/documentation/coregraphics/cgevent/post(tap:)) · [预检](https://developer.apple.com/documentation/coregraphics/cgpreflightposteventaccess()) | 按目标就绪与输入许可串行投递短操作。macOS 云客户端已实测（实测轮 ①）：绝对位移、点击与拖拽均有效；**合成滚轮事件被客户端忽略**，遍历列表滚动必须走拖拽（按下→插值移动→抬起，已实测产生列表滚动）。Windows 本地 1920×1080 窗口模式的点击落点、转盘拖拽与驱动仓库滚轮推进已实机验证（见 §2.1、M4 与 [T5 §8](t5-zzz-inventory-traversal.md#8-windows-驱动仓库单页混排入口2026-11-22)）；其他档位与 Windows 云客户端的落点、按键映射和通用滚轮行为仍待实测，不把驱动仓库“一格约一行”的刻度直接外推到其他页面或客户端。 |
| 录屏授权 | 官方示例要求 Screen Recording 权限；示例说明首次授权后需重启应用才能采集。[示例](https://developer.apple.com/documentation/screencapturekit/capturing-screen-content-in-macos) | 预检录屏权限，并以枚举/启动流和首个有效画面的实际结果判断可用。授权、重启和不同系统版本的提示行为均纳入安装后验收；没有固定“点了允许立即成功”的承诺。 |
| 辅助功能与输入授权 | Apple 工程师说明事件投递需要用户明确授予辅助功能权限；`AXIsProcessTrustedWithOptions` 查询信任，异步提示不改变当前返回值。[Apple 工程师说明](https://developer.apple.com/forums/thread/103992) · [AX 查询](https://developer.apple.com/documentation/applicationservices/1459186-axisprocesstrustedwithoptions) · [用户授权说明](https://support.apple.com/guide/mac-help/mh43185/mac) | 分别检查 AX 信任与事件合成能力；录屏已获准不能代替输入授权。请求必须由明确的用户操作发起，之后重新查询。监听输入与合成输入是不同能力，不先要求 Input Monitoring。 |
| 应用沙箱 | Apple 当前文档将辅助应用使用 Accessibility API 列为 App Sandbox 限制。[App Sandbox 限制](https://developer.apple.com/documentation/security/protecting-user-data-with-app-sandbox) | 当前 AX 路径建议按非 App Sandbox 的普通 DMG 应用核对，签名/公证另交 T1/T7；DMG 格式本身不证明未启用沙箱。游戏来自 App Store 不代表扫描器也必须进入 App Sandbox；签名不代替 TCC 授权。该 macOS 交付路径随后续版本验收。 |

辅助功能查询用于核对窗口，不要求用 AX 控件执行游戏操作。若目标不暴露足够窗口属性，需要在“唯一目标窗口 + 前台进程 + 屏幕窗口列表/几何”的候选判定上补实机证据；无法排除登录弹窗、同进程其他窗口或遮挡时，停止或拒绝开始，不声明所有 App Store 云应用都兼容。

**Go 路径建议：**用薄层 Objective-C/C ABI 桥接 ScreenCaptureKit、CoreGraphics/ApplicationServices；Go 持有会话控制和自有图像，原生层持有 SCStream、delegate、dispatch queue 与 Core Foundation 对象。优先显式复制所需图像数据后交给 Go，回调不等待 OCR、保存或 UI；不为减少一次复制先引入跨语言零拷贝生命周期。若需保留原生 buffer，必须有明确 retain/release 和上限。C 不长期保存未固定的 Go 指针，使用句柄关联回调；Go context 不会自动停止原生流。[cgo 规则](https://pkg.go.dev/cmd/cgo)

AppKit 相关操作交由应用已有的主线程调度，帧回调用单独串行队列；停止流使用异步完成回调，不能在主线程等扫描 goroutine、也不能持服务锁同步等待主线程。原生停止完成且在途回调处理妥当后才释放资源；旧流/旧会话回调必须能被拒绝。不增加独立 Swift 辅助应用或另一套 UI。

**macOS 实现状态（2026-10-18）：**本节方案的最小实现已落地在 `internal/platform/macos`（M2 平台底座 PR，未接入扫描内核/适配器/UI）：SCShareableContent 枚举与 bundle+PID+windowID 身份锁定（同名/替换窗口判歧义）、desktopIndependentWindow 单窗口流（仅图像、BGRA、帧回调独立串行队列并在回调内显式复制像素为 Go 自有图像、有界最新帧缓存、异步停止并区分“已请求/原生已停/回调已排空/已释放”、迟到回调计数拒绝）、SCFrameStatus 与 displayTime 的 mach→Go 单调时间锚定转换、AX 信任（不弹授权）与事件合成预检及基于实际枚举/启动流结果的录屏可用性判定、Quartz 短输入串行派发（未派发/部分/已投递三态如实表达 CGEventPost 无确认返回值、自身按下的键鼠单独记账并在停止时尝试释放且失败如实记录）、前台 PID + 屏幕内可见性 + AXFocusedWindow（有限超时、失败即拒绝）的就绪核验、点/像素与 contentRect/contentScale/scaleFactor 的单位建模及几何版本化（旧版本坐标拒绝输入）、Carbon RegisterEventHotKey 全局停止热键（在主线程注册、经宿主应用主 run loop 派发、无 run loop 时限期失败而非挂起、注册失败上报）。这些主队列 dispatch 共享在途标记：上一次入队任务未确认执行前新调用立即失败（不排队、不等待超时），迟到任务最终执行后标记经恢复探针自动清除，主线程停摆期间不再逐次堆积主队列任务（实测轮 ① 报告 §12 的建议已实现）。几何/缓存/竞争/权限映射/热键生命周期的纯逻辑有单元测试并随双平台 CI 运行；需要真实原生环境的路径（实际 SCStream 出帧与附件、CGEvent 送达游戏、AX 实窗查询、热键触发且不抢焦点、权限授予/撤回行为）不写假装通过的测试，留实测轮 ① 验证。该包自包含、不定义跨平台共享接口；Windows 侧由并行 PR 实现，统一集成接口由后续 PR 裁定。

**macOS 端口接入（PR 4a，2026-10-19）：**本节方案已由 `internal/platform` 的 macOS 适配器接入统一端口：每会话按 bundle、layer 0、onScreen、最小候选尺寸 320×240 点、完全落在某显示器内过滤候选并要求恰好一个（为零报 targetNotFound、多于一个报 targetAmbiguous 并记录候选清单；后续观测只有通过过滤的同进程窗口才算歧义来源，目标自身不参与过滤）。最小尺寸用于排除云客户端在游戏前台时出现的瞬时状态角标（实测轮 ② 前预检遇到 66×20 的同进程小窗，旧谓词把它当成第二候选而报 targetAmbiguous）；320×240 远低于任何可用游戏窗口、远高于此类角标。用户点击开始后，控制器调用平台的可选 `Activator` 将已锁定的目标应用切到前台一次；该能力只服务用户发起的准备，扫描期间失焦仍是停止条件，且每次输入仍逐次复核前台。AX 恒不查询（本机系统级焦点查询不可用，前台证据用 `NSWorkspace.frontmostApplication`，完全可见分数设为 1）；录屏按枚举（其他进程窗口）+流启动+首个完整帧的实际证据判定，枚举无其他进程窗口即快速失败；帧只返回几何有效者（BGRA→RGBA 新分配转换、Content=有效区、After 支持新帧与 idle 复用 Reused）；输入派发带按住时长与拖拽（实测滚轮被忽略，遍历滚动走拖拽），派发前在平台串行段内重查闸门、几何、身份、前台、在屏内、落点在内容区与事件合成权限；观测线程每 250ms 重查观测与两项输入权限，每个故障码只上报一次；Close 按停观测→关派发（释放自身按键）→停流排空→注销热键→dwell（约 50ms，见第 5 节）执行。两个适配器与 fake（`internal/platform/platformfake`）都在两平台 CI 可运行，fake 覆盖项见第 7 节。

**macOS 实测轮 ① 结论（2026-10-18）：**平台底座已在真实云客户端（macOS 26）上验证，采集与输入所需的平台能力全部通过，完整证据见[实测轮 ① 报告](../reports/2026-10-18-m2-macos-field-round1.md)。对本文有约束力的实测事实：窗口位置每次启动漂移（级联+用户拖动），窗口身份须每次会话按 bundle + layer 0 + onScreen + 完整在屏内重新解析，过滤后必须唯一；rect 附件（contentRect/screenRect）在 macOS 26 以 NSDictionary{X,Y,Width,Height}（NSNumber）到达而非 Apple 示例暗示的 NSValue(CGRect)，平台已兼容两种形态、未知形态按无附件处理并记录；`SCWindow.isOnScreen` 须观测进程初始化 AppKit 后才有意义（未初始化时全 false 为伪象），`isActive` 多应用可同时为真、仅作观测不作前台依据；AX 系统级焦点窗口查询在本机恒返 AXError -25205（辅助功能已信任仍如此），平台的可选输入、失败即拒绝（fail-closed）设计维持，前台证据用 `NSWorkspace.frontmostApplication`；SCStream 在未初始化 AppKit 的进程创建会触发 CGS_REQUIRE_INIT 断言（真实 NSApplication 应用不受影响，开发工具须先 NSApplicationLoad）；合成滚轮被云客户端忽略，遍历列表滚动必须走拖拽（点击默认 ≥50–80ms 按下→抬起间隔，kCGMouseEventClickState 未设置、集成时考虑）；云客户端长时间空闲自动退出，空闲等待必须有界；退出路径的 dwell 要求见第 5 节。全局停止热键维持已定方案：仅扫描期间注册、可自定义，实测注册/注销全程不抢焦点。

### 2.3 API 可用版本不等于产品下限

下表来自 Apple DocC 可用性与已安装 SDK 的声明；只限定使用相应 API 的条件。

| 能力 | macOS 起始版本 | 对候选的影响 |
| --- | --- | --- |
| SCStream、SCWindow、单窗口 filter、基本帧附件 | 12.3 | 基本流方案的框架边界，不是 youkai 已支持 12.3。 |
| SCStreamFrameInfo.screenRect、SCWindow.isActive | 13.1 | 选择较低部署目标时不能无条件调用；isActive 仍非前台证明。 |
| SCContentFilter.contentRect / pointPixelScale、SCScreenshotManager | 14.0 | 14+ 可简化初始点/像素核对；首版仍只建议一套 SCStream，不额外维护单帧后端。 |
| 当前 Apple 截图样例 | macOS 15、Xcode 16 | 是样例要求，不能当作框架或产品最低版本。 |

出处：[SCStream](https://developer.apple.com/documentation/screencapturekit/scstream)、[screenRect](https://developer.apple.com/documentation/screencapturekit/scstreamframeinfo/screenrect)、[pointPixelScale](https://developer.apple.com/documentation/screencapturekit/sccontentfilter/pointpixelscale)、[SCScreenshotManager](https://developer.apple.com/documentation/screencapturekit/scscreenshotmanager)。事件权限预检自 macOS 10.15 可用，基础事件投递更早；它们不能据此证明当前游戏兼容。

技术简化候选是 **macOS 14+ 使用一套流路径**。Go 1.27 要求 macOS 13+，当前 ORT 1.32.0 arm64 制品的最低系统标记仍为 14.0，覆盖 12.3 至 13.x 会改变工具链或运行库候选；系统候选由 [T7](t7-public-release-acceptance.md#最低系统候选与证据)统一维护。游戏的 macOS 12+/M1+ 条件仍只引用 [T1 的 App Store 核查](t1-mygo-ui-distribution.md#仍需技术核对的事项)。Windows 的 PMv2 自 Windows 10 1703 可用，同样不能推出产品最低 Windows 版本。

## 3. 图像、窗口与输入坐标

### 3.1 每层坐标必须带单位与来源

| 层 | Windows | macOS |
| --- | --- | --- |
| 采集图像 | GDI 输出位图的物理图像像素、宽高、行步长和颜色通道；不随校对 UI 的缩放改变。 | CVPixelBuffer 的输出像素尺寸与行步长；可能被 SCStream 配置缩放或留边，不保证等于窗口 backing 像素。 |
| 窗口/显示几何 | DPI awareness 已明确的客户区与屏幕物理像素；保留显示器、虚拟桌面原点及 DPI 观测。 | 窗口/AX 几何以屏幕点表达；SCStream 附件提供图像与内容之间的缩放信息，不能使用扫描器自身窗口的 Retina 倍率代替目标。 |
| 游戏视频区域 | 完整客户端也需确认游戏渲染区域是否等于客户区；云入口另有客户端外壳和视频区域。 | App Store 云客户端窗口、输出图像、窗口内容区及视频有效区域是不同矩形。标题栏、黑边、工具栏和视频内黑边须分别确认。 |
| 最终输入 | 屏幕物理像素转换到 SendInput 的绝对坐标域。 | 转到 Quartz 全局显示坐标；与左上原点的屏幕点几何对齐，避免混入 AppKit 的其他坐标原点。Retina 图像像素不得直接作为点击坐标。 |

已读 SDK 对 `SCStreamFrameInfoContentRect` 的注释是“surface 内以点表示的内容位置/尺寸”，`scaleFactor` 是像素/点比例，`contentScale` 是原始内容到 surface 的缩放；它们不是三个可随意互换的比例。配置的 `sourceRect` 是逻辑点，`destinationRect` 是输出像素。应按所用 API 的单位建立变换，再以标记点与图像验证，不能仅看到 `CGRect` 就当像素。[Apple 帧几何讲解](https://developer.apple.com/videos/play/wwdc2022/10155/)

建议把“图像有效矩形 ↔ 对应屏幕矩形”的转换与采集几何绑定：Windows 在无额外缩放时为物理像素平移；macOS 根据窗口位置、帧内容范围和缩放转换到屏幕点。只有已经证明两矩形表示同一内容时，才可用对应边界构造比例映射。裁剪/放大后的 OCR 图需要先逆变换回源帧像素，不能直接投递其坐标。转换结果还须落在已验证的视频/操作区域内部。

平台负责窗口与图像几何，T5 以画面锚点确认视频区域及游戏布局，并把拟操作目标绑定到源帧及几何版本。窗口移动/缩放、DPI、显示器、SCStream 输出配置或视频区域改变后，旧坐标失效。首版建议结束本次采集并重新预检，不在仍派发输入时悄悄改比例。

**云视频额外未知量：**编码分辨率可能小于窗口输出图像，客户端可能把它放大并添加黑边；即使窗口尺寸不变，画质/比例或播放器覆盖层也可能变化。ScreenCaptureKit 的 contentRect 描述系统采集内容，不能直接当作内部云视频矩形。T5 需验证布局锚点、视频区域和文字有效像素；固定坐标比例或强行缩成 1920×1080 不能替代该证据。无法从公开 UI 得到编码分辨率时记录“未知”，以可观测区域与样本为依据。

### 3.2 可验收的窄显示配置候选

Windows 完整客户端 **1920×1080** 已开放并完成多轮窗口模式（125% 缩放）实机全扫（见 [README](../../README.md)、[M4](scanner-implementation-plan.md#m4双平台交付验收) 与[驱动仓库构建说明](../development.md#windows-驱动仓库安装包和本地验收版)）；下表其余档位、未测形态（100% 缩放、SDR/HDR、无边框）及后续客户端均未通过验收。

**已知信息：** 用户已定案（2026-10-18）：Windows 首版认证配置为 1920×1080（窗口/无边框模式），2560×1440 留后续版本。Mac 首组验证设备为 14 英寸 MacBook Pro（M1 Pro），该平台随后续版本交付，尺寸尚不能确认。机型不能推出截图尺寸、窗口点尺寸、视频分辨率或缩放倍率。单屏、SDR、100% Windows 缩放与无边框形态仍是实测核验项，不假定成立；2026-11-01 的 Windows 本地客户端探针与 2026-11-02 的 1920×1080 全量真机扫描都只在单块 4K、125% 缩放的窗口模式下取得证据，SDR/HDR、100% 缩放与无边框/独占全屏均未覆盖。用户拥有 Windows 与 Mac 设备并参与测试，会在测试前准备设备和客户端；具体参数在实测准备时补录到本节，不作为当前待答项。

**显示配置策略（Windows 定案 2026-10-18；2026-12-09 驱动仓库新增 2560×1440；其余沿用 2026-10-16 确认）：** 首版开放 1920×1080 实际客户区（窗口或无边框模式）；2026-12-09 默认「驱动仓库」入口在 `2560×1440` 完成整仓 1,037 件实机验收后同步开放 `2560×1440`（旧转盘入口保持 `1920×1080`，`1280×720` 经实测保持关闭），其余游戏内置尺寸随后续版本逐组验收。Mac 在后续版本合理支持一个常用尺寸。首版只验收 Windows 本地客户端；Windows 云客户端随后续版本分别验收。第 3.2 节原有的实测核验要求保留：游戏设置项、系统缩放 100% 与客户区像素实测记录都须逐项测定填入验收记录，不以候选数值假定三者一致。2026-11-02 的 Windows 本地客户端决定把上述候选收敛为可执行前提：Windows 只支持标准 16:9 档位，客户区不符合或窗口超出屏幕时拒绝开始并提示调整，首批开放范围只到 1920×1080（该档完成接线与实机字段验收后开放）；完整措辞与理由见[决策的 2026-11-02 Windows 本地客户端决定](../decisions/2026-10-28-scanner-rearchitecture.md#2026-11-02-windows-本地客户端决定)。

Mac 的显示配置随后续版本确定：先在现有设备上检查客户端提供的显示或窗口选项，选取可复现、能容纳完整仓库与详情、文字可辨且便于其他用户设置的一组；没有内置选项时固定可复现的窗口几何。现有材料没有尺寸使用率数据，不宣称某个数值最常用。确定后记录设置步骤、窗口点尺寸、输出像素和视频区域；新增尺寸时逐组补齐验收，不按比例换算宣布兼容。

| 场景 | 第一组候选 | 必须填入验收记录的参数 |
| --- | --- | --- |
| Windows 完整客户端 | 1920×1080（首版认证配置，窗口/无边框模式）；单主屏与 125% 缩放已在 2026-11-02 全量扫描中出现，SDR/HDR 与 100% 缩放待实测核验，排除独占全屏与跨屏。 | 分别记录桌面尺寸、游戏显示设置和实测客户区，不假定三者相同。另记 Windows/游戏版本、进程/窗口身份、DPI awareness、捕获尺寸/颜色、内容区域及点击落点。游戏无法配置成候选形态即修订，不宣称适配。 |
| Windows 云客户端（后续版本） | 在同一 1920×1080 配置下验证一种可复现形态；单屏、SDR、100% 缩放及窗口模式待实测。使用官方客户端，记录实际窗口尺寸。 | 另记录客户端外壳、视频矩形、黑边、可见画质设置；桌面、窗口和云视频尺寸分别测定，编码尺寸不知道就记未知，不能由候选数值推断。 |
| Apple Silicon macOS 云客户端（后续版本） | 后续版本只选一组合理且具有代表性的尺寸，具体数值待测。优先用现有 Mac 的内建屏、默认缩放和普通窗口；首组排除全屏 Space、Stage Manager、跨屏和扫描中改尺寸。 | macOS/应用版本、bundle/PID/windowID、屏幕点尺寸、目标窗口点矩形、输出像素尺寸、逐帧 scaleFactor/contentScale/contentRect、有效视频矩形及安全点击落点，并记录复现该尺寸的设置步骤。不预设 2 倍或 1080p。 |

每个候选均按已确认的简体中文游戏界面验收，并记录界面缩放及云画质选项（若存在），交 T5/T3 核对其支持边界。窄范围不等于隐藏异常：未开放档位（含实测关闭的 1280×720 及留待后续版本的 1600×900/3840×2160）、125%/150% DPI、另一个 macOS 显示缩放、负坐标副屏、拖动/跨屏、全屏切换等即使暂不支持，也要验证能拒绝开始或停止，不能错点。后续逐步覆盖游戏内置尺寸是用户认可的方向；具体新增支持记录仍须取得对应客户端的证据。

### Windows 扫描前预检（W2b，权威说明）

本节是预检实现约定（顺序、条件、白名单落点和故障提示）的唯一权威来源，其他位置只引用本节；16:9、D-1、D-2 的决策理由与范围见[决策 §5](../decisions/2026-10-28-scanner-rearchitecture.md#2026-11-02-windows-本地客户端决定)，显示配置摘要见本节上方。代码落点：`internal/platform/windows`（几何、命中测试、完整性、独占全屏、画面兜底）、`internal/platform`（档位/工作区策略与故障码）、`internal/game/zzz/collect`（参考布局采样点、档位白名单、macOS 帧配置）和 `internal/ui`（中文映射）。

**档位白名单（D-2 的实现落点）：**Windows 本地客户端的**客户区**必须精确等于 `ReferenceClientTiers()` 中的一档，并且落入当前入口对应的开放白名单：旧转盘入口（`PageWarehouse`）沿用 `WindowsLocalDisplayPolicy()` / `openClientTiers`（仅 `1920×1080`）；默认驱动仓库入口（`PageDriveStorage`）使用 `WindowsStorageDisplayPolicy()` / `openStorageClientTiers`，当前开放 **`2560×1440`** 与 **`1920×1080`**（2026-12-09 已在 `2560×1440` 完成整仓 1,037 件实机验收，详见 [T5 §8.8](t5-zzz-inventory-traversal.md#88-多分辨率适配与-25601440-实机验收2026-12-09)；`1280×720` 经同轮实机测试因 OCR 高笔画汉字丢字与卡片号位徽章低于零误判门槛而保持关闭）。已知但未开放的档位与未知尺寸分别返回不同故障码（见下表），不做无验收的比例换算。开放新档位不能只改白名单，必须在该档位的 Windows 本地客户端原生客户区上取得自己的实机字段验收：游戏显示设置与实测客户区像素（含边框内缩和用户 DPI）、采集保真、全部锚点/徽章/OCR/头像、筛选/滚动阈值（含长列表滑块）、输入时序和一次完整扫描验收。列在 `ReferenceClientTiers()` 或按比例缩放都不构成开放证据。

**目标识别（PR-05 / P-01）：**Windows 安装版不依赖 `YOUKAI_GAME_EXE`。按进程映像名 `ZenlessZoneZero.exe` 枚举可见的顶层窗口，窗口类 `UnityWndClass` 作为筛选提示：多个候选时缩小集合，一个都不匹配时保留映像名候选，不报“未找到”。候选只读取进程完整可执行文件路径、PID、进程启动时间与窗口类，不读取窗口标题；隐藏与 DWM cloaked 窗口不作为候选。首次检查或尚未选过目标时，唯一候选直接选中并显示实际识别结果，不额外要求勾选；多候选由用户从单选列表选择（界面见 [08 §1.1](../design/uiux-2026-11/08-screens.md#11-准备检查清单)）。选中项向会话传完整可执行文件路径、窗口句柄、PID 与进程启动时间提示；句柄与进程实例只用于选中用户确认的那一个窗口，窗口消失、被替换或进程实例不一致时令原选择失效并拒绝开始；后续刷新即使只有一个候选，也须显式重新选择，不能自动改选或静默复用旧句柄。自动选中不会启动扫描；点击开始仍执行本节完整预检，真正输入前仍逐次核对输入许可、目标与几何条件。窗口身份仍按 2.1 节的路径、进程实例与句柄核验。若可见窗口的窗口类匹配，但进程无法打开，则改用进程快照（`CreateToolhelp32Snapshot`/`Process32Next`，不打开目标进程）读取映像名；只有映像名为 `ZenlessZoneZero.exe` 的窗口才单独计数。youkai 未提权时界面提示“游戏以管理员身份运行，请以管理员身份重新打开 youkai”（措辞见 08 §1.1 的权限项）；youkai 已提权或无法读取自身完整性级别时仍被拒绝，则显示通用的“无法读取游戏进程信息”提示，不写“未找到”或“请以管理员身份运行”。其他共用 `UnityWndClass` 的 Unity 程序不计数；两种拒绝都写诊断日志。

**检查分两段，沿用现有准备流程：**

1. **切换焦点前（Open 首次观测与准备期每次观测）：**设备/进程前提、客户区档位、屏幕包含、DPI、权限。任何一项不成立都在用户切回游戏前给出原因；其中档位、工作区包含、DPI、完整性属于 Setup 类，准备阶段立即失败。
   - **已最小化窗口：**首次观测识别到最小化时，直接报告 `targetHidden`，不使用此时的客户区测量。会话期间观测到最小化也拒绝截图与输入，并保留最后有效的几何记录供诊断。准备等待期间恢复窗口后，重新测量客户区再判断就绪。
   - **档位：**客户区尺寸精确匹配已知档位并已开放；不按比例换算，不把未知尺寸“缩放到”已开放档位。
   - **屏幕包含：**客户区完整落在其所在显示器的工作区（`MonitorWorkArea`，即显示器矩形减去任务栏和应用栏）内，**或者**客户区恰好等于整块显示器矩形（无边框全屏，任务栏会被盖住）。两者都不满足即拒绝；跨屏或被任务栏裁掉都走同一拒绝。窗口只覆盖工作区的一部分、或仅与显示器相交，都不算满足。
   - **DPI：**沿用既有 PMv2 与目标窗口/显示器 DPI 一致性检查（见 2.1）；不因新的预检放宽或改变 DPI 模式。
   - **权限（D-1 的实现）：**读取游戏进程与 youkai 自身的强制完整性级别；目标高于自身即拒绝，查询失败按 fail-closed 拒绝。读取只用 `PROCESS_QUERY_LIMITED_INFORMATION` 打开目标进程、`TOKEN_QUERY` 查询令牌。双方级别写入诊断日志，失败时也写入故障参数。UIPI 不能靠投递结果发现（见 2.1 的 A 轮证据），本检查是开始前的判据。
2. **激活请求之后（准备等待内，有界）：**前台/可见/未最小化、遮挡采样、独占全屏、画面兜底。激活请求之后复查未见前台时，仍由用户手动切回或等待异步切换完成，适用同一组条件。这些条件使用现有 30 秒准备预算和 200 ms 观测节奏反复检查；准备期间界面只显示“准备中”，不在每个观测点弹出原因；预算耗尽后会话以该原因结束，界面再显示对应中文提示（遮挡/纯黑保留自身故障码，不用通用 `prepareTimeout` 覆盖）。准备期间实时显示逐项原因列为后续工作。
   - **遮挡采样：**旧转盘入口由 `ReferenceLayout()` 经当前档位的 `clientRect` 变换推导 18 个固定点，驱动仓库入口由 `StorageLayout()` 经 `storageClientProbes`（像素中心映射与原生客户区比例）推导 13 个固定点，加客户区屏幕原点。每点做 `WindowFromPoint` 再取 `GetAncestor(GA_ROOT)`；任一点的根窗口不是目标窗口即拒绝，诊断记录点名称、屏幕坐标、命中的根窗口句柄、类名和进程名；外部窗口标题可能含隐私，不进入参数、日志或记录。这样任务栏 `Shell_TrayWnd`、对话框和置顶覆盖层都能被发现。窗口不在前台时不采样，避免把“用户还没切回游戏”误报为遮挡。
   - **独占全屏：**用 `SHQueryUserNotificationState` 的 `QUNS_RUNNING_D3D_FULL_SCREEN` 判定独占 Direct3D 全屏；只在目标是实际前台窗口时归因于目标。`QUNS_BUSY` 也可能来自无边框全屏，不能据此宣称独占；查询失败或未知值只写明“无法判定”，不猜，仍由画面兜底和 GDI 黑边检查拒绝明显的不可采集画面。
   - **画面兜底：**在前台条件成立、锁定基线之前截一帧。每条边从边缘向内检查「已标定纯黑余量」内的所有行/列：只要其中有一行/列不是整条纯黑即通过。1920×1080 原生帧的顶部实测有约 22 px 游戏自带黑边（2026-11-01），因此 1080p 配置 24 px 顶部余量（2 px 富余），驱动仓库其他开放档位按 `max(1, h*24/1080)` 映射到对应像素高度（2560×1440 为 32 px），左/右/底余量为 0；余量内出现全黑行/列说明屏幕外区域被截成纯黑。可选的内容探针区域也要求至少一个非黑像素；参考夹具是掩码图，尚无未掩码的底部按钮栏实测样本，因此当前不配置这一可选探针，只有四边检查生效，开放新档位前应补测。
3. **基线锁定后：**预检不再重复遮挡/全屏/画面兜底；采集中一旦几何变化按既有 Broken 规则停止，输入前仍逐次做落点命中检查。

**只读准备检查（R-01 / PR-11）的复用边界：**扫描页的只读准备检查直接复用第 1 段的判定函数（目标候选枚举、档位、屏幕包含、DPI、完整性级别）以及固定目标所用的窗口探针收集，但不在会话内运行：不建立会话、不取得扫描占用、不注册停止热键、不派发输入、不做 GDI 采样；探针收集同样不读取任何外部窗口标题。它只覆盖目标客户端（含 PR-05 候选列表）、档位、屏幕包含、DPI、完整性级别，外加应用层的磁盘空间与识别资源文件核对；第 2 段的前台/可见/遮挡/独占全屏/画面兜底、游戏页面与停止热键仍标为“点开始后检查”，其中停止热键不试注册（Q-B，2026-11-05 用户决定）。只读结果不能当作开始后的预检结果：点开始后仍按本节完整执行（P-03）。检查时间由服务层给出，界面按“窗口重新获得焦点或距上次检查超过 10 秒”决定是否重查。

已识别的目标最小化时，准备清单保留该候选，在目标客户端行提示恢复窗口。客户区尺寸、位置及目标窗口的 DPI 待恢复后重新读取。

**故障码、参数与中文提示约定：**平台和采集层只返回稳定故障码与结构化参数（`Fault.Params` / `scan.Trigger.Params` / 记录的 `SessionShell.FailureParams`），不在底层拼接中文句子；界面在 [`internal/ui/session_status.go`](../../internal/ui/session_status.go) 的故障码映射表（`faultGuidanceTable`）统一生成“原因 + 怎么做 + 出口”，逐字文案只在该表维护。下表的“中文提示（摘要）”只规定处理方法和必须保留的事实，不构成第二份逐字文案。参数至少保留当前尺寸、期望档位、显示器与工作区、命中的窗口（句柄/类名/进程名）以及双方完整性级别；外部窗口标题不作为参数持久化。未识别的码仍显示诊断码，不能因此改写结束类型。

| 故障码 | 阶段/类别 | 关键参数 | 中文提示（摘要） |
| --- | --- | --- | --- |
| `clientTierNotOpened` | 切换焦点前 / Setup | `current`、`tier`、`known`、`allowed` | 当前分辨率是已知但未开放的档位，请在游戏设置中切换到 `allowed` 中的档位（窗口模式；驱动仓库当前为 2560×1440 或 1920×1080，旧转盘入口为 1920×1080）后重新开始。 |
| `clientTierUnsupported` | 切换焦点前 / Setup | `current`、`known`、`allowed` | 当前分辨率不受支持，请切换到 `allowed` 中的档位（窗口模式；驱动仓库当前为 2560×1440 或 1920×1080，旧转盘入口为 1920×1080）后重新开始。 |
| `windowOutsideWorkArea` | 切换焦点前 / Setup | `client`、`monitor`、`workArea`、`allowed` | 窗口超出屏幕或被任务栏遮挡，请切换到 `allowed` 中的窗口模式并把窗口完整放在屏幕内。 |
| `dpiAwarenessMismatch` | 切换焦点前 / Setup | — | youkai 自身不是每显示器 DPI 感知 v2；用户无法自行修复，界面说明这是 youkai 自身的问题并给出“复制诊断信息”，不引导修改系统缩放。 |
| `dpiVirtualized` | 切换焦点前 / Setup | — | 游戏窗口被 DPI 虚拟化；请在游戏程序的兼容性设置中关闭“替代高 DPI 缩放行为”，重新打开游戏后重试，仍不通过时复制诊断信息。 |
| `dpiCheckUnavailable` | 切换焦点前 / Setup | — | DPI 事实无法读取，按拒绝处理；请重新打开游戏和 youkai 后重试，仍无法读取时复制诊断信息。 |
| `integrityMismatch` | 切换焦点前 / Setup | `target`、`self` | 游戏正在以管理员身份运行，youkai 需要同样的权限；请右键 youkai 选择“以管理员身份运行”后重新打开。另说明只发送鼠标操作、不加载驱动、不注入、不读内存。 |
| `integrityUnverifiable` | 切换焦点前 / Setup | `target`、`self`、`detail` | 无法读取双方权限级别，出于安全考虑不能开始；请以管理员身份运行 youkai 后重试。同样说明只发送鼠标操作、不加载驱动、不注入、不读内存；级别以中文显示。 |
| `windowOccluded` | 切回游戏后 / Premise | `probe`、`point`、`hit`、`hitClass`、`hitProcess`、`target` | 游戏窗口被其他窗口遮挡（写出检查点、窗口类或进程名），请关闭遮挡窗口后重新开始。外部窗口标题可能含隐私，不写入参数、日志或记录。 |
| `frameContentBlank` | 切回游戏后 / Premise | `reason`、`edge`/`line`、`client` | 游戏画面边缘为纯黑，可能处于独占全屏或窗口在屏幕外；请切换到窗口模式或无边框模式并把窗口完整放在屏幕内。 |
| `exclusiveFullscreen` | 切回游戏后 / Setup | `state` | 游戏正在以独占全屏运行，请切换到窗口模式或无边框模式。 |
| `targetOffscreen` | macOS 准备 / Setup | `window`、`count` | 请把云·绝区零窗口完整放在一块屏幕内。 |
| `windowSizeUnsupported` | macOS 准备 / Setup | `current`、`expected`、`window` | 请把云·绝区零窗口调整为 1164×762。 |
| `frameConfigMismatch` | 采集预检 / Broken | `client`、`image`、`content`、`expectedImage`、`expectedContent`、`allowed` | 游戏画面尺寸与已标定配置不一致；macOS 云客户端请把窗口调整为 1164×762，Windows 本地客户端请恢复到 `allowed` 中的窗口模式。 |
| `anchorsMissing` | 采集预检 / 采集层 | 布局诊断 | 游戏画面与当前客户端布局不匹配，请确认分辨率与窗口尺寸后重新开始。 |

**DPI 检查的处理方法：**`dpiAwarenessMismatch` 是 youkai 自身的配置问题，用户无法自行修复；界面只说明这一点并给出“复制诊断信息”，不引导用户修改系统缩放。`dpiVirtualized` 的处理方法是关闭游戏程序的“替代高 DPI 缩放行为”后重新打开游戏重试；`dpiCheckUnavailable` 的处理方法是重新打开游戏和 youkai 后重试。两者仍失败时都复制诊断信息；无法判定时按拒绝处理，不能开始。平台不按 DPI 数缩放整张图绕过（见 2.1）。

**DPI 码的透传（PR-11）：**适配器按原码把 `dpiAwarenessMismatch`、`dpiVirtualized`、`dpiCheckUnavailable` 透传到端口层，并归类为 Setup（`internal/platform/winadapter.go` 的 `mapWinFault`）；记录与界面的故障码映射使用同一组码。`Preflight` 的 DPI 感知能力检查在 youkai 已知不是每显示器 DPI 感知 v2 时同样报 `dpiAwarenessMismatch`（经 `CapabilityCheck.Code`），使开始被拒与只读准备检查同码；能力查询本身失败时仍按能力缺失报 `permissionMissing`，因为无法据此断定感知模式。

**macOS 云客户端（后续版本，沿用已验收 1164×762）：**目标解析先按 bundle、layer 0、onScreen、最小尺寸和“完整落在一块显示器内”过滤。若同 bundle 存在满足其他条件、只是跨屏或超出所有显示器的正常窗口，报 `targetOffscreen`，而不是笼统的 `targetNotFound`；确实没有可解析窗口仍报 `targetNotFound`。窗口点尺寸不是 1164×762 时在启动采集流之前报 `windowSizeUnsupported`；采集流已启动但帧尺寸或内容区与 `MacCloudLayout()` 不一致时报 `frameConfigMismatch`。三者的中文提示见上表。macOS 的窗口常量、布局和阈值不变。

**验证边界。** W2b 的脚本测试覆盖显示档位、工作区、遮挡、黑边、独占全屏、进程完整性和故障码中文映射。当前 Windows 默认入口的原生探针与滚动判据见 [T5 §8](t5-zzz-inventory-traversal.md#8-windows-驱动仓库单页混排入口2026-11-22)。其他档位的 OCR 和真实输入仍需分别验证。macOS 云客户端的中文提示属于界面映射。


## 4. 帧时序、短输入与交给内核的故障

### 4.1 区分采集新鲜度与游戏就绪

- **采集调用/到达时间：**Windows 记录采集调用的开始与完成，SCStream 记录回调到达，即本机取得数据的时间。DXGI 在采集内部用桌面呈现时间判断更新新鲜度，游戏画面的更新仍由 T5 证实。
- **系统帧时间/状态：**ScreenCaptureKit 的 displayTime 是 WindowServer 显示该帧的 mach 时间；应注明时钟域并转换到可比较的单调时间，不能直接与 Go 墙钟比较。complete 表示系统生成新帧；idle 表示显示内容未改变，blank/suspended/stopped 各有不同含义。[帧状态](https://developer.apple.com/documentation/screencapturekit/scframestatus)
- **动作效果：**系统新到达帧、新时间戳甚至图像变化，都不能证明云端已处理点击。客户端光标、状态提示或动画可能继续变化而视频尚未更新。页面、选中标记、详情对应关系及动作后就绪由 T5 证明，不能用固定睡眠代替。

图像重复可由静态页面、相同内容、采集队列或云视频冻结造成；idle、相同哈希或一段时间未变化，均不能直接宣布断流或库存末页。反过来，回调持续到达也不证明云连接正常。平台可报告“没有新的可用采集证据/超过采集等待期限”，T5 可报告“动作效果未证实/连接页面”，原因要按实际证据保留。

一次动作返回“已投递但效果未知”后，超时不授权重复点击或滚动；迟到的首次动作可能在重试后才生效。重试及结束策略交 T5/内核处理，平台不自行重放。

### 4.2 交给内核的数据语义

以下是平台专项提出的数据语义与后端限制，不是 Go 接口、全局状态机或最终导出契约。共享部分统一见[平台观测与内核的交接](scanner-architecture.md#平台观测与内核的交接)；本表用于保留平台细节及依据。

| 交接对象 | 需要表达的输入/输出语义 |
| --- | --- |
| 目标观测 | 目标进程实例/窗口标识、观测时间、前台/可见性/最小化状态、已知遮挡或歧义、权限检查结果、屏幕与窗口几何及版本。标题不作为身份保证。 |
| 图像观测 | 图像像素尺寸、步长/格式/颜色约定、有效图像区域、目标和几何版本、流实例、采集请求/到达时间，以及后端实际提供的状态与帧时间。没有源视频时间就明确未知。 |
| 短输入请求 | 预期会话/目标/几何版本、对应源帧、有限的一次操作与落点；平台在真正派发前重查许可及窗口条件。平台不解释“下一页”或字段。 |
| 输入结果 | 区分未派发、全部/部分事件进入系统、投递结果未知和必要释放的结果；不输出“物品选择成功”。CGEventPost 无确认返回值的限制应原样表达。 |
| 故障或不可用 | 原因类别、原始平台错误（如有）、发生阶段、观测时间和最后有效几何/帧标识；通知内核关闭输入许可、停止采集并统一收尾。平台不另开恢复会话。 |
| 资源收尾 | 请求停止与原生流已停止/回调排空分别报告；图像、句柄、事件对象按拥有者释放，旧回调不再写入新会话。慢 UI、OCR 或保存不得阻塞故障通知。 |

采集后端缓存与 OCR 任务队列须区分：连续流可有有界的“最新可用帧”缓存，但内核已接纳为证据的采集任务必须保留其序号、图像和终结记账，不能被后来的相似帧覆盖。帧等待需要后端状态、截止时间和取消入口；静态 idle 不是即时故障，超时也只报告证据不足，不臆测网络原因。

### 4.3 平台条件失效后的处理

| 观测或事件 | 平台/适配器上报 | 给内核的处理建议 |
| --- | --- | --- |
| 进程退出、窗口销毁/替换、身份不一致 | 目标失效及最后一次目标观测。 | 关闭新输入许可，结束本次采集并收尾；不能按同名新窗口继续。 |
| 失焦、最小化、移出支持显示范围、已知遮挡 | 前提不成立；焦点返回只是一条新观测。扫描前预检的档位、工作区包含、遮挡、独占全屏与画面兜底条件、顺序和故障提示见 [3.2 节](#windows-扫描前预检w2b权威说明)。 | 一旦触发停止，不因随后隐藏 UI、游戏重获焦点或遮挡消失自动重开许可。 |
| 窗口移动/尺寸/DPI/显示器/图像变换变化 | 几何版本失效，拒绝旧帧坐标输入。视频内部布局变化由 T5 同样上报。 | 停止本次采集，重新开始前重新测量与预检，不复用旧比例。 |
| macOS 授权撤回，或窗口/输入 API 明确失败 | 分别报告录屏、AX、事件合成的预检与实际失败；Windows 保留投递计数及权限诊断。 | 关闭许可并收尾；重新授权后的新预检不恢复当前库存遍历。无错误码不能反推“权限正常”。 |
| 空 buffer、尺寸/附件无效、SC blank/suspended/stopped 或流错误 | 后端不可用或无有效图像，保留具体状态；全黑像素本身只是一条质量线索。 | 不把无效帧交作新证据；明确停止/撤权立即走停止入口，暂时无帧在有界等待后报告采集失败。 |
| 长时间无有效采集证据，或读取缓存旧帧 | 超过采集等待期限/帧来源不满足当前请求，不宣布云断流。 | 停止派发依赖该帧的新输入；期限用实机数据定，不由 T2 虚设硬时限。 |
| 云排队、掉线/重连界面，或动作效果到期仍不确定 | T5 的页面/连接证据及动作未证实；OS 流可能仍正常。 | 停止本次采集并按架构语义保存部分结果；重连成功不意味着原位置与库存状态可续扫。 |

`SCStreamDelegate` 的停止错误回调可用于明确流故障，包括用户主动停止共享的情形；回调仍不能描述云游戏内部网络状态。[停止回调](https://developer.apple.com/documentation/screencapturekit/scstreamdelegate/stream(_:didstopwitherror:))

**停止能力的实际边界：**许可关闭要与短操作派发入口同步，防止已排队的下一次操作绕过取消；不能把一次批量调用塞成整段库存遍历。已进入系统的事件无法撤回，核验到投递之间的焦点竞争无法由普通用户态 API 原子消除。只尝试释放扫描器自身记录的按键/鼠标，不批量松开用户的键，也不为清理而强抢游戏焦点；撤权时释放也可能失败，必须如实记录。Go context 不能中断任意 GDI、AX 或其他原生调用；AX 查询应使用有限消息超时。T2 不另给“零误投”“200 ms 硬停止”或“5 s 必定退出”的保证，时限按测量统一。

## 5. 隐藏、恢复与退出契约的平台约束

服务拥有会话、单会话占用、快照与修订通知、有界队列和异步收尾均由[架构生命周期](scanner-architecture.md#生命周期)维护。以下只核对这些契约与平台行为能否一致，不另定义状态名称。

| 契约行为 | 必须满足的平台条件与反例 |
| --- | --- |
| 开始并隐藏，在派发输入前完成 | 权限与使用提示、托盘创建、隐藏及焦点移交先完成；实际游戏前台、目标与几何就绪才允许进入正式采集。Windows 激活请求可能被系统拒绝，macOS 前台应用相符也可能仍在登录弹窗。可在准备阶段取预检帧，不代表已开始库存采集。 |
| 隐藏本身不中断，进度不激活窗口 | Hide/托盘更新不能触发主窗激活、自动弹进度窗或关闭必要消息循环。窗口流能继续出图不允许忽略游戏失焦/遮挡；Windows 的前台和可见标记同样不证明没有置顶覆盖层。 |
| 用户恢复可交互主窗，先关许可再显示，停止本次采集并收尾 | 主窗显示/激活必须排在关闭许可之后。此时仍可异步显示收尾状态；不能把“已请求停止”显示成全部资源已释放。没有自动续扫。 |
| 用户先点托盘/关闭按钮已经导致失焦 | OS 可能在菜单回调或 OnClose 执行前就改变焦点；此时按已有失焦走停止。再次 Hide 不能把正在收尾的会话救回，关窗偏好不覆盖已经发生的停止原因。 |
| 明确退出/⌘Q 优先于关窗偏好 | 先关闭许可，再统一异步停止/保存；回调快速返回，不阻塞 UI 主线程等采集/OCR。正常退出可等待清理，进程崩溃、强制退出与系统关机不是同等级可保证的路径。**退出路径集成要求（实测轮 ①）**：最后一次释放事件后停留 ~50ms 或做一次同步 WindowServer 调用再退出——`CGEventPost` 无确认语义，进程立即退出可能丢失在途释放事件（键/鼠标卡在按下态；驱动侧复现，见报告）。**dwell 已实现（PR 4a，2026-10-19）**：macOS 适配器的 Session.Close 在注销热键前按 `max(0, 50ms − 距最后事件投递的时间)` 停留，整个会话未投递过事件则不停留；内核的控制器释放（scan.Releaser）保证 Close 在会话封存与进程退出路径（Quit 等 wrapDone）之前完成，因此进程不会抢在 dwell 前退出。Windows 无此需求（SendInput 为同步插入），不停留。 |

“前台”还不等于“无遮挡”：Windows 的 `WindowFromPoint` 可辅助检查落点所属窗口，但它忽略隐藏/禁用窗口，并非全图无遮挡证明；macOS 的独立窗口流可能绕过其他窗口的遮挡。建议结合窗口叠放/相交检查与 T5 的当前页面证据，发现未知遮挡时拒绝输入，并实测置顶悬浮窗/系统提示等反例。[点命中限制](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-windowfrompoint)

停止入口必须在隐藏后可用。Windows 可用 `RegisterHotKey`，注册失败/冲突要在开始前处理，所在线程持续处理 WM_HOTKEY；macOS 要验证所选原生快捷键确实为后台全局注册，不能把 MyGo 窗口内按键或菜单快捷键当全局停止。若方案使用事件监听，另核对是否增加 Input Monitoring 权限。快捷键、菜单“停止”和退出均交同一停止入口，不为显示停止界面先抢焦点。[Windows 全局快捷键](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-registerhotkey)

## 6. 主要成本与可推翻假设的证据

| 假设/成本项 | 当前建议 | 可推翻或迫使调整的证据 |
| --- | --- | --- |
| Windows 桌面采集在窄配置可得到正确画面 | 全客户区 GDI 与区域 DXGI/DIB 共用身份、DPI、失焦和遮挡核验。 | 核对同一可见区域的像素与采集耗时，记录正确裁剪下仍黑屏或持续旧帧的配置。 |
| macOS 云应用能采集且接受短输入（后续版本） | 一套 SCStream + Quartz；原生桥接、授权、几何、回调与安装身份是独立成本。 | 已获所需授权、窗口确认正确却采集缺失/受保护，或人工鼠标有效而事件无效。不能靠换 OCR 解决；须报告该客户端受阻并按后续版本重新评估。 |
| Mac 点/像素映射和视频区域稳定 | 先接受一组有记录的配置，不照搬 Windows。 | 窗口固定时视频范围/缩放仍动态变化，或窗口有效范围与输入对应关系无法可靠确定；需 T5 校准/拒绝机制或调整支持配置。 |
| 云帧可证实动作效果 | 平台提供时序与状态，T5 验证语义。 | 新到达帧持续显示动作前状态、画面自变但选择不变、重连回到不同页面；按未证实动作/部分结果处理，重估云适配与回归。 |
| 单进程可完成正常停止和资源释放 | 短调用、异步停止、有限查询等待、有界队列。 | 原生调用可复现长时间阻塞、崩溃或泄漏；先定位，再判断是否需要隔离，不能预先承诺硬退出时限。 |
| Windows 云端可直接复用 Mac 适配 | 只预期共用页面语义与故障类别；不预期共用所有坐标。 | 客户端比例、输入映射、画质或仓库布局不一致；保留独立配置和实机回归。 |
| 最低系统候选覆盖所需能力 | macOS 14+ 是简化候选；最终与 MyGo/OCR/分发要求取交集。 | 必需依赖要求更高系统、当前系统版本行为不同，或目标用户必须覆盖更低版本；由 T1/T2/T3/T7 共同核对。 |

首版只承担 Windows 本地客户端的交付成本；上表中 macOS 云客户端、Windows 云客户端与双平台相关的条目保留为后续版本范围。双平台交付成本不能只在 Windows 估算上加“Mac 开窗”：macOS 原生采集/输入、授权与发行身份、点/像素映射、云视频语义、实际扫描闭环和干净机器回归都是独立工作。没有双平台测试条件时，只能报告资料评估完成，不能报告该范围的支持完成。

## 7. 后续验收清单

以下随正式功能完成；首版只要求 Windows 本地客户端，macOS 与 Windows 云客户端条目随后续版本执行。macOS 侧部分条目已由实测轮 ①（2026-10-18，见[M2 macOS 实测轮 ① 报告](../reports/2026-10-18-m2-macos-field-round1.md)）覆盖并逐项标注；PR 4a（2026-10-19）为两平台适配器补齐了任意平台可运行的 fake 驱动测试（macOS：候选解析与回滚、Preflight、帧转换与 Reuse、派发拒绝路径与按住/拖拽/中止、实测几何换算、观测线程各码一次、Close 顺序/幂等/dwell/超时；Windows：解析与 DPI、几何变化拒绝、派发拒绝路径、两批与拖拽分批、UIPI 粘滞、热键触发与 Close；collect 与 app 另有 `platformfake` 端到端）。fake 覆盖纯逻辑与接线，不能证明原生行为；其余尚未运行。

### 不运行游戏的检查

| 检查 | 可验收的证据 |
| --- | --- |
| 身份/几何纯逻辑 | 构造窗口替换、PID/句柄复用、同名多窗、负坐标、客户区边框、DPI 变化、点/像素非 1:1、capture 留边、视频黑边与裁剪逆变换；无有效几何时不产生输入请求，旧版本拒绝。往返坐标误差和边界规则明确记录。 |
| 输入许可与异步竞争 | 取消与下一次派发竞争、已排队动作、输入部分投递、回调晚到、权限变为未知、恢复主窗先于原生停止完成等序列；许可关闭后没有新普通操作被接受，释放操作单独记账。 |
| 帧与云时序回放 | 合成/授权录制资料覆盖 idle、相同图、空白、乱序/迟到帧、客户端动画而视频冻结、点击后旧详情、掉线/重连与相邻同属性物品；不从哈希重复推断断流或末页。页面期望由 T5 提供。 |
| 队列与资源 | 原生帧缓存、已接纳证据任务与慢 UI/OCR 的界限；满队列、停止及晚到数据都有归属，不泄漏或覆盖已接受证据。原生资源生命周期须在对应平台验证，纯逻辑检查不能代替。 |
| 正式构建静态检查 | Windows 的 DPI 声明、amd64 API 布局和消息循环；macOS 的 deployment target、API availability、框架链接及 App Sandbox 配置。读取源码或构建成功不能证明游戏兼容。 |
| 应用集成 | 开始并隐藏、隐藏不激活、恢复先关许可、失焦后再 Hide 不续扫、明确退出优先、保存失败与重复停止；验证同一个服务会话和停止入口，不另维护 UI 状态真相。 |

### Windows x64 实机

- 交互桌面显示持续刷新的验收图案后，运行 `go test ./internal/platform/windows -run TestDXGIVisibleDesktopReadsDisjointRegions -args -dxgi-desktop-fixture <图案坐标 JSON>`。JSON 记录图案的 `x`、`y`、`width`、`height` 和显示器的 `monitor_x`、`monitor_y`、`monitor_width`、`monitor_height`，均为物理像素。测试核对两块分离区域的像素与全客户区 GDI 一致，并检查未请求的像素保持空白。
- 首版对 Windows 完整客户端记录第 3 节参数，锁定实际进程/窗口；Windows 云客户端随后续版本按同一清单验收。启动器、同名窗口、游戏重启、登录弹窗不能误选。
- 人工选择安全仓库目标，取得正确帧；核对客户区角点、内容区与输入落点，单击/短按/滚轮产生对应可辨认变化。GDI 成功或 SendInput 计数正确不单独算通过。
- 普通/较高权限游戏、输入部分失败、置顶遮挡、窗口移动、失焦/快速切回、最小化、DPI 改变、副屏负坐标、锁屏/休眠后恢复：分别验证拒绝或停止及原因，不自动恢复遍历。
- 实测开始并隐藏、进度、托盘菜单、打开主窗、两种关窗与退出；记录故障观测、许可关闭、最后一次派发及原生结束的时间。验证隐藏后全局停止键与消息循环仍有效。
- Windows 云客户端（后续版本）必须加做下方云端时序/断流检查；首版完整客户端与后续版本云客户端分别完成完整扫描及安装后的回归，不能仅跑其中一种。

### Apple Silicon macOS 实机

2026-11-03 范围调整：本节验收随后续版本执行。

- 使用用户确认的 App Store 云绝区零应用，记录应用/系统版本和真实窗口身份；从目标窗口得到可核验图像，实测点、输出像素、有效视频区域和一次安全操作的对应关系。（实测轮 ① 已覆盖前半：应用/系统版本、窗口身份、~56fps 可核验图像、点/像素/输出几何（surface/scaleFactor/contentScale/contentRect 自洽，右侧黑边与顶部标题条已量出）与安全点击/拖拽的对应已记录；视频有效区域与布局的精确测绘归实施清单 M2 第 1 项。）
- 分别验证录屏/辅助功能拒绝、授予、撤回、应用重启后的行为；检查事件合成预检与真实投递效果。以最终 app bundle 及安装方式验收，不能把终端/开发启动进程获得的权限当发行版已获准。（未覆盖：本轮三项权限已就位（TCC 归属宿主应用），首次授权弹窗流程未观察到；事件合成预检与真实投递效果已实测通过。权限授予/拒绝/撤回与重启行为留安装版验收。）
- 覆盖普通窗口、选定显示缩放及其不支持变体、窗口拖动、Space/Stage Manager 切换、遮挡、同应用弹窗、最小化、锁屏/休眠；继续出图也不能掩盖输入前提失效。（未覆盖：本轮仅普通窗口形态；窗口位置漂移已记录并要求每会话重新解析。其余变体留后续实测。）
- 核对原生全局停止入口、菜单栏菜单、主窗恢复、关窗和 ⌘Q；停止期间继续显示收尾状态，采集流回调结束后释放资源，连续启停无累积原生资源增长。（部分覆盖：全局热键 ⌃⌥⌘S 实测触发、注销干净、不抢焦点；停止→排空→释放完整，8 轮采集（跨进程）均如此。菜单栏/主窗恢复/关窗/⌘Q、收尾状态显示与同进程连续启停的资源核查属应用集成（M2/M3），退出路径 dwell 要求见第 5 节。）
- **云端必验：**静态页面、低帧率、视频延迟、客户端仍动画但游戏图像不变、断流/排队/重连、点击晚生效、视频区域或画质变化。已投递动作未证实就不继续导航，重连不自动续扫。（未覆盖：本轮仅正常网络与正常帧率；另有运维事实——云客户端长时间空闲自动退出，空闲等待必须有界。）
- 与 Windows 一样，用人工核对的固定库存完成真实扫描、证据保存、校对及架构规定的结果交付，核对逐项出现次数与导航证据；只有 UI 可打开、能截一帧或能点一次均不算闭环完成。实体与字段采用架构第 6 节的范围。（部分覆盖：2026-10-19 样本采集轮已完成自动化采样 131 件不重复（120 视口 + 10 名称 + 1 补采）、9 个中文名复核与五类管理状态覆盖，精选 27 件入库识别测试数据（见[M2 样本采集轮报告](../reports/2026-10-19-m2-macos-sample-round.md)）；扫描闭环属 M2 后续。）

首版 Windows 本地客户端与后续版本客户端的验收记录至少包含支持配置、应用与依赖版本、截图与坐标证据、输入与停止日志、失败原因、原生资源与进程总内存观测。稳定性与耗时预算由架构统一。

## 8. 待实测事项

Windows 本地 1920×1080 窗口模式（4K 125% 缩放）的进程/窗口身份、GDI 捕获、点击/拖拽/驱动仓库滚轮及全局停止键已通过真机扫描验证（见 M4 与 §2.1）。仍待实测的事项包括：Windows 100% 缩放、SDR/HDR、无边框形态、非 1920×1080 档位、权限撤回时效、Windows 云客户端版本与窗口形态，以及后续版本中的 macOS 完整安装版权限与云延迟/断流回归。Apple DocC 页面以官方 DocC JSON 读取，部分声明另由本机 `MacOSX26.5.sdk` 头文件核对；SDK 版本不是产品最低系统。
