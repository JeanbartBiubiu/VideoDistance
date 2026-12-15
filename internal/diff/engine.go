package diff

import (
	"context"
	"fmt"
	"image"
	"math"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/jeanbart/videodistance/internal/align"
	"github.com/jeanbart/videodistance/internal/ffmpeg"
	"github.com/jeanbart/videodistance/internal/vision"
)

// videoSource wraps a video's probed metadata, optional auto-detected letterbox crop,
// and automatic pure-Go HDR (PQ/HLG) -> SDR BT.709 tone-mapping so every pipeline stage stays consistent.
type videoSource struct {
	info *ffmpeg.VideoInfo
	crop ffmpeg.CropRect
}

func (s videoSource) effDims() (int, int) {
	if s.crop.Valid() {
		return s.crop.W, s.crop.H
	}
	return s.info.Width, s.info.Height
}

func (s videoSource) stream(ctx context.Context, bins ffmpeg.Binaries, opts ffmpeg.StreamOptions, onFrame func(ffmpeg.RGBFrame) error) error {
	opts.BaseCrop = s.crop
	return ffmpeg.StreamRGB24(ctx, bins, s.info.Path, opts, func(f ffmpeg.RGBFrame) error {
		if s.info.IsHDR {
			vision.TonemapHDRToSDRInPlace(f.Data, s.info.ColorTransfer, s.info.ColorPrimaries)
		}
		return onFrame(f)
	})
}

func (s videoSource) extractFrame(ctx context.Context, bins ffmpeg.Binaries, tsSec float64, maxWidth int) (ffmpeg.RGBFrame, error) {
	w, h := s.effDims()
	f, err := ffmpeg.ExtractFrame(ctx, bins, s.info.Path, tsSec, w, h, maxWidth, s.crop)
	if err != nil {
		return f, err
	}
	if s.info.IsHDR {
		vision.TonemapHDRToSDRInPlace(f.Data, s.info.ColorTransfer, s.info.ColorPrimaries)
	}
	return f, nil
}

// Run executes the complete video diff pipeline:
// 0. Auto aspect-ratio letterbox/pillarbox detection + HDR->SDR tone-mapping setup
// 1. Multi-point constant-offset fast path OR full streaming coarse fingerprinting + DP alignment
// 2. Persistent single-stream lockstep fine scan (odd-stride rational FPS + pooled Local SSIM / CDF CrossGrade)
// 2.5 Native-frame (±2 native frames) jitter verification on candidate edits
// 3. HD evidence frame extraction & heatmap/bounding-box overlay rendering
func Run(ctx context.Context, opts Options, onProgress func(Progress)) (*Report, error) {
	startedAt := time.Now()
	opts = opts.Normalized()

	reportProgress := func(stage, msg string, pct float64, cuts, edits int) {
		if onProgress != nil {
			onProgress(Progress{
				Stage:        stage,
				Message:      msg,
				Percent:      math.Min(100, math.Max(0, pct)),
				EventsFound:  cuts + edits,
				TimelineCuts: cuts,
				VisualEdits:  edits,
				ElapsedSec:   time.Since(startedAt).Seconds(),
			})
		}
	}

	bins, err := ffmpeg.Locate(opts.FFmpegPath)
	if err != nil {
		return nil, err
	}

	reportProgress("probing", "正在解析两路视频元信息...", 3, 0, 0)
	infoA, err := ffmpeg.Probe(ctx, bins, opts.VideoAPath)
	if err != nil {
		return nil, fmt.Errorf("解析视频 A 失败: %w", err)
	}
	infoB, err := ffmpeg.Probe(ctx, bins, opts.VideoBPath)
	if err != nil {
		return nil, fmt.Errorf("解析视频 B 失败: %w", err)
	}

	srcA := videoSource{info: infoA}
	srcB := videoSource{info: infoB}
	var notes []string

	// Stage 0A: Automatic letterbox / pillarbox removal when aspect ratios differ (e.g. 1920x816 vs 1920x1080)
	arA := float64(infoA.Width) / float64(max(1, infoA.Height))
	arB := float64(infoB.Width) / float64(max(1, infoB.Height))
	if math.Abs(arA-arB) > 0.03 {
		reportProgress("probing", "检测到两视频画面比例不同，正在自动识别黑边裁切区...", 5, 0, 0)
		var cropA, cropB ffmpeg.CropRect
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); cropA = ffmpeg.DetectActiveCrop(ctx, bins, infoA) }()
		go func() { defer wg.Done(); cropB = ffmpeg.DetectActiveCrop(ctx, bins, infoB) }()
		wg.Wait()

		if cropA.Valid() && (cropA.W < infoA.Width || cropA.H < infoA.Height) {
			srcA.crop = cropA
			notes = append(notes, fmt.Sprintf("自动去除原版 A 黑边 (%dx%d → %dx%d)", infoA.Width, infoA.Height, cropA.W, cropA.H))
		}
		if cropB.Valid() && (cropB.W < infoB.Width || cropB.H < infoB.Height) {
			srcB.crop = cropB
			notes = append(notes, fmt.Sprintf("自动去除对比版 B 黑边 (%dx%d → %dx%d)", infoB.Width, infoB.Height, cropB.W, cropB.H))
		}
	}

	// Stage 0B: Automatic HDR -> SDR tone-mapping + Cross-Grade CDF matching
	crossGrade := infoA.IsHDR != infoB.IsHDR
	if infoA.IsHDR || infoB.IsHDR {
		if crossGrade {
			notes = append(notes, "检测到 HDR 与 SDR 混比，已自动启用纯 Go PQ/HLG→SDR 色调映射与跨调色直方图匹配")
		} else {
			notes = append(notes, "已自动启用 HDR→SDR 色调映射进行视觉比对")
		}
	}

	cropTop := opts.CropTopPct / 100.0
	cropBot := opts.CropBottomPct / 100.0

	// Stage 1: Try multi-point constant-offset fast path first
	var timeline []align.Segment
	usedFastPath := false

	reportProgress("align", "阶段 1/3：多点探针检测全局偏移一致性...", 6, 0, 0)
	if fastTL, ok := tryFastConstantOffset(ctx, bins, srcA, srcB, crossGrade, cropTop, cropBot); ok {
		timeline = fastTL
		usedFastPath = true
		reportProgress("align", "检测到全片恒定时间轴偏移，已启用单遍流式极速模式...", 20, 0, 0)
	} else {
		timeline, err = runFullCoarseAlignment(ctx, bins, opts, srcA, srcB, cropTop, cropBot, reportProgress)
		if err != nil {
			return nil, err
		}
	}

	// Stage 2: Persistent single-stream fine-grained Local SSIM + Chromatic scan
	cmpCfg := vision.DefaultCompareConfig(opts.Sensitivity)
	cmpCfg.CropTopPct = cropTop
	cmpCfg.CropBottomPct = cropBot
	cmpCfg.CrossGrade = crossGrade

	effWA, effHA := srcA.effDims()
	analysisW, analysisH := ffmpeg.ScaledDimensions(effWA, effHA, opts.AnalysisWidth)
	fineFPS, fineFPSFilter, finePhaseOffset := resolveFineFPS(infoA, infoB, opts.FineFPS)

	runStage2 := func(tl []align.Segment, abortOnDesync bool) ([]visualEventPending, bool, float64, error) {
		var totalMatched float64
		for _, seg := range tl {
			if seg.Kind == align.SegmentMatched && seg.EndA > seg.StartA {
				totalMatched += seg.EndA - seg.StartA
			}
		}

		var scanned float64
		var pending []visualEventPending
		basePct := 22.0
		spanPct := 62.0
		if !usedFastPath {
			basePct = 42.0
			spanPct = 42.0
		}

		cutCount := countTimelineCuts(tl)
		for segIdx, seg := range tl {
			if seg.Kind != align.SegmentMatched || seg.EndA-seg.StartA < 0.4 {
				continue
			}
			if ctx.Err() != nil {
				return nil, false, totalMatched, ctx.Err()
			}
			segDur := seg.EndA - seg.StartA
			segEdits, desynced, err := scanMatchedSegmentStream(
				ctx, bins, srcA, srcB, seg, fineFPS, fineFPSFilter, finePhaseOffset, analysisW, analysisH, cmpCfg, abortOnDesync,
				func(localDone float64) {
					frac := 0.0
					if totalMatched > 0 {
						frac = (scanned + localDone) / totalMatched
					}
					pct := basePct + spanPct*frac
					reportProgress("fine",
						fmt.Sprintf("阶段 2/3：流式局部 SSIM 精检片段 %d (%.0f%%)...", segIdx+1, frac*100),
						pct, cutCount, len(pending))
				},
			)
			if err != nil {
				return nil, false, totalMatched, err
			}
			if desynced {
				return nil, true, totalMatched, nil
			}
			pending = append(pending, segEdits...)
			scanned += segDur
		}
		return pending, false, totalMatched, nil
	}

	visualEvents, desynced, totalMatchedDur, err := runStage2(timeline, usedFastPath)
	if err != nil {
		return nil, err
	}
	if desynced && usedFastPath {
		usedFastPath = false
		reportProgress("coarse", "检测到片中隐藏剪辑跳变，自动切换至完整时序对齐...", 12, 0, 0)
		timeline, err = runFullCoarseAlignment(ctx, bins, opts, srcA, srcB, cropTop, cropBot, reportProgress)
		if err != nil {
			return nil, err
		}
		visualEvents, _, totalMatchedDur, err = runStage2(timeline, false)
		if err != nil {
			return nil, err
		}
	}

	// Stage 2.5: Native-frame (±2 native frames) verification on candidate visual edits
	cutCount := countTimelineCuts(timeline)
	if len(visualEvents) > 0 {
		reportProgress("fine", fmt.Sprintf("阶段 2/3：对 %d 处候选修改执行原生邻帧抗抖校验...", len(visualEvents)), 85, cutCount, len(visualEvents))
		visualEvents = verifyVisualEventsNative(ctx, bins, srcA, srcB, visualEvents, analysisW, analysisH, cmpCfg)
	}

	// Build unified chronological events list
	events := buildTimelineEvents(timeline)
	for _, ve := range visualEvents {
		dur := math.Max(1.0/fineFPS, ve.endA-ve.startA)
		events = append(events, DiffEvent{
			Kind:        EventVisualEdit,
			Title:       fmt.Sprintf("画面局部修改 (%.2f%% 区域)", ve.changedPct),
			Description: fmt.Sprintf("原版 %s–%s 检测到 %d 处局部画面变更，峰值异常度 %.0f%%", fmtTime(ve.startA), fmtTime(ve.endA), len(ve.boxes), ve.peakScore*100),
			StartA:      ve.startA,
			EndA:        ve.endA,
			StartB:      ve.startB,
			EndB:        ve.endB,
			DurationSec: dur,
			PeakTimeA:   ve.peakTimeA,
			PeakTimeB:   ve.peakTimeB,
			PeakScore:   ve.peakScore,
			MeanSSIM:    ve.meanSSIM,
			ChangedPct:  ve.changedPct,
			Boxes:       ve.boxes,
		})
	}

	sort.Slice(events, func(i, j int) bool {
		if math.Abs(events[i].StartA-events[j].StartA) > 0.05 {
			return events[i].StartA < events[j].StartA
		}
		return events[i].StartB < events[j].StartB
	})
	for i := range events {
		events[i].ID = fmt.Sprintf("ev-%03d", i+1)
	}

	anomalyByEvent := make(map[string]*visualEventPending, len(visualEvents))
	for i := range visualEvents {
		ve := &visualEvents[i]
		for j := range events {
			if events[j].Kind == EventVisualEdit && math.Abs(events[j].PeakTimeA-ve.peakTimeA) < 0.001 && math.Abs(events[j].StartA-ve.startA) < 0.001 {
				anomalyByEvent[events[j].ID] = ve
				break
			}
		}
	}

	// Stage 3: Extract HD evidence frames & render heatmap overlays (parallelized!)
	images := make(map[string][]byte, len(events)*3)
	var imgMu sync.Mutex
	evW, evH := ffmpeg.ScaledDimensions(effWA, effHA, opts.EvidenceWidth)

	evWorkers := min(4, max(1, len(events)))
	evJobs := make(chan int, len(events))
	for i := range events {
		evJobs <- i
	}
	close(evJobs)

	var doneCount int
	var evWG sync.WaitGroup
	evWG.Add(evWorkers)
	for wi := 0; wi < evWorkers; wi++ {
		go func() {
			defer evWG.Done()
			for idx := range evJobs {
				if ctx.Err() != nil {
					return
				}
				ev := &events[idx]
				var imgA, imgB *image.NRGBA
				var keyA, keyB, keyH string
				var pngA, pngB, pngH []byte

				if ev.Kind != EventInserted {
					if fA, err := srcA.extractFrame(ctx, bins, ev.PeakTimeA, evW); err == nil {
						imgA = fA.ToNRGBA()
						if b, err := ffmpeg.EncodePNG(imgA); err == nil {
							keyA, pngA = ev.ID+"_a.png", b
						}
					}
				} else {
					imgA = ffmpeg.BlankNRGBA(evW, evH)
					if b, err := ffmpeg.EncodePNG(imgA); err == nil {
						keyA, pngA = ev.ID+"_a.png", b
					}
				}

				if ev.Kind != EventDeleted {
					if fB, err := srcB.extractFrame(ctx, bins, ev.PeakTimeB, evW); err == nil {
						imgB = fB.ToNRGBA()
						if b, err := ffmpeg.EncodePNG(imgB); err == nil {
							keyB, pngB = ev.ID+"_b.png", b
						}
					}
				} else {
					imgB = ffmpeg.BlankNRGBA(evW, evH)
					if b, err := ffmpeg.EncodePNG(imgB); err == nil {
						keyB, pngB = ev.ID+"_b.png", b
					}
				}

				if ev.Kind == EventVisualEdit && imgA != nil {
					if pend, ok := anomalyByEvent[ev.ID]; ok && len(pend.peakAnomalyMap) > 0 {
						heat := vision.RenderHeatmapOverlay(imgA, pend.peakAnomalyMap, pend.mapW, pend.mapH, ev.Boxes, cmpCfg.Threshold, cropTop, cropBot)
						if b, err := ffmpeg.EncodePNG(heat); err == nil {
							keyH, pngH = ev.ID+"_heat.png", b
						}
					}
				}

				imgMu.Lock()
				if keyA != "" {
					images[keyA] = pngA
					ev.ImageAKey = keyA
				}
				if keyB != "" {
					images[keyB] = pngB
					ev.ImageBKey = keyB
				}
				if keyH != "" {
					images[keyH] = pngH
					ev.HeatmapKey = keyH
				}
				doneCount++
				curDone := doneCount
				imgMu.Unlock()

				pct := 87.0 + 12.0*float64(curDone)/float64(max(1, len(events)))
				reportProgress("evidence", fmt.Sprintf("阶段 3/3：生成高清差异证据截图 (%d/%d)...", curDone, len(events)), pct, cutCount, len(visualEvents))
			}
		}()
	}
	evWG.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	summary := Summary{
		TotalEvents: len(events),
		ElapsedSec:  time.Since(startedAt).Seconds(),
		Notes:       notes,
	}
	for _, ev := range events {
		switch ev.Kind {
		case EventDeleted:
			summary.DeletedCount++
			summary.DeletedTotalSec += ev.DurationSec
		case EventInserted:
			summary.InsertedCount++
			summary.InsertedTotalSec += ev.DurationSec
		case EventReplaced:
			summary.ReplacedCount++
		case EventVisualEdit:
			summary.VisualEditCount++
		}
	}
	if infoA.Duration > 0 {
		summary.MatchedCoverageA = math.Min(100, totalMatchedDur/infoA.Duration*100.0)
	}

	reportProgress("done", fmt.Sprintf("对比完成！共发现 %d 处差异（时间轴 %d 处，画面局部 %d 处）", summary.TotalEvents, cutCount, summary.VisualEditCount), 100, cutCount, summary.VisualEditCount)

	return &Report{
		JobID:     fmt.Sprintf("vd-%d", time.Now().UnixMilli()),
		CreatedAt: time.Now().Format("2006-01-02 15:04:05"),
		Options:   opts,
		VideoA:    infoA,
		VideoB:    infoB,
		Timeline:  timeline,
		Events:    events,
		Summary:   summary,
		Images:    images,
	}, nil
}

// resolveFineFPS locks the fine-scan sampling rate to an ODD integer divisor of native FPS
// (e.g., stride=5 => 24000/5005 on 23.976fps) whenever both videos share native FPS.
// Odd stride guarantees FFmpeg's fps:round=near slot boundaries land at half-frames (±20.8ms margin),
// making MP4 (1/24000) and MKV (1/1000) 100% frame-locked with zero periodic rounding splits!
func resolveFineFPS(infoA, infoB *ffmpeg.VideoInfo, requested float64) (float64, string, float64) {
	if requested <= 0 {
		requested = 4.0
	}
	if infoA != nil && infoB != nil && math.Abs(infoA.FPS-infoB.FPS) < 0.05 && infoA.FPSNum > 0 && infoA.FPSDen > 0 {
		stride := max(1, int(math.Round(infoA.FPS/requested)))
		if stride > 1 && stride%2 == 0 {
			stride--
		}
		actual := infoA.FPS / float64(stride)
		filter := fmt.Sprintf("%d/%d", infoA.FPSNum, infoA.FPSDen*stride)
		phaseOffset := float64(stride-1) / (2.0 * infoA.FPS)
		return actual, filter, phaseOffset
	}
	return requested, "", 0
}

// tryFastConstantOffset probes 6 evenly-spaced 1.2s checkpoints across the episode (< 2.5s total)
// at EXACT NATIVE FPS with frame-aligned search windows (zero sub-frame -ss rounding error!).
func tryFastConstantOffset(
	ctx context.Context,
	bins ffmpeg.Binaries,
	srcA, srcB videoSource,
	crossGrade bool,
	cropTop, cropBot float64,
) ([]align.Segment, bool) {
	infoA, infoB := srcA.info, srcB.info
	minDur := math.Min(infoA.Duration, infoB.Duration)
	durDiff := math.Abs(infoA.Duration - infoB.Duration)
	// Allow up to 4 minutes duration difference (common for Netflix international dubbing credits!)
	if minDur < 24.0 || durDiff > 240.0 {
		return nil, false
	}

	probeFPS := infoA.FPS
	if probeFPS < 10 || probeFPS > 65 {
		probeFPS = 24.0
	}
	probeFilter := ""
	if infoA.FPSNum > 0 && infoA.FPSDen > 0 {
		probeFilter = fmt.Sprintf("%d/%d", infoA.FPSNum, infoA.FPSDen)
	}
	frameDur := 1.0 / probeFPS
	effW, effH := srcA.effDims()
	w, h := ffmpeg.ScaledDimensions(effW, effH, 120)

	maeLimit0 := 15.0
	maeLimitChk := 18.0
	if crossGrade {
		maeLimit0 = 26.0
		maeLimitChk = 28.0
	}

	// Step 1: Discover exact native-frame offset at 24% checkpoint within ±12s
	searchMargin := math.Min(15.0, math.Max(6.0, math.Min(durDiff, 12.0)+2.0))
	t0 := math.Round((minDur*0.24)*probeFPS) * frameDur
	off0, mae0, ok := probeCheckpointOffset(ctx, bins, srcA, srcB, t0, 0, searchMargin, probeFPS, probeFilter, w, h, cropTop, cropBot)
	if !ok || mae0 > maeLimit0 {
		return nil, false
	}

	// Step 2: Verify 5 additional checkpoints across the entire timeline in parallel
	fracs := []float64{0.08, 0.40, 0.56, 0.72, 0.88}
	type chkRes struct {
		off float64
		mae float64
		ok  bool
	}
	results := make([]chkRes, len(fracs))
	var wg sync.WaitGroup
	wg.Add(len(fracs))
	for i, f := range fracs {
		go func(idx int, frac float64) {
			defer wg.Done()
			t := math.Round((minDur*frac)*probeFPS) * frameDur
			off, mae, ok := probeCheckpointOffset(ctx, bins, srcA, srcB, t, off0, 0.5, probeFPS, probeFilter, w, h, cropTop, cropBot)
			results[idx] = chkRes{off: off, mae: mae, ok: ok}
		}(i, f)
	}
	wg.Wait()

	var validOffsets []float64
	validOffsets = append(validOffsets, off0)
	for _, r := range results {
		if r.ok && r.mae <= maeLimitChk && math.Abs(r.off-off0) <= 0.09 {
			validOffsets = append(validOffsets, r.off)
		}
	}
	if len(validOffsets) < 5 {
		return nil, false
	}
	sort.Float64s(validOffsets)
	exactOffset := validOffsets[len(validOffsets)/2]

	if math.Abs(infoA.FPS-infoB.FPS) < 0.05 {
		exactOffset = math.Round(exactOffset*probeFPS) * frameDur
	}
	if math.Abs(exactOffset) < 0.5*frameDur {
		exactOffset = 0
	}

	startA := math.Max(0, -exactOffset)
	endA := math.Min(infoA.Duration, infoB.Duration-exactOffset)
	if endA <= startA+5.0 {
		return nil, false
	}

	seg := align.Segment{
		Kind:       align.SegmentMatched,
		StartA:     startA,
		EndA:       endA,
		StartB:     startA + exactOffset,
		EndB:       endA + exactOffset,
		OffsetSec:  exactOffset,
		Confidence: 0.98,
	}
	trimMatchedEnds(ctx, bins, srcA, srcB, &seg, cropTop, cropBot)
	tl := tightenAndReclassifyGaps([]align.Segment{seg}, infoA.Duration, infoB.Duration)
	return tl, true
}

func probeCheckpointOffset(
	ctx context.Context,
	bins ffmpeg.Binaries,
	srcA, srcB videoSource,
	tA, centerOffset, searchMargin, fps float64,
	fpsFilter string,
	w, h int,
	cropTop, cropBot float64,
) (float64, float64, bool) {
	durA, durB := srcA.info.Duration, srcB.info.Duration
	frameDur := 1.0 / fps
	probeFrames := int(math.Round(1.2 * fps))
	probeDur := float64(probeFrames) * frameDur
	if tA+probeDur > durA {
		tA = math.Max(0, math.Floor((durA-probeDur)*fps)*frameDur)
	}

	marginFrames := max(2, int(math.Round(searchMargin*fps)))
	centerB := math.Round((tA+centerOffset)*fps) * frameDur
	bStart := centerB - float64(marginFrames)*frameDur
	if bStart < 0 {
		bStart = 0
	}
	bEnd := math.Min(durB, centerB+probeDur+float64(marginFrames)*frameDur)
	bDur := bEnd - bStart
	if bDur < probeDur {
		return 0, 255, false
	}

	var fa, fb []storedFrame
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = srcA.stream(ctx, bins, ffmpeg.StreamOptions{
			StartSec: tA, DurationSec: probeDur, FPS: fps, FPSFilter: fpsFilter, Width: w, Height: h,
			CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
		}, func(f ffmpeg.RGBFrame) error {
			cp := make([]byte, len(f.Data))
			copy(cp, f.Data)
			fa = append(fa, storedFrame{ts: f.Timestamp, data: cp})
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		_ = srcB.stream(ctx, bins, ffmpeg.StreamOptions{
			StartSec: bStart, DurationSec: bDur, FPS: fps, FPSFilter: fpsFilter, Width: w, Height: h,
			CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
		}, func(f ffmpeg.RGBFrame) error {
			cp := make([]byte, len(f.Data))
			copy(cp, f.Data)
			fb = append(fb, storedFrame{ts: f.Timestamp, data: cp})
			return nil
		})
	}()
	wg.Wait()

	if len(fa) < 6 || len(fb) < len(fa) {
		return 0, 255, false
	}

	bestMAE := math.MaxFloat64
	bestOff := centerOffset
	for lag := 0; lag <= len(fb)-len(fa); lag++ {
		var s float64
		for i := range fa {
			s += vision.QuickFrameMAE(fa[i].data, fb[lag+i].data, w, h, 0, 0)
		}
		m := s / float64(len(fa))
		candOff := fb[lag].ts - fa[0].ts
		if m < bestMAE-0.02 || (math.Abs(m-bestMAE) <= 0.02 && math.Abs(candOff-centerOffset) < math.Abs(bestOff-centerOffset)) {
			bestMAE = m
			bestOff = candOff
		}
	}
	return bestOff, bestMAE, true
}

func trimMatchedEnds(ctx context.Context, bins ffmpeg.Binaries, srcA, srcB videoSource, seg *align.Segment, cropTop, cropBot float64) {
	const checkFPS = 4.0
	const edgeSpan = 4.0
	effW, effH := srcA.effDims()
	w, h := ffmpeg.ScaledDimensions(effW, effH, 120)
	matchPair := func(a, b []byte) bool {
		if vision.QuickFrameMAE(a, b, w, h, 0, 0) < 22.0 {
			return true
		}
		fpA := vision.ComputeFingerprint(0, 0, a, w, h)
		fpB := vision.ComputeFingerprint(0, 0, b, w, h)
		return vision.FingerprintSimilarity(fpA, fpB) >= 0.68
	}

	streamEdge := func(startA, dur float64) ([]storedFrame, []storedFrame) {
		var fa, fb []storedFrame
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = srcA.stream(ctx, bins, ffmpeg.StreamOptions{
				StartSec: startA, DurationSec: dur, FPS: checkFPS, Width: w, Height: h,
				CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
			}, func(f ffmpeg.RGBFrame) error {
				cp := make([]byte, len(f.Data))
				copy(cp, f.Data)
				fa = append(fa, storedFrame{ts: f.Timestamp, data: cp})
				return nil
			})
		}()
		go func() {
			defer wg.Done()
			_ = srcB.stream(ctx, bins, ffmpeg.StreamOptions{
				StartSec: math.Max(0, startA+seg.OffsetSec), DurationSec: dur, FPS: checkFPS, Width: w, Height: h,
				CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
			}, func(f ffmpeg.RGBFrame) error {
				cp := make([]byte, len(f.Data))
				copy(cp, f.Data)
				fb = append(fb, storedFrame{ts: f.Timestamp, data: cp})
				return nil
			})
		}()
		wg.Wait()
		return fa, fb
	}

	fa, fb := streamEdge(seg.StartA, math.Min(edgeSpan, seg.EndA-seg.StartA))
	n := min(len(fa), len(fb))
	for k := 0; k < n; k++ {
		if matchPair(fa[k].data, fb[k].data) {
			if k >= 2 {
				seg.StartA = fa[k].ts
				seg.StartB = seg.StartA + seg.OffsetSec
			}
			break
		}
	}
}

func runFullCoarseAlignment(
	ctx context.Context,
	bins ffmpeg.Binaries,
	opts Options,
	srcA, srcB videoSource,
	cropTop, cropBot float64,
	reportProgress func(stage, msg string, pct float64, cuts, edits int),
) ([]align.Segment, error) {
	infoA, infoB := srcA.info, srcB.info
	reportProgress("coarse", "阶段 1/3：跳 B 帧流式提取两路视频时间轴指纹...", 8, 0, 0)
	effW, effH := srcA.effDims()
	coarseW, coarseH := ffmpeg.ScaledDimensions(effW, effH, 160)
	coarseOpts := ffmpeg.StreamOptions{
		FPS:           opts.CoarseFPS,
		Width:         coarseW,
		Height:        coarseH,
		CropTopPct:    cropTop,
		CropBottomPct: cropBot,
		SkipNonRef:    true,
		FastScale:     true,
	}

	var fpsA, fpsB []vision.FrameFingerprint
	var errA, errB error
	var wg sync.WaitGroup
	var progMu sync.Mutex
	var progA, progB float64

	updateCoarseProg := func() {
		progMu.Lock()
		p := 8.0 + 24.0*0.5*(progA+progB)
		pctText := 50 * (progA + progB)
		progMu.Unlock()
		reportProgress("coarse", fmt.Sprintf("阶段 1/3：流式提取时间轴指纹 (%.0f%%)...", pctText), p, 0, 0)
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		errA = srcA.stream(ctx, bins, coarseOpts, func(f ffmpeg.RGBFrame) error {
			fpsA = append(fpsA, vision.ComputeFingerprint(f.Index, f.Timestamp, f.Data, f.Width, f.Height))
			if infoA.Duration > 0 && f.Index%12 == 0 {
				progMu.Lock()
				progA = math.Min(1.0, f.Timestamp/infoA.Duration)
				progMu.Unlock()
				updateCoarseProg()
			}
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		errB = srcB.stream(ctx, bins, coarseOpts, func(f ffmpeg.RGBFrame) error {
			fpsB = append(fpsB, vision.ComputeFingerprint(f.Index, f.Timestamp, f.Data, f.Width, f.Height))
			if infoB.Duration > 0 && f.Index%12 == 0 {
				progMu.Lock()
				progB = math.Min(1.0, f.Timestamp/infoB.Duration)
				progMu.Unlock()
				updateCoarseProg()
			}
			return nil
		})
	}()
	wg.Wait()
	if errA != nil {
		return nil, fmt.Errorf("提取视频 A 指纹失败: %w", errA)
	}
	if errB != nil {
		return nil, fmt.Errorf("提取视频 B 指纹失败: %w", errB)
	}

	reportProgress("align", "阶段 1/3：正在执行分段时序对齐（识别删减/插片/偏移）...", 34, 0, 0)
	timeline := align.AlignTimelines(fpsA, fpsB, opts.CoarseFPS, infoA.Duration, infoB.Duration)

	reportProgress("align", "阶段 1/3：正在校准各匹配片段亚秒级偏移与精确边界...", 38, 0, 0)
	for i := range timeline {
		if timeline[i].Kind != align.SegmentMatched {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		seg := &timeline[i]
		if seg.EndA-seg.StartA >= 1.0 {
			refinedOffset := calibrateSegmentOffset(ctx, bins, srcA, srcB, *seg, cropTop, cropBot)
			seg.OffsetSec = refinedOffset

			minA, minB := 0.0, 0.0
			for p := i - 1; p >= 0; p-- {
				if timeline[p].Kind == align.SegmentMatched {
					minA, minB = timeline[p].EndA, timeline[p].EndB
					break
				}
			}
			maxA, maxB := infoA.Duration, infoB.Duration
			for n := i + 1; n < len(timeline); n++ {
				if timeline[n].Kind == align.SegmentMatched {
					maxA, maxB = timeline[n].StartA, timeline[n].StartB
					break
				}
			}
			minA = math.Max(minA, minB-refinedOffset)
			maxA = math.Min(maxA, maxB-refinedOffset)

			expandSegmentBoundaries(ctx, bins, srcA, srcB, seg, minA, maxA, cropTop, cropBot)

			seg.StartA = math.Max(minA, math.Min(maxA, seg.StartA))
			seg.EndA = math.Max(seg.StartA, math.Min(maxA, seg.EndA))
			seg.StartB = math.Max(0, math.Min(infoB.Duration, seg.StartA+refinedOffset))
			seg.EndB = math.Max(seg.StartB, math.Min(infoB.Duration, seg.EndA+refinedOffset))
		}
	}

	return tightenAndReclassifyGaps(timeline, infoA.Duration, infoB.Duration), nil
}

func countTimelineCuts(timeline []align.Segment) int {
	c := 0
	for _, s := range timeline {
		if s.Kind != align.SegmentMatched {
			c++
		}
	}
	return c
}

func buildTimelineEvents(timeline []align.Segment) []DiffEvent {
	var events []DiffEvent
	for _, seg := range timeline {
		switch seg.Kind {
		case align.SegmentDeleted:
			dur := seg.EndA - seg.StartA
			events = append(events, DiffEvent{
				Kind:        EventDeleted,
				Title:       fmt.Sprintf("片段删减 (-%.1fs)", dur),
				Description: fmt.Sprintf("原版 %s – %s 在对比版中被删减（约 %.1f 秒）", fmtTime(seg.StartA), fmtTime(seg.EndA), dur),
				StartA:      seg.StartA, EndA: seg.EndA, StartB: seg.StartB, EndB: seg.EndB,
				DurationSec: dur, PeakTimeA: 0.5 * (seg.StartA + seg.EndA), PeakTimeB: seg.StartB, PeakScore: 1.0,
			})
		case align.SegmentInserted:
			dur := seg.EndB - seg.StartB
			events = append(events, DiffEvent{
				Kind:        EventInserted,
				Title:       fmt.Sprintf("新增片段 (+%.1fs)", dur),
				Description: fmt.Sprintf("对比版 %s – %s 新增了原版不存在的内容（约 %.1f 秒）", fmtTime(seg.StartB), fmtTime(seg.EndB), dur),
				StartA:      seg.StartA, EndA: seg.EndA, StartB: seg.StartB, EndB: seg.EndB,
				DurationSec: dur, PeakTimeA: seg.StartA, PeakTimeB: 0.5 * (seg.StartB + seg.EndB), PeakScore: 1.0,
			})
		case align.SegmentReplaced:
			durA := seg.EndA - seg.StartA
			durB := seg.EndB - seg.StartB
			events = append(events, DiffEvent{
				Kind:        EventReplaced,
				Title:       fmt.Sprintf("片段替换 (%.1fs → %.1fs)", durA, durB),
				Description: fmt.Sprintf("原版 %s–%s 与对比版 %s–%s 画面完全不同", fmtTime(seg.StartA), fmtTime(seg.EndA), fmtTime(seg.StartB), fmtTime(seg.EndB)),
				StartA:      seg.StartA, EndA: seg.EndA, StartB: seg.StartB, EndB: seg.EndB,
				DurationSec: math.Max(durA, durB), PeakTimeA: 0.5 * (seg.StartA + seg.EndA), PeakTimeB: 0.5 * (seg.StartB + seg.EndB), PeakScore: 1.0,
			})
		}
	}
	return events
}

func calibrateSegmentOffset(
	ctx context.Context,
	bins ffmpeg.Binaries,
	srcA, srcB videoSource,
	seg align.Segment,
	cropTop, cropBot float64,
) float64 {
	infoA, infoB := srcA.info, srcB.info
	calibFPS := infoA.FPS
	if calibFPS < 10 || calibFPS > 65 {
		calibFPS = 16.0
	}
	calibFilter := ""
	if infoA.FPSNum > 0 && infoA.FPSDen > 0 {
		calibFilter = fmt.Sprintf("%d/%d", infoA.FPSNum, infoA.FPSDen)
	}
	frameDur := 1.0 / calibFPS

	const searchMargin = 0.75
	segDur := seg.EndA - seg.StartA
	probeDur := math.Min(2.0, math.Max(0.8, segDur*0.6))
	probeStartA := math.Round((seg.StartA+math.Max(0, (segDur-probeDur)*0.5))*calibFPS) * frameDur

	marginFrames := max(2, int(math.Round(searchMargin*calibFPS)))
	centerB := math.Round((probeStartA+seg.OffsetSec)*calibFPS) * frameDur
	probeStartB := math.Max(0, centerB-float64(marginFrames)*frameDur)
	probeEndB := math.Min(infoB.Duration, centerB+probeDur+float64(marginFrames)*frameDur)
	probeDurB := probeEndB - probeStartB
	if probeDurB <= 0.3 {
		return seg.OffsetSec
	}

	effW, effH := srcA.effDims()
	w, h := ffmpeg.ScaledDimensions(effW, effH, 120)

	var framesA, framesB []storedFrame
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = srcA.stream(ctx, bins, ffmpeg.StreamOptions{
			StartSec: probeStartA, DurationSec: probeDur, FPS: calibFPS, FPSFilter: calibFilter, Width: w, Height: h,
			CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
		}, func(f ffmpeg.RGBFrame) error {
			cp := make([]byte, len(f.Data))
			copy(cp, f.Data)
			framesA = append(framesA, storedFrame{ts: f.Timestamp, data: cp})
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		_ = srcB.stream(ctx, bins, ffmpeg.StreamOptions{
			StartSec: probeStartB, DurationSec: probeDurB, FPS: calibFPS, FPSFilter: calibFilter, Width: w, Height: h,
			CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
		}, func(f ffmpeg.RGBFrame) error {
			cp := make([]byte, len(f.Data))
			copy(cp, f.Data)
			framesB = append(framesB, storedFrame{ts: f.Timestamp, data: cp})
			return nil
		})
	}()
	wg.Wait()

	if len(framesA) < 4 || len(framesB) < 4 {
		return seg.OffsetSec
	}

	bestMAE := math.MaxFloat64
	bestOffset := seg.OffsetSec
	minOverlap := max(4, len(framesA)/2)

	for lag := -(len(framesA) / 2); lag <= len(framesB)-minOverlap; lag++ {
		iStart := max(0, -lag)
		iEnd := min(len(framesA), len(framesB)-lag)
		overlap := iEnd - iStart
		if overlap < minOverlap {
			continue
		}
		var maeSum float64
		for i := iStart; i < iEnd; i++ {
			maeSum += vision.QuickFrameMAE(framesA[i].data, framesB[lag+i].data, w, h, 0, 0)
		}
		avgMAE := maeSum / float64(overlap)
		if avgMAE < bestMAE {
			bestMAE = avgMAE
			bestOffset = framesB[lag+iStart].ts - framesA[iStart].ts
		}
	}
	if math.Abs(infoA.FPS-infoB.FPS) < 0.05 {
		bestOffset = math.Round(bestOffset*calibFPS) * frameDur
	}
	return bestOffset
}

func expandSegmentBoundaries(
	ctx context.Context,
	bins ffmpeg.Binaries,
	srcA, srcB videoSource,
	seg *align.Segment,
	minA, maxA float64,
	cropTop, cropBot float64,
) {
	const (
		expandFPS = 8.0
		maxSpan   = 6.0
	)
	effW, effH := srcA.effDims()
	w, h := ffmpeg.ScaledDimensions(effW, effH, 120)

	framesMatch := func(a, b []byte) bool {
		if vision.QuickFrameMAE(a, b, w, h, 0, 0) < 20.0 {
			return true
		}
		fpA := vision.ComputeFingerprint(0, 0, a, w, h)
		fpB := vision.ComputeFingerprint(0, 0, b, w, h)
		return vision.FingerprintSimilarity(fpA, fpB) >= 0.70
	}

	streamPair := func(startA, dur float64) ([]storedFrame, []storedFrame) {
		var fa, fb []storedFrame
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = srcA.stream(ctx, bins, ffmpeg.StreamOptions{
				StartSec: startA, DurationSec: dur, FPS: expandFPS, Width: w, Height: h,
				CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
			}, func(f ffmpeg.RGBFrame) error {
				cp := make([]byte, len(f.Data))
				copy(cp, f.Data)
				fa = append(fa, storedFrame{ts: f.Timestamp, data: cp})
				return nil
			})
		}()
		go func() {
			defer wg.Done()
			_ = srcB.stream(ctx, bins, ffmpeg.StreamOptions{
				StartSec: math.Max(0, startA+seg.OffsetSec), DurationSec: dur, FPS: expandFPS, Width: w, Height: h,
				CropTopPct: cropTop, CropBottomPct: cropBot, FastScale: true,
			}, func(f ffmpeg.RGBFrame) error {
				cp := make([]byte, len(f.Data))
				copy(cp, f.Data)
				fb = append(fb, storedFrame{ts: f.Timestamp, data: cp})
				return nil
			})
		}()
		wg.Wait()
		return fa, fb
	}

	if backAvail := seg.StartA - minA; backAvail > 0.15 {
		span := math.Min(maxSpan, backAvail)
		winStart := seg.StartA - span
		fa, fb := streamPair(winStart, span)
		n := min(len(fa), len(fb))
		misses := 0
		newStart := seg.StartA
		for k := n - 1; k >= 0; k-- {
			if framesMatch(fa[k].data, fb[k].data) {
				misses = 0
				newStart = math.Max(minA, fa[k].ts)
			} else {
				misses++
				if misses >= 2 {
					break
				}
			}
		}
		if newStart-minA < 0.25 {
			newStart = minA
		}
		seg.StartA = newStart
	}

	if fwdAvail := maxA - seg.EndA; fwdAvail > 0.15 {
		span := math.Min(maxSpan, fwdAvail)
		winStart := seg.EndA
		fa, fb := streamPair(winStart, span)
		n := min(len(fa), len(fb))
		misses := 0
		newEnd := seg.EndA
		for k := 0; k < n; k++ {
			if framesMatch(fa[k].data, fb[k].data) {
				misses = 0
				newEnd = math.Min(maxA, fa[k].ts+1.0/expandFPS)
			} else {
				misses++
				if misses >= 2 {
					break
				}
			}
		}
		if maxA-newEnd < 0.25 {
			newEnd = maxA
		}
		seg.EndA = newEnd
	}
}

func tightenAndReclassifyGaps(timeline []align.Segment, durA, durB float64) []align.Segment {
	var matched []align.Segment
	for _, s := range timeline {
		if s.Kind == align.SegmentMatched && s.EndA > s.StartA+0.1 {
			matched = append(matched, s)
		}
	}
	if len(matched) == 0 {
		return timeline
	}

	const minGapSec = 0.35
	var out []align.Segment
	curA, curB := 0.0, 0.0

	emitGap := func(nextA, nextB float64) {
		gA := nextA - curA
		gB := nextB - curB
		if gA < minGapSec && gB < minGapSec {
			return
		}
		switch {
		case gA >= minGapSec && gB < minGapSec:
			midB := 0.5 * (curB + nextB)
			out = append(out, align.Segment{
				Kind: align.SegmentDeleted, StartA: curA, EndA: nextA, StartB: midB, EndB: midB,
			})
		case gB >= minGapSec && gA < minGapSec:
			midA := 0.5 * (curA + nextA)
			out = append(out, align.Segment{
				Kind: align.SegmentInserted, StartA: midA, EndA: midA, StartB: curB, EndB: nextB,
			})
		default:
			out = append(out, align.Segment{
				Kind: align.SegmentReplaced, StartA: curA, EndA: nextA, StartB: curB, EndB: nextB,
			})
		}
	}

	for _, m := range matched {
		if m.StartA < curA {
			shift := curA - m.StartA
			m.StartA += shift
			m.StartB += shift
		}
		if m.StartB < curB {
			shift := curB - m.StartB
			m.StartA += shift
			m.StartB += shift
		}
		if m.EndA <= m.StartA || m.EndB <= m.StartB {
			continue
		}
		emitGap(m.StartA, m.StartB)
		out = append(out, m)
		curA = m.EndA
		curB = m.EndB
	}
	emitGap(durA, durB)
	return out
}

type storedFrame struct {
	ts   float64
	data []byte
}

type visualEventPending struct {
	startA         float64
	endA           float64
	startB         float64
	endB           float64
	peakTimeA      float64
	peakTimeB      float64
	peakScore      float32
	meanSSIM       float64
	changedPct     float64
	boxes          []vision.DiffBox
	hitFrames      int
	peakAnomalyMap []float32
	mapW           int
	mapH           int
}

type frameHit struct {
	seq        int
	tsA        float64
	tsB        float64
	peakScore  float32
	meanSSIM   float64
	changedPct float64
	boxes      []vision.DiffBox
	anomalyMap []float32
}

// scanMatchedSegmentStream launches ONE persistent FFmpeg pair per matched segment,
// piping cropped + tone-mapped RGB24 frames straight to a multi-core SSIM worker pool.
func scanMatchedSegmentStream(
	ctx context.Context,
	bins ffmpeg.Binaries,
	srcA, srcB videoSource,
	seg align.Segment,
	fineFPS float64,
	fpsFilter string,
	phaseOffsetSec float64,
	w, h int,
	cmpCfg vision.CompareConfig,
	abortOnDesync bool,
	onProgress func(doneSec float64),
) ([]visualEventPending, bool, error) {
	segDur := seg.EndA - seg.StartA
	if segDur <= 0.1 {
		return nil, false, nil
	}

	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()

	frameBytes := w * h * 3
	bufPool := &sync.Pool{
		New: func() any { return make([]byte, frameBytes) },
	}

	type refFrame struct {
		ts   float64
		data []byte
	}
	chA := make(chan refFrame, 16)
	chB := make(chan refFrame, 16)

	var errA, errB error
	var decWG sync.WaitGroup
	decWG.Add(2)

	go func() {
		defer decWG.Done()
		defer close(chA)
		errA = srcA.stream(streamCtx, bins, ffmpeg.StreamOptions{
			StartSec:       seg.StartA,
			DurationSec:    segDur,
			FPS:            fineFPS,
			FPSFilter:      fpsFilter,
			PhaseOffsetSec: phaseOffsetSec,
			Width:          w,
			Height:         h,
		}, func(f ffmpeg.RGBFrame) error {
			buf := bufPool.Get().([]byte)
			copy(buf, f.Data)
			select {
			case chA <- refFrame{ts: f.Timestamp, data: buf}:
				return nil
			case <-streamCtx.Done():
				bufPool.Put(buf)
				return streamCtx.Err()
			}
		})
	}()

	go func() {
		defer decWG.Done()
		defer close(chB)
		bStart := math.Max(0, seg.StartA+seg.OffsetSec)
		errB = srcB.stream(streamCtx, bins, ffmpeg.StreamOptions{
			StartSec:       bStart,
			DurationSec:    segDur + 1.0/fineFPS,
			FPS:            fineFPS,
			FPSFilter:      fpsFilter,
			PhaseOffsetSec: phaseOffsetSec,
			Width:          w,
			Height:         h,
		}, func(f ffmpeg.RGBFrame) error {
			buf := bufPool.Get().([]byte)
			copy(buf, f.Data)
			select {
			case chB <- refFrame{ts: f.Timestamp, data: buf}:
				return nil
			case <-streamCtx.Done():
				bufPool.Put(buf)
				return streamCtx.Err()
			}
		})
	}()

	type cmpJob struct {
		seq   int
		a     refFrame
		bPrev *refFrame
		bCur  refFrame
		bNext *refFrame
	}

	workers := max(2, runtime.NumCPU())
	jobCh := make(chan cmpJob, workers*2)

	var hitMu sync.Mutex
	var allHits []frameHit
	var desyncMu sync.Mutex
	var desyncTriggered bool
	desyncFlags := make(map[int]bool)

	var workWG sync.WaitGroup
	workWG.Add(workers)
	for wi := 0; wi < workers; wi++ {
		go func() {
			defer workWG.Done()
			for job := range jobCh {
				chosen := job.bCur
				if job.bPrev != nil || job.bNext != nil {
					bestMAE := vision.QuickFrameMAE(job.a.data, job.bCur.data, w, h, cmpCfg.CropTopPct, cmpCfg.CropBottomPct)
					// Only borrow an adjacent sampled frame when bCur actually exhibits a real scene-cut/VFR jitter (> 3.0 MAE)
					if bestMAE > 3.0 {
						if job.bPrev != nil {
							if m := vision.QuickFrameMAE(job.a.data, job.bPrev.data, w, h, cmpCfg.CropTopPct, cmpCfg.CropBottomPct); m < bestMAE*0.85 {
								bestMAE = m
								chosen = *job.bPrev
							}
						}
						if job.bNext != nil {
							if m := vision.QuickFrameMAE(job.a.data, job.bNext.data, w, h, cmpCfg.CropTopPct, cmpCfg.CropBottomPct); m < bestMAE*0.85 {
								chosen = *job.bNext
							}
						}
					}
				}

				diffRes := vision.CompareFramesAligned(job.a.data, chosen.data, w, h, cmpCfg)
				if len(diffRes.Boxes) > 0 {
					hitMu.Lock()
					allHits = append(allHits, frameHit{
						seq:        job.seq,
						tsA:        job.a.ts,
						tsB:        chosen.ts,
						peakScore:  diffRes.PeakAnomaly,
						meanSSIM:   diffRes.MeanSSIM,
						changedPct: diffRes.ChangedPct,
						boxes:      diffRes.Boxes,
						anomalyMap: diffRes.AnomalyMap,
					})
					hitMu.Unlock()
				}

				// Guard against hidden mid-video cuts when using constant-offset fast path,
				// but do NOT restart the whole scan over divergent end credits in the final 10% of the video!
				inEndCreditsZone := job.a.ts >= seg.EndA-math.Max(20.0, segDur*0.10)
				if abortOnDesync && !inEndCreditsZone && diffRes.MeanSSIM < 0.32 && diffRes.ChangedPct > 60.0 {
					desyncMu.Lock()
					desyncFlags[job.seq] = true
					need := max(12, int(math.Round(6.0*fineFPS)))
					run := 1
					for k := job.seq - 1; desyncFlags[k]; k-- {
						run++
					}
					for k := job.seq + 1; desyncFlags[k]; k++ {
						run++
					}
					if run >= need && !desyncTriggered {
						desyncTriggered = true
						cancelStream()
					}
					desyncMu.Unlock()
				}

				bufPool.Put(job.a.data)
				if job.bPrev != nil {
					bufPool.Put(job.bPrev.data)
				}
				bufPool.Put(job.bCur.data)
				if job.bNext != nil {
					bufPool.Put(job.bNext.data)
				}
			}
		}()
	}

	var bWindow []refFrame
	bDone := false
	fillB := func(minLen int) {
		for !bDone && len(bWindow) < minLen {
			f, ok := <-chB
			if !ok {
				bDone = true
				break
			}
			bWindow = append(bWindow, f)
		}
	}

	cloneRef := func(r refFrame) refFrame {
		cp := bufPool.Get().([]byte)
		copy(cp, r.data)
		return refFrame{ts: r.ts, data: cp}
	}

	seq := 0
	for fa := range chA {
		targetB := fa.ts + seg.OffsetSec
		fillB(3)
		for len(bWindow) >= 3 && math.Abs(bWindow[1].ts-targetB) < math.Abs(bWindow[0].ts-targetB) {
			if len(bWindow) >= 4 || math.Abs(bWindow[2].ts-targetB) < math.Abs(bWindow[1].ts-targetB) {
				bufPool.Put(bWindow[0].data)
				bWindow = bWindow[1:]
				fillB(3)
			} else {
				break
			}
		}

		if len(bWindow) == 0 {
			bufPool.Put(fa.data)
			continue
		}

		bestIdx := 0
		bestDist := math.Abs(bWindow[0].ts - targetB)
		for k := 1; k < len(bWindow); k++ {
			if d := math.Abs(bWindow[k].ts - targetB); d < bestDist {
				bestDist = d
				bestIdx = k
			}
		}

		job := cmpJob{
			seq:  seq,
			a:    fa,
			bCur: cloneRef(bWindow[bestIdx]),
		}
		if bestIdx > 0 {
			p := cloneRef(bWindow[bestIdx-1])
			job.bPrev = &p
		}
		if bestIdx+1 < len(bWindow) {
			n := cloneRef(bWindow[bestIdx+1])
			job.bNext = &n
		}

		select {
		case jobCh <- job:
		case <-streamCtx.Done():
			bufPool.Put(job.a.data)
			if job.bPrev != nil {
				bufPool.Put(job.bPrev.data)
			}
			bufPool.Put(job.bCur.data)
			if job.bNext != nil {
				bufPool.Put(job.bNext.data)
			}
		}

		for len(bWindow) > 3 {
			bufPool.Put(bWindow[0].data)
			bWindow = bWindow[1:]
		}

		seq++
		if onProgress != nil && seq%16 == 0 {
			onProgress(math.Min(segDur, fa.ts-seg.StartA))
		}
	}

	close(jobCh)
	for f := range chB {
		bufPool.Put(f.data)
	}
	for _, f := range bWindow {
		bufPool.Put(f.data)
	}

	workWG.Wait()
	decWG.Wait()

	if desyncTriggered {
		return nil, true, nil
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if errA != nil && streamCtx.Err() == nil {
		return nil, false, fmt.Errorf("精检解码视频 A 失败: %w", errA)
	}
	if errB != nil && streamCtx.Err() == nil {
		return nil, false, fmt.Errorf("精检解码视频 B 失败: %w", errB)
	}

	return clusterFrameHits(allHits, fineFPS, w, h), false, nil
}

func verifyVisualEventsNative(
	ctx context.Context,
	bins ffmpeg.Binaries,
	srcA, srcB videoSource,
	candidates []visualEventPending,
	w, h int,
	cmpCfg vision.CompareConfig,
) []visualEventPending {
	infoB := srcB.info
	nativeFPS := infoB.FPS
	if nativeFPS <= 1 || nativeFPS > 120 {
		nativeFPS = 24.0
	}
	nativeFilter := ""
	if infoB.FPSNum > 0 && infoB.FPSDen > 0 {
		nativeFilter = fmt.Sprintf("%d/%d", infoB.FPSNum, infoB.FPSDen)
	}

	results := make([]*visualEventPending, len(candidates))
	workers := min(max(2, runtime.NumCPU()), max(1, len(candidates)))
	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(workers)
	for wi := 0; wi < workers; wi++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				cand := candidates[idx]

				var aData []byte
				_ = srcA.stream(ctx, bins, ffmpeg.StreamOptions{
					StartSec:    cand.peakTimeA,
					DurationSec: 1.5 / nativeFPS,
					FPS:         nativeFPS,
					FPSFilter:   nativeFilter,
					Width:       w,
					Height:      h,
				}, func(f ffmpeg.RGBFrame) error {
					if aData == nil {
						aData = make([]byte, len(f.Data))
						copy(aData, f.Data)
					}
					return nil
				})
				if len(aData) != w*h*3 {
					cp := cand
					results[idx] = &cp
					continue
				}

				halfWin := 2.5 / nativeFPS
				bStart := math.Max(0, cand.peakTimeB-halfWin)
				bDur := 5.5 / nativeFPS
				var bFrames []storedFrame
				_ = srcB.stream(ctx, bins, ffmpeg.StreamOptions{
					StartSec:    bStart,
					DurationSec: bDur,
					FPS:         nativeFPS,
					FPSFilter:   nativeFilter,
					Width:       w,
					Height:      h,
				}, func(f ffmpeg.RGBFrame) error {
					cp := make([]byte, len(f.Data))
					copy(cp, f.Data)
					bFrames = append(bFrames, storedFrame{ts: f.Timestamp, data: cp})
					return nil
				})

				if len(bFrames) == 0 {
					cp := cand
					results[idx] = &cp
					continue
				}

				matchedClean := false
				var bestDiff vision.FrameDiffResult
				bestTSB := cand.peakTimeB
				bestMetric := math.MaxFloat64

				for _, bf := range bFrames {
					d := vision.CompareFramesAligned(aData, bf.data, w, h, cmpCfg)
					if len(d.Boxes) == 0 {
						matchedClean = true
						break
					}
					metric := d.ChangedPct + float64(d.PeakAnomaly)*10.0
					if metric < bestMetric {
						bestMetric = metric
						bestDiff = d
						bestTSB = bf.ts
					}
				}

				if matchedClean {
					continue
				}

				cp := cand
				cp.peakTimeB = bestTSB
				cp.boxes = bestDiff.Boxes
				cp.changedPct = bestDiff.ChangedPct
				cp.peakScore = bestDiff.PeakAnomaly
				cp.meanSSIM = bestDiff.MeanSSIM
				cp.peakAnomalyMap = bestDiff.AnomalyMap
				results[idx] = &cp
			}
		}()
	}
	wg.Wait()

	var verified []visualEventPending
	for _, r := range results {
		if r != nil {
			verified = append(verified, *r)
		}
	}
	return verified
}

func clusterFrameHits(hits []frameHit, fineFPS float64, w, h int) []visualEventPending {
	if len(hits) == 0 {
		return nil
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].tsA < hits[j].tsA })

	maxGapSec := math.Max(0.75, 2.5/fineFPS)
	var events []visualEventPending

	for _, hit := range hits {
		merged := false
		if len(events) > 0 {
			last := &events[len(events)-1]
			dt := hit.tsA - last.endA
			if dt <= maxGapSec && (dt <= 1.5/fineFPS || vision.BoxesSpatiallyRelated(last.boxes, hit.boxes, 0.08)) {
				last.endA = hit.tsA
				last.endB = hit.tsB
				last.hitFrames++
				if hit.peakScore > last.peakScore || (math.Abs(float64(hit.peakScore-last.peakScore)) < 0.04 && hit.changedPct > last.changedPct) {
					last.peakTimeA = hit.tsA
					last.peakTimeB = hit.tsB
					last.peakScore = hit.peakScore
					last.meanSSIM = hit.meanSSIM
					last.changedPct = hit.changedPct
					last.boxes = hit.boxes
					last.peakAnomalyMap = hit.anomalyMap
				}
				merged = true
			}
		}
		if !merged {
			events = append(events, visualEventPending{
				startA:         hit.tsA,
				endA:           hit.tsA,
				startB:         hit.tsB,
				endB:           hit.tsB,
				peakTimeA:      hit.tsA,
				peakTimeB:      hit.tsB,
				peakScore:      hit.peakScore,
				meanSSIM:       hit.meanSSIM,
				changedPct:     hit.changedPct,
				boxes:          hit.boxes,
				hitFrames:      1,
				peakAnomalyMap: hit.anomalyMap,
				mapW:           w,
				mapH:           h,
			})
		}
	}

	var filtered []visualEventPending
	for _, ev := range events {
		if ev.hitFrames >= 2 || (ev.peakScore >= 0.80 && ev.changedPct >= 0.40) {
			filtered = append(filtered, ev)
		}
	}
	return filtered
}

func fmtTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	totalMs := int(math.Round(sec * 1000))
	ms := totalMs % 1000
	totalSec := totalMs / 1000
	s := totalSec % 60
	m := (totalSec / 60) % 60
	h := totalSec / 3600
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d.%01d", h, m, s, ms/100)
	}
	return fmt.Sprintf("%02d:%02d.%01d", m, s, ms/100)
}
