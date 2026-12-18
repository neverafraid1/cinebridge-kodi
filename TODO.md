# CineBridge 待办事项（Post-v0.4.12）

记录日期：2026-12-18（基线版本：`v0.4.12` / `5ea4f9a`）

当前策略：**先基于 `v0.4.12` 进行真机日常使用与稳定性观察，暂停纯结构性重构；以下事项留待下一版本迭代时一并处理。**

---

## 1. ~~[P2] 合并 `outbox` 入队与本地观看状态更新为单事务~~（已在 `v0.4.14` 完成）

- **完成说明**：已新增单事务 `QueueAndUpdateWatchState` 与 `AckOrAdvanceWatchState`，修复 `excluded.seq >= outbox.seq` 同序号重试幂等，并加入 `priorityGate` 播放期/前台交互期后台写库礼让与心跳分级容错。

---

## 2. [P3] `cmd/cinebridge/playback.go` 同包按职责拆分（按需顺手做）

- **涉及文件**：`cmd/cinebridge/playback.go`（约 1,554 行）
- **触发时机**：下次修改播放链路或接入新数据源（如 Emby 播放能力）时顺手拆分，不单独为此发版。
- **拆分边界（保持 `package main` 同包，不跨包搬迁）**：
  - `playback.go`：播放会话表、生命周期（`activate` / `retireStopped` / `abortPrepared`）、`play_options` / `play_prepare` / `play_abort` / `play_event` / `watch_mark` / `rating_set`
  - `playback_http.go`：本地回环 `/play/`、`/subtitle/`、`/image/` 代理与 302/307 跳转缓存
  - `playback_detail.go`：`detail_local` / `detail_enrich` / `detail_bundle` 与 `saveCreditsAsync`
  - `playback_progress.go`：`enqueueProgressSync` / `flushProgress` 后台异步同步逻辑

---

## 3. 真机日常使用观察项（`v0.4.12` 稳定期）

- [ ] **连播与片尾浮层时序**：CoreELEC 实机在慢网络 / 302 直链下，片尾自动连播、浮层手动点“下一集”与取消播放时，`pb.play_queue` 的 `peek -> onAVStarted commit` 是否始终准确。
- [ ] **退出与待机进度落盘**：播放途中直接退出 Kodi、遥控器关机/CEC 待机后，重新进入时的本地续播点及 Plex 远端观看进度是否一致。
- [ ] **GitHub Actions 运行器维护**：后续按上游 Action 发布节奏升级 `.github/workflows/ci.yml` 中的 `checkout` / `setup-go` / `setup-python` / `setup-zig` 版本号，消除 GitHub Runner 的 Node.js 20 弃用提示。
