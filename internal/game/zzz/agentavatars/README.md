# 装备者圆形头像资源与匹配

本目录把 Nanoka 3.4 资料中全部 65 名代理人的 `IconRoleCircle` 圆形头像作为离线资源嵌入（`assets/*.webp`，共约 796 KB），供详情页等级右侧头像与列表格右上角头像的装备者身份匹配使用。资源在构建时通过 `go:embed` 打包，运行时不联网。

## 来源与覆盖

- 来源：Nanoka 3.4 代理人快照中 62 名由 `partner_info.icon_path` 直接给出的 `IconRoleCircle*.png`，以及 `1381`（零号·安比）、`1531`（星徽·比利）、`1551`（佩洛伊斯）由索引 `icon`（`IconRole40`/`62`/`63`）对应的 `IconRoleCircle40`/`62`/`63`，扩展名改 `.webp` 后从 `https://static.nanoka.cc/assets/zzz/` 取得（均为 `142×142` 真实头像，65/65 完整覆盖）。
- 此前 `1581`（蕾米埃尔）与 `1621`（洛克茜）在上游字节相同，现上游 `IconRoleCircle68.webp` 已更新为洛克茜本体，65 张内置头像互不重复；匹配器仍保留相同归一化图像检测作为防御性保护，避免未来上游撞图时按 ID 顺序猜一个。

## 归一化与判定

1. 详情头像和列表头像各自由 `collect` 按 `Layout.DetailAvatar` /
   `Cell.Avatar` 裁出，经 `Observation.Context` 交给 app，并作为证据
   PNG 写入记录（不进入导出 JSON）。
2. 匹配器在裁剪块内按亮度阈值找出圆形头像的方形包围盒（阈值取裁剪
   边缘中位亮度 + 30，限制在 25–90），缩放到 32×32；比较半径为 13
   的圆形区域，避开游戏外圈和资源透明角，并在 ±1 像素内搜索最佳对齐。
3. 分数为灰度 NCC 与 R/G/B 三通道 NCC 的平均；详情与列表分别匹配，
   取两者平均分排序。
4. 仅当以下全部成立才返回 fairy 数值 ID：
   - 平均分 ≥ 0.90；
   - 详情分和列表分各自 ≥ 0.88；
   - 详情、列表各自的第一名与平均分第一名一致；
   - 第一名与第二名平均分差 ≥ 0.08；
   - 第一名不是相同归一化图像对。
   任一不成立即 `agentId=null`，证据字符串记录最高候选、分数、次优与
   间隔。

## 真实帧可行性结论

当前入库的独立真值帧是 `s2-70-unlocked-equipped`（macOS 云客户端，报告记录该盘由仪玄 1371 装备；源帧 SHA-256 `37507eed8f92e5587a2886f89a2beee763a8aa566f2ade21e02761de96a0d64f`）。在早期 57 张 Nanoka 3.2 默认头像基线上，该样本的完整源帧结果为：

- 57 张默认资源中最高候选为 1151（露西），平均分 0.457（详情 0.332、列表 0.581）；次优 1181（格莉丝）0.444，间隔 0.013。
- 已知真值 1371（仪玄）平均分仅 0.120（详情 0.219、列表 0.022）。

该样本在当前 65 张默认头像集下仍被拒识（`TestRealFrameIdentityStaysUnknown` 固定该样本返回 `AgentID == 0`），不按最高候选硬填。注意 `internal/app/gameobservation.go` 已在装备存在性确认（`Equipped`）时调用 `Match`，只要双侧分数与间隔达标就会写入非零 `agentId`；当前结论仅限定为“上述样本拒识，Windows 驱动仓库的自动装备者身份识别尚未完成实机验收”。

## 测试

- `TestEmbeddedAvatarCatalog`：65 个文件可解码、尺寸 142×142、与
  catalog 的 `Avatar` 一一对应且互不重复，无孤立文件。
- `TestSyntheticMatchesEveryAvailableAgent`：全部 65 个资源按真实裁剪几何
  缩放并加确定性 ±3 噪声后，匹配器返回其 ID。
- `TestSyntheticAmbiguityStaysUnknown`：混合两个头像、纯色圆盘或注入
  相同归一化图像对时均不返回 ID。
- `TestRealFrameIdentityStaysUnknown`：使用本目录 `testdata/` 下从
  `s2-70-unlocked-equipped/frame-0001.png` 裁出的详情（800,250）–
  （844,294）与列表（139,193）–（171,225）头像，断言
  `AgentID == 0` 且证据记录分数。两张裁剪只包含头像像素，不含账号
  或整帧信息。
