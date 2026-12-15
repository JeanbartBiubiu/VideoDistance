package ffmpeg

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// CropRect defines a pixel crop window (W x H starting at X, Y) applied before scaling/analysis.
type CropRect struct {
	W int `json:"w"`
	H int `json:"h"`
	X int `json:"x"`
	Y int `json:"y"`
}

// Valid reports whether the crop rectangle is non-empty.
func (c CropRect) Valid() bool {
	return c.W >= 16 && c.H >= 16 && c.X >= 0 && c.Y >= 0
}

// VideoInfo stores probed video metadata.
type VideoInfo struct {
	Path           string  `json:"path"`
	FileName       string  `json:"fileName"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	FPS            float64 `json:"fps"`
	FPSNum         int     `json:"fpsNum"`
	FPSDen         int     `json:"fpsDen"`
	Duration       float64 `json:"duration"`
	FrameCount     int     `json:"frameCount"`
	Codec          string  `json:"codec"`
	PixelFormat    string  `json:"pixelFormat"`
	ColorSpace     string  `json:"colorSpace"`
	ColorTransfer  string  `json:"colorTransfer"`
	ColorPrimaries string  `json:"colorPrimaries"`
	IsHDR          bool    `json:"isHDR"`
	BitRate        int64   `json:"bitRate"`
	FileSize       int64   `json:"fileSize"`
	HasAudio       bool    `json:"hasAudio"`
}

type ffprobeOutput struct {
	Streams []struct {
		CodecType      string `json:"codec_type"`
		CodecName      string `json:"codec_name"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
		PixFmt         string `json:"pix_fmt"`
		ColorSpace     string `json:"color_space"`
		ColorTransfer  string `json:"color_transfer"`
		ColorPrimaries string `json:"color_primaries"`
		AvgFrameRate   string `json:"avg_frame_rate"`
		RFrameRate   string `json:"r_frame_rate"`
		Duration     string `json:"duration"`
		NbFrames     string `json:"nb_frames"`
		BitRate      string `json:"bit_rate"`
	} `json:"streams"`
	Format struct {
		Filename string `json:"filename"`
		Duration string `json:"duration"`
		Size     string `json:"size"`
		BitRate  string `json:"bit_rate"`
	} `json:"format"`
}

func parseFractionRational(s string) (float64, int, int) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0/0" {
		return 0, 0, 0
	}
	if parts := strings.Split(s, "/"); len(parts) == 2 {
		num, err1 := strconv.Atoi(parts[0])
		den, err2 := strconv.Atoi(parts[1])
		if err1 == nil && err2 == nil && num > 0 && den > 0 {
			return float64(num) / float64(den), num, den
		}
		fnum, e1 := strconv.ParseFloat(parts[0], 64)
		fden, e2 := strconv.ParseFloat(parts[1], 64)
		if e1 == nil && e2 == nil && fden > 0 {
			return fnum / fden, 0, 0
		}
		return 0, 0, 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return 0, 0, 0
	}
	iv := int(v + 0.5)
	if float64(iv) == v {
		return v, iv, 1
	}
	return v, 0, 0
}

// Probe reads media metadata via ffprobe.
func Probe(ctx context.Context, bins Binaries, videoPath string) (*VideoInfo, error) {
	if _, err := os.Stat(videoPath); err != nil {
		return nil, fmt.Errorf("视频文件不存在: %w", err)
	}
	if bins.FFprobe == "" {
		return nil, fmt.Errorf("未找到 ffprobe，请确认与 ffmpeg 同目录下存在 ffprobe")
	}

	args := []string{
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		videoPath,
	}
	cmd := exec.CommandContext(ctx, bins.FFprobe, args...)
	hideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffprobe 解析失败: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}

	var parsed ffprobeOutput
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return nil, fmt.Errorf("ffprobe JSON 解析失败: %w", err)
	}

	info := &VideoInfo{
		Path: videoPath,
	}
	if st, err := os.Stat(videoPath); err == nil {
		info.FileName = st.Name()
		info.FileSize = st.Size()
	}

	foundVideo := false
	for _, s := range parsed.Streams {
		if s.CodecType == "audio" {
			info.HasAudio = true
		}
		if s.CodecType == "video" && !foundVideo {
			foundVideo = true
			info.Width = s.Width
			info.Height = s.Height
			info.Codec = s.CodecName
			info.PixelFormat = s.PixFmt
			info.ColorSpace = strings.ToLower(strings.TrimSpace(s.ColorSpace))
			info.ColorTransfer = strings.ToLower(strings.TrimSpace(s.ColorTransfer))
			info.ColorPrimaries = strings.ToLower(strings.TrimSpace(s.ColorPrimaries))
			info.IsHDR = info.ColorTransfer == "smpte2084" || info.ColorTransfer == "arib-std-b67"
			fps, num, den := parseFractionRational(s.AvgFrameRate)
			if fps <= 0 || fps > 240 {
				fps, num, den = parseFractionRational(s.RFrameRate)
			}
			if fps <= 0 || fps > 240 {
				fps, num, den = 24, 24, 1
			}
			info.FPS = fps
			info.FPSNum = num
			info.FPSDen = den
			if d, err := strconv.ParseFloat(s.Duration, 64); err == nil && d > 0 {
				info.Duration = d
			}
			if n, err := strconv.Atoi(s.NbFrames); err == nil && n > 0 {
				info.FrameCount = n
			}
			if br, err := strconv.ParseInt(s.BitRate, 10, 64); err == nil && br > 0 {
				info.BitRate = br
			}
		}
	}
	if !foundVideo {
		return nil, fmt.Errorf("未在文件中检测到视频流: %s", videoPath)
	}

	if info.Duration <= 0 {
		if d, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil && d > 0 {
			info.Duration = d
		}
	}
	if info.BitRate <= 0 {
		if br, err := strconv.ParseInt(parsed.Format.BitRate, 10, 64); err == nil && br > 0 {
			info.BitRate = br
		}
	}
	if info.FrameCount <= 0 && info.Duration > 0 && info.FPS > 0 {
		info.FrameCount = int(info.Duration * info.FPS)
	}
	return info, nil
}

var cropDetectRe = regexp.MustCompile(`crop=(\d+):(\d+):(\d+):(\d+)`)

// DetectActiveCrop samples 3 short spots across the video using normalized 10-bit-safe cropdetect
// (limit=0.08 works identically on 8-bit and 10-bit TV-range sources!) and returns the active image area
// with black letterbox / pillarbox bars removed. Returns full frame if no solid bars are detected.
func DetectActiveCrop(ctx context.Context, bins Binaries, info *VideoInfo) CropRect {
	full := CropRect{W: info.Width, H: info.Height, X: 0, Y: 0}
	if bins.FFmpeg == "" || info == nil || info.Width < 32 || info.Height < 32 {
		return full
	}

	fracs := []float64{0.20, 0.50, 0.78}
	if info.Duration < 6.0 {
		fracs = []float64{0.35}
	}

	var rects []CropRect
	for _, f := range fracs {
		ts := math.Max(0, info.Duration*f)
		args := []string{
			"-hide_banner",
			"-nostdin",
			"-ss", fmt.Sprintf("%.3f", ts),
			"-t", "1.2",
			"-i", info.Path,
			"-vf", "fps=4,cropdetect=limit=0.08:round=2:reset=0",
			"-an", "-sn", "-dn",
			"-f", "null", "-",
		}
		cmd := exec.CommandContext(ctx, bins.FFmpeg, args...)
		hideWindow(cmd)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		_ = cmd.Run()

		matches := cropDetectRe.FindAllStringSubmatch(stderr.String(), -1)
		if len(matches) == 0 {
			continue
		}
		last := matches[len(matches)-1]
		w, _ := strconv.Atoi(last[1])
		h, _ := strconv.Atoi(last[2])
		x, _ := strconv.Atoi(last[3])
		y, _ := strconv.Atoi(last[4])
		// Reject dark/fade frames where cropdetect collapsed below half the frame
		if w >= info.Width/2 && h >= info.Height/2 && x+w <= info.Width && y+h <= info.Height {
			rects = append(rects, CropRect{W: w, H: h, X: x, Y: y})
		}
	}

	if len(rects) == 0 {
		return full
	}

	// Take the bounding union across sampled bright scenes so a dark scene never over-crops real picture!
	minX, minY := info.Width, info.Height
	maxX, maxY := 0, 0
	for _, r := range rects {
		if r.X < minX {
			minX = r.X
		}
		if r.Y < minY {
			minY = r.Y
		}
		if r.X+r.W > maxX {
			maxX = r.X + r.W
		}
		if r.Y+r.H > maxY {
			maxY = r.Y + r.H
		}
	}
	w := EvenDim(maxX - minX)
	h := EvenDim(maxY - minY)
	if minX+w > info.Width {
		w = info.Width - minX
	}
	if minY+h > info.Height {
		h = info.Height - minY
	}
	// Only accept crop if bars are clearly real (>= 8px removed)
	if info.Width-w < 8 && info.Height-h < 8 {
		return full
	}
	return CropRect{W: w, H: h, X: minX, Y: minY}
}
