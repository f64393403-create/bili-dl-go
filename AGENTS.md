# AGENTS.md — bili-dl (Go Edition) 项目记忆

## 1. 技术栈与核心约束

- **语言**：Go 1.22+（实测 Go 1.24，`CGO_ENABLED=0` 纯标准库跨平台编译）
- **外部 Go 模块依赖**：**零**（`go.mod` 无任何第三方 `require`，TOML 解析、CLI 参数解析、WBI 签名、多云 CDN 竞速、HTTP/2 多流下载、SOCKS5 代理、Windows 原生 COM 文件夹选择器、ANSI/Windows VT 终端控制均基于标准库实现）
- **外部运行时程序**：仅可选依赖静态 `ffmpeg` 用于无损 MP4 混流与 M4A `+faststart` 重封装，支持**自动按需拉取与托管缓存**（优先复用托管目录或系统 `PATH`；缺失时首次运行自动下载独立静态版并校验 SHA-256，可通过 `--update-deps` 更新；若离线无法获取 `ffmpeg` 则自动回退渐进流并打印警告跳过混流/容器重封装，不阻塞核心下载）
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
│   ├── toolchain/                    # 静态 ffmpeg 自动发现、首次按需下载与 SHA-256 校验（纯逻辑，无 ui）
│   ├── ffmpeg/                       # 零损失 MP4 混流、单趟音频提取与 +faststart 容器重封装（纯逻辑，无 ui）
│   ├── downloader/                   # 纯原生 Go WBI/PGC 解析、多云 CDN 竞速与 HTTP/2 32 流分段下载（纯逻辑，无 ui）
│   ├── ui/                           # stderr ANSI 彩色输出、NO_COLOR/TERM=dumb、Windows VT（仅被 cli 调用）
│   ├── webui/                        # 嵌入式桌面 Web UI 服务、SSE 实时进度、原生文件夹选择器与 App 启动器（无 ui 依赖）
│   └── cli/                          # CLI 展示与控制层：参数解析、配置合并、批量并发下载、REPL、--gui
└── testdata/
```

- **单向依赖**：`config` 为叶节点；`ui` 仅被 `cli` 调用；所有领域模块返回 `*Result` + `[]config.Message`，由 `cli` 或 `webui` 展示层统一消费。

## 3. 核心工程不变量

1. **Cookie 隐私不变量**：同时支持 7 列 Netscape 格式与浏览器请求头 `key=value; ...` 格式（自动标准化为 7 列 Netscape `cookies_bilibili.txt`）；7 列 Netscape 行按第 1 列域名精确匹配 `bilibili`，请求头行按 B 站特征 Cookie 名精确识别（杜绝其他站点因 value 含 `bilibili` 字样或非 B 站请求头泄漏），落盘前自动备份旧 `cookies_bilibili.txt`。
2. **foobar2000 音频容器标准化**：`a` 与 `all` 模式产出的 M4A 均经 `ffmpeg.RemuxAudioToM4A` / `RepairAudioContainer` / `ExtractAudio` 执行 `-c:a copy -movflags +faststart`（临时文件原子替换 + 体积阈值校验），零重编码且即开即播。
3. **纯原生 Go 多流下载引擎**：`downloader` 纯标准库完成 `BV`/`av`/`?p=N`/`b23.tv`/`ep`/`ss` 解析与 WBI MD5 签名，两级并发优选 B 站多云 UPOS CDN 镜像节点，并通过 32 并发 HTTP/2 Range 流（2 MiB 分片 + `os.File.WriteAt` 直写 + 单分片自动镜像故障转移 + 原生 `http(s)://`/`socks5://` 代理）高速落盘。
4. **配置优先级**：`CLI 旗帜 > config.toml > 环境变量 (HTTPS_PROXY/HTTP_PROXY) > 默认值`；`config.toml` 中 `proxy = ""` 显式保留空串并阻断环境变量回退。
5. **托管静态 `ffmpeg` 安全校验**：`toolchain` 下载的固定版本 `ffmpeg` `.gz` 严格核对内置 SHA-256，流式解压并通过临时文件原子替换落盘。
6. **本地桌面 Web UI 安全、无黑框与原生文件夹选择器不变量**：`webui` 仅绑定 `127.0.0.1:0`，强制校验 `Host` 头、`HttpOnly; SameSite=Strict` 随机令牌 Cookie 及 `X-Bili-CSRF: 1` 请求头；Windows 下通过纯标准库 `ole32.dll`/`shell32.dll` 调用原生 `IFileOpenDialog` (`FOS_PICKFOLDERS`) 与 `SHBrowseForFolderW` 回退提供零延迟系统文件夹选择对话框，所有子进程附带 `CREATE_NO_WINDOW` 杜绝黑框闪烁，窗口全部关闭且无活跃任务后自动优雅退出。

## 4. 常用命令

```bash
go vet ./...
GOOS=windows GOARCH=amd64 go vet ./...
gofmt -s -l cmd internal
go test -race -cover ./...
go build -trimpath -ldflags="-s -w" -o bili-dl ./cmd/bili-dl
make build-windows   # 生成 Windows x64: bili-dl.exe 与无黑框窗口版 bili-dl-gui.exe
```
