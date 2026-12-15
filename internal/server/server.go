package server

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/jeanbart/videodistance/internal/desktop"
	"github.com/jeanbart/videodistance/internal/diff"
	"github.com/jeanbart/videodistance/internal/ffmpeg"
	"github.com/jeanbart/videodistance/internal/report"
	"github.com/jeanbart/videodistance/internal/vision"
)

//go:embed web/*
var webFS embed.FS

// Server hosts the embedded desktop UI and local loopback API for VideoDistance.
type Server struct {
	mu           sync.RWMutex
	customFFmpeg string
	running      bool
	cancelFunc   context.CancelFunc
	lastProgress diff.Progress
	lastReport   *diff.Report
	lastErr      string
	subs         map[chan sseMsg]struct{}

	httpSrv  *http.Server
	listener net.Listener
	addr     string
}

type sseMsg struct {
	Event string
	Data  any
}

// New creates a new local loopback server ready to listen on 127.0.0.1:0 (or specified addr).
func New(customFFmpeg string) *Server {
	return &Server{
		customFFmpeg: customFFmpeg,
		subs:         make(map[chan sseMsg]struct{}),
	}
}

// Start binds to a local loopback port and serves requests in a background goroutine.
func (s *Server) Start(bindAddr string) (string, error) {
	if bindAddr == "" {
		bindAddr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return "", err
	}
	s.listener = ln
	s.addr = "http://" + ln.Addr().String()

	mux := http.NewServeMux()
	webSub, err := fs.Sub(webFS, "web")
	if err != nil {
		return "", err
	}
	fileServer := http.FileServer(http.FS(webSub))

	mux.HandleFunc("/api/env", s.handleEnv)
	mux.HandleFunc("/api/set-ffmpeg", s.handleSetFFmpeg)
	mux.HandleFunc("/api/pick-file", s.handlePickFile)
	mux.HandleFunc("/api/probe", s.handleProbe)
	mux.HandleFunc("/api/preview", s.handlePreview)
	mux.HandleFunc("/api/compare", s.handleCompare)
	mux.HandleFunc("/api/cancel", s.handleCancel)
	mux.HandleFunc("/api/events/stream", s.handleSSE)
	mux.HandleFunc("/api/report", s.handleReport)
	mux.HandleFunc("/api/images/", s.handleImage)
	mux.HandleFunc("/api/export-html", s.handleExportHTML)
	mux.Handle("/", fileServer)

	s.httpSrv = &http.Server{Handler: mux}
	go func() {
		_ = s.httpSrv.Serve(ln)
	}()
	return s.addr, nil
}

// Close gracefully stops the server and cancels any running diff job.
func (s *Server) Close() {
	s.mu.Lock()
	if s.cancelFunc != nil {
		s.cancelFunc()
	}
	s.mu.Unlock()
	if s.httpSrv != nil {
		_ = s.httpSrv.Close()
	}
}

func (s *Server) broadcast(ev string, data any) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	msg := sseMsg{Event: ev, Data: data}
	for ch := range s.subs {
		select {
		case ch <- msg:
		default:
			// Drop stale frame update if client is lagging
		}
	}
}

func (s *Server) resolveFFmpeg(override string) (ffmpeg.Binaries, error) {
	s.mu.RLock()
	custom := s.customFFmpeg
	s.mu.RUnlock()
	if strings.TrimSpace(override) != "" {
		custom = strings.TrimSpace(override)
	}
	return ffmpeg.Locate(custom)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleEnv(w http.ResponseWriter, r *http.Request) {
	bins, err := s.resolveFFmpeg("")
	resp := map[string]any{
		"ok":      err == nil,
		"ffmpeg":  bins.FFmpeg,
		"ffprobe": bins.FFprobe,
	}
	if err != nil {
		resp["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSetFFmpeg(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	bins, err := ffmpeg.Locate(req.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.mu.Lock()
	s.customFFmpeg = bins.FFmpeg
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"ffmpeg":  bins.FFmpeg,
		"ffprobe": bins.FFprobe,
	})
}

func (s *Server) handlePickFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Kind string `json:"kind"` // "video" | "ffmpeg"
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	var path string
	var err error
	if req.Kind == "ffmpeg" {
		path, err = desktop.OpenFileDialog("选择 ffmpeg.exe 可执行文件",
			"FFmpeg 可执行文件 (ffmpeg.exe)", "ffmpeg.exe;*.exe",
			"所有文件 (*.*)", "*.*",
		)
	} else {
		path, err = desktop.OpenFileDialog("选择视频文件",
			"视频文件 (*.mp4;*.mkv;*.mov;*.avi;*.flv;*.webm;*.ts;*.m4v)", "*.mp4;*.mkv;*.mov;*.avi;*.flv;*.webm;*.ts;*.m4v",
			"所有文件 (*.*)", "*.*",
		)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path})
}

func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Path       string `json:"path"`
		FFmpegPath string `json:"ffmpegPath"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	bins, err := s.resolveFFmpeg(req.FFmpegPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	info, err := ffmpeg.Probe(r.Context(), bins, strings.TrimSpace(req.Path))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	videoPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if videoPath == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	bins, err := s.resolveFFmpeg("")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	info, err := ffmpeg.Probe(r.Context(), bins, videoPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ts := info.Duration * 0.2
	if q := r.URL.Query().Get("ts"); q != "" {
		if parsed, err := strconv.ParseFloat(q, 64); err == nil && parsed >= 0 {
			ts = parsed
		}
	}
	frame, err := ffmpeg.ExtractFrame(r.Context(), bins, videoPath, ts, info.Width, info.Height, 640)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if info.IsHDR {
		vision.TonemapHDRToSDRInPlace(frame.Data, info.ColorTransfer, info.ColorPrimaries)
	}
	pngBytes, err := ffmpeg.EncodePNG(frame.ToNRGBA())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(pngBytes)
}

func (s *Server) handleCompare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var opts diff.Options
	if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	opts.VideoAPath = strings.TrimSpace(opts.VideoAPath)
	opts.VideoBPath = strings.TrimSpace(opts.VideoBPath)
	if opts.VideoAPath == "" || opts.VideoBPath == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请先选择两路待对比的视频文件"})
		return
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "已有对比任务正在运行中"})
		return
	}
	if opts.FFmpegPath == "" {
		opts.FFmpegPath = s.customFFmpeg
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.running = true
	s.cancelFunc = cancel
	s.lastErr = ""
	s.lastProgress = diff.Progress{Stage: "probing", Message: "任务已启动...", Percent: 1}
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			s.running = false
			s.cancelFunc = nil
			s.mu.Unlock()
		}()

		rep, err := diff.Run(ctx, opts, func(p diff.Progress) {
			s.mu.Lock()
			s.lastProgress = p
			s.mu.Unlock()
			s.broadcast("progress", p)
		})
		if err != nil {
			stage := "error"
			msg := err.Error()
			if ctx.Err() != nil {
				stage = "canceled"
				msg = "任务已手动取消"
			}
			p := diff.Progress{Stage: stage, Message: msg}
			s.mu.Lock()
			s.lastErr = msg
			s.lastProgress = p
			s.mu.Unlock()
			s.broadcast("error", p)
			return
		}
		s.mu.Lock()
		s.lastReport = rep
		s.mu.Unlock()
		s.broadcast("done", rep)
	}()

	writeJSON(w, http.StatusAccepted, map[string]any{"started": true})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	if s.cancelFunc != nil {
		s.cancelFunc()
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"canceled": true})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan sseMsg, 32)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	running := s.running
	lastP := s.lastProgress
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()

	if running {
		if raw, err := json.Marshal(lastP); err == nil {
			_, _ = fmt.Fprintf(w, "event: progress\ndata: %s\n\n", raw)
			flusher.Flush()
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			raw, err := json.Marshal(msg.Data)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", msg.Event, raw)
			flusher.Flush()
		}
	}
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	rep := s.lastReport
	running := s.running
	prog := s.lastProgress
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"running":  running,
		"progress": prog,
		"report":   rep,
	})
}

func (s *Server) handleImage(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/api/images/")
	s.mu.RLock()
	var data []byte
	if s.lastReport != nil && s.lastReport.Images != nil {
		data = s.lastReport.Images[key]
	}
	s.mu.RUnlock()
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleExportHTML(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	rep := s.lastReport
	s.mu.RUnlock()
	if rep == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "尚无已完成的对比报告"})
		return
	}

	baseName := "videodistance_report.html"
	if rep.VideoA != nil && rep.VideoA.FileName != "" {
		stem := strings.TrimSuffix(rep.VideoA.FileName, filepath.Ext(rep.VideoA.FileName))
		baseName = stem + "_diff_report.html"
	}

	savePath, err := desktop.SaveFileDialog("导出离线交互式 HTML 差异报告", baseName, "html",
		"HTML 报告文件 (*.html)", "*.html",
		"所有文件 (*.*)", "*.*",
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if savePath == "" {
		writeJSON(w, http.StatusOK, map[string]any{"canceled": true})
		return
	}

	htmlBytes, err := report.ExportHTML(rep)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if err := os.WriteFile(savePath, htmlBytes, 0o644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": fmt.Sprintf("写入报告失败: %v", err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"savedPath": savePath})
}
