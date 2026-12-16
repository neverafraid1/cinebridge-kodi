"""Interface text for Chinese and English Kodi installations."""
import xbmc

_EN = {
    "本机存储读写失败。": "Local storage error.",
    "后端连续退出，已停止自动重启。": "Backend exited repeatedly. Automatic restart stopped.",
    "无法更新海报预下载状态。": "Could not update poster preloading.",
    "后端繁忙，请稍后重试。": "Backend busy. Try again later.",
    "获取媒体详情失败。": "Failed to load media details.",
    "更新观看状态失败。": "Failed to update watched status.",
    "获取播放队列失败。": "Failed to load the play queue.",
    "播放队列分页异常。": "Invalid play queue pagination.",
    "获取播放信息失败。": "Failed to load playback details.",
    "准备播放失败。": "Could not prepare playback.",
    "插件请求或响应格式异常。": "Invalid plugin request or response.",

    "请先登录并选择服务器。": "Sign in and choose a server first.",
    "无法读取同步设置，请检查连接。": "Cannot load sync settings. Check your connection.",
    "全部媒体库（包括以后新增的库）": "All libraries, including future additions",
    "指定媒体库": "Selected libraries", "仅在线浏览": "Browse online only",
    "电影": "Movies", "剧集": "TV shows", "同步范围": "Library sync",
    "选择要同步的媒体库": "Select libraries to sync",
    "请至少选择一个库，或使用仅在线浏览。": "Select a library or choose online browsing only.",
    "未保存，请重新打开同步设置。": "Changes not saved. Reopen library sync settings.",
    "同步范围已保存。": "Library sync settings saved.",
    "进度已变化或正在播放，请稍后重新选择。": "Progress changed or playback is active. Review it again later.",
    "重置损坏的授权文件并重新登录？": "Reset the damaged sign-in file and sign in again?",
    "重置损坏的授权文件": "Reset damaged sign-in file",
    "  ·  上次使用": "  ·  last used", "  ·  离线": "  ·  offline",
    "Plex 上的进度  ": "Plex progress  ", "本机记录的进度  ": "Local progress  ",
    "本轮已处理 {lists} 个列表、{items} 个条目": "This run: {lists} lists, {items} items",
    "上一页": "Previous page", "下一页": "Next page", "选择播放位置": "Choose where to start",
    "从上次位置继续播放": "Resume from the last position", "从头播放": "Play from the beginning",
    "全部": "All", "全部类型": "All genres", "按类型筛选": "Filter by genre", "冲突": "Conflict", "切换服务器": "Switch server", "合集": "Collections", "播放列表": "Playlists",
    "刷新同步状态": "Refresh sync status", "刷新服务器列表": "Refresh server list",
    "实时连接已建立": "Live updates connected", "实时连接未建立": "Live updates disconnected",
    "本轮同步失败，可手动重试": "Sync failed. You can retry manually.", "同步完成": "Sync complete",
    "同步状态": "Sync status", "同步状态未知": "Sync status unknown", "尚未开始": "Not started",
    "已观看": "Watched", "年份": "Year", "当前账号没有可见的媒体库。": "No visible libraries for this account.",
    "待发送": "Pending", "待处理的观看进度": "Pending watch progress",
    "授权失败，请检查网络。": "Sign-in failed. Check your connection.",
    "授权已失效，请退出后重新登录。": "Authorization expired. Sign out and sign in again.",
    "授权码已过期，请重试。": "The link code expired. Try again.", "排序": "Sort", "搜索标题": "Search titles",
    "搜索所有媒体库": "Search all libraries", "搜索结果": "Search results",
    "设置评分": "Set rating", "清除评分": "Clear rating", "评分已保存，本地缓存稍后更新。": "Rating saved; the local cache will update later.", "无法保存评分。": "Could not save rating.",
    "播放本季": "Play this season", "从本集连续播放": "Play from this episode", "播放整个列表": "Play this playlist",
    "正在准备播放队列…": "Preparing the play queue…", "播放队列过长，请缩小范围。": "The play queue is too large.", "播放队列为空。": "The play queue is empty.",
    "无法保存授权。": "Could not save authorization.", "无法启动 PlexBridge 或请求超时。": "PlexBridge could not start or the request timed out.",
    "无法读取 Plex 上的进度，请检查网络。": "Could not read Plex progress. Check your connection.",
    "无法连接 Plex，请检查网络。": "Could not connect to Plex. Check your connection.",
    "无法连接所选服务器，请重新选择。": "Could not connect to that server. Choose another.",
    "显示媒体详情": "Show media details", "最近添加": "Recently added", "最近新增": "Recently added", "未观看": "Unwatched",
    "标为已观看": "Mark watched", "标为未观看": "Mark unwatched", "标题": "Title", "正在同步": "Syncing",
    "正在获取 Plex 授权码…": "Getting a Plex link code…", "此项目没有可直接播放的单文件版本。": "No single-file version can be directly played.",
    "没有待处理的观看进度。": "No pending watch progress.", "没有更多项目。": "No more items.",
    "清除搜索与筛选": "Clear search and filters", "清除本机授权、服务器选择、媒体缓存和待发送的观看进度？": "Remove local authorization, server selection, media cache, and pending watch progress?",
    "登录 Plex": "Sign in to Plex", "筛选": "Filter", "继续观看": "Continue watching", "评分": "Rating",
    "退出登录": "Sign out", "选择 Plex 服务器": "Choose a Plex server", "选择版本": "Choose a version",
    "选择观看进度": "Choose watch progress", "部分观看状态暂未更新。": "Some watch states could not be refreshed.",
    "重新同步当前服务器": "Resync this server", "重试": "Retry", "默认": "Default",
    "请用手机打开 plex.tv/link[CR]输入授权码    [B]{code}[/B]": "Open plex.tv/link on your phone[CR]Enter the code    [B]{code}[/B]",
    "观看进度存在冲突，已保留本机记录": "Watch progress conflicts. The local record was kept.",
}


def tr(text):
    try:
        language = xbmc.getLanguage(xbmc.ISO_639_1).lower()
    except (AttributeError, RuntimeError):
        language = "zh"
    return text if language.startswith("zh") else _EN.get(text, text)
