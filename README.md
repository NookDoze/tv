# live-allinone (Go)

轻量级直播源聚合与解析服务，纯 Go 标准库实现（零外部依赖，最终镜像约 15MB，运行内存 < 10MB），兼容原有 M3U 订阅与单房间路径。

## 支持平台与接口

| 路径 | 说明 |
| --- | --- |
| `GET /huyayqk.m3u` | 虎牙一起看 M3U 列表（3 分钟内存缓存） |
| `GET /huya/{room_id}` | 虎牙直播间解析（默认 `ratio=0` 原画，`huya_pc_exe` 签名 + 匿名 UID；拦截 UA 自动走 `HYSDK` 流式反代） |
| `GET /douyuyqk.m3u` | 斗鱼一起看 M3U 列表（3 分钟内存缓存） |
| `GET /douyu/{room_id}` | 斗鱼直播间解析（默认 `rate=0` 原画，支持热读取登录 Cookie 解锁原画） |
| `GET /bililive.m3u` | B 站热门分区直播 M3U 列表（3 分钟内存缓存） |
| `GET /bilibili/{room_id}` | B 站直播间解析（默认 `qn=10000` 最高画质，同时兼容 `/bili/{room_id}`） |
| `GET /tv.m3u` | IPTV 4K / 央视 / 卫视精选列表（每 30 分钟自动并发测活，剔除死链并按延迟排序，自带 EPG） |
| `GET /tv-ipv6.m3u` | IPTV IPv6 高清源列表（适合家庭 IPv6 网络设备直连） |
| `GET /healthz` | 健康检查 |

### 常用查询参数
- 虎牙：`?cdn=al|tx|hs`、`?media=flv|hls`、`?ratio=0|2000|500`、`?type=json`、`?proxy=1`
- 斗鱼：`?rate=0|3|2`、`?cdn=...`、`?type=json`、`?proxy=1`
- B 站：`?qn=10000`、`?media=flv|hls`、`?type=json`、`?proxy=1`

## 快速部署

```bash
# 1. 如需解锁斗鱼原画（未登录会被斗鱼锁死 550kbps），创建 Cookie 文件（留空则匿名）
touch douyu_cookie.txt
chmod 600 douyu_cookie.txt
# 将浏览器登录 douyu.com 后的 Cookie 粘贴进 douyu_cookie.txt（热读取，后续更新无需重启容器）

# 2. 构建并启动
docker compose up -d --build
```

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `LISTEN_PORT` | `35455` | 监听端口 |
| `HUYA_DEFAULT_CDN` | `AL` | 虎牙默认 CDN（`AL` / `TX` / `HS`） |
| `AUTO_PROXY_BLOCKED_UA` | `true` | 检测到 `Lavf`/`ffmpeg`/`curl` 等易被虎牙断流的 UA 时自动流式反代 |
| `DOUYU_COOKIE_FILE` | `/app/douyu_cookie.txt` | 斗鱼 Cookie 文件路径（热读取） |
| `DOUYU_DEFAULT_RATE` | `0` | 斗鱼默认清晰度（`0` 为原画） |
| `IPTV_SOURCES` | 内置双源 | 自定义上游 IPTV M3U 列表（逗号分隔） |
