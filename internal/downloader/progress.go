package downloader

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// Stage identifiers for the 4-step download pipeline visualization.
const (
	StageResolve  = "resolve"
	StageCDNRace  = "cdn"
	StageDownload = "download"
	StageMux      = "mux"
)

// ProgressEvent carries structured pipeline & byte-transfer telemetry to CLI
// and Web UI presenters.
type ProgressEvent struct {
	Stage      string  `json:"stage"`
	StageIndex int     `json:"stageIndex"`
	StageTotal int     `json:"stageTotal"`
	StageLabel string  `json:"stageLabel"`
	Percent    float64 `json:"percent"`
	Downloaded int64   `json:"downloaded"`
	TotalBytes int64   `json:"totalBytes"`
	SpeedBPS   float64 `json:"speedBps"`
	ETASeconds int     `json:"etaSeconds"`
	CDNHost    string  `json:"cdnHost,omitempty"`
	Streams    int     `json:"streams,omitempty"`
	Detail     string  `json:"detail,omitempty"`
	Done       bool    `json:"done,omitempty"`
}

// RenderASCIIBar builds a fixed-width Unicode block progress bar like:
// [████████████░░░░░░░░]
func RenderASCIIBar(percent float64, width int) string {
	if width < 5 {
		width = 20
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	filled := int(math.Round((percent / 100.0) * float64(width)))
	if filled > width {
		filled = width
	}
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-filled) + "]"
}

// FormatETA formats seconds into MM:SS or HH:MM:SS.
func FormatETA(seconds int) string {
	if seconds <= 0 {
		return "00:00"
	}
	h := seconds / 3600
	m := (seconds % 3600) / 60
	s := seconds % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

// FormatMiB formats byte counts in MiB with 1 decimal place.
func FormatMiB(b int64) string {
	return fmt.Sprintf("%.1f MiB", float64(b)/(1024*1024))
}

// FormatSpeedMiBps formats bytes/sec as "XX.X MiB/s".
func FormatSpeedMiBps(bps float64) string {
	if bps <= 0 {
		return "-- MiB/s"
	}
	return fmt.Sprintf("%.2f MiB/s", bps/(1024*1024))
}

// FormatTransferLine renders a single-line visual stage + progress bar string:
// [3/4 高速下载] [████████████░░░░░░░░]  60.2% | 1106.4 / 1838.2 MiB | 20.45 MiB/s | ETA 00:35
func FormatTransferLine(ev ProgressEvent) string {
	bar := RenderASCIIBar(ev.Percent, 20)
	prefix := fmt.Sprintf("[%d/%d %s]", ev.StageIndex, ev.StageTotal, ev.StageLabel)
	if ev.TotalBytes > 0 {
		return fmt.Sprintf("%s %s %5.1f%% | %s / %s | %s | ETA %s",
			prefix,
			bar,
			ev.Percent,
			FormatMiB(ev.Downloaded),
			FormatMiB(ev.TotalBytes),
			FormatSpeedMiBps(ev.SpeedBPS),
			FormatETA(ev.ETASeconds),
		)
	}
	if ev.Detail != "" {
		return fmt.Sprintf("%s %s %5.1f%% | %s", prefix, bar, ev.Percent, ev.Detail)
	}
	return fmt.Sprintf("%s %s %5.1f%%", prefix, bar, ev.Percent)
}

// speedWindow computes smoothed rolling transfer speed over recent samples.
type speedWindow struct {
	samples []speedSample
}

type speedSample struct {
	t     time.Time
	bytes int64
}

func (w *speedWindow) Record(now time.Time, totalBytes int64) float64 {
	w.samples = append(w.samples, speedSample{t: now, bytes: totalBytes})
	cutoff := now.Add(-3 * time.Second)
	keep := 0
	for keep < len(w.samples)-1 && w.samples[keep].t.Before(cutoff) {
		keep++
	}
	if keep > 0 {
		w.samples = w.samples[keep:]
	}
	if len(w.samples) < 2 {
		return 0
	}
	first := w.samples[0]
	last := w.samples[len(w.samples)-1]
	dt := last.t.Sub(first.t).Seconds()
	if dt <= 0.02 {
		return 0
	}
	return float64(last.bytes-first.bytes) / dt
}
