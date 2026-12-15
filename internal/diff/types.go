package diff

import (
	"github.com/jeanbart/videodistance/internal/align"
	"github.com/jeanbart/videodistance/internal/ffmpeg"
	"github.com/jeanbart/videodistance/internal/vision"
)

// Options configures a complete video diff run.
type Options struct {
	VideoAPath    string  `json:"videoAPath"`
	VideoBPath    string  `json:"videoBPath"`
	FFmpegPath    string  `json:"ffmpegPath"`
	CropTopPct    float64 `json:"cropTopPct"`    // 0..45 (percentage, e.g., 10 = 10%)
	CropBottomPct float64 `json:"cropBottomPct"` // 0..45 (percentage, e.g., 14 = 14%)
	Sensitivity   string  `json:"sensitivity"`   // "low" | "medium" | "high"
	CoarseFPS     float64 `json:"coarseFPS"`     // default 2.0
	FineFPS       float64 `json:"fineFPS"`       // default 4.0
	AnalysisWidth int     `json:"analysisWidth"` // default 480
	EvidenceWidth int     `json:"evidenceWidth"` // default 960
}

// Normalized returns a copy of Options with sane defaults filled in.
func (o Options) Normalized() Options {
	if o.Sensitivity == "" {
		o.Sensitivity = "medium"
	}
	if o.CoarseFPS <= 0 {
		o.CoarseFPS = 2.0
	}
	if o.FineFPS <= 0 {
		o.FineFPS = 4.0
	}
	if o.AnalysisWidth <= 0 {
		o.AnalysisWidth = 480
	}
	if o.EvidenceWidth <= 0 {
		o.EvidenceWidth = 960
	}
	if o.CropTopPct < 0 {
		o.CropTopPct = 0
	}
	if o.CropTopPct > 45 {
		o.CropTopPct = 45
	}
	if o.CropBottomPct < 0 {
		o.CropBottomPct = 0
	}
	if o.CropBottomPct > 45 {
		o.CropBottomPct = 45
	}
	return o
}

// Progress reports live task status to the UI / CLI.
type Progress struct {
	Stage         string  `json:"stage"`         // probing | coarse | align | fine | evidence | done | error | canceled
	Message       string  `json:"message"`
	Percent       float64 `json:"percent"`       // 0..100
	EventsFound   int     `json:"eventsFound"`
	TimelineCuts  int     `json:"timelineCuts"`
	VisualEdits   int     `json:"visualEdits"`
	ElapsedSec    float64 `json:"elapsedSec"`
}

// EventKind identifies each reported diff finding.
type EventKind string

const (
	EventDeleted    EventKind = "deleted"     // cut out from B
	EventInserted   EventKind = "inserted"    // added in B
	EventReplaced   EventKind = "replaced"    // full segment replacement
	EventVisualEdit EventKind = "visual_edit" // localized in-frame edit (cigarette removed, cloth added, redraw, etc.)
)

// DiffEvent is one unified, actionable finding shown in the UI and exported HTML report.
type DiffEvent struct {
	ID            string           `json:"id"`
	Kind          EventKind        `json:"kind"`
	Title         string           `json:"title"`
	Description   string           `json:"description"`
	StartA        float64          `json:"startA"`
	EndA          float64          `json:"endA"`
	StartB        float64          `json:"startB"`
	EndB          float64          `json:"endB"`
	DurationSec   float64          `json:"durationSec"`
	PeakTimeA     float64          `json:"peakTimeA"`
	PeakTimeB     float64          `json:"peakTimeB"`
	PeakScore     float32          `json:"peakScore"`
	MeanSSIM      float64          `json:"meanSSIM"`
	ChangedPct    float64          `json:"changedPct"`
	Boxes         []vision.DiffBox `json:"boxes,omitempty"`
	ImageAKey     string           `json:"imageAKey,omitempty"`
	ImageBKey     string           `json:"imageBKey,omitempty"`
	HeatmapKey    string           `json:"heatmapKey,omitempty"`
}

// Summary collects top-level statistics for the diff report.
type Summary struct {
	TotalEvents       int      `json:"totalEvents"`
	DeletedCount      int      `json:"deletedCount"`
	DeletedTotalSec   float64  `json:"deletedTotalSec"`
	InsertedCount     int      `json:"insertedCount"`
	InsertedTotalSec  float64  `json:"insertedTotalSec"`
	ReplacedCount     int      `json:"replacedCount"`
	VisualEditCount   int      `json:"visualEditCount"`
	MatchedCoverageA  float64  `json:"matchedCoverageA"` // percentage of A matched
	ElapsedSec        float64  `json:"elapsedSec"`
	Notes             []string `json:"notes,omitempty"`
}

// Report is the complete output of one VideoDistance analysis run.
type Report struct {
	JobID      string           `json:"jobId"`
	CreatedAt  string           `json:"createdAt"`
	Options    Options          `json:"options"`
	VideoA     *ffmpeg.VideoInfo `json:"videoA"`
	VideoB     *ffmpeg.VideoInfo `json:"videoB"`
	Timeline   []align.Segment  `json:"timeline"`
	Events     []DiffEvent      `json:"events"`
	Summary    Summary          `json:"summary"`
	Images     map[string][]byte `json:"-"` // in-memory PNG evidence images keyed by ImageAKey/ImageBKey/HeatmapKey
}
