# 装备者圆形头像资源与匹配

本目录把绝区零 3.4 资料中全部 65 名代理人的默认 `IconRoleCircle` 圆形头像，以及全部 29 张替换时装圆形头像（覆盖 23 名代理人，共 94 张 `assets/*.webp`，约 0.90 MiB）作为离线资源嵌入，供详情页装备头像与列表格右上角头像的装备者身份匹配使用。资源在构建时通过 `go:embed` 打包，运行时不联网。

## 来源与覆盖

- 默认头像（65/65）：Nanoka 3.4 代理人快照中 62 名由 `partner_info.icon_path` 直接给出的 `IconRoleCircle*.png`，以及 `1381`（零号·安比）、`1531`（星徽·比利）、`1551`（佩洛伊斯）由索引 `icon`（`IconRole40`/`62`/`63`）对应的 `IconRoleCircle40`/`62`/`63`，扩展名改 `.webp` 后从 `https://static.nanoka.cc/assets/zzz/` 取得（均为 `142×142`）。
- 时装头像（29 张，23 名代理人）：其中 27 张来自 Nanoka 3.4（`https://static.nanoka.cc/assets/zzz/`，`IconRoleCircle*_01` / `_02` / `_03`），其余 2 张在 Nanoka 3.4 / 3.5.2 CDN 返回 404 的替换时装（`1601_01` 挽昼·晴夜闲游与 `1661_01` 知更鸟·银河律动）取自 Enka Network 公开静态资源（`https://enka.network/ui/zzz/IconRoleCircle1601_01.png` / `IconRoleCircle1661_01.png`，原生 `142×142` RGBA，经与同角色默认头像逐像素核验掩码完全一致后无损转为 `.webp`；映射定义见 [catalog.go](../catalog.go) 的 `AgentSkinAvatars`）。不从立绘手工裁剪。
- 跨代理人撞图保护：匹配器按圆形掩码（`MaskRadius = 13.0`）内像素哈希索引**不同 `AgentID`** 之间的同图冲突（同一 `AgentID` 下的相同掩码时装，如 `1641_01`/`1641_02`，不视为冲突）。发生跨 `AgentID` 撞图的模板仍保留在评分池中参与竞争以否决次优候选，并在命中时强制返回 `AgentID == 0`。当前固定几何路径检查全部 **94 张**内置资源（`BiLinear`，两两跨 `AgentID` 最高相关性仍为 `0.7994`），兼容路径检查 **65 张**默认头像（`CatmullRom`，时装不生成 `legacyPacked`/`legacySig`），两者均不存在跨 `AgentID` 撞图。

## 归一化与判定

1. 详情头像和列表头像各自由 `collect` 按 `Layout.DetailAvatar` / `Cell.Avatar` 裁出，经 `Observation.Context` 交给 app，并作为证据 PNG 写入记录（不进入导出 JSON）。
2. 匹配器提供两种模式，模板归一化彼此隔离：
   - **固定几何模式（`MatchWithOptions`）**：供 Windows 1080p `PageDriveStorage` 启用。`collect.Layout.AvatarMatchSpecFor` 提供已标定的彩色头像圆心与直径容差（详情 `44×44` 内圆心 `(1477.5, 336.5)`、直径 `31±2`，列表 `46×46` 内相对圆心 `(+46, -48)`、直径 `36.5±2`、横向容差 `±3`、纵向容差 `±4` 以覆盖 9 列横移及底行点击自动滚动后的纵移），模板以 `BiLinear` 缩放到 `32×32`（贴近 GPU 双线性/mipmap 渲染并消除 `CatmullRom` 振铃），直接用双线性采样在 `MaskRadius = 13.0` 的圆掩码上生成窗口，绕过卡片选中黄绿边框角对整框亮度包围盒的干扰，并启用时装模板（`IncludeSkins: true`）；先在步长 2 的粗网格快速筛选候选（粗筛即拒识时直接返回），在**准备写入非零 `AgentID` 前**对所有未入围活跃模板补算完整细网格并重新执行双侧首选与跨 ID 间隔判决，确保每一次非零 ID 输出与全量穷举完全等价。
   - **兼容模式（`Match`）**：保留给 `PageWarehouse` / macOS 旧布局，仅使用 65 张默认头像的独立 `CatmullRom` 归一化向量，沿用裁剪块内亮度包围盒（`circleBounds`）与 ±1 像素对齐搜索，保持旧路径分数与判决不变。
3. 评分方式：每个候选模板以灰度与 R/G/B 四通道零均值单位向量点积平均（即 4 通道平均 NCC）分别在详情与列表窗口取最高分，同一模板取双侧均值作为该模板得分；同一 `AgentID` 下按单模板最高均值聚合（若详情与列表分别呈现同一代理人的两套不同时装，在不存在同时过线的单一模板时会拒识；但掩码像素相同的同代理人时装，如 `1641_01`/`1641_02`，无法区分且均归属同一 `AgentID`）。
4. 仅当以下全部成立才返回 fairy 数值 ID：
   - 最高 `AgentID` 的单模板双侧均值达标：兼容模式 ≥ `MinScore`（`0.90`），固定几何模式 ≥ `FixedMinScore`（`0.86`）；
   - 该模板的详情分与列表分各自达标：兼容模式 ≥ `MinSideScore`（`0.88`），固定几何模式 ≥ `FixedMinSideScore`（`0.82`）；
   - 详情单侧最高分与列表单侧最高分均归属同一 `AgentID`；
   - 第一名与次优不同 `AgentID` 的均值差 ≥ `MinMargin`（`0.08`）；
   - 第一名模板不存在活跃的跨 `AgentID` 撞图对。
   任一不成立即 `agentId=null`，证据字符串记录最高候选、模板名、双侧分数、次优与间隔。固定几何阈值依据 92 张模板两两跨 ID 最高相关性（`0.7994`，无一对超过 `0.80`）与 `run-02` 1,040 件真机样本的离线 `BiLinear` 标定分布（162 件有模板真值最低合分 `0.8749` / 最低单侧 `0.8441` / 最低间隔 `0.1202`，6 件 `1601_01` 挽昼最高合分 `0.6971` / 最高单侧 `0.7108` / 最高间隔 `0.0655`）选定。

## 真实帧与实测说明

- 历史入库基线 `s2-70-unlocked-equipped`（macOS 云客户端，仪玄 `1371`；源帧 SHA-256 `37507eed8f92e5587a2886f89a2beee763a8aa566f2ade21e02761de96a0d64f`）：在早期 57 张 Nanoka 3.2 默认头像基线上，最高候选为 `1151`（0.457），真值 `1371` 为 `0.120`。在当前默认兼容模式 `Match`（独立 `CatmullRom` 向量）下仍稳定拒识（`TestRealFrameIdentityStaysUnknown` 固定返回 `AgentID == 0`）。
- 2026-12-07 Windows 1080p `PageDriveStorage` 真机定向采样确认：已装备详情头像位于详情号位徽章右侧（彩色圆 `(1462,321)-(1493,352)`），等级行右侧的 `EMPTY` 与是否装备无关；列表卡片头像位于卡片右上角（彩色圆直径 `36–37 px`，黑边 `44–45 px`，选中黄绿边框仅进入外角、不进入彩色圆内）。
- 2026-12-08 Windows 1080p `PageDriveStorage` 完整整仓实机验收（`a2b9ffd`，`run-03`，1,040 件 S 盘，`complete / verifiedEnd`，3 分 13.62 秒，含 `fadeLock` 613 件）：
  - 装备存在性：168 件 `equipped`、872 件 `unequipped`、0 件 `null`；872 件 `unequipped` 详情裁剪均为空白证据且 `agentId` 为 `null`。
  - 装备者身份：162 件输出非零 `agentId`（覆盖 31 组不同 `(agentId, template)`；经 31 组代表双侧图目视对照内置模板，并将全部 168 对装备头像与首轮真值样本交叉核验，未见错认；边缘列 C1 16/16、C9 19/19；`run-03` 全仓最低合分 `0.8749`、最低单侧 `0.8493`、最低间隔 `0.1202`）；余下 6 件均为 `1601_01` 挽昼时装，保守拒识为 `agentId=null`（最高候选合分 `0.6971`）；旧 C1 底行点击自动滚动 `+4 px` 样本在 `CenterTolY=4` 下原样通过（`1331 / IconRoleCircle41_01`，合分 `0.9454`）。
  - `b6c4ffe` 复核（补齐兼容路径独立 `CatmullRom` 向量与接受路径全量补算否决后）：在 Windows 上用生产代码复算 `run-03` 全部 168 对已装备头像与旧 C1 `+4 px` 样本，162 件非零 ID、6 件 `1601_01` 拒识及全部候选分数/次优/间隔逐件未变；Windows amd64（i7-12700K）双路径基准为接受路径 `37.20 ms/op · 260 KB/op · 55 allocs/op`、拒识路径 `19.05 ms/op · 148 KB/op · 41 allocs/op`。
  - 2026-12-13 补齐 `1601_01` / `1661_01` 后的说明：两张 Enka 来源模板已通过 94 张全量固定几何合成测试与 94×94 跨 ID 相关性上限复验（`0.7994` 未变化），但尚未在 Windows 实机重新回放历史 `run-03` 的 6 件 `1601_01` 样本。
  - 以上实机验收结论限定于 Windows 1080p `PageDriveStorage` 固定几何路径；旧 `PageWarehouse` / macOS 兼容路径仍未完成实拍一致性验收。

## 测试

- `TestEmbeddedAvatarCatalog`：94 个文件（65 默认 + 29 时装）可解码、尺寸 `142×142`、与 catalog 精确对应且无孤立文件、总嵌入体积 `< 2 MiB`、固定几何（94×94 跨 ID 相关性 `< FixedMinSideScore`）与兼容路径均无跨 `AgentID` 掩码撞图。
- `TestSyntheticMatchesEveryAvailableAgent` / `TestLegacyMatchUsesCatmullRomTemplates`：全部 65 张默认资源在兼容模式 `Match` 下使用独立 `CatmullRom` 向量并返回正确 ID。
- `TestFixedGeometryMatchesAllDefaultsAndSkins`：全部 94 张默认与时装资源在驱动仓库固定几何下（含卡片黄绿选中角、`±2.5 px` 横移与 `+4 px` 纵移）返回正确 ID，且 `IncludeSkins=false` 不采用时装模板。
- `TestFixedGeometrySelectionCornersAndHalfSkinMismatch`：验证选中边框角与 `+4 px` 纵移不影响固定几何识别，以及同代理人双侧不同时装（无单一过线模板时）被拒识。
- `TestDuplicateHandlingViaBuildMatcher`：通过真实 `buildMatcher` 覆盖同 ID 重图时装、跨 ID 撞图否决以及单张时装撞图不污染同代理人其余模板三种场景。
- `TestCoarseToFineMatchesExhaustive` / `TestAcceptPathExhaustiveVetoRejectsCoarseMissedCompetitor`：验证接受路径经未入围模板补算后与全量穷举逐字段一致，且仅在非粗筛窗口出现高分的竞争模板仍能把边界间隔压低并否决非零写入。
- `TestRealFrameIdentityStaysUnknown`：固定 `testdata/s2-70-*` 样本在兼容模式下返回 `AgentID == 0`。
