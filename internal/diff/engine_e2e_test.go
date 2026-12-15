package diff_test

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeanbart/videodistance/internal/diff"
	"github.com/jeanbart/videodistance/internal/ffmpeg"
	"github.com/jeanbart/videodistance/internal/report"
)

// TestEndToEndSyntheticMP4 generates two real H.264 MP4 videos via FFmpeg with:
// 1. Non-integer intro insertion (+2.2s) in Video B
// 2. Small localized visual edit (~0.3% area "cigarette" painted out) + different bottom subtitle in Scene 1
// 3. Mid-video scene deletion (3.5s cut out from A: 5.0s-8.5s)
// 4. Different bitrate (CRF 27 vs CRF 18) + brightness/contrast shift + second local edit ("added dark cloth")
// Then verifies the full 3-stage Go engine & HTML report exporter!
func TestEndToEndSyntheticMP4(t *testing.T) {
	bins, err := ffmpeg.Locate("")
	if err != nil {
		t.Skipf("skipping E2E MP4 test because ffmpeg is unavailable: %v", err)
	}

	tmpDir := t.TempDir()
	videoA := filepath.Join(tmpDir, "original_a.mp4")
	videoB := filepath.Join(tmpDir, "edited_b.mp4")

	// Build Video A (16s, 640x360, 24fps):
	// 0-5s: testsrc2 animated scene
	// 5-8.5s: mandelbrot distinct pattern (will be DELETED in B!)
	// 8.5-16s: testsrc animated scene (deterministic moving clock + color bars)
	runFFmpeg(t, bins.FFmpeg,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=5",
		"-f", "lavfi", "-i", "mandelbrot=size=640x360:rate=24,trim=duration=3.5,setpts=PTS-STARTPTS",
		"-f", "lavfi", "-i", "testsrc=size=640x360:rate=24:duration=7.5",
		"-filter_complex",
		"[0:v]drawbox=x=260:y=150:w=36:h=14:color=white@1.0:t=fill:enable='between(t,1.2,3.8)'[v0];"+
			"[v0][1:v][2:v]concat=n=3:v=1:a=0,format=yuv420p[out]",
		"-map", "[out]",
		"-c:v", "libx264", "-crf", "18", "-preset", "veryfast",
		videoA,
	)

	// Build Video B (edited version, re-encoded at CRF 27 + slight brightness shift eq=brightness=0.04):
	// - 2.2s distinct intro card INSERTED at start!
	// - Scene 1 (0-5s of A): white "cigarette" box at (260,150,36x14) REMOVED, PLUS white bottom subtitle bar added (should be masked by CropBottomPct=15%)!
	// - Scene 2 (5-8.5s of A): DELETED completely!
	// - Scene 3 (8.5-16s of A): black "cloth" box (300,120,64x52) ADDED during t=2.0..4.5 of Scene 3 (i.e. A: 10.5s..13.0s)!
	runFFmpeg(t, bins.FFmpeg,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "rgbtestsrc=size=640x360:rate=24:duration=2.2",
		"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=5",
		"-f", "lavfi", "-i", "testsrc=size=640x360:rate=24:duration=7.5",
		"-filter_complex",
		"[1:v]drawbox=x=120:y=320:w=400:h=26:color=white@1.0:t=fill[v1];"+
			"[2:v]drawbox=x=300:y=120:w=64:h=52:color=black@1.0:t=fill:enable='between(t,2.0,4.5)'[v2];"+
			"[0:v][v1][v2]concat=n=3:v=1:a=0,eq=brightness=0.04:contrast=1.03,format=yuv420p[out]",
		"-map", "[out]",
		"-c:v", "libx264", "-crf", "27", "-preset", "veryfast",
		videoB,
	)

	rep, err := diff.Run(context.Background(), diff.Options{
		VideoAPath:    videoA,
		VideoBPath:    videoB,
		FFmpegPath:    bins.FFmpeg,
		CropBottomPct: 15, // ignore the bottom subtitle bar
		Sensitivity:   "medium",
		CoarseFPS:     2.0,
		FineFPS:       4.0,
		AnalysisWidth: 480,
		EvidenceWidth: 640,
	}, nil)
	if err != nil {
		t.Fatalf("diff.Run failed: %v", err)
	}

	t.Logf("Summary: %+v", rep.Summary)
	for _, ev := range rep.Events {
		t.Logf("Event [%s] %s | A: %.2f-%.2f | B: %.2f-%.2f | area=%.2f%% peak=%.2f boxes=%d",
			ev.Kind, ev.Title, ev.StartA, ev.EndA, ev.StartB, ev.EndB, ev.ChangedPct, ev.PeakScore, len(ev.Boxes))
	}

	var gotInsert, gotDelete, gotEdit1, gotEdit2 bool
	for _, ev := range rep.Events {
		switch ev.Kind {
		case diff.EventInserted:
			if ev.StartB <= 0.5 && math.Abs(ev.DurationSec-2.2) <= 0.9 {
				gotInsert = true
			}
		case diff.EventDeleted:
			if ev.StartA >= 4.0 && ev.EndA <= 9.5 && math.Abs(ev.DurationSec-3.5) <= 1.0 {
				gotDelete = true
			}
		case diff.EventVisualEdit:
			if ev.StartA <= 2.2 && ev.EndA >= 2.8 {
				gotEdit1 = true
			}
			if ev.StartA <= 11.5 && ev.EndA >= 12.0 {
				gotEdit2 = true
			}
		}
	}

	if !gotInsert {
		t.Errorf("missed 2.2s intro insertion")
	}
	if !gotDelete {
		t.Errorf("missed 3.5s mid-video deletion")
	}
	if !gotEdit1 {
		t.Errorf("missed Scene 1 tiny cigarette removal edit (A: 1.2s-3.8s)")
	}
	if !gotEdit2 {
		t.Errorf("missed Scene 3 added black cloth edit (A: 10.5s-13.0s)")
	}

	htmlBytes, err := report.ExportHTML(rep)
	if err != nil {
		t.Fatalf("ExportHTML failed: %v", err)
	}
	htmlStr := string(htmlBytes)
	if !strings.Contains(htmlStr, "data:image/png;base64,") {
		t.Fatalf("exported HTML missing embedded base64 PNG evidence images")
	}
	if len(htmlBytes) < 10_000 {
		t.Fatalf("exported HTML unexpectedly tiny: %d bytes", len(htmlBytes))
	}
	_ = os.WriteFile(filepath.Join(tmpDir, "e2e_report.html"), htmlBytes, 0o644)
}

func runFFmpeg(t *testing.T, ffmpegExe string, args ...string) {
	t.Helper()
	cmd := exec.Command(ffmpegExe, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg %v failed: %v\n%s", args, err, string(out))
	}
}
