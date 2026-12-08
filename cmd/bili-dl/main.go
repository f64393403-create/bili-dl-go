// Command bili-dl is a zero-dependency cross-platform Bilibili video and audio
// downloader built entirely on the Go standard library.
//
// It resolves Bilibili WBI and PGC/Bangumi streams natively in Go, races
// multi-cloud UPOS CDN mirrors, downloads DASH tracks across 32 multiplexed
// HTTP/2 Range streams with automatic mirror failover, standardizes M4A audio
// containers with +faststart via auto-managed static ffmpeg, and includes both
// a clig.dev-compliant CLI/REPL and an embedded loopback Desktop Web UI (--gui).
//
// # Installation
//
//	go install github.com/f64393403-create/bili-dl-go/cmd/bili-dl@latest
//
// # Usage
//
//	bili-dl https://www.bilibili.com/video/BV...     # download merged MP4 + lossless M4A
//	bili-dl -a https://www.bilibili.com/video/BV...  # audio only (M4A +faststart)
//	bili-dl -v https://www.bilibili.com/video/BV...  # video only (MP4)
//	bili-dl -j 2 --batch-file urls.txt               # bounded parallel batch download
//	bili-dl --gui                                    # launch embedded Desktop Web UI
//	bili-dl                                          # interactive terminal REPL
package main

import (
	"os"

	"github.com/f64393403-create/bili-dl-go/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
