package align

import (
	"math"
	"testing"

	"github.com/jeanbart/videodistance/internal/vision"
)

func synthFP(idx int, fps float64, seed uint64) vision.FrameFingerprint {
	// Deterministic spread hash
	x := seed*0x9e3779b97f4a7c15 + 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	x = x ^ (x >> 31)
	var grid [48]float32
	for i := range grid {
		v := ((x >> uint(i%48)) & 0xFF)
		grid[i] = float32(v)/128.0 - 1.0
	}
	return vision.FrameFingerprint{
		Index:     idx,
		Timestamp: (float64(idx) + 0.5) / fps,
		PHash:     x,
		Grid:      grid,
		MeanLuma:  128,
		LumaStd:   40,
	}
}

func TestAlignTimelinesInsertDeleteAndBridge(t *testing.T) {
	const fps = 2.0
	// Video A: 40 frames (20s), seeds 1..40
	var fpsA []vision.FrameFingerprint
	for i := 0; i < 40; i++ {
		fpsA = append(fpsA, synthFP(i, fps, uint64(100+i)))
	}

	// Video B:
	// - 5 frames inserted intro (2.5s): seeds 900..904
	// - A[0..14] (7.5s) matched
	// - A[14..22] (4.0s) DELETED!
	// - A[22..40] (9.0s) matched, with 2 frames at A[30..31] heavily altered (different seed, same duration!)
	var fpsB []vision.FrameFingerprint
	for i := 0; i < 5; i++ {
		fpsB = append(fpsB, synthFP(len(fpsB), fps, uint64(900+i)))
	}
	for i := 0; i < 14; i++ {
		fp := synthFP(len(fpsB), fps, uint64(100+i))
		fpsB = append(fpsB, fp)
	}
	for i := 22; i < 40; i++ {
		seed := uint64(100 + i)
		if i == 30 || i == 31 {
			seed = uint64(7770 + i) // heavy local censor fog for 1s, unchanged duration
		}
		fp := synthFP(len(fpsB), fps, seed)
		fpsB = append(fpsB, fp)
	}

	segs := AlignTimelines(fpsA, fpsB, fps, 20.0, float64(len(fpsB))/fps)

	var foundInsert, foundDelete bool
	matchedCount := 0
	for _, s := range segs {
		switch s.Kind {
		case SegmentInserted:
			if math.Abs((s.EndB-s.StartB)-2.5) <= 0.6 {
				foundInsert = true
			}
		case SegmentDeleted:
			if math.Abs(s.StartA-7.0) <= 0.6 && math.Abs(s.EndA-11.0) <= 0.6 {
				foundDelete = true
			}
		case SegmentMatched:
			matchedCount++
		}
	}

	if !foundInsert {
		t.Fatalf("expected 2.5s intro insertion to be detected, got segments: %+v", segs)
	}
	if !foundDelete {
		t.Fatalf("expected 4.0s mid-video deletion (7.0s-11.0s) to be detected, got segments: %+v", segs)
	}
	if matchedCount != 2 {
		t.Fatalf("expected exactly 2 matched spans (heavy same-offset censor should merge!), got %d: %+v", matchedCount, segs)
	}
}
