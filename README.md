# VideoDistance

[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-red.svg)](LICENSE)

> **视频版 `git diff` 本地桌面客户端** —— 专为跨版本视频差异分析打造。自动跨越片头偏移、多段删减与插片完成精准时序对齐，并定位画面内的局部修改（BD vs TV 作画修正、审片修改核对、局部擦除/遮挡、文字花字变动），一键生成可交互的离线 HTML 差异报告。

## 项目背景

本项目最初源于 2022 年的一个 Java + JavaCV + OpenCV 原型（历史代码仍保留在 Git 提交记录中），当年试图通过视频编码关键帧（I-frame）切分片段并配合全局直方图找出两个视频之间的和谐/修改部分，但受限于 I 帧与镜头边界不一致、全局直方图对小目标不敏感以及落盘抽帧 I/O 瓶颈而搁置。

如今项目已使用 **纯 Go（`CGO_ENABLED=0`）** 彻底重构：
- **零 CGO / 零 OpenCV DLL / 零磁盘临时图片**，单二进制 ~7.6 MB 开箱即用；
- 用**无落盘流式解码 + 分段序列对齐 + 积分图局部 SSIM/色度检测 + 原生邻帧校验**替代了脆弱的关键帧与全局直方图方案；
- 内置原生 Windows 高分屏桌面工作台（Edge WebView2 + Win32 原生文件弹窗），同时提供命令行批处理模式。

---

## 效果预览

### 1. 交互式对比工作台 & 离线单文件 HTML 报告
> 实测案例：《为美好的世界献上祝福！S3》第 10 集（TV 1080p H.264 MP4 vs BD 1080p 10-bit HEVC MKV，24 分钟全片耗时 **78.3s**，100% 匹配覆盖率，精准检出 5 处真实差异、0 误报）

![交互式对比工作台总览](docs/images/ui-report-overview.jpg)

### 2. BD vs TV 局部作画修正精准定位（左：TV 原图 ｜ 中：BD 修正版 ｜ 右：局部 SSIM 红框热力图）
> 精准锁定背景砖墙与木门位移修正，未改动的角色人脸区域零误报；底部硬字幕区域通过虚线忽略区自动屏蔽：

![BD 背景作画修正定位](docs/images/demo-bd-bg-fix.jpg)

### 3. 画面局部文字/花字差异检出 + 字幕忽略区掩码
> 仅框出 TV 字幕组新增的右上角与底部中文花字，复杂背景人物与日文原字零干扰：

![局部花字检出与字幕掩码](docs/images/demo-overlay-mask.jpg)

### 4. 跨画幅自动去黑边 + HDR10/杜比视界 vs SDR 混比
> 实测案例：《双城之战 S02E09》（蓝光 SDR `1920×816` vs Netflix HDR10/DV `1920×1080`，双 50 分钟 10-bit HEVC 耗时 **159.1s**）。自动去除 B 侧上下各 132px 黑边并启用纯 Go PQ→SDR 色调映射与跨调色直方图匹配，精准识别片头 `+5.0s` Netflix Logo、片尾 `+101.0s` 多语言字幕及演职员表增补差异：

![HDR vs SDR 与自动去黑边实测](docs/images/demo-hdr-autocrop.jpg)

---

## 核心特性

### 1. 抗偏移、抗删减的自动时序对齐（不依赖关键帧）
- **多点原生帧探针快路径**：先用 6 个均匀分布的原生帧率检查点探测全局偏移；对于无片中删减（或仅含片头 Logo / 片尾多语言演职员表差异）的版本对，几秒内直锁精确偏移并进入单遍流式扫描，省去整片预扫描耗时。
- **完整分段对齐回退**：检测到片中删减、插片或替换时，自动切换至跳非参考 B 帧（`-skip_frame noref`）2fps 流式指纹提取（64-bit 2D-DCT pHash + 4×4 归一化 YCbCr 网格），经 **8-band 多索引哈希投票 + 线性对角扫描 + 单调区间链式动态规划（DP）** 与亚秒级边界校准，精准拆出所有匹配段、删减段、新增段与替换段。

### 2. 面向真实片源脏数据的自适应预处理
- **自动黑边探测与裁切**：当两视频画幅比例不同时（如 `1920×816` 宽银幕蓝光 vs `1920×1080` 带上下黑边流媒体），自动使用适配 10-bit 的归一化 `cropdetect` 识别并裁切黑边，避免画面被拉伸压扁。
- **纯 Go HDR → SDR 色调映射**：内置 SMPTE ST 2084 (PQ) / HLG → BT.2020→BT.709 矩阵 → Hable 电影色调映射（单帧 `< 0.6ms`，完全不依赖 FFmpeg `zscale` 编解码环境差异），让 HDR10/杜比视界片源可直接与 SDR 版本精准比对并输出自然色彩截图。
- **跨调色 CDF 直方图匹配**：面对 HDR 与 SDR 混比时的非线性调色曲线差异，自动启用 256 级亮度 CDF 单调曲线匹配与色度增益归一化，消除整体调色干扰。
- **奇数步长有理帧率锁定**：针对 `23.976fps` (`24000/1001`) 视频在 MP4 (`1/24000`) 与 MKV (`1/1000`) 容器间每 41.708 秒踩中 1ms 取整边界导致错帧的经典坑，自动锁定奇数整数步长有理帧率（如 `24000/5005`），留出 ±20.8ms 安全余量实现 100% 同帧锁定。

### 3. 精准定位极小局部画面修改
- **6 路积分图局部 SSIM + 色度双路检测**：在 `sync.Pool` 零分配缓冲区上以 $O(W \times H)$ 复杂度计算像素级 9×9 局部 SSIM、RMS 噪底门控与色度变化，配合 ±2px 微平移配准与顶/底硬字幕忽略区实时预览，可稳定揪出占比 `< 0.5%` 的局部修改、纯色相改色与作画重绘。
- **±2 原生邻帧抗抖校验**：对候选修改点自动核对前后 5 个原生视频帧，过滤 VFR 或 1～2 帧口型/运动微抖误报，并将红框热力图精确贴齐到最佳原生帧。

### 4. 原生桌面工作台 & 离线单文件报告
- **Windows 原生高分屏窗口**：声明 Per-Monitor DPI Awareness V2，高缩放屏幕文字锐利清晰。
- **4 种专业审片视图**：`卷帘滑动对比` / `红框热力图叠加` / `三联并排对比` / `空格键 A-B 极速闪烁对比`，配合可点击的双时间轴总览。
- **离线自包含 HTML 报告**：一键导出单个 `.html` 文件（证据截图与热力图以 Base64 内嵌，无需依赖任何外部资源即可浏览器打开与分享）。

---

## 算法管线总览

```mermaid
flowchart LR
    A["输入双视频 A / B"] --> B["Stage 0 预处理<br/>ffprobe + 自动黑边裁切 + HDR→SDR 色调映射"]
    B --> C{"6点原生帧探针<br/>是否恒定偏移?"}
    C -- 是 --> E["Stage 2 单遍常驻流式精检<br/>奇数有理帧率 + 12x12快筛 + 积分图局部SSIM/CDF"]
    C -- 否 / 检测到片中失步 --> D["Stage 1 完整时序对齐<br/>2fps pHash + 8-band MIH + 链式DP + 亚秒校准"]
    D --> E
    E --> F["Stage 2.5 原生邻帧校验<br/>±2原生帧抗抖过滤"]
    F --> G["Stage 3 证据渲染<br/>高清截图 + 红框热力图 + 桌面交互 / 离线HTML"]
```

---

## 适用场景

- **动漫 / 影视版本考据**：TV 放送版 vs BD 蓝光无修版作画修正、重绘、删减与片头片尾差异自动盘点；
- **影视后期 / 发行 / 审片质检（QC）**：对比初版与返修版成片，快速核对指定修改项是否到位、有无误伤其他镜头或音画错位；
- **转码 / 渲染视觉回归测试**：排查滤镜、补帧、压制参数或引擎版本升级引入的局部画面异常。

---

## 运行环境

- **操作系统**：Windows 10 / 11（系统自带 Microsoft Edge WebView2 Runtime）；其他系统自动回退至浏览器模式。
- **外部依赖**：`ffmpeg` 与 `ffprobe`（放入系统 `PATH`、程序同目录，设置环境变量 `VIDEODISTANCE_FFMPEG`，或在桌面端右上角点击一键指定 `ffmpeg.exe` 路径）。

---

## 编译与使用

无需安装 GCC、MinGW 或 OpenCV，仅需 Go 1.26+（自动按 `go.mod` 工具链拉取）：

```powershell
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"

# 编译无黑框原生 Windows 桌面客户端
go build -ldflags="-s -w -H windowsgui" -o bin/VideoDistance.exe ./cmd/videodistance

# 编译带控制台输出的命令行工具（适合批处理与自动化脚本）
go build -ldflags="-s -w" -o bin/videodistance-cli.exe ./cmd/videodistance
```

### 运行方式

1. **原生桌面客户端（推荐）**：直接双击 `bin/VideoDistance.exe`。
2. **本地浏览器模式**：
   ```powershell
   .\bin\videodistance-cli.exe --web
   ```
3. **命令行批处理模式**：
   ```powershell
   .\bin\videodistance-cli.exe cli `
     -a "original.mp4" `
     -b "edited.mp4" `
     -crop-top 0 `
     -crop-bottom 12 `
     -sensitivity medium `
     -fine-fps 4 `
     -width 640 `
     -o "diff_report.html"
   ```

### 运行测试

包含视觉算法单测（亮度/位移不变性、极小目标检出、色度改色、HDR PQ 色调映射、非线性 Gamma CDF 匹配）、时序对齐 DP 单测、HTTP 服务冒烟测试，以及自动用 FFmpeg 合成真实 H.264 MP4 的端到端测试：

```powershell
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
go test -count=1 -v ./...
```

---

## 目录结构

```text
cmd/videodistance/main.go        # 桌面窗口 / 本地 Web / CLI 三模式入口
internal/
├── ffmpeg/                      # FFmpeg 自动定位、ffprobe 元信息与黑边探测、无落盘 RGB24 流式解码
├── vision/                      # 2D-DCT pHash、纯 Go PQ/HLG 色调映射、池化积分图局部 SSIM+CDF、热力图框选
├── align/                       # 8-band 多索引哈希 + 对角扫描 + 单调区间链式 DP 时序对齐
├── diff/                        # 三阶段核心对比引擎（恒定偏移快路径、单常驻锁步流、原生邻帧校验）
├── report/                      # 单文件自包含离线交互式 HTML 报告生成器
├── desktop/                     # 纯 Go Edge WebView2 HiDPI 窗口与 Win32 原生文件/保存弹窗
└── server/                      # 本地回环 HTTP/SSE 服务与内嵌前端工作台 (web/)
```

---

## 许可协议

本项目采用 **[MIT + NO CLAUDE License (`MITNC-1.0`)](LICENSE)**（`SPDX-License-Identifier: LicenseRef-MITNC-1.0`）发布。

除明确排除的主体（Anthropic, PBC 及其关联方、相关产品、爬虫、训练/评测管线与内部模型）外，其余所有个人与组织均享有与标准 MIT 协议一致的使用、修改、分发与商用权限。完整条款请参阅 [LICENSE](LICENSE)。
