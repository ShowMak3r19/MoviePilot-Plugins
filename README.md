# MoviePilot-Plugins

本仓库同时维护：
1. **MoviePilot-Neo-Go（Plugin API v1 原生 Go 插件源）**：位于 `plugins.go/` 与根目录 `registry.json`；
2. **MoviePilot V2 / V3 Python 插件**：保留原 `plugins.v2/`、`plugins.v3/` 与 `package.v2.json` / `package.v3.json` 向下兼容。

---

## 一、MoviePilot-Neo-Go 插件源配置

在 MoviePilot-Neo-Go 网页端进入 **插件 → 插件商店 → 插件源管理**，添加自定义插件源：

```text
https://raw.githubusercontent.com/ShowMak3r19/MoviePilot-Plugins/main/registry.json
```

### 已适配 Go 插件列表（共 13 款，全部通过 `mp-neo plugin validate` 一致性验收）

| 插件 ID | 中文名 | 核心功能 | 原 Python 上游仓库 |
|---|---|---|---|
| `SaDiscoverSub` | 神医媒体订阅请求 | 接 Emby `library.subscribe` Webhook，豆瓣转 TMDB、季号解析、媒体库查重与自动建订 | [sjtuross/MoviePilot-Plugins](https://github.com/sjtuross/MoviePilot-Plugins) |
| `DoubanSync` | 豆瓣想看 | 定时同步豆瓣用户想看 RSS，经 TMDB 匹配与媒体库查重后自动添加订阅 | [jxxghp/MoviePilot-Plugins](https://github.com/jxxghp/MoviePilot-Plugins) |
| `MediaServerMsgAI` | 媒体库服务器通知AI版 | 接 Emby Webhook，融合 TMDB 元数据与 15 秒剧集连续集号聚合推送清爽通知 | [jxxghp/MoviePilot-Plugins](https://github.com/jxxghp/MoviePilot-Plugins) |
| `SubscribeAssistantMod` | 订阅助手魔改版 | 未开播剧集自动暂停/开播自动恢复、下载中自动挂起防重复 | [InfinityPacer/MoviePilot-Plugins](https://github.com/InfinityPacer/MoviePilot-Plugins) |
| `FFprobeNamingSupplement` | ffprobe命名补充 | 监听 `transfer.complete` + 游标补拉，用内置 `ffprobe` 补全分辨率/HDR/音视频编码标签并局部刷新 Emby | [DDS-Derek/MoviePilot-Plugins](https://github.com/DDS-Derek/MoviePilot-Plugins) |
| `ImdbSource` | IMDb源与探索 | 聚合 IMDb 热门电影/剧集及自定义兴趣分类榜单缓存 | [wumode/MoviePilot-Plugins](https://github.com/wumode/MoviePilot-Plugins) |
| `AutoSignIn` | 站点自动签到 | 从本地 CookieCloud 自动解密同步站点 Cookie，支持多站签到、M-Team API 保活与登录保活 | [thsrite/MoviePilot-Plugins](https://github.com/thsrite/MoviePilot-Plugins) |
| `GroupChatZone` | 群聊区 | 从本地 CookieCloud 取 Cookie 执行群聊区喊话（如青蛙求上传）及每日福利领取 | [KoWming/MoviePilot-Plugins](https://github.com/KoWming/MoviePilot-Plugins) |
| `HanHanRescueSeeding` | 憨憨保种区 | 扫描憨憨低做种数保种区，自动推送至 qBittorrent / Transmission 强制保种 | [Seed680/MoviePilot-Plugins](https://github.com/Seed680/MoviePilot-Plugins) |
| `IYUUAutoSeed` | IYUU自动辅种 | 对接新版 `2025.iyuu.cn` API，批量查询下载器 info_hash 并执行跳过校验自动辅种 | [jxxghp/MoviePilot-Plugins](https://github.com/jxxghp/MoviePilot-Plugins) |
| `TorrentTransfer` | 自动转移做种 | 按标签筛选 QB 保种任务，读取 `/BT_backup` 种子自动转移至 TR 继续做种 | [jxxghp/MoviePilot-Plugins](https://github.com/jxxghp/MoviePilot-Plugins) |
| `RemoveLink` | 清理媒体文件 | 维护本地硬链接 inode 索引，删除任一侧文件时延迟清理同 inode 硬链、刮削伴生文件与种子 | [DzAvril/MoviePilot-Plugins](https://github.com/DzAvril/MoviePilot-Plugins) |
| `SiteRefresh` | 站点自动更新 | 定时检测站点 Cookie 有效性，失效时登录（支持 FlareSolverr）并加密写回本地 CookieCloud | [thsrite/MoviePilot-Plugins](https://github.com/thsrite/MoviePilot-Plugins) |

### Webhook 接入地址说明（Go 版）
- **神医媒体订阅请求 (`library.subscribe`)**：
  `http://<MP地址>:<端口>/api/v1/plugin/proxy/SaDiscoverSub/webhook?token=<API_TOKEN>`
- **媒体库服务器通知AI版 (`library.new`, `playback.*`, `user.authenticated` 等)**：
  `http://<MP地址>:<端口>/api/v1/plugin/proxy/MediaServerMsgAI/webhook?token=<API_TOKEN>`

---

## 二、旧版 V2 / V3 Python 插件（保留兼容）

`plugins.v2/sadiscoversub` 与 `plugins.v3/sadiscoversub` 保持原样不变，继续支持旧版 Python MoviePilot。
