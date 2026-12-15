# PlexBridge for Kodi

PlexBridge is an independent Plex client add-on for Kodi, currently in the design stage. It is not affiliated with Plex or Team Kodi.

PlexBridge 是一款面向 Kodi 用户的第三方 Plex 客户端插件。目前处于设计阶段，尚无可安装版本。

## 首版目标

支持 Plex OAuth 登录。用户可以通过自己的 Plex 账号授权插件访问媒体库。

## 待验证的技术方案

计划探索用 Go 将媒体资料同步到独立的 SQLite 数据库，由 Python 插件提供浏览和播放入口，利用 Kodi 皮肤展示媒体，并调用 Kodi 原生播放器。首个测试环境为运行 Kodi 22 的 CoreELEC 设备。

## 本地配置

请勿提交真实服务器地址、账号凭据、运行日志或媒体缓存。
