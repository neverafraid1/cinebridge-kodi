# CineBridge 待办事项（Post-v0.4.12）

记录日期：2026-12-18（基线版本：`v0.4.12` / `5ea4f9a`）

当前策略：**先基于 `v0.4.12` 进行真机日常使用与稳定性观察，暂停纯结构性重构；以下事项留待下一版本迭代时一并处理。**

---

## 1. [P2] 合并 `outbox` 入队与本地观看状态更新为单事务

- **涉及文件**：
  - `cmd/cinebridge/playback.go`（`play_event` 本地持久化段，约 `L1481-L1508`）
  - `internal/store/store.go`（`Queue` 约 `L726-L752`，`UpdateWatchState` 约 `L995-L1085`）
- **问题根因**：
  - 目前 `p.db.Queue()` 与 `p.db.UpdateWatchState()` 是两次独立的 SQLite 写事务。
  - 若 `Queue()` 已提交（`outbox.seq` 已更新为 `N`），而紧随其后的 `UpdateWatchState()` 超时或报错，`play_event` 会返回 `storage_error`，且不会更新内存中的 `ps.lastSeq` 或启动 `enqueueProgressSync`。
  - 当 Python 端携带同一 `seq = N` 重试 `stopped` 时，`Queue()` 中的 `ON CONFLICT(id) DO UPDATE ... WHERE excluded.seq > outbox.seq` 因 `N > N` 不成立导致 `RETURNING` 返回 `sql.ErrNoRows`，使当次会话内的同序号重试持续报 `storage_error`（虽有后台周期 `recoverPending` / 下次启动兜底不丢数据，但当次立即同步与本地缓存刷新会延后）。
- **修改方案**：
  - 在 `internal/store/store.go` 中抽取出 `updateWatchStateTx(ctx, tx, ...)`，新增单事务方法（如 `QueueWatchProgress`），在同一个 `sql.Tx` 内原子完成 `outbox` 写入与 `items` / `item_meta` 观看状态更新（事务 `Commit()` 成功后调用 `markWatchTouched`）。
  - 顺带收益：每次播放进度上报的 SQLite 写事务从 2 次降为 1 次。
  - 补充回归单测：验证单事务回滚及同 `(session, state, seq)` 重试幂等性。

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
