# Plex Go 库评估

评估日期为 2026-12-16。初评基于公开的 Go 模块与源码。接入后已用本地 Plex 验证增量同步。

| 项目 | 版本与许可 | 优点 | 与当前需求的差异 |
| --- | --- | --- | --- |
| [jrudio/go-plex-client](https://github.com/jrudio/go-plex-client) | v2.0.0，Apache-2.0 | 账号授权、PMS、搜索、观看状态、WebSocket | 服务器发现过滤要求 provides 精确等于 server，默认客户端标识固定。现有账户与共享服务器隔离、连接身份核验、重定向策略需要单独适配和测试 |
| [LukasParke/plexgo](https://github.com/LukasParke/plexgo) | v0.30.3，MIT | 由 OpenAPI 生成，覆盖 PMS 和 plex.tv 多种接口，允许自定义 HTTP 客户端 | 生成代码较大，项目声明处于 beta。需要逐项验证响应模型、分页、实际传输行为及版本兼容 |
| [cplieger/plexapi](https://github.com/cplieger/plexapi) | v3.0.1，Apache-2.0 | 服务器令牌保护、禁止重定向、有限重试、按更新时间读取 | 需要自行提供令牌。当前 Item 类型没有覆盖列表详情需要的摘要、海报、评分和演职员。仍需适配四位码、服务器发现及本项目会话边界 |

这些是接口库，不是带独立 SQLite、Kodi 会话与本地媒体代理的完整后端。项目已固定引入 `plexapi/v3 v3.0.1`，使用它的按更新时间分页迭代器读取电影和单集变更，并使用 FlexInt、FlexInt64 和 FlexBool 兼容不同的 JSON 字段类型。通过 WithHTTPClient 传入自有客户端，库默认的重试策略不生效。调用前仍由本项目发现服务器并匿名核对身份，只向核对成功的服务器发送其专用令牌。剧名和季的更新查询由本项目处理，完成后定期全量核对删除。登录、发现、媒体详情和播放仍使用已通过真实 Plex 测试的实现。依赖的许可证通知随安装包附带。共享服务器和 Kodi 实机仍需继续验证。不要默认使用其他应用的客户端标识或凭据。
