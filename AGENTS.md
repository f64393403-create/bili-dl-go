# AGENTS.md — bili-dl (Go Edition) 项目记忆

## 1. 技术栈与核心约束

- **语言**：Go 1.22+（实测 Go 1.24）
- **外部 Go 模块依赖**：**零**（`go.mod` 无任何第三方 `require`，TOML 解析、CLI 参数解析、ANSI/Windows VT 终端控制均基于标准库实现）
- **外部运行时程序**：`yt-dlp` 与 `ffmpeg` 支持**自动按需拉取与托管缓存**（优先复用托管目录或系统 `PATH`；缺失时首次运行自动下载独立运行版并校验 SHA-256，可通过 `--update-deps` 更新；若离线且无法获取 `yt-dlp` 则报错退出 1，`ffmpeg` 不可用则打印警告并跳过音频提取/容器修复）
- **入口**：
  - `cmd/bili-dl/main.go` → 生成 CLI + `--gui` 原生二进制 `bili-dl` / `bili-dl.exe`
  - `cmd/bili-dl-gui/main.go` → 生成无控制台桌面窗口版二进制 `bili-dl-gui` / `bili-dl-gui.exe`（Windows 下配合 `-ldflags="-H=windowsgui"`）

## 2. 分层架构与依赖方向

```text
bili_dl_go/
├── cmd/
│   ├── bili-dl/main.go               # CLI 入口：os.Exit(cli.Main(os.Args[1:]))（支持 --gui）
│   └── bili-dl-gui/main.go           # 桌面窗口 GUI 入口：os.Exit(webui.Main(os.Args[1:]))
├── internal/
│   ├── config/                       # 叶节点：纯常量与共享 Message 结构
│   ├── paths/                        # 跨平台目录解析（Windows/macOS/Linux + XDG + ~/ 展开）
│   ├── settings/                     # 零依赖 TOML 解析、加载与保存（纯逻辑，无 ui）
│   ├── cookiesource/                 # Cookie 源自动发现、过滤与文本直导（纯逻辑，无 ui）
│   ├── cookiestore/                  # Cookie 校验、nav 在线探测与 EnsureCookie 编排（纯逻辑，无 ui）
│   ├── toolchain/                    # yt-dlp / ffmpeg 自动发现、首次按需下载与 SHA-256 校验（纯逻辑，无 ui）
│   ├── ffmpeg/                       # 零损失 MP4 混流、单趟音频提取与 +faststart 容器重封装（纯逻辑，无 ui）
│   ├── downloader/                   # 原生 Go WBI 解析、多云 CDN 竞速、HTTP/2 32 流分段下载与 yt-dlp 回退（纯逻辑，无 ui）
│   ├── ui/                           # stderr ANSI 彩色输出、NO_COLOR/TERM=dumb、Windows VT（仅被 cli 调用）
│   ├── webui/                        # 嵌入式桌面 Web UI 服务、SSE 实时进度与 Edge/Chrome App 启动器（无 ui 依赖）
│   └── cli/                          # CLI 展示与控制层：参数解析、配置合并、批量下载、REPL、--gui
└── testdata/sample_cookies_all.txt
```

- **单向依赖**：`config` 为叶节点；`ui` 仅被 `cli` 调用；所有领域模块返回 `*Result` + `[]config.Message`，由 `cli` 或 `webui` 展示层统一消费。

## 3. 核心工程不变量

1. **Cookie 隐私不变量**：同时支持 7 列 Netscape 格式与浏览器请求头 `key=value; ...` 格式（自动标准化为 Netscape 格式供 `yt-dlp` 消费）；7 列 Netscape 行按第 1 列域名精确匹配 `bilibili`，请求头行按 B 站特征 Cookie 名精确识别（杜绝其他站点因 value 含 `bilibili` 字样或非 B 站请求头泄漏），落盘前自动备份旧 `cookies_bilibili.txt`。
2. **foobar2000 音频容器标准化**：`a` 模式直下音频经 `ffmpeg.RepairAudioContainer`（`-c:a copy -movflags +faststart` + 临时文件 + 0.5 体积比阈值），`all` 模式经 `ffmpeg.ExtractAudio` 单趟直接输出 `-c:a copy -movflags +faststart`（临时文件原子替换，省去二次重封装）。
3. **产物优先与单趟下载**：`downloader` 通过 `--no-simulate --print-to-file` 单趟完成解析、下载/合并与路径捕获（消除双次进程冷启动与双倍 API 请求），自动启用并发分片与 10 MiB 分块或 `aria2c` 多连接加速（SOCKS 代理自动回退原生分块），并以落盘文件存在作为成功判据、`yt-dlp` 非零退出码降级为 `[警告]`。
4. **Windows CJK 文件名兼容**：Windows 下若 `yt-dlp` 输出非 UTF-8 本地代码页字节（如 CP936/GBK），`downloader` 通过 `MultiByteToWideChar(CP_ACP)` 转为 UTF-8，确保 `os.Stat` 与 Win32 UTF-16 落盘文件名严格一致。
5. **配置优先级**：`CLI 旗帜 > config.toml > 环境变量 (HTTPS_PROXY/HTTP_PROXY) > 默认值`；`config.toml` 中 `proxy = ""` 显式保留空串并阻断环境变量回退。
6. **托管工具链安全与 `--ffmpeg-location` 透传**：`toolchain` 下载的 `yt-dlp` 严格核对上游 `SHA2-256SUMS`，`ffmpeg` 核对固定版本 `.gz` 的 SHA-256 并流式解压、原子替换；当解析到 `ffmpeg` 路径时，`downloader.CommonArgs` 显式传递 `--ffmpeg-location` 确保 `yt-dlp` 合并 DASH 音视频流也能使用托管二进制。
7. **本地桌面 Web UI 安全与无黑框不变量**：`webui` 仅绑定 `127.0.0.1:0`，强制校验 `Host` 头、`HttpOnly; SameSite=Strict` 随机令牌 Cookie 及 `X-Bili-CSRF: 1` 请求头；Windows 下子进程均附带 `CREATE_NO_WINDOW` 避免黑框闪烁，窗口全部关闭且无活跃任务后自动优雅退出。

## 4. 常用命令

```bash
go vet ./...
gofmt -s -l cmd internal
go test -race -cover ./...
go build -trimpath -ldflags="-s -w" -o bili-dl ./cmd/bili-dl
make build-windows   # 生成 Windows x64: bili-dl.exe 与无黑框窗口版 bili-dl-gui.exe
```
