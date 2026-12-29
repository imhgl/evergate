# 开发计划与验收

> 本文件只保存活动任务、最近关闭卡和归档索引。已完成工作的正文与证据保存在 [归档目录](./docs/archive/README.md)；当前交接见 [HANDOFF.md](./docs/ai/HANDOFF.md)。

## 状态枚举

- `planned`：已建卡，未开始。
- `in-progress`：执行中。
- `blocked`：受阻，最新进度行写明原因或绕行。
- `done`：验收满足且有验证证据。
- `canceled`：取消，最新进度行写明原因。

## 里程碑

当前产品版本为 v0.19.2。P0–P19 的里程碑结论和逐任务证据保留在 [历史里程碑](./docs/archive/milestones.md)；它不再作为默认上下文。

进度行格式固定为 `YYYY-MM-DD 计划|执行|验证|交付 结果`；已有进度行不重写，新证据只追加。

## 任务清单

### 执行中

#### T228: 发布 v0.20.0

- 目标：合并 T223 与 T224–T227 到 `main`，按 0.x 新增功能规则以 MINOR 发布正式版 `v0.20.0`（GitHub Latest + npm 五包 `latest`）
- 验收标准：
  - [ ] `CHANGELOG.md` 新增精确 `## v0.20.0` 段，`openapi.yaml` 同步 0.20.0，`RISK.md` 复查日期已更新
  - [ ] 本地门禁（`release-gate`、脚本测试、`check-project-docs`、`check-gofmt`、`go vet`、`actionlint`、跨平台编译）全绿
  - [ ] `main` CI 全绿，annotated tag `v0.20.0` 指向 `main`，Release workflow 全绿且不等待 macOS runner
  - [ ] GitHub Release 只含 `evergate_0.20.0_windows_x64.exe`、`evergate_0.20.0_linux_x64.tar.gz` 与 `checksums.txt`，下载重算 SHA-256 一致
  - [ ] npm 五包版本与 `latest` 均为 `0.20.0`，`@heguoliang/evergate-updates` tarball integrity 一致且不含 macOS 系统文件
  - [ ] Action URL、资产大小与 SHA-256、npm dist-tags 回写任务卡并归档
- 边界：不移动既有 tag；不停止/重启/覆盖本机 `8787` 生产实例；不发布 macOS 系统包
- 阻塞项：无；类型：发布；重启条件：不适用；复查日期：2026-12-29
- 状态：in-progress
- 进度：
  - 2026-12-29 计划 按用户确认执行 MINOR 发版 `v0.20.0`，合并特性分支到 `main` 后走完整门禁与 tag 发布

### 待执行（自上而下即执行顺序）

### 最近完成 / 已取消（新在上）

> 已关闭卡按批次整卡迁入 [归档目录](./docs/archive/README.md)。

## 归档索引

- [归档说明与已有批次](./docs/archive/README.md)
- [P9–P12 任务卡](./docs/archive/P9-P12.md) · [P13–P16](./docs/archive/P13-P16.md) · [P17–P19](./docs/archive/P17-P19.md) · [P3 人工复验](./docs/archive/P3-retrospectives.md)
- [P0–P19 历史里程碑原文](./docs/archive/milestones.md)
- [T48 原卡](./docs/archive/T48.md)（由 T215 取代）
- [T216 关闭卡](./docs/archive/T216.md) · [T220 发布关闭卡](./docs/archive/T220.md)
- [T221 CommandCode 会话头与 Responses 兼容关闭卡](./docs/archive/T221.md)
- [T222 发布 v0.19.2 关闭卡](./docs/archive/T222.md)
- [T223 托盘单开、已有窗口聚焦与更新后原页刷新关闭卡](./docs/archive/T223.md)
- [T224 热路径可靠性、配额结算与用量聚合核心缺陷修复关闭卡](./docs/archive/T224.md)
- [T225 流式骨架收口、SQLite 性能与安全边界加固关闭卡](./docs/archive/T225.md)
- [T226 渠道冷启动提效与多协议配置体验升级关闭卡](./docs/archive/T226.md)
- [T227 模型路由聚合、客户端接入向导与运维排障闭环关闭卡](./docs/archive/T227.md)

## 复核入口

- 交接状态：[HANDOFF.md](./docs/ai/HANDOFF.md)
- 决策理由：[DECISIONS.md](./docs/ai/DECISIONS.md)
- 模块与数据：[MODULE_DATA_MAP.md](./docs/ai/MODULE_DATA_MAP.md)
- 工作约定：[AGENTS.md](./AGENTS.md)
