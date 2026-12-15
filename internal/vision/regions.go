package vision

import (
	"image"
	"image/color"
	"math"
	"sort"
)

// DiffBox describes one localized modified region in both pixel and normalized [0..1] coordinates.
type DiffBox struct {
	X          int     `json:"x"`
	Y          int     `json:"y"`
	W          int     `json:"w"`
	H          int     `json:"h"`
	NormX      float64 `json:"normX"`
	NormY      float64 `json:"normY"`
	NormW      float64 `json:"normW"`
	NormH      float64 `json:"normH"`
	AreaPct    float64 `json:"areaPct"`
	PeakScore  float32 `json:"peakScore"`
	MeanScore  float32 `json:"meanScore"`
	PixelCount int     `json:"pixelCount"`
}

// ExtractRegions finds connected anomaly regions, merges nearby boxes, and filters noise specks.
func ExtractRegions(anomaly []float32, w, h int, threshold float32, minAreaPixels int, activeArea int) ([]DiffBox, float64) {
	if w <= 0 || h <= 0 || len(anomaly) < w*h {
		return nil, 0
	}
	if activeArea <= 0 {
		activeArea = w * h
	}

	visited := make([]bool, w*h)
	queue := make([]int, 0, 1024)
	var rawBoxes []DiffBox
	totalChanged := 0

	// Hysteresis: a component must contain at least one core pixel clearly above threshold.
	coreThresh := float32(math.Min(0.95, float64(threshold)*1.12))

	dirs := [8][2]int{
		{-1, 0}, {1, 0}, {0, -1}, {0, 1},
		{-1, -1}, {1, -1}, {-1, 1}, {1, 1},
	}

	for y := 0; y < h; y++ {
		row := y * w
		for x := 0; x < w; x++ {
			idx := row + x
			if visited[idx] || anomaly[idx] < threshold {
				continue
			}
			visited[idx] = true
			queue = queue[:0]
			queue = append(queue, idx)

			minX, maxX := x, x
			minY, maxY := y, y
			count := 0
			var sumScore float64
			var peak float32

			for head := 0; head < len(queue); head++ {
				cur := queue[head]
				cx := cur % w
				cy := cur / w
				val := anomaly[cur]
				count++
				sumScore += float64(val)
				if val > peak {
					peak = val
				}
				if cx < minX {
					minX = cx
				}
				if cx > maxX {
					maxX = cx
				}
				if cy < minY {
					minY = cy
				}
				if cy > maxY {
					maxY = cy
				}

				for _, d := range dirs {
					nx, ny := cx+d[0], cy+d[1]
					if nx < 0 || nx >= w || ny < 0 || ny >= h {
						continue
					}
					nIdx := ny*w + nx
					if !visited[nIdx] && anomaly[nIdx] >= threshold {
						visited[nIdx] = true
						queue = append(queue, nIdx)
					}
				}
			}

			if count < minAreaPixels || peak < coreThresh {
				continue
			}
			totalChanged += count
			bw := maxX - minX + 1
			bh := maxY - minY + 1
			rawBoxes = append(rawBoxes, DiffBox{
				X:          minX,
				Y:          minY,
				W:          bw,
				H:          bh,
				NormX:      float64(minX) / float64(w),
				NormY:      float64(minY) / float64(h),
				NormW:      float64(bw) / float64(w),
				NormH:      float64(bh) / float64(h),
				AreaPct:    float64(count) / float64(activeArea) * 100.0,
				PeakScore:  peak,
				MeanScore:  float32(sumScore / float64(count)),
				PixelCount: count,
			})
		}
	}

	if len(rawBoxes) == 0 {
		return nil, 0
	}

	// Merge close neighboring boxes (e.g., fragments of the same edited object)
	pad := max(8, w/40)
	merged := mergeNearbyBoxes(rawBoxes, w, h, activeArea, pad)

	// Sort largest / strongest first and cap to top 8 boxes for clean presentation
	sort.Slice(merged, func(i, j int) bool {
		si := float64(merged[i].PeakScore) * math.Sqrt(float64(merged[i].PixelCount))
		sj := float64(merged[j].PeakScore) * math.Sqrt(float64(merged[j].PixelCount))
		return si > sj
	})
	if len(merged) > 8 {
		merged = merged[:8]
	}

	return merged, float64(totalChanged) / float64(activeArea) * 100.0
}

func mergeNearbyBoxes(boxes []DiffBox, w, h, activeArea, pad int) []DiffBox {
	res := append([]DiffBox(nil), boxes...)
	changed := true
	for changed {
		changed = false
		for i := 0; i < len(res); i++ {
			for j := i + 1; j < len(res); j++ {
				if boxesOverlapPadded(res[i], res[j], pad) {
					res[i] = unionBoxes(res[i], res[j], w, h, activeArea)
					res = append(res[:j], res[j+1:]...)
					changed = true
					break
				}
			}
			if changed {
				break
			}
		}
	}
	return res
}

func boxesOverlapPadded(a, b DiffBox, pad int) bool {
	return a.X-pad <= b.X+b.W && b.X-pad <= a.X+a.W &&
		a.Y-pad <= b.Y+b.H && b.Y-pad <= a.Y+a.H
}

func unionBoxes(a, b DiffBox, w, h, activeArea int) DiffBox {
	x0 := min(a.X, b.X)
	y0 := min(a.Y, b.Y)
	x1 := max(a.X+a.W, b.X+b.W)
	y1 := max(a.Y+a.H, b.Y+b.H)
	pix := a.PixelCount + b.PixelCount
	peak := a.PeakScore
	if b.PeakScore > peak {
		peak = b.PeakScore
	}
	mean := float32((float64(a.MeanScore)*float64(a.PixelCount) + float64(b.MeanScore)*float64(b.PixelCount)) / float64(max(1, pix)))
	return DiffBox{
		X:          x0,
		Y:          y0,
		W:          x1 - x0,
		H:          y1 - y0,
		NormX:      float64(x0) / float64(w),
		NormY:      float64(y0) / float64(h),
		NormW:      float64(x1-x0) / float64(w),
		NormH:      float64(y1-y0) / float64(h),
		AreaPct:    float64(pix) / float64(activeArea) * 100.0,
		PeakScore:  peak,
		MeanScore:  mean,
		PixelCount: pix,
	}
}

// BoxesSpatiallyRelated checks whether two frames' detected boxes overlap (with margin) for temporal continuity tracking.
func BoxesSpatiallyRelated(a, b []DiffBox, margin float64) bool {
	for _, ba := range a {
		for _, bb := range b {
			ax0, ay0 := ba.NormX-margin, ba.NormY-margin
			ax1, ay1 := ba.NormX+ba.NormW+margin, ba.NormY+ba.NormH+margin
			bx0, by0 := bb.NormX-margin, bb.NormY-margin
			bx1, by1 := bb.NormX+bb.NormW+margin, bb.NormY+bb.NormH+margin
			if ax0 <= bx1 && bx0 <= ax1 && ay0 <= by1 && by0 <= ay1 {
				return true
			}
		}
	}
	return false
}

// RenderHeatmapOverlay draws a semi-transparent anomaly heatmap and crisp bounding boxes on top of a frame.
func RenderHeatmapOverlay(base *image.NRGBA, anomaly []float32, aw, ah int, boxes []DiffBox, threshold float32, cropTopPct, cropBottomPct float64) *image.NRGBA {
	b := base.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	copy(out.Pix, base.Pix)

	// 1. Blend anomaly heatmap (bilinear upsampling from aw x ah)
	if len(anomaly) == aw*ah && aw > 1 && ah > 1 {
		lowFloor := float64(threshold) * 0.55
		for y := 0; y < h; y++ {
			fy := (float64(y) + 0.5) * float64(ah) / float64(h) - 0.5
			y0 := int(math.Floor(fy))
			y1 := y0 + 1
			wy := fy - float64(y0)
			if y0 < 0 {
				y0 = 0
			}
			if y1 >= ah {
				y1 = ah - 1
			}
			for x := 0; x < w; x++ {
				fx := (float64(x) + 0.5) * float64(aw) / float64(w) - 0.5
				x0 := int(math.Floor(fx))
				x1 := x0 + 1
				wx := fx - float64(x0)
				if x0 < 0 {
					x0 = 0
				}
				if x1 >= aw {
					x1 = aw - 1
				}
				v00 := float64(anomaly[y0*aw+x0])
				v10 := float64(anomaly[y0*aw+x1])
				v01 := float64(anomaly[y1*aw+x0])
				v11 := float64(anomaly[y1*aw+x1])
				val := (v00*(1-wx)+v10*wx)*(1-wy) + (v01*(1-wx)+v11*wx)*wy
				if val <= lowFloor {
					continue
				}
				t := clamp01((val - lowFloor) / math.Max(0.05, 1.0-lowFloor))
				hr, hg, hb := heatColor(t)
				alpha := 0.18 + 0.58*t

				p := (y*w + x) * 4
				out.Pix[p] = uint8(float64(out.Pix[p])*(1-alpha) + float64(hr)*alpha)
				out.Pix[p+1] = uint8(float64(out.Pix[p+1])*(1-alpha) + float64(hg)*alpha)
				out.Pix[p+2] = uint8(float64(out.Pix[p+2])*(1-alpha) + float64(hb)*alpha)
			}
		}
	}

	// 2. Subtle darkened tint + dashed guide on ignored top/bottom subtitle margins
	if cropTopPct > 0.005 {
		my := int(math.Round(float64(h) * clamp01(cropTopPct)))
		shadeMargin(out, 0, my)
		drawDashedHLine(out, my, color.NRGBA{R: 148, G: 163, B: 184, A: 200})
	}
	if cropBottomPct > 0.005 {
		my := h - int(math.Round(float64(h)*clamp01(cropBottomPct)))
		shadeMargin(out, my, h)
		drawDashedHLine(out, my, color.NRGBA{R: 148, G: 163, B: 184, A: 200})
	}

	// 3. Draw crisp bounding boxes with dark shadow halo for high contrast on any background
	thickness := max(2, w/320)
	padPx := max(4, w/180)
	for _, bx := range boxes {
		rx0 := max(0, int(math.Floor(bx.NormX*float64(w)))-padPx)
		ry0 := max(0, int(math.Floor(bx.NormY*float64(h)))-padPx)
		rx1 := min(w-1, int(math.Ceil((bx.NormX+bx.NormW)*float64(w)))+padPx)
		ry1 := min(h-1, int(math.Ceil((bx.NormY+bx.NormH)*float64(h)))+padPx)

		drawRectOutline(out, rx0-1, ry0-1, rx1+1, ry1+1, thickness+2, color.NRGBA{R: 0, G: 0, B: 0, A: 170})
		drawRectOutline(out, rx0, ry0, rx1, ry1, thickness, color.NRGBA{R: 255, G: 59, B: 92, A: 255})
	}
	return out
}

func heatColor(t float64) (uint8, uint8, uint8) {
	// Warm amber -> fiery orange -> vivid crimson-magenta
	switch {
	case t < 0.5:
		u := t * 2.0
		return 255, uint8(215 - 115*u), uint8(40 * (1 - u))
	default:
		u := (t - 0.5) * 2.0
		return 255, uint8(100 * (1 - u)), uint8(120 * u)
	}
}

func shadeMargin(img *image.NRGBA, y0, y1 int) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	y0 = max(0, y0)
	y1 = min(h, y1)
	for y := y0; y < y1; y++ {
		for x := 0; x < w; x++ {
			p := (y*w + x) * 4
			img.Pix[p] = uint8(float64(img.Pix[p]) * 0.55)
			img.Pix[p+1] = uint8(float64(img.Pix[p+1]) * 0.55)
			img.Pix[p+2] = uint8(float64(img.Pix[p+2]) * 0.55)
		}
	}
}

func drawDashedHLine(img *image.NRGBA, y int, c color.NRGBA) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if y < 0 || y >= h {
		return
	}
	for x := 0; x < w; x++ {
		if (x/8)%2 == 0 {
			blendPixel(img, x, y, c)
		}
	}
}

func drawRectOutline(img *image.NRGBA, x0, y0, x1, y1, thickness int, c color.NRGBA) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	for t := 0; t < thickness; t++ {
		tx0, ty0, tx1, ty1 := x0+t, y0+t, x1-t, y1-t
		if tx0 >= tx1 || ty0 >= ty1 {
			break
		}
		for x := max(0, tx0); x <= min(w-1, tx1); x++ {
			if ty0 >= 0 && ty0 < h {
				blendPixel(img, x, ty0, c)
			}
			if ty1 >= 0 && ty1 < h {
				blendPixel(img, x, ty1, c)
			}
		}
		for y := max(0, ty0); y <= min(h-1, ty1); y++ {
			if tx0 >= 0 && tx0 < w {
				blendPixel(img, tx0, y, c)
			}
			if tx1 >= 0 && tx1 < w {
				blendPixel(img, tx1, y, c)
			}
		}
	}
}

func blendPixel(img *image.NRGBA, x, y int, c color.NRGBA) {
	w := img.Bounds().Dx()
	p := (y*w + x) * 4
	a := float64(c.A) / 255.0
	img.Pix[p] = uint8(float64(img.Pix[p])*(1-a) + float64(c.R)*a)
	img.Pix[p+1] = uint8(float64(img.Pix[p+1])*(1-a) + float64(c.G)*a)
	img.Pix[p+2] = uint8(float64(img.Pix[p+2])*(1-a) + float64(c.B)*a)
}
