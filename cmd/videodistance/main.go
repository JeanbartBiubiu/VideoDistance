package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jeanbart/videodistance/internal/desktop"
	"github.com/jeanbart/videodistance/internal/diff"
	"github.com/jeanbart/videodistance/internal/report"
	"github.com/jeanbart/videodistance/internal/server"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "cli" {
		os.Exit(runCLI(os.Args[2:]))
	}

	webMode := flag.Bool("web", false, "在默认浏览器中打开本地界面，而非原生桌面窗口")
	debug := flag.Bool("debug", false, "启用 WebView2 开发者工具")
	addr := flag.String("addr", "127.0.0.1:0", "本地监听地址（默认随机空闲端口）")
	ffmpegPath := flag.String("ffmpeg", "", "可选：手动指定 ffmpeg 可执行文件路径")
	flag.Parse()

	srv := server.New(*ffmpegPath)
	url, err := srv.Start(*addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "启动本地服务失败: %v\n", err)
		os.Exit(1)
	}
	defer srv.Close()

	if *webMode {
		fmt.Printf("VideoDistance 本地 Web 工作台已启动: %s\n按 Ctrl+C 退出\n", url)
		_ = desktop.OpenInBrowser(url)
		waitSignal()
		return
	}

	if err := desktop.RunWindow("VideoDistance · 视频差异对比工作台", url, 1340, 860, *debug); err != nil {
		fmt.Fprintf(os.Stderr, "原生窗口启动失败 (%v)，自动回退至系统浏览器: %s\n", err, url)
		_ = desktop.OpenInBrowser(url)
		waitSignal()
	}
}

func waitSignal() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
}

func runCLI(args []string) int {
	fs := flag.NewFlagSet("cli", flag.ExitOnError)
	videoA := fs.String("a", "", "原版/基准视频路径 (必填)")
	videoB := fs.String("b", "", "对比版/修改版视频路径 (必填)")
	outHTML := fs.String("o", "diff_report.html", "输出离线交互式 HTML 报告路径")
	outJSON := fs.String("json", "", "可选：输出结构化 JSON 报告路径")
	ffmpegPath := fs.String("ffmpeg", "", "可选：指定 ffmpeg 可执行文件路径")
	sensitivity := fs.String("sensitivity", "medium", "检测灵敏度: low | medium | high")
	cropTop := fs.Float64("crop-top", 0, "顶部忽略百分比 (0..45)")
	cropBottom := fs.Float64("crop-bottom", 0, "底部字幕忽略百分比 (0..45)")
	coarseFPS := fs.Float64("coarse-fps", 2.0, "粗对齐抽帧率 (fps)")
	fineFPS := fs.Float64("fine-fps", 4.0, "局部精检抽帧率 (fps)")
	analysisWidth := fs.Int("width", 480, "局部精检分析宽度 (px)")
	_ = fs.Parse(args)

	if strings.TrimSpace(*videoA) == "" || strings.TrimSpace(*videoB) == "" {
		fmt.Fprintln(os.Stderr, "用法: videodistance cli -a <原版视频> -b <对比版视频> [-o report.html]")
		fs.PrintDefaults()
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := diff.Options{
		VideoAPath:    *videoA,
		VideoBPath:    *videoB,
		FFmpegPath:    *ffmpegPath,
		CropTopPct:    *cropTop,
		CropBottomPct: *cropBottom,
		Sensitivity:   *sensitivity,
		CoarseFPS:     *coarseFPS,
		FineFPS:       *fineFPS,
		AnalysisWidth: *analysisWidth,
		EvidenceWidth: 960,
	}

	lastStage := ""
	rep, err := diff.Run(ctx, opts, func(p diff.Progress) {
		if p.Stage != lastStage || int(p.Percent)%10 == 0 || p.Stage == "done" {
			lastStage = p.Stage
			fmt.Printf("[%5.1f%%] %s (耗时 %.1fs)\n", p.Percent, p.Message, p.ElapsedSec)
		}
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "对比失败: %v\n", err)
		return 1
	}

	fmt.Println("\n========== VideoDistance 对比摘要 ==========")
	fmt.Printf("原版 A: %s (%dx%d, %.2fs)\n", rep.VideoA.FileName, rep.VideoA.Width, rep.VideoA.Height, rep.VideoA.Duration)
	fmt.Printf("对比 B: %s (%dx%d, %.2fs)\n", rep.VideoB.FileName, rep.VideoB.Width, rep.VideoB.Height, rep.VideoB.Duration)
	fmt.Printf("总差异: %d 处 | 删减: %d 处 (-%.1fs) | 新增: %d 处 (+%.1fs) | 画面局部修改: %d 处 | 耗时: %.2fs\n",
		rep.Summary.TotalEvents,
		rep.Summary.DeletedCount, rep.Summary.DeletedTotalSec,
		rep.Summary.InsertedCount, rep.Summary.InsertedTotalSec,
		rep.Summary.VisualEditCount,
		rep.Summary.ElapsedSec,
	)
	for _, note := range rep.Summary.Notes {
		fmt.Printf("  [自动预处理] %s\n", note)
	}
	for _, ev := range rep.Events {
		fmt.Printf("  - [%s] %s | A: %.2fs–%.2fs | B: %.2fs–%.2fs | %s\n",
			ev.Kind, ev.Title, ev.StartA, ev.EndA, ev.StartB, ev.EndB, ev.Description)
	}

	if *outHTML != "" {
		htmlBytes, err := report.ExportHTML(rep)
		if err != nil {
			fmt.Fprintf(os.Stderr, "生成 HTML 报告失败: %v\n", err)
			return 1
		}
		if err := os.WriteFile(*outHTML, htmlBytes, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "写入 HTML 报告失败: %v\n", err)
			return 1
		}
		fmt.Printf("\n离线交互式 HTML 报告已生成: %s\n", *outHTML)
	}

	if *outJSON != "" {
		raw, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "序列化 JSON 失败: %v\n", err)
			return 1
		}
		if err := os.WriteFile(*outJSON, raw, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "写入 JSON 失败: %v\n", err)
			return 1
		}
		fmt.Printf("JSON 报告已生成: %s\n", *outJSON)
	}
	return 0
}
