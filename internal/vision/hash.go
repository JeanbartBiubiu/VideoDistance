package vision

import (
	"math"
	"math/bits"
	"sort"
)

const (
	phashSize = 32
	dctLow    = 8
	gridCols  = 4
	gridRows  = 4
)

var dctCos [dctLow][phashSize]float64

func init() {
	for u := 0; u < dctLow; u++ {
		scale := math.Sqrt(2.0 / float64(phashSize))
		if u == 0 {
			scale = math.Sqrt(1.0 / float64(phashSize))
		}
		for x := 0; x < phashSize; x++ {
			dctCos[u][x] = scale * math.Cos(math.Pi*(2.0*float64(x)+1.0)*float64(u)/(2.0*float64(phashSize)))
		}
	}
}

// FrameFingerprint is a compact, compression- and color-shift-tolerant descriptor for coarse temporal alignment.
type FrameFingerprint struct {
	Index     int
	Timestamp float64
	PHash     uint64
	Grid      [gridCols * gridRows * 3]float32 // 4x4 normalized Y, Cb, Cr cells
	MeanLuma  float32
	LumaStd   float32
	IsLowInfo bool
}

// ComputeFingerprint extracts a 64-bit 2D-DCT pHash and 4x4 normalized YCbCr grid from an RGB24 frame.
func ComputeFingerprint(idx int, ts float64, rgb []byte, w, h int) FrameFingerprint {
	fp := FrameFingerprint{
		Index:     idx,
		Timestamp: ts,
	}
	if w <= 0 || h <= 0 || len(rgb) < w*h*3 {
		fp.IsLowInfo = true
		return fp
	}

	// 1. Downsample into 32x32 luma grid (for 2D DCT pHash) + 4x4 YCbCr grid simultaneously.
	var smallY [phashSize * phashSize]float64
	var smallCount [phashSize * phashSize]float64
	var gridSum [gridCols * gridRows * 3]float64
	var gridCount [gridCols * gridRows]float64

	var sumY, sumY2 float64
	totalPix := float64(w * h)

	for y := 0; y < h; y++ {
		sy := y * phashSize / h
		gy := y * gridRows / h
		rowOff := y * w * 3
		for x := 0; x < w; x++ {
			si := rowOff + x*3
			r := float64(rgb[si])
			g := float64(rgb[si+1])
			b := float64(rgb[si+2])

			// BT.601 luma/chroma
			luma := 0.299*r + 0.587*g + 0.114*b
			cb := -0.168736*r - 0.331264*g + 0.5*b
			cr := 0.5*r - 0.418688*g - 0.081312*b

			sumY += luma
			sumY2 += luma * luma

			sx := x * phashSize / w
			sIdx := sy*phashSize + sx
			smallY[sIdx] += luma
			smallCount[sIdx]++

			gx := x * gridCols / w
			gCell := gy*gridCols + gx
			gridSum[gCell*3] += luma
			gridSum[gCell*3+1] += cb
			gridSum[gCell*3+2] += cr
			gridCount[gCell]++
		}
	}

	meanY := sumY / totalPix
	varY := sumY2/totalPix - meanY*meanY
	if varY < 0 {
		varY = 0
	}
	stdY := math.Sqrt(varY)
	fp.MeanLuma = float32(meanY)
	fp.LumaStd = float32(stdY)
	fp.IsLowInfo = stdY < 7.5

	for i := range smallY {
		if smallCount[i] > 0 {
			smallY[i] /= smallCount[i]
		}
	}

	// Normalize 4x4 grid (zero-mean, std-scaled Y for illumination invariance; scaled chroma)
	normDiv := math.Max(stdY, 14.0)
	for c := 0; c < gridCols*gridRows; c++ {
		cnt := gridCount[c]
		if cnt <= 0 {
			continue
		}
		cy := gridSum[c*3] / cnt
		ccb := gridSum[c*3+1] / cnt
		ccr := gridSum[c*3+2] / cnt
		fp.Grid[c*3] = float32((cy - meanY) / normDiv)
		fp.Grid[c*3+1] = float32(ccb / 48.0)
		fp.Grid[c*3+2] = float32(ccr / 48.0)
	}

	// 2. Separable 2D DCT: 32x32 -> 32x8 -> 8x8 low-frequency coefficients.
	var tmp [phashSize][dctLow]float64
	for y := 0; y < phashSize; y++ {
		row := smallY[y*phashSize : (y+1)*phashSize]
		for u := 0; u < dctLow; u++ {
			s := 0.0
			cosRow := &dctCos[u]
			for x := 0; x < phashSize; x++ {
				s += row[x] * cosRow[x]
			}
			tmp[y][u] = s
		}
	}

	var dctVals [dctLow * dctLow]float64
	var sorted [dctLow*dctLow - 1]float64
	k := 0
	for v := 0; v < dctLow; v++ {
		cosCol := &dctCos[v]
		for u := 0; u < dctLow; u++ {
			s := 0.0
			for y := 0; y < phashSize; y++ {
				s += tmp[y][u] * cosCol[y]
			}
			idx2 := v*dctLow + u
			dctVals[idx2] = s
			if idx2 > 0 { // exclude DC [0,0]
				sorted[k] = s
				k++
			}
		}
	}

	sort.Float64s(sorted[:])
	median := sorted[len(sorted)/2]

	var hash uint64
	for i := 0; i < 64; i++ {
		if i == 0 {
			// Bit 0 encodes coarse brightness half so completely inverted scenes separate cleanly
			if meanY > 127.5 {
				hash |= 1
			}
			continue
		}
		if dctVals[i] > median {
			hash |= 1 << uint(i)
		}
	}
	fp.PHash = hash
	return fp
}

// Hamming returns the Hamming distance between two 64-bit hashes.
func Hamming(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// FingerprintSimilarity returns a similarity score in [0, 1] between two coarse frame fingerprints.
func FingerprintSimilarity(a, b FrameFingerprint) float64 {
	if a.IsLowInfo && b.IsLowInfo {
		diff := math.Abs(float64(a.MeanLuma - b.MeanLuma))
		if diff > 18.0 {
			return 0.0
		}
		// Moderate similarity so black fades can bridge continuous shots without falsely anchoring distant cuts.
		return 0.62 * (1.0 - diff/18.0)
	}
	if a.IsLowInfo != b.IsLowInfo {
		return 0.0
	}

	ham := Hamming(a.PHash, b.PHash)
	hashSim := 1.0 - float64(ham)/64.0

	var gridL1 float64
	for i := 0; i < len(a.Grid); i++ {
		d := float64(a.Grid[i] - b.Grid[i])
		if d < 0 {
			d = -d
		}
		gridL1 += d
	}
	gridL1 /= float64(len(a.Grid))
	gridSim := 1.0 - gridL1/1.25
	if gridSim < 0 {
		gridSim = 0
	}

	lumaDiff := math.Abs(float64(a.MeanLuma-b.MeanLuma)) / 255.0
	lumaPenalty := 0.0
	if lumaDiff > 0.22 {
		lumaPenalty = (lumaDiff - 0.22) * 0.65
	}

	score := 0.52*hashSim + 0.48*gridSim - lumaPenalty
	if score < 0 {
		return 0
	}
	if score > 1 {
		return 1
	}
	return score
}
