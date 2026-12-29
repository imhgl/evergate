# Handoff

## 当前摘要

- 当前正式版为 `v0.19.2`，GitHub Latest 与 npm 五包 `latest` 均指向该版本；T216–T222 已关闭并归档。
- D-0011 已生效：macOS 用 `npm i -g @heguoliang/evergate` 安装、用 `npm i -g @heguoliang/evergate@latest` 升级；GitHub Release 不发布 macOS 系统包，`evergate-updates` 也只含 Windows/Linux 资产。
- 新 Release run [51490005154](https://github.com/imhgl/evergate/actions/runs/51490005154) 全绿，无 `macos-installer`；annotated tag `v0.19.2` 指向 main `7d33783`。
- GitHub Release 只有 Windows 安装器、Linux tar.gz 与 checksums；五个 npm 包均为 `0.19.2`/`latest`，含 `@heguoliang/evergate-darwin-arm64` 与 `@heguoliang/evergate-updates`。
- T221/T222 已完成并归档：Command Code 三种协议自动携带 `CommandCode-Session-Id`，Responses 兼容边界与 `x-cmd-zdr: 1` 已核对并随 `v0.19.2` 发布。
- T223 已完成并归档：托盘左键 500ms 去重；Windows 已有 EverGate 浏览器窗口优先聚焦；升级安装以 `--autostart` 启动新版本，原管理台页面版本一致后自动刷新。代码已在 main `cf6fe2e`，尚未随新版本发布。
- T224–T227 已在分支 `feat/t224-t227-reliability-and-ux-overhaul` 完成并归档：涵盖热路径可靠性/配额/用量聚合缺陷修复、四协议流式骨架与指标收口、SQLite 连接池与安全加固、渠道冷启动与多协议提效、模型路由聚合与只读模拟、常驻客户端接入向导与排障闭环。
- 当前执行顺序与验收见 [DEVELOP_PLAN.md](../../DEVELOP_PLAN.md)，实现约束见 [AGENTS.md](../../AGENTS.md)。

## 下一步

- 分支 `feat/t224-t227-reliability-and-ux-overhaul` 待复核合并至 `main` 并随下一正式版（MINOR）发布；macOS 用户升级只执行 `npm i -g @heguoliang/evergate@latest`。

## 阻塞

- 无。T216 原 macOS cgo/真机阻塞因 macOS 系统产物退出维护范围而解除，race 证据已由 main CI 补齐。

## 最后验证

- main CI [51300344793](https://github.com/imhgl/evergate/actions/runs/51300344793) 全绿；Release [51301645617](https://github.com/imhgl/evergate/actions/runs/51301645617) 的 gate-ci、create-release、release、windows-installer、verify-release 全成功。
- `node --test scripts/*.test.mjs` 16/16、actionlint、`node scripts/check-project-docs.mjs` 通过；Release 资产 SHA-256 与 checksums 一致。
- 五 npm 包均为 `0.19.2`/`latest`；更新包 tarball 重算 integrity 与 registry 一致，清单无 macOS 文件。
- `v0.19.2` tag 已指向 main `7d33783` 且未移动；本轮没有停止、重启或覆盖生产进程。最终只读观察 `8787` 监听 PID 为 `28120`，与任务开始时的 `15088` 不同，该变化发生在本轮命令之外。
- T221 本地验证：`go test -p 1 ./... -count=1`、`go vet ./...`、`make gofmt-check`、`make staticcheck`、`make govulncheck`（No vulnerabilities）、`make build`、前端 lint、45 unit + 50 文件/202 UI、format、build、`make audit-web`（0 vulnerabilities）通过；调度语句覆盖率 93.1%，relay 语句覆盖率 85.7%。
- T221 main CI [51483511944](https://github.com/imhgl/evergate/actions/runs/51483511944) 全绿；T222 发布准备 main CI [51488976261](https://github.com/imhgl/evergate/actions/runs/51488976261) 全绿。
- `v0.19.2` Release run [51490005154](https://github.com/imhgl/evergate/actions/runs/51490005154) 的 gate-ci、create-release、release、windows-installer、verify-release 全成功；公开资产 checksum、五 npm 包与更新包无 macOS 清单均已核验。
- T223 本地门禁通过；main CI [51496251941](https://github.com/imhgl/evergate/actions/runs/51496251941) 全绿：Quality（含 `go test -race`、前端、覆盖率）与 Security 成功。浏览器窗口聚焦是 Windows 标题匹配的最佳努力，不能保证切换所有浏览器的非活动标签页。
- T224–T227 本地全量验证（2026-12-29）：`check-gofmt`、`go vet ./...`、`go test -p 1 -count=1 ./...`（30 包全绿）、调度语句覆盖率 93.1%（≥90%）、relay 语句覆盖率 86.1%（≥81%）、`staticcheck` 0、`govulncheck` 0、`go build` 成功；前端 `prettier --check`、`eslint --max-warnings=0`、46/46 单元测试、52 文件/207 UI 测试、`tsc -b && vite build`、`npm audit --audit-level=high`（0 漏洞）与 `check-project-docs` 全通过。

## 工作区

- 分支 `feat/t224-t227-reliability-and-ux-overhaul`，T224–T227 已完成并归档，无活动卡。

## 最近日志

- 2026-12-29 交付 T224–T227：完成热路径可靠性与配额/用量修复、四协议流式骨架与 SQLite/CSRF 加固、渠道冷启动与多协议提效、模型路由模拟与排障闭环全量落地并通过前后端全部本地门禁。
- 2026-12-24 交付 T223：托盘单击去重、Windows 已有窗口聚焦、升级后原页刷新完成，main CI 全绿并归档；待随下一版本发布。
- 2026-12-24 交付 `v0.19.2`：CommandCode 会话头修复与 Responses 兼容边界正式发布，Release 全绿，五 npm 包与公开资产校验完成。
- 2026-12-24 交付 T221：CommandCode 三协议会话头、Responses 兼容边界与 ZDR 显式透传完成，main CI 全绿并归档；随后随 `v0.19.2` 发布。
- 2026-12-23 交付 `v0.19.1`：macOS 收敛为 npm-only，Release 全绿，五 npm 包与公开资产校验完成；T216/T220 归档。
