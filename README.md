# PlexBridge for Kodi

PlexBridge is an independent Plex client add-on for Kodi, currently an early preview. It is not affiliated with Plex or Team Kodi.

PlexBridge 是一款面向 Kodi 用户的第三方 Plex 客户端插件。目前提供 Linux ARM64 预览，支持电影和剧集浏览、单文件直放和媒体库同步。已在开发机 Kodi 20 和一台 CoreELEC 22 RC2 设备上进行基本验证。

## 首版目标

在 Kodi 选择「登录 Plex」，用手机打开 https://plex.tv/link 输入电视上的四位短码。授权信息保存在当前 Kodi 配置文件的插件数据目录 session.json 中。请勿分享此文件。

预览目标为 Kodi 20 或更新版本，Linux ARM64。实际兼容性尚待设备测试。本地构建需要 Go 1.27.5 和 Python 3。在仓库根目录运行 `python3 package.py` 生成 `dist/plexbridge-linux-arm64.zip`。

Kodi 后台服务会启动并维持 Go 进程，前台插件通过本机 Unix 套接字发送请求。Kodi 退出时会停止后端。首次启动服务可能需要几秒钟。

为给低功耗设备上的 Kodi 留出资源，插件默认将 Go 代码的并行执行限制在最多两个逻辑 CPU 上，已有的 `GOMAXPROCS` 环境变量优先。后端并发处理最多 4 个普通请求，播放准备和进度回传各有 1 个独立名额。图片同时最多从 Plex 读取 3 张。遇到明确的过载拒绝时，前台最多再试 3 次。网络超时不会自动重发写操作。

SQLite 使用 WAL 模式、单写连接和最多 4 个只读连接。后台同步按单任务执行。Kodi 播放事件交给一个后台线程按顺序发送，连续跳转会合并。切换服务器时先验证目标服务器，成功后取消旧会话请求并撤销旧的播放和图片地址。

## 插件仓库

仓库地址为 `https://neverafraid1.github.io/plexbridge-kodi/`。在 Kodi 文件管理器添加此地址后，进入「插件 → 从 ZIP 文件安装」，选择 `repository.plexbridge-1.0.0.zip`，再通过「从仓库安装 → PlexBridge Repository」安装 PlexBridge。首次安装第三方仓库需要按 Kodi 提示允许未知来源。仓库目前处于预览阶段，仅提供 Linux ARM64 包；Kodi 的 Linux 平台标签不能区分所有 CPU 架构，其他设备不要安装此包。

正式发布前提高插件版本并提交源码，然后运行 `python3 publish_repository.py`：脚本构建插件和仓库，将发布文件推送到 `gh-pages` 分支，由 GitHub Pages 提供下载。普通代码推送不会发布调试版。Kodi 会按仓库设置检查更新；发布脚本会拒绝相同或更低的版本号。

本地调试继续使用 `python3 package.py` 生成 ZIP，不依赖 GitHub Pages。运行 `python3 repository_build.py` 可由该 ZIP 生成 `dist/repository-site/`，用于检查发布内容；公开地址只有在 GitHub Pages 启用且工作流成功后才可使用。

## 技术架构

PlexBridge uses a Go backend, a thin Python add-on for Kodi, and a separate SQLite database. Kodi handles playback and renders the interface through the active skin.

| 组件 | 职责 |
| --- | --- |
| Go 后端 | 处理 Plex 授权、媒体库同步、本地查询、播放地址解析和观看进度回传 |
| Python 插件 | 对接 Kodi 插件接口，将查询结果转换为媒体列表，发起播放并转发播放器事件 |
| 独立 SQLite 数据库 | 保存媒体资料、Plex 条目标识和同步状态，由 Go 后端管理 |
| Kodi | 使用当前皮肤展示列表，负责视频解码、音频输出和字幕渲染 |

在 Kodi 的 **PlexBridge → 设置 → 媒体库 → 同步范围** 或插件首页的 **同步范围** 中，可选择全部媒体库（包括将来新增的库）、指定媒体库（多选）或仅在线浏览。设置按登录会话和服务器分别保存。首次选择新服务器会提示设置，取消后仅在线浏览。已有服务器升级后沿用全部同步。未选中的库仍可在线访问，已有缓存会保留，但不再用于浏览。

后台按选定范围以电影、剧集、季和集为单位同步到插件自己的 SQLite。同步期间仍可在线浏览，已完成的列表通过本地数据库读取，并在使用前核对当前媒体库访问权限。浏览时按登录会话缓存服务器列表两分钟，手动刷新或切换服务器会重新发现。若无法核实缓存条目是否仍可访问，会重新向 Plex 请求当前页。后台按更新时间增量更新，并定期完整核对删除。电影和单集的变更遍历使用开源 `plexapi` Go 库。插件不写入 Kodi 的媒体数据库。

服务器首页提供跨媒体库的「继续观看」「最近新增」、搜索和视频播放列表浏览。电影、剧集、季和集支持分页，翻页时可返回上一页；电影和剧集库还支持浏览 Plex 合集、按标题搜索、排序及按类型和观看状态筛选。

用户可选择「播放本季」「从本集连续播放」或「播放整个列表」，将条目交给 Kodi 原生视频播放队列，跨页收集条目并保留播放列表顺序；跨季连续播放暂不支持。插件不修改 Kodi 的自动连播设置或 Plex 播放列表。队列功能目前只经模拟测试，尚未实播验证。

媒体列表和详情可向 Kodi 皮肤提供海报、背景、剧情、评分、演职员、剧集观看数量，以及单版本媒体的分辨率、视频和音频编码信息。已有缓存中的格式信息会随后台同步更新。

电影、剧集及单集的右键菜单提供个人评分设置和清除入口；这会按选择修改 Plex 上的个人评分。评分写入目前经过接口和缓存测试，尚未修改真实账号评分做验证。

目前支持单文件直放、多版本选择、Kodi 音轨和内封字幕选择，以及 SRT、ASS、SSA、WebVTT 外挂字幕。播放流、字幕和图片经本机回环地址转发，服务器令牌不放入 Kodi 播放地址。本项目不支持转码；多段文件拼接暂不支持，直放可用性取决于 Plex、网络、设备和媒体格式。

播放器事件会回传观看位置。断网时待发送进度保存在独立数据库，检测到服务器状态已变化时保留本机记录，并提供冲突处理入口。授权、缓存和待处理记录位于当前 Kodi 用户配置目录，退出登录会清除当前账号的记录。

本地 Plex 的授权、库浏览、图片、字幕和单文件分段读取已在开发机测试。开发机 Kodi 20 和 CoreELEC 22 RC2 ARM64 均已验证电影、剧集、季、集、分页、媒体详情接口、单文件直放、暂停、继续、续播和取消续播；真实多轨样本已验证音轨切换及字幕启用，跳转后的进度也确认写回 Plex。CoreELEC 22 还验证了从指定剧集建立整季队列、片尾自动续集、手动切集和同步范围设置。画面呈现和声音输出尚未经人目视、试听，遥控器操作、多设备冲突及更多媒体格式仍需验证。后端进程异常退出后，Kodi 后台服务在开发机上成功重启并重新进入媒体库。

首个目标验证环境为运行 Kodi 22 的 CoreELEC 设备。其他平台的支持情况将在实测后列出。

## 设计参考

- [PM4K](https://github.com/pannal/plex-for-kodi) 的登录、播放控制和 CoreELEC 适配。
- [PlexKodiConnect](https://github.com/croneter/PlexKodiConnect) 的增量同步和观看状态管理。

## 本地配置

请勿提交真实服务器地址、账号凭据、运行日志或媒体缓存。
