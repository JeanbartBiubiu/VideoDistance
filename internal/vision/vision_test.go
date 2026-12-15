package vision

import (
	"math"
	"testing"
)

func makeTexturedFrame(w, h int, brightnessShift float64, shiftX, shiftY int) []byte {
	rgb := make([]byte, w*h*3)
	for y := 0; y < h; y++ {
		sy := y + shiftY
		for x := 0; x < w; x++ {
			sx := x + shiftX
			r := 110 + 55*math.Sin(float64(sx)/18.0) + 35*math.Cos(float64(sy)/14.0) + brightnessShift
			g := 105 + 45*math.Cos(float64(sx+sy)/22.0) + 30*math.Sin(float64(sx)/11.0) + brightnessShift
			b := 120 + 50*math.Sin(float64(sy-sx)/25.0) + 25*math.Cos(float64(sy)/17.0) + brightnessShift
			i := (y*w + x) * 3
			rgb[i] = clampByte(r)
			rgb[i+1] = clampByte(g)
			rgb[i+2] = clampByte(b)
		}
	}
	return rgb
}

func drawBoxRGB(rgb []byte, w, h, x0, y0, bw, bh int, r, g, b uint8) {
	for y := max(0, y0); y < min(h, y0+bh); y++ {
		for x := max(0, x0); x < min(w, x0+bw); x++ {
			i := (y*w + x) * 3
			rgb[i] = r
			rgb[i+1] = g
			rgb[i+2] = b
		}
	}
}

func clampByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func TestFingerprintBrightnessInvariance(t *testing.T) {
	a := makeTexturedFrame(160, 90, 0, 0, 0)
	b := makeTexturedFrame(160, 90, 18, 0, 0)
	fpA := ComputeFingerprint(0, 0, a, 160, 90)
	fpB := ComputeFingerprint(0, 0, b, 160, 90)
	sim := FingerprintSimilarity(fpA, fpB)
	if sim < 0.90 {
		t.Fatalf("expected high similarity under brightness shift, got %.3f (hamming=%d)", sim, Hamming(fpA.PHash, fpB.PHash))
	}
}

func TestCompareFramesAlignedIgnoresShiftAndBrightness(t *testing.T) {
	const w, h = 480, 270
	a := makeTexturedFrame(w, h, 0, 0, 0)
	b := makeTexturedFrame(w, h, 14, 1, -1) // +14 brightness + (1,-1)px crop shift!

	cfg := DefaultCompareConfig("medium")
	res := CompareFramesAligned(a, b, w, h, cfg)
	if len(res.Boxes) != 0 {
		t.Fatalf("expected 0 false positive boxes under brightness+1px shift, got %d (peak=%.3f, shift=%d,%d)",
			len(res.Boxes), res.PeakAnomaly, res.ShiftX, res.ShiftY)
	}
}

func TestCompareFramesAlignedCatchesTinyCigaretteEdit(t *testing.T) {
	const w, h = 480, 270
	a := makeTexturedFrame(w, h, 0, 0, 0)
	b := makeTexturedFrame(w, h, 8, 0, 0) // slight brightness shift too

	// Draw a tiny cigarette-sized white stick in original A (24x8 px = ~0.15% of frame)
	drawBoxRGB(a, w, h, 210, 120, 24, 8, 248, 246, 240)
	drawBoxRGB(a, w, h, 234, 120, 4, 8, 245, 95, 30) // orange glowing tip

	// Also draw a different subtitle bar at bottom (should be ignored with CropBottomPct=0.15)
	drawBoxRGB(b, w, h, 100, 242, 280, 18, 255, 255, 255)

	cfg := DefaultCompareConfig("medium")
	cfg.CropBottomPct = 0.15
	res := CompareFramesAligned(a, b, w, h, cfg)

	if len(res.Boxes) == 0 {
		t.Fatalf("expected tiny cigarette edit to be detected, got 0 boxes (peak=%.3f)", res.PeakAnomaly)
	}
	foundCigarette := false
	for _, bx := range res.Boxes {
		if bx.Y+bx.H > int(math.Ceil(float64(h)*0.86)) {
			t.Fatalf("subtitle region box was not masked out: %+v", bx)
		}
		if bx.X <= 235 && bx.X+bx.W >= 210 && bx.Y <= 128 && bx.Y+bx.H >= 120 {
			foundCigarette = true
		}
	}
	if !foundCigarette {
		t.Fatalf("detected boxes did not localize cigarette edit: %+v", res.Boxes)
	}
}

func TestCompareFramesAlignedCatchesChromaRecolorEdit(t *testing.T) {
	const w, h = 480, 270
	a := makeTexturedFrame(w, h, 0, 0, 0)
	b := makeTexturedFrame(w, h, 0, 0, 0)

	// Recolor blood-like crimson patch to same-luminance cyan/gray patch
	drawBoxRGB(a, w, h, 150, 90, 32, 28, 190, 35, 40)
	drawBoxRGB(b, w, h, 150, 90, 32, 28, 82, 82, 82)

	cfg := DefaultCompareConfig("medium")
	res := CompareFramesAligned(a, b, w, h, cfg)
	if len(res.Boxes) == 0 {
		t.Fatalf("expected chroma recolor edit to be detected, got 0 boxes (peak=%.3f)", res.PeakAnomaly)
	}
}

func TestCrossGradeCDFIgnoresNonlinearGammaAndCatchesEdit(t *testing.T) {
	const w, h = 480, 270
	a := makeTexturedFrame(w, h, 0, 0, 0)
	b := make([]byte, len(a))
	// Apply a strong nonlinear gamma curve (simulating HDR->SDR tonemap vs Blu-ray SDR)
	for i, v := range a {
		f := math.Pow(float64(v)/255.0, 1.45)
		b[i] = clampByte(f * 255.0)
	}

	cfg := DefaultCompareConfig("medium")
	cfg.CrossGrade = true

	// 1. Same content with nonlinear gamma difference -> 0 false boxes!
	clean := CompareFramesAligned(a, b, w, h, cfg)
	if len(clean.Boxes) != 0 {
		t.Fatalf("expected 0 false positive boxes under CrossGrade nonlinear gamma, got %d (peak=%.3f)", len(clean.Boxes), clean.PeakAnomaly)
	}

	// 2. Add a localized dark cloth edit on B -> STILL caught cleanly!
	drawBoxRGB(b, w, h, 200, 100, 44, 34, 10, 10, 14)
	edited := CompareFramesAligned(a, b, w, h, cfg)
	if len(edited.Boxes) == 0 {
		t.Fatalf("expected localized edit to still be caught under CrossGrade mode, got 0 boxes")
	}
}

func TestTonemapPQProducesValidSDR(t *testing.T) {
	rgb := []byte{128, 128, 128, 200, 150, 90, 0, 0, 0}
	TonemapHDRToSDRInPlace(rgb, "smpte2084", "bt2020")
	// Mid-level PQ (128/255 ≈ 100 nits) should brighten significantly into mid-high SDR (> 140)
	if rgb[0] < 130 || rgb[0] > 245 {
		t.Fatalf("unexpected tonemapped mid-gray PQ value: %d", rgb[0])
	}
	// Pure black stays black
	if rgb[6] != 0 || rgb[7] != 0 || rgb[8] != 0 {
		t.Fatalf("expected black to remain 0, got %v", rgb[6:9])
	}
}
