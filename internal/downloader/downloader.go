// Package downloader implements the zero-dependency native Go Bilibili media
// resolution, multi-cloud UPOS CDN mirror racing, 32-stream HTTP/2 Range
// downloading, and lossless ffmpeg container muxing pipeline.
//
// Pure logic — returns DownloadResult values and never calls ui functions directly.
package downloader

import (
	"context"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/ffmpeg"
)

// Injectable post-processing hooks for deterministic unit testing.
var (
	RepairAudioFn      = ffmpeg.RepairAudioContainer
	ExtractFn          = ffmpeg.ExtractAudio
	MuxMP4Fn           = ffmpeg.MuxVideoAudio
	RemuxAudioStreamFn = ffmpeg.RemuxAudioToM4A
)

// DownloadConfig bundles all parameters for a single download invocation.
type DownloadConfig struct {
	Mode            string
	VideoDir        string
	AudioDir        string
	CookiePath      string
	Proxy           string
	Insecure        bool
	FFmpegBin       string
	DisableMirrors  bool
	TurboStreams    int
	TurboChunkSize  int64
	Referer         string
	Context         context.Context
	OnProgress      func(line string)
	OnProgressEvent func(ev ProgressEvent)
}

// DownloadResult holds the outcome of a download + post-processing operation.
type DownloadResult struct {
	Success    bool
	Messages   []config.Message
	OutputPath string
}

// Download executes the 4-stage native Go Bilibili download pipeline for url:
//  1. Parallel Bilibili WBI / PGC stream resolution
//  2. Two-tier multi-cloud UPOS CDN mirror racing
//  3. 32-stream HTTP/2 Range download with direct WriteAt & automatic failover
//  4. Zero-loss ffmpeg MP4 merge and/or +faststart M4A container standardization
func Download(url string, cfg DownloadConfig) DownloadResult {
	return runNativeDownload(url, cfg)
}
