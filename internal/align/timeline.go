package align

import (
	"math"
	"sort"

	"github.com/jeanbart/videodistance/internal/vision"
)

// SegmentKind classifies a timeline span between Video A (original) and Video B (edited).
type SegmentKind string

const (
	SegmentMatched  SegmentKind = "matched"
	SegmentDeleted  SegmentKind = "deleted"  // present in A, cut from B
	SegmentInserted SegmentKind = "inserted" // absent in A, added in B
	SegmentReplaced SegmentKind = "replaced" // different content in both A and B
)

// Segment represents one aligned or divergent span along both video timelines.
type Segment struct {
	Kind       SegmentKind `json:"kind"`
	StartA     float64     `json:"startA"`
	EndA       float64     `json:"endA"`
	StartB     float64     `json:"startB"`
	EndB       float64     `json:"endB"`
	OffsetSec  float64     `json:"offsetSec"` // StartB - StartA for matched spans
	Confidence float64     `json:"confidence"`
	// Internal frame-index coordinates at coarse sample FPS
	idxStartA int
	idxEndA   int
	idxStartB int
	idxEndB   int
	offsetIdx int
}

type diagRun struct {
	startA int
	endA   int // exclusive
	startB int
	endB   int // exclusive
	offset int // startB - startA
	avgSim float64
	weight float64
}

// AlignTimelines aligns two coarse frame-fingerprint sequences sampled at sampleFPS without relying on keyframes.
// It uses 8-band multi-index hashing for candidate offset discovery, linear diagonal sweep, and globally optimal
// monotonic segment chaining DP to handle arbitrary intro offsets, cuts, insertions, and replacements.
func AlignTimelines(fpsA, fpsB []vision.FrameFingerprint, sampleFPS, durA, durB float64) []Segment {
	nA := len(fpsA)
	nB := len(fpsB)
	if nA == 0 && nB == 0 {
		return nil
	}
	if nA == 0 {
		return []Segment{{Kind: SegmentInserted, StartB: 0, EndB: durB}}
	}
	if nB == 0 {
		return []Segment{{Kind: SegmentDeleted, StartA: 0, EndA: durA}}
	}
	if sampleFPS <= 0 {
		sampleFPS = 2.0
	}

	// 1. Build 8-band (8-bit each) multi-index hash table on non-low-info frames of B.
	var bands [8][256][]int
	for j, fp := range fpsB {
		if fp.IsLowInfo {
			continue
		}
		h := fp.PHash
		for b := 0; b < 8; b++ {
			key := byte((h >> (uint(b) * 8)) & 0xFF)
			bands[b][key] = append(bands[b][key], j)
		}
	}

	// 2. Vote for diagonal offsets d = j - i.
	offsetVotes := make(map[int]float64, 256)
	seenEpoch := make([]int, nB)
	epoch := 0

	// Cap per-bucket scans on huge pathological static videos while staying exact on normal videos.
	const maxBucketEntries = 512

	for i, fa := range fpsA {
		if fa.IsLowInfo {
			continue
		}
		epoch++
		h := fa.PHash
		for b := 0; b < 8; b++ {
			key := byte((h >> (uint(b) * 8)) & 0xFF)
			bucket := bands[b][key]
			step := 1
			if len(bucket) > maxBucketEntries {
				step = len(bucket) / maxBucketEntries
			}
			for bi := 0; bi < len(bucket); bi += step {
				j := bucket[bi]
				if seenEpoch[j] == epoch {
					continue
				}
				seenEpoch[j] = epoch

				if vision.Hamming(h, fpsB[j].PHash) > 15 {
					continue
				}
				sim := vision.FingerprintSimilarity(fa, fpsB[j])
				if sim >= 0.72 {
					d := j - i
					offsetVotes[d] += sim
				}
			}
		}
	}

	// Select prominent offset peaks (always include d = 0 and neighbor smoothing).
	candidateOffsets := selectCandidateOffsets(offsetVotes, 64)

	// 3. Sweep each candidate diagonal linearly to extract contiguous matched runs.
	var runs []diagRun
	const (
		matchThresh = 0.70
		weakThresh  = 0.56
		maxBridge   = 2
	)
	minRunLen := 2
	if nA < 4 || nB < 4 {
		minRunLen = 1
	}

	for _, d := range candidateOffsets {
		iStart := max(0, -d)
		iEnd := min(nA, nB-d)
		if iEnd-iStart < minRunLen {
			continue
		}

		// Compute similarity along diagonal d
		runStart := -1
		lastStrong := -1
		bridge := 0
		var simSum float64
		strongCount := 0

		flush := func() {
			if runStart >= 0 && lastStrong >= runStart {
				endA := lastStrong + 1
				length := endA - runStart
				if length >= minRunLen && strongCount >= minRunLen {
					avg := simSum / float64(length)
					runs = append(runs, diagRun{
						startA: runStart,
						endA:   endA,
						startB: runStart + d,
						endB:   endA + d,
						offset: d,
						avgSim: avg,
						weight: float64(length) * avg,
					})
				}
			}
			runStart = -1
			lastStrong = -1
			bridge = 0
			simSum = 0
			strongCount = 0
		}

		for i := iStart; i < iEnd; i++ {
			j := i + d
			sim := vision.FingerprintSimilarity(fpsA[i], fpsB[j])
			strong := !fpsA[i].IsLowInfo && !fpsB[j].IsLowInfo && sim >= matchThresh
			acceptable := sim >= weakThresh || (fpsA[i].IsLowInfo && fpsB[j].IsLowInfo && sim >= 0.45)

			if strong {
				if runStart < 0 {
					runStart = i
					simSum = 0
					strongCount = 0
				}
				lastStrong = i
				bridge = 0
				simSum += sim
				strongCount++
			} else if runStart >= 0 && acceptable && bridge < maxBridge {
				bridge++
				simSum += sim
			} else {
				flush()
			}
		}
		flush()
	}

	if len(runs) == 0 {
		return []Segment{{
			Kind:   SegmentReplaced,
			StartA: 0, EndA: durA,
			StartB: 0, EndB: durB,
		}}
	}

	// 4. Deduplicate & run optimal monotonic segment chaining DP.
	selected := chainBestRuns(runs)

	// 5. Resolve tiny boundary overlaps between consecutive chosen runs.
	for k := 1; k < len(selected); k++ {
		prev := &selected[k-1]
		cur := &selected[k]
		overlapA := prev.endA - cur.startA
		overlapB := prev.endB - cur.startB
		ov := max(overlapA, overlapB)
		if ov > 0 {
			// Split evenly at the midpoint of overlap
			cutPrev := ov / 2
			cutCur := ov - cutPrev
			prev.endA -= cutPrev
			prev.endB -= cutPrev
			cur.startA += cutCur
			cur.startB += cutCur
		}
	}

	// Filter out any collapsed runs
	var clean []diagRun
	for _, r := range selected {
		if r.endA > r.startA && r.endB > r.startB {
			clean = append(clean, r)
		}
	}

	// 6. Merge adjacent runs that have the same offset (or ±1 frame drift with equal gap length),
	// so heavily censored shots of unchanged duration stay inside a matched span for Stage 2 local diff!
	merged := mergeSameOffsetRuns(clean, sampleFPS)

	// 7. Emit full alternating timeline: matched spans + deleted / inserted / replaced gaps.
	return buildTimelineSegments(merged, fpsA, fpsB, sampleFPS, durA, durB)
}

func selectCandidateOffsets(votes map[int]float64, maxOffsets int) []int {
	// Smooth votes slightly with ±1 neighbors so 0.5-frame rounding jitter consolidates onto the dominant peak.
	type cand struct {
		offset int
		score  float64
	}
	cands := make([]cand, 0, len(votes)+1)
	seenZero := false
	for d, v := range votes {
		if d == 0 {
			seenZero = true
		}
		smoothed := v + 0.35*votes[d-1] + 0.35*votes[d+1]
		if smoothed >= 1.2 || d == 0 {
			cands = append(cands, cand{offset: d, score: smoothed})
		}
	}
	if !seenZero {
		cands = append(cands, cand{offset: 0, score: 0.1})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return absInt(cands[i].offset) < absInt(cands[j].offset)
	})

	// Pick top offsets while also including immediate ±1 neighbors of the strongest peaks (handles fractional-frame boundaries).
	chosenSet := map[int]bool{0: true}
	result := []int{0}
	for _, c := range cands {
		if len(result) >= maxOffsets {
			break
		}
		if !chosenSet[c.offset] {
			chosenSet[c.offset] = true
			result = append(result, c.offset)
		}
	}
	return result
}

func chainBestRuns(runs []diagRun) []diagRun {
	// Sort by startA, then startB, then descending weight
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].startA != runs[j].startA {
			return runs[i].startA < runs[j].startA
		}
		if runs[i].startB != runs[j].startB {
			return runs[i].startB < runs[j].startB
		}
		return runs[i].weight > runs[j].weight
	})

	// Cap candidate pool if huge (keep strongest runs)
	if len(runs) > 600 {
		sort.Slice(runs, func(i, j int) bool { return runs[i].weight > runs[j].weight })
		runs = runs[:600]
		sort.Slice(runs, func(i, j int) bool {
			if runs[i].startA != runs[j].startA {
				return runs[i].startA < runs[j].startA
			}
			return runs[i].startB < runs[j].startB
		})
	}

	k := len(runs)
	dp := make([]float64, k)
	parent := make([]int, k)
	const switchPenalty = 1.5

	bestIdx := 0
	for i := 0; i < k; i++ {
		dp[i] = runs[i].weight
		parent[i] = -1

		for p := 0; p < i; p++ {
			// Enforce strict monotonic progression
			if runs[i].startA <= runs[p].startA || runs[i].startB <= runs[p].startB {
				continue
			}
			if runs[i].endA <= runs[p].endA || runs[i].endB <= runs[p].endB {
				continue
			}

			overlapA := max(0, runs[p].endA-runs[i].startA)
			overlapB := max(0, runs[p].endB-runs[i].startB)
			ov := max(overlapA, overlapB)

			lenP := runs[p].endA - runs[p].startA
			lenI := runs[i].endA - runs[i].startA
			if ov > min(lenP, lenI)/2 {
				continue
			}

			effLen := float64(lenI - ov)
			if effLen <= 0 {
				continue
			}
			gain := effLen * runs[i].avgSim
			penalty := 0.0
			if runs[i].offset != runs[p].offset {
				penalty = switchPenalty
			}
			cand := dp[p] + gain - penalty
			if cand > dp[i] {
				dp[i] = cand
				parent[i] = p
			}
		}

		if dp[i] > dp[bestIdx] {
			bestIdx = i
		}
	}

	var chain []diagRun
	for cur := bestIdx; cur >= 0; cur = parent[cur] {
		chain = append(chain, runs[cur])
	}
	// Reverse to chronological order
	for l, r := 0, len(chain)-1; l < r; l, r = l+1, r-1 {
		chain[l], chain[r] = chain[r], chain[l]
	}
	return chain
}

func mergeSameOffsetRuns(runs []diagRun, sampleFPS float64) []diagRun {
	if len(runs) <= 1 {
		return runs
	}
	maxMergeGapFrames := int(math.Round(sampleFPS * 6.0)) // up to 6s of heavy local edit with identical duration
	out := []diagRun{runs[0]}

	for i := 1; i < len(runs); i++ {
		prev := &out[len(out)-1]
		cur := runs[i]
		gapA := cur.startA - prev.endA
		gapB := cur.startB - prev.endB
		offsetDiff := absInt(cur.offset - prev.offset)

		if offsetDiff == 0 && gapA >= 0 && gapA <= maxMergeGapFrames && absInt(gapA-gapB) <= 1 {
			totalLen := (prev.endA - prev.startA) + (cur.endA - cur.startA)
			prev.avgSim = (prev.avgSim*float64(prev.endA-prev.startA) + cur.avgSim*float64(cur.endA-cur.startA)) / float64(max(1, totalLen))
			prev.endA = cur.endA
			prev.endB = cur.endB
			prev.weight = float64(prev.endA-prev.startA) * prev.avgSim
			continue
		}
		out = append(out, cur)
	}
	return out
}

func buildTimelineSegments(runs []diagRun, fpsA, fpsB []vision.FrameFingerprint, sampleFPS, durA, durB float64) []Segment {
	frameStartSec := func(fps []vision.FrameFingerprint, idx int, totalDur float64) float64 {
		if idx <= 0 {
			return 0
		}
		if idx >= len(fps) {
			return totalDur
		}
		t := float64(idx) / sampleFPS
		if t > totalDur {
			t = totalDur
		}
		return t
	}

	// Minimum gap duration to report as a real cut/insertion (absorbs sub-step quantization at edges)
	minGapSec := math.Max(0.45, 0.85/sampleFPS)

	var segs []Segment
	curA := 0.0
	curB := 0.0

	emitGap := func(nextA, nextB float64) {
		gA := nextA - curA
		gB := nextB - curB
		if gA < minGapSec && gB < minGapSec {
			return
		}
		switch {
		case gA >= minGapSec && gB < minGapSec:
			segs = append(segs, Segment{
				Kind:   SegmentDeleted,
				StartA: curA, EndA: nextA,
				StartB: curB, EndB: curB,
			})
		case gB >= minGapSec && gA < minGapSec:
			segs = append(segs, Segment{
				Kind:   SegmentInserted,
				StartA: curA, EndA: curA,
				StartB: curB, EndB: nextB,
			})
		default:
			segs = append(segs, Segment{
				Kind:   SegmentReplaced,
				StartA: curA, EndA: nextA,
				StartB: curB, EndB: nextB,
			})
		}
	}

	for _, r := range runs {
		sA := frameStartSec(fpsA, r.startA, durA)
		eA := frameStartSec(fpsA, r.endA, durA)
		sB := frameStartSec(fpsB, r.startB, durB)
		eB := frameStartSec(fpsB, r.endB, durB)

		// Snap tiny leading/edge quantization (< minGapSec) onto previous cursor when offset is consistent
		if sA-curA < minGapSec && sB-curB < minGapSec {
			sA = curA
			sB = curB
		} else {
			emitGap(sA, sB)
		}

		// Snap trailing end cleanly if within 1 coarse frame of EOF
		if durA-eA < minGapSec && durB-eB < minGapSec {
			eA = durA
			eB = durB
		}

		segs = append(segs, Segment{
			Kind:       SegmentMatched,
			StartA:     sA,
			EndA:       eA,
			StartB:     sB,
			EndB:       eB,
			OffsetSec:  float64(r.offset) / sampleFPS,
			Confidence: r.avgSim,
			idxStartA:  r.startA,
			idxEndA:    r.endA,
			idxStartB:  r.startB,
			idxEndB:    r.endB,
			offsetIdx:  r.offset,
		})
		curA = eA
		curB = eB
	}

	// Trailing gap after last matched run
	emitGap(durA, durB)

	return segs
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
