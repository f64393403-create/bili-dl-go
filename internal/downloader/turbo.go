package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
)

const (
	// TurboChunkBytes (2 MiB) matches Bilibili/Akamai's high-speed initial burst
	// window per Range request before long-stream traffic shaping kicks in.
	TurboChunkBytes = 2 * 1024 * 1024

	// TurboMaxStreams (32) multiplexes Range chunks over a warmed-up HTTP/2 (or
	// pooled HTTP/1.1) transport to keep the link's bandwidth-delay product full.
	TurboMaxStreams = 32

	mirrorSprintSampleBytes = 256 * 1024
	fastMirrorThresholdMiB  = 6.0
)

// UPOSMirrors lists official Bilibili UPOS CDN edge clusters across mainland
// China and overseas Anycast providers that serve identical signed /upgcxcode/ paths.
var UPOSMirrors = []string{
	"upos-hz-mirrorakam.akamaized.net",
	"upos-sz-mirrorali.bilivideo.com",
	"upos-sz-mirrorcos.bilivideo.com",
	"upos-sz-mirror08c.bilivideo.com",
	"upos-sz-mirror08h.bilivideo.com",
	"upos-sz-mirror08ct.bilivideo.com",
	"upos-sz-mirrorbos.bilivideo.com",
	"upos-sz-estgcos.bilivideo.com",
	"upos-sz-estgoss.bilivideo.com",
	"upos-sz-mirroraliov.bilivideo.com",
	"upos-sz-mirrorcosov.bilivideo.com",
	"upos-sz-mirrorhw.bilivideo.com",
}

type mirrorCandidate struct {
	Host  string
	URL   string
	MiBps float64
	Size  int64
}

func swapURLHost(rawURL, newHost string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.Host = newHost
	return u.String()
}

func isUPOSTemplateURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return strings.HasPrefix(h, "upos-") || strings.Contains(u.Path, "/upgcxcode/")
}

func buildCandidateURLs(track *resolvedTrack, enableMirrors bool) []mirrorCandidate {
	seen := make(map[string]struct{})
	var out []mirrorCandidate
	var uposSeed string

	add := func(raw string) {
		if raw == "" {
			return
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return
		}
		key := strings.ToLower(u.Host)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, mirrorCandidate{Host: u.Host, URL: raw})
		if uposSeed == "" && isUPOSTemplateURL(raw) {
			uposSeed = raw
		}
	}

	add(track.BaseURL)
	for _, bu := range track.BackupURL {
		add(bu)
	}
	if enableMirrors && uposSeed != "" {
		for _, m := range UPOSMirrors {
			add(swapURLHost(uposSeed, m))
		}
	}
	return out
}

func parseTotalFromResponse(resp *http.Response) int64 {
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if idx := strings.LastIndex(cr, "/"); idx != -1 {
			if total, err := strconv.ParseInt(strings.TrimSpace(cr[idx+1:]), 10, 64); err == nil && total > 0 {
				return total
			}
		}
	}
	if resp.StatusCode == http.StatusOK && resp.ContentLength > 0 {
		return resp.ContentLength
	}
	return 0
}

func probeCandidateBatch(ctx context.Context, client *http.Client, cands []mirrorCandidate, referer string, timeout time.Duration, maxParallel int) []mirrorCandidate {
	if len(cands) == 0 {
		return nil
	}
	if maxParallel < 1 {
		maxParallel = 4
	}
	bctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	sem := make(chan struct{}, maxParallel)
	var mu sync.Mutex
	var out []mirrorCandidate
	var wg sync.WaitGroup

	for _, cand := range cands {
		wg.Add(1)
		go func(c mirrorCandidate) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-bctx.Done():
				return
			}

			req, err := http.NewRequestWithContext(bctx, http.MethodGet, c.URL, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", config.UserAgent)
			req.Header.Set("Referer", referer)
			req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", mirrorSprintSampleBytes-1))

			t0 := time.Now()
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
				return
			}
			totalSize := parseTotalFromResponse(resp)
			if totalSize <= 0 {
				return
			}
			n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, mirrorSprintSampleBytes))
			dt := time.Since(t0).Seconds()
			if n <= 0 || dt <= 0 {
				return
			}
			c.Size = totalSize
			c.MiBps = (float64(n) / (1024 * 1024)) / dt
			mu.Lock()
			out = append(out, c)
			mu.Unlock()
		}(cand)
	}
	wg.Wait()

	sort.SliceStable(out, func(i, j int) bool {
		return out[i].MiBps > out[j].MiBps
	})
	return out
}

// raceTrackMirrors uses a 2-tier bounded-concurrency CDN sprint:
//   - Tier 1 probes Bilibili's GeoDNS-assigned primary + backup_url endpoints (1-3 hosts).
//     If the fastest assigned node already exceeds fastMirrorThresholdMiB (>= 6 MiB/s),
//     it wins immediately in ~200ms without probing distant mirrors.
//   - Tier 2 (rescue path for slow MCDN/PCDN or throttled edges) probes official UPOS
//     mirrors with bounded concurrency (4 at a time) so local DNS is never overwhelmed.
func raceTrackMirrors(ctx context.Context, client *http.Client, track *resolvedTrack, referer string, enableMirrors bool) ([]string, string, int64, error) {
	primaryCands := buildCandidateURLs(track, false)
	if len(primaryCands) == 0 {
		return nil, "", 0, errors.New("无可用流地址")
	}

	winners := probeCandidateBatch(ctx, client, primaryCands, referer, 3*time.Second, 3)

	// Only sweep extra UPOS mirrors if primary/backup mirrors failed or were slow (< 6 MiB/s).
	if enableMirrors && (len(winners) == 0 || winners[0].MiBps < fastMirrorThresholdMiB) {
		allCands := buildCandidateURLs(track, true)
		if len(allCands) > len(primaryCands) {
			extra := probeCandidateBatch(ctx, client, allCands[len(primaryCands):], referer, 4*time.Second, 4)
			winners = append(winners, extra...)
			sort.SliceStable(winners, func(i, j int) bool {
				return winners[i].MiBps > winners[j].MiBps
			})
		}
	}

	if len(winners) == 0 {
		size, err := probeExactSize(ctx, client, primaryCands[0].URL, referer)
		if err != nil {
			return nil, "", 0, err
		}
		urls := make([]string, 0, len(primaryCands))
		for _, c := range primaryCands {
			urls = append(urls, c.URL)
		}
		return urls, primaryCands[0].Host, size, nil
	}

	seen := make(map[string]struct{}, len(winners)+len(primaryCands))
	orderedURLs := make([]string, 0, len(winners)+len(primaryCands))
	for _, w := range winners {
		seen[w.URL] = struct{}{}
		orderedURLs = append(orderedURLs, w.URL)
	}
	for _, c := range primaryCands {
		if _, ok := seen[c.URL]; !ok {
			orderedURLs = append(orderedURLs, c.URL)
		}
	}
	return orderedURLs, winners[0].Host, winners[0].Size, nil
}

func probeExactSize(ctx context.Context, client *http.Client, streamURL, referer string) (int64, error) {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", config.UserAgent)
	req.Header.Set("Referer", referer)
	req.Header.Set("Range", "bytes=0-0")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 256))
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	size := parseTotalFromResponse(resp)
	if size <= 0 {
		return 0, errors.New("无法获取流文件大小")
	}
	return size, nil
}

func alignAudioCandidates(track *resolvedTrack, preferredHost string, enableMirrors bool) []string {
	cands := buildCandidateURLs(track, enableMirrors)
	var urls []string
	// Put preferredHost (winner of video CDN sprint) first if present.
	for _, c := range cands {
		if strings.EqualFold(c.Host, preferredHost) {
			urls = append(urls, c.URL)
		}
	}
	for _, c := range cands {
		if !strings.EqualFold(c.Host, preferredHost) {
			urls = append(urls, c.URL)
		}
	}
	return urls
}

type rangeChunk struct {
	file  *os.File
	urls  []string
	start int64
	end   int64
}

type partSpec struct {
	partPath string
	urls     []string
	size     int64
}

// downloadPartsParallel downloads one or more pre-sized media tracks (e.g. video
// + audio simultaneously) over a shared pool of multiplexed HTTP/2 Range workers,
// writing directly to target file offsets via WriteAt (zero chunk-merge overhead).
func downloadPartsParallel(
	ctx context.Context,
	client *http.Client,
	parts []partSpec,
	referer string,
	winnerHost string,
	maxStreams int,
	chunkBytes int64,
	emitEvent func(ProgressEvent),
) error {
	if maxStreams < 1 {
		maxStreams = TurboMaxStreams
	}
	if chunkBytes < 64*1024 {
		chunkBytes = TurboChunkBytes
	}

	var totalBytes int64
	var openFiles []*os.File
	defer func() {
		for _, f := range openFiles {
			_ = f.Close()
		}
	}()

	var allChunks []rangeChunk
	for _, p := range parts {
		if err := os.MkdirAll(filepath.Dir(p.partPath), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(p.partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		if err := f.Truncate(p.size); err != nil {
			_ = f.Close()
			return err
		}
		openFiles = append(openFiles, f)
		totalBytes += p.size

		for off := int64(0); off < p.size; off += chunkBytes {
			end := off + chunkBytes - 1
			if end >= p.size {
				end = p.size - 1
			}
			allChunks = append(allChunks, rangeChunk{
				file:  f,
				urls:  p.urls,
				start: off,
				end:   end,
			})
		}
	}

	if len(allChunks) == 0 {
		return errors.New("空媒体流")
	}

	workers := maxStreams
	if workers > len(allChunks) {
		workers = len(allChunks)
	}

	dlCtx, cancelDL := context.WithCancel(ctx)
	defer cancelDL()

	chunkCh := make(chan rangeChunk, len(allChunks))
	for _, c := range allChunks {
		chunkCh <- c
	}
	close(chunkCh)

	var downloaded atomic.Int64
	startTime := time.Now()

	// Progress ticker goroutine (~8 updates/sec) for smooth visual progress bars.
	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		var win speedWindow
		win.Record(startTime, 0)
		ticker := time.NewTicker(125 * time.Millisecond)
		defer ticker.Stop()

		emitSnap := func(done bool) {
			if emitEvent == nil {
				return
			}
			cur := downloaded.Load()
			if done {
				cur = totalBytes
			}
			now := time.Now()
			spd := win.Record(now, cur)
			if spd <= 0 {
				if el := now.Sub(startTime).Seconds(); el > 0.05 {
					spd = float64(cur) / el
				}
			}
			pct := 0.0
			if totalBytes > 0 {
				pct = (float64(cur) / float64(totalBytes)) * 100.0
				if pct > 100 {
					pct = 100
				}
			}
			eta := 0
			if spd > 1 && totalBytes > cur {
				eta = int(float64(totalBytes-cur) / spd)
			}
			emitEvent(ProgressEvent{
				Stage:      StageDownload,
				StageIndex: 3,
				StageTotal: 4,
				StageLabel: "高速下载",
				Percent:    pct,
				Downloaded: cur,
				TotalBytes: totalBytes,
				SpeedBPS:   spd,
				ETASeconds: eta,
				CDNHost:    winnerHost,
				Streams:    workers,
				Done:       done,
			})
		}

		emitSnap(false)
		for {
			select {
			case <-stopProgress:
				return
			case <-dlCtx.Done():
				return
			case <-ticker.C:
				emitSnap(false)
			}
		}
	}()

	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 128*1024)
			for job := range chunkCh {
				if dlCtx.Err() != nil {
					return
				}
				if err := fetchChunkWithFailover(dlCtx, client, job, referer, buf, &downloaded); err != nil {
					if ctx.Err() == nil {
						errOnce.Do(func() {
							firstErr = err
							cancelDL()
						})
					}
					return
				}
			}
		}()
	}

	wg.Wait()
	close(stopProgress)
	<-progressDone

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if firstErr != nil {
		return firstErr
	}

	for _, f := range openFiles {
		if err := f.Sync(); err != nil {
			return err
		}
	}

	if emitEvent != nil {
		el := time.Since(startTime).Seconds()
		avgSpd := 0.0
		if el > 0 {
			avgSpd = float64(totalBytes) / el
		}
		emitEvent(ProgressEvent{
			Stage:      StageDownload,
			StageIndex: 3,
			StageTotal: 4,
			StageLabel: "高速下载",
			Percent:    100,
			Downloaded: totalBytes,
			TotalBytes: totalBytes,
			SpeedBPS:   avgSpd,
			ETASeconds: 0,
			CDNHost:    winnerHost,
			Streams:    workers,
			Done:       true,
		})
	}
	return nil
}

func fetchChunkWithFailover(
	ctx context.Context,
	client *http.Client,
	job rangeChunk,
	referer string,
	buf []byte,
	downloaded *atomic.Int64,
) error {
	want := job.end - job.start + 1
	var lastErr error

	for attempt := 0; attempt < 4; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Attempt 0 uses the fastest winning mirror; retries rotate across backup CDN mirrors!
		targetURL := job.urls[attempt%len(job.urls)]
		attCtx, cancel := context.WithTimeout(ctx, 10*time.Second)

		req, err := http.NewRequestWithContext(attCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("User-Agent", config.UserAgent)
		req.Header.Set("Referer", referer)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", job.start, job.end))

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusPartialContent && !(resp.StatusCode == http.StatusOK && job.start == 0) {
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("CDN HTTP %d", resp.StatusCode)
			continue
		}

		var written int64
		var writeErr error
		for written < want {
			nr, rerr := resp.Body.Read(buf)
			if nr > 0 {
				toWrite := int64(nr)
				if written+toWrite > want {
					toWrite = want - written
				}
				if _, werr := job.file.WriteAt(buf[:toWrite], job.start+written); werr != nil {
					writeErr = werr
					break
				}
				written += toWrite
				downloaded.Add(toWrite)
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					break
				}
				writeErr = rerr
				break
			}
		}
		_ = resp.Body.Close()
		cancel()

		if writeErr == nil && written == want {
			return nil
		}
		// Roll back partial byte count before retrying this chunk cleanly.
		if written > 0 {
			downloaded.Add(-written)
		}
		if writeErr != nil {
			lastErr = writeErr
		} else {
			lastErr = fmt.Errorf("分片不完整 (%d/%d bytes)", written, want)
		}
	}
	return lastErr
}

// runNativeDownload executes the 4-stage native Go high-speed Bilibili pipeline:
//  1. Parallel WBI / PGC playurl API stream resolution (~250ms, zero external tools)
//  2. Two-tier bounded-concurrency multi-cloud UPOS CDN mirror sprint
//  3. 32-stream HTTP/2 Range download with direct WriteAt & automatic mirror failover
//  4. Zero-loss ffmpeg -c copy +faststart MP4/M4A container muxing
func runNativeDownload(rawURL string, cfg DownloadConfig) DownloadResult {
	ctx := cfg.Context
	if ctx == nil {
		ctx = context.Background()
	}
	referer := cfg.Referer
	if referer == "" {
		referer = config.Referer
	}

	tr, err := BuildHTTPTransport(cfg.Proxy, cfg.Insecure)
	if err != nil {
		return DownloadResult{
			Success:  false,
			Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 网络传输初始化失败: %v", err)}},
		}
	}
	defer func() {
		tr.CloseIdleConnections()
	}()
	client := &http.Client{Transport: tr}

	ref, ok := ParseBiliVideoRef(ctx, rawURL, client)
	if !ok {
		return DownloadResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: fmt.Sprintf("[失败] 无法识别的 B 站视频链接: %s（支持 BV / av / ep / ss / b23.tv）", strings.TrimSpace(rawURL))},
			},
		}
	}

	emitEv := func(ev ProgressEvent) {
		if cfg.OnProgressEvent != nil {
			cfg.OnProgressEvent(ev)
		} else if cfg.OnProgress != nil {
			cfg.OnProgress(FormatTransferLine(ev))
		}
	}

	// Stage 1/4: Resolve Bilibili WBI playurl metadata
	t0 := time.Now()
	emitEv(ProgressEvent{
		Stage:      StageResolve,
		StageIndex: 1,
		StageTotal: 4,
		StageLabel: "解析视频",
		Percent:    0,
		Detail:     "正在直连 B 站 WBI 接口解析最高画质音视频流...",
	})

	cookieHdr := cookieHeaderFromNetscape(cfg.CookiePath)
	media, err := ResolveBiliMedia(ctx, client, ref, cfg.Mode, cfg.FFmpegBin != "", cookieHdr, referer)
	if err != nil && cfg.Proxy == "@env" && ResolveEnvProxy() != "" && ctx.Err() == nil {
		// Implicit environment proxy failed/timed out reaching Bilibili (e.g. a closed
		// or GitHub-only proxy left in HTTPS_PROXY); fall back to direct connection.
		if directTr, dErr := BuildHTTPTransport("", cfg.Insecure); dErr == nil {
			directClient := &http.Client{Transport: directTr}
			if m2, err2 := ResolveBiliMedia(ctx, directClient, ref, cfg.Mode, cfg.FFmpegBin != "", cookieHdr, referer); err2 == nil {
				tr.CloseIdleConnections()
				tr = directTr
				client = directClient
				media = m2
				err = nil
			} else {
				directTr.CloseIdleConnections()
			}
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return DownloadResult{
				Success:  false,
				Messages: []config.Message{{Level: "warn", Text: "[已取消] 下载任务已中止"}},
			}
		}
		return DownloadResult{
			Success:  false,
			Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 无法获取视频信息: %v", err)}},
		}
	}

	qualInfo := media.Title
	if media.QualityDesc != "" {
		qualInfo = fmt.Sprintf("%s (%s, %.2fs)", media.Title, media.QualityDesc, time.Since(t0).Seconds())
	}
	emitEv(ProgressEvent{
		Stage:      StageResolve,
		StageIndex: 1,
		StageTotal: 4,
		StageLabel: "解析视频",
		Percent:    100,
		Detail:     qualInfo,
		Done:       true,
	})

	// Stage 2/4: Concurrent CDN Mirror Sprint
	emitEv(ProgressEvent{
		Stage:      StageCDNRace,
		StageIndex: 2,
		StageTotal: 4,
		StageLabel: "优选节点",
		Percent:    0,
		Detail:     "正在并发测速 B 站多云 CDN 镜像节点...",
	})

	enableMirrors := !cfg.DisableMirrors
	var (
		videoURLs  []string
		audioURLs  []string
		videoSize  int64
		audioSize  int64
		winnerHost string
	)

	if cfg.Mode == "a" {
		uList, host, sz, raceErr := raceTrackMirrors(ctx, client, media.Audio, referer, enableMirrors)
		if raceErr != nil {
			if ctx.Err() != nil {
				return DownloadResult{
					Success:  false,
					Messages: []config.Message{{Level: "warn", Text: "[已取消] 下载任务已中止"}},
				}
			}
			return DownloadResult{
				Success:  false,
				Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] CDN 节点探测失败: %v", raceErr)}},
			}
		}
		audioURLs, winnerHost, audioSize = uList, host, sz
	} else {
		uList, host, sz, raceErr := raceTrackMirrors(ctx, client, media.Video, referer, enableMirrors)
		if raceErr != nil {
			if ctx.Err() != nil {
				return DownloadResult{
					Success:  false,
					Messages: []config.Message{{Level: "warn", Text: "[已取消] 下载任务已中止"}},
				}
			}
			return DownloadResult{
				Success:  false,
				Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] CDN 节点探测失败: %v", raceErr)}},
			}
		}
		videoURLs, winnerHost, videoSize = uList, host, sz

		if !media.Progressive && media.Audio != nil {
			audioURLs = alignAudioCandidates(media.Audio, winnerHost, enableMirrors)
			var aErr error
			for _, au := range audioURLs {
				if audioSize, aErr = probeExactSize(ctx, client, au, referer); aErr == nil && audioSize > 0 {
					break
				}
			}
			if audioSize <= 0 {
				return DownloadResult{
					Success:  false,
					Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 音频流探测失败: %v", aErr)}},
				}
			}
		}
	}

	emitEv(ProgressEvent{
		Stage:      StageCDNRace,
		StageIndex: 2,
		StageTotal: 4,
		StageLabel: "优选节点",
		Percent:    100,
		CDNHost:    winnerHost,
		Detail:     fmt.Sprintf("最快节点: %s（备选镜像 %d 个）", winnerHost, max(len(videoURLs), len(audioURLs))),
		Done:       true,
	})

	// Stage 3/4: Parallel Multi-Stream HTTP/2 Range Download
	var parts []partSpec
	var videoPart, audioPart string
	var finalVideoPath, finalAudioPath string

	if cfg.Mode == "a" {
		finalAudioPath = filepath.Join(cfg.AudioDir, media.Title+".m4a")
		audioPart = finalAudioPath + ".part"
		parts = append(parts, partSpec{partPath: audioPart, urls: audioURLs, size: audioSize})
	} else if media.Progressive {
		finalVideoPath = filepath.Join(cfg.VideoDir, media.Title+".mp4")
		videoPart = finalVideoPath + ".part"
		parts = append(parts, partSpec{partPath: videoPart, urls: videoURLs, size: videoSize})
	} else {
		finalVideoPath = filepath.Join(cfg.VideoDir, media.Title+".mp4")
		videoPart = filepath.Join(cfg.VideoDir, fmt.Sprintf(".%s.video.m4s.part", media.Title))
		audioPart = filepath.Join(cfg.VideoDir, fmt.Sprintf(".%s.audio.m4s.part", media.Title))
		parts = append(parts,
			partSpec{partPath: videoPart, urls: videoURLs, size: videoSize},
			partSpec{partPath: audioPart, urls: audioURLs, size: audioSize},
		)
		if cfg.Mode == "all" {
			finalAudioPath = filepath.Join(cfg.AudioDir, media.Title+".m4a")
		}
	}

	cleanupParts := func() {
		if videoPart != "" {
			_ = os.Remove(videoPart)
		}
		if audioPart != "" {
			_ = os.Remove(audioPart)
		}
	}

	dlStart := time.Now()
	err = downloadPartsParallel(ctx, client, parts, referer, winnerHost, cfg.TurboStreams, cfg.TurboChunkSize, emitEv)
	if err != nil {
		cleanupParts()
		if ctx.Err() != nil {
			return DownloadResult{
				Success:  false,
				Messages: []config.Message{{Level: "warn", Text: "[已取消] 下载任务已中止"}},
			}
		}
		return DownloadResult{
			Success:  false,
			Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 下载未完成: %v", err)}},
		}
	}
	dlElapsed := time.Since(dlStart).Seconds()
	totalBytes := videoSize + audioSize
	avgSpeedStr := ""
	if dlElapsed > 0 {
		avgSpeedStr = fmt.Sprintf("（%.1f MiB，平均 %.2f MiB/s）", float64(totalBytes)/(1024*1024), (float64(totalBytes)/(1024*1024))/dlElapsed)
	}

	// Stage 4/4: Container Muxing & +faststart Standardization
	emitEv(ProgressEvent{
		Stage:      StageMux,
		StageIndex: 4,
		StageTotal: 4,
		StageLabel: "无损封装",
		Percent:    0,
		Detail:     "正在进行零损失容器封装与 +faststart 优化...",
	})
	defer cleanupParts()

	if cfg.Mode == "a" {
		var msgs []config.Message
		if cfg.FFmpegBin != "" {
			remux := RemuxAudioStreamFn(audioPart, finalAudioPath, cfg.FFmpegBin)
			if !remux.Success {
				return DownloadResult{Success: false, Messages: remux.Messages}
			}
			msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 音频: %s %s", finalAudioPath, avgSpeedStr)})
			msgs = append(msgs, remux.Messages...)
		} else {
			if err := os.MkdirAll(filepath.Dir(finalAudioPath), 0o755); err != nil {
				return DownloadResult{
					Success:  false,
					Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 无法创建音频目录: %v", err)}},
				}
			}
			if err := os.Rename(audioPart, finalAudioPath); err != nil {
				return DownloadResult{
					Success:  false,
					Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 无法保存音频文件: %v", err)}},
				}
			}
			msgs = append(msgs,
				config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 音频: %s %s", finalAudioPath, avgSpeedStr)},
				config.Message{Level: "warn", Text: "[跳过] ffmpeg 不可用，跳过容器修复"},
			)
		}
		emitEv(ProgressEvent{
			Stage:      StageMux,
			StageIndex: 4,
			StageTotal: 4,
			StageLabel: "无损封装",
			Percent:    100,
			Detail:     filepath.Base(finalAudioPath),
			Done:       true,
		})
		return DownloadResult{Success: true, Messages: msgs, OutputPath: finalAudioPath}
	}

	// Mode "v" or "all"
	var msgs []config.Message
	if media.Progressive {
		if err := os.MkdirAll(filepath.Dir(finalVideoPath), 0o755); err != nil {
			return DownloadResult{
				Success:  false,
				Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 无法创建视频目录: %v", err)}},
			}
		}
		if err := os.Rename(videoPart, finalVideoPath); err != nil {
			return DownloadResult{
				Success:  false,
				Messages: []config.Message{{Level: "error", Text: fmt.Sprintf("[失败] 无法保存视频文件: %v", err)}},
			}
		}
		msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 视频: %s %s", finalVideoPath, avgSpeedStr)})
		if cfg.Mode == "all" {
			if cfg.FFmpegBin != "" {
				ext := ExtractFn(finalVideoPath, cfg.AudioDir, cfg.FFmpegBin)
				msgs = append(msgs, ext.Messages...)
			} else {
				msgs = append(msgs, config.Message{Level: "warn", Text: "[跳过] ffmpeg 不可用，跳过音频提取"})
			}
		}
	} else {
		// DASH muxing: in "all" mode, mux MP4 and remux M4A (+faststart) concurrently!
		var audioMsgs []config.Message
		var wgMux sync.WaitGroup

		if cfg.Mode == "all" && cfg.FFmpegBin != "" {
			wgMux.Add(1)
			go func() {
				defer wgMux.Done()
				remux := RemuxAudioStreamFn(audioPart, finalAudioPath, cfg.FFmpegBin)
				audioMsgs = append([]config.Message{
					{Level: "info", Text: fmt.Sprintf("[提取音频] %s", media.Title)},
				}, remux.Messages...)
			}()
		} else if cfg.Mode == "all" {
			audioMsgs = []config.Message{{Level: "warn", Text: "[跳过] ffmpeg 不可用，跳过音频提取"}}
		}

		muxRes := MuxMP4Fn(videoPart, audioPart, finalVideoPath, cfg.FFmpegBin)
		wgMux.Wait()

		if !muxRes.Success {
			return DownloadResult{Success: false, Messages: muxRes.Messages}
		}
		msgs = append(msgs, config.Message{Level: "ok", Text: fmt.Sprintf("[完成!] 视频: %s %s", finalVideoPath, avgSpeedStr)})
		msgs = append(msgs, audioMsgs...)
	}

	emitEv(ProgressEvent{
		Stage:      StageMux,
		StageIndex: 4,
		StageTotal: 4,
		StageLabel: "无损封装",
		Percent:    100,
		Detail:     filepath.Base(finalVideoPath),
		Done:       true,
	})
	return DownloadResult{Success: true, Messages: msgs, OutputPath: finalVideoPath}
}
