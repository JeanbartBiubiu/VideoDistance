package ffmpeg

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os/exec"
	"strings"
)

// RGBFrame represents one decoded RGB24 frame in memory.
type RGBFrame struct {
	Index     int
	Timestamp float64
	Width     int
	Height    int
	Data      []byte // length Width * Height * 3, RGB order
}

// ToNRGBA converts the RGBFrame into a standard Go image.NRGBA.
func (f RGBFrame) ToNRGBA() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, f.Width, f.Height))
	src := f.Data
	dst := img.Pix
	di := 0
	for si := 0; si+2 < len(src); si += 3 {
		dst[di] = src[si]
		dst[di+1] = src[si+1]
		dst[di+2] = src[si+2]
		dst[di+3] = 255
		di += 4
	}
	return img
}

// StreamOptions configures streaming decode parameters.
type StreamOptions struct {
	StartSec       float64
	DurationSec    float64
	FPS            float64
	FPSFilter      string   // optional exact rational string, e.g., "24000/5005" (odd stride eliminates 23.976fps MP4/MKV drift!)
	PhaseOffsetSec float64  // timestamp phase offset of output frame 0 relative to StartSec
	Width          int
	Height         int
	BaseCrop       CropRect // optional pixel crop (e.g. letterbox removal) applied FIRST before subtitle crop & scaling
	CropTopPct     float64  // 0..0.45, applied after BaseCrop and before scaling if >0
	CropBottomPct  float64  // 0..0.45, applied after BaseCrop and before scaling if >0
	SkipNonRef     bool     // pass -skip_frame noref before -i for fast coarse decoding
	FastScale      bool     // use fast_bilinear instead of area scaling for thumbnails
}

// EvenDim rounds a dimension to the nearest positive even integer (>= 2).
func EvenDim(v int) int {
	if v < 2 {
		return 2
	}
	if v%2 != 0 {
		v++
	}
	return v
}

// ScaledDimensions computes an even (width, height) fitting targetWidth while keeping aspect ratio.
func ScaledDimensions(srcW, srcH, targetWidth int) (int, int) {
	if srcW <= 0 || srcH <= 0 {
		return EvenDim(targetWidth), EvenDim(targetWidth * 9 / 16)
	}
	if targetWidth <= 0 || targetWidth >= srcW {
		return EvenDim(srcW), EvenDim(srcH)
	}
	w := EvenDim(targetWidth)
	h := int(math.Round(float64(srcH) * float64(w) / float64(srcW)))
	return w, EvenDim(h)
}

// StreamRGB24 decodes video frames directly into memory without touching disk.
// Note: the RGBFrame.Data slice passed to onFrame is reused across iterations; callers that retain
// pixel data must copy it.
func StreamRGB24(ctx context.Context, bins Binaries, videoPath string, opts StreamOptions, onFrame func(RGBFrame) error) error {
	if bins.FFmpeg == "" {
		return errors.New("ffmpeg 路径未配置")
	}
	w := EvenDim(opts.Width)
	h := EvenDim(opts.Height)

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-nostdin",
	}
	if opts.SkipNonRef {
		args = append(args, "-skip_frame", "noref")
	}
	if opts.StartSec > 0.0001 {
		args = append(args, "-ss", fmt.Sprintf("%.6f", opts.StartSec))
	}
	args = append(args, "-i", videoPath)
	if opts.DurationSec > 0.0001 {
		args = append(args, "-t", fmt.Sprintf("%.6f", opts.DurationSec))
	}

	var filters []string
	if opts.FPSFilter != "" {
		filters = append(filters, fmt.Sprintf("fps=%s:round=near", opts.FPSFilter))
	} else if opts.FPS > 0 {
		filters = append(filters, fmt.Sprintf("fps=%.6f:round=near", opts.FPS))
	}
	if opts.BaseCrop.Valid() {
		filters = append(filters, fmt.Sprintf("crop=%d:%d:%d:%d", opts.BaseCrop.W, opts.BaseCrop.H, opts.BaseCrop.X, opts.BaseCrop.Y))
	}
	top := math.Max(0, math.Min(0.45, opts.CropTopPct))
	bot := math.Max(0, math.Min(0.45, opts.CropBottomPct))
	if top > 0.0001 || bot > 0.0001 {
		keep := 1.0 - top - bot
		if keep < 0.1 {
			keep = 0.1
		}
		filters = append(filters, fmt.Sprintf("crop=iw:max(2\\,trunc(ih*%.6f/2)*2):0:trunc(ih*%.6f/2)*2", keep, top))
	}
	scaleFlags := "area"
	if opts.FastScale {
		scaleFlags = "fast_bilinear"
	}
	filters = append(filters, fmt.Sprintf("scale=%d:%d:flags=%s", w, h, scaleFlags))

	args = append(args,
		"-vf", strings.Join(filters, ","),
		"-an", "-sn", "-dn",
		"-f", "rawvideo",
		"-pix_fmt", "rgb24",
		"pipe:1",
	)

	cmd := exec.CommandContext(ctx, bins.FFmpeg, args...)
	hideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("创建 ffmpeg stdout 管道失败: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 ffmpeg 失败: %w", err)
	}

	frameSize := w * h * 3
	buf := make([]byte, frameSize)
	reader := bufio.NewReaderSize(stdout, max(frameSize*2, 256*1024))

	idx := 0
	var cbErr error
	for {
		_, err := io.ReadFull(reader, buf)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			cbErr = fmt.Errorf("读取视频帧流失败: %w", err)
			break
		}
		ts := opts.StartSec + opts.PhaseOffsetSec
		if opts.FPS > 0 {
			ts = opts.StartSec + opts.PhaseOffsetSec + float64(idx)/opts.FPS
		}
		if err := onFrame(RGBFrame{
			Index:     idx,
			Timestamp: ts,
			Width:     w,
			Height:    h,
			Data:      buf,
		}); err != nil {
			cbErr = err
			break
		}
		idx++
	}

	if cbErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return cbErr
	}

	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ffmpeg 解码退出异常: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// ExtractFrame decodes a single crisp frame near tsSec scaled to fit maxWidth (optionally cropping letterbox first).
func ExtractFrame(ctx context.Context, bins Binaries, videoPath string, tsSec float64, srcW, srcH, maxWidth int, baseCrop ...CropRect) (RGBFrame, error) {
	if tsSec < 0 {
		tsSec = 0
	}
	var crop CropRect
	if len(baseCrop) > 0 && baseCrop[0].Valid() {
		crop = baseCrop[0]
		srcW, srcH = crop.W, crop.H
	}
	w, h := ScaledDimensions(srcW, srcH, maxWidth)
	var vfParts []string
	if crop.Valid() {
		vfParts = append(vfParts, fmt.Sprintf("crop=%d:%d:%d:%d", crop.W, crop.H, crop.X, crop.Y))
	}
	vfParts = append(vfParts, fmt.Sprintf("scale=%d:%d:flags=lanczos", w, h))
	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-nostdin",
		"-ss", fmt.Sprintf("%.6f", tsSec),
		"-i", videoPath,
		"-frames:v", "1",
		"-vf", strings.Join(vfParts, ","),
		"-an", "-sn", "-dn",
		"-f", "rawvideo",
		"-pix_fmt", "rgb24",
		"pipe:1",
	}
	cmd := exec.CommandContext(ctx, bins.FFmpeg, args...)
	hideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return RGBFrame{}, fmt.Errorf("抽取关键画面失败(%.2fs): %v (%s)", tsSec, err, strings.TrimSpace(stderr.String()))
	}
	frameSize := w * h * 3
	data := stdout.Bytes()
	if len(data) < frameSize {
		// Fallback to black frame if seek landed right past EOF
		if tsSec > 0.25 {
			return ExtractFrame(ctx, bins, videoPath, math.Max(0, tsSec-0.25), srcW, srcH, maxWidth, baseCrop...)
		}
		blank := make([]byte, frameSize)
		return RGBFrame{Timestamp: tsSec, Width: w, Height: h, Data: blank}, nil
	}
	out := make([]byte, frameSize)
	copy(out, data[:frameSize])
	return RGBFrame{Timestamp: tsSec, Width: w, Height: h, Data: out}, nil
}

// EncodePNG encodes an image into PNG bytes.
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BlankNRGBA creates a solid dark placeholder image.
func BlankNRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	bg := color.NRGBA{R: 18, G: 20, B: 26, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, bg)
		}
	}
	return img
}
