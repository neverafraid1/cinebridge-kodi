# PlexBridge for Kodi

PlexBridge is an independent Plex client add-on for Kodi, currently in the design stage. It is not affiliated with Plex or Team Kodi.

PlexBridge 是一款面向 Kodi 用户的第三方 Plex 客户端插件。目前处于设计阶段，尚无可安装版本。

## 首版目标

支持 Plex OAuth 登录。用户可以通过自己的 Plex 账号授权插件访问媒体库。

## 技术架构

PlexBridge uses a Go backend, a thin Python add-on for Kodi, and a separate SQLite database. Kodi handles playback and renders the interface through the active skin.

| 组件 | 职责 |
| --- | --- |
| Go 后端 | 处理 Plex 授权、媒体库同步、本地查询、播放地址解析和观看进度回传 |
| Python 插件 | 对接 Kodi 插件接口，将查询结果转换为媒体列表，发起播放并转发播放器事件 |
| 独立 SQLite 数据库 | 保存媒体资料、Plex 条目标识和同步状态，由 Go 后端管理 |
| Kodi | 使用当前皮肤展示列表，负责视频解码、音频输出和字幕渲染 |

浏览已同步的媒体时，插件通过 Go 后端查询本地数据。开始播放时，后端再向 Plex 获取播放信息。PlexBridge 不直接写入 Kodi 的媒体数据库。

首个验证环境为运行 Kodi 22 的 CoreELEC 设备。其他平台的支持情况将在实测后列出。

## 设计参考

- [PM4K](https://github.com/pannal/plex-for-kodi) 的登录、播放控制和 CoreELEC 适配。
- [PlexKodiConnect](https://github.com/croneter/PlexKodiConnect) 的增量同步和观看状态管理。

## 本地配置

请勿提交真实服务器地址、账号凭据、运行日志或媒体缓存。
