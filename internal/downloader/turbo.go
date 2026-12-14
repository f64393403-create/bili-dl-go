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
	// TurboChunkBytes (2 MiB) matches Bilibili/Akamai's high-speed burst window
	// per Range request while keeping request count reasonable on multi-GB files.
	TurboChunkBytes = 2 * 1024 * 1024

	// TurboMaxStreams (32) runs 32 concurrent Range workers across pooled
	// persistent Keep-Alive connections.
	TurboMaxStreams = 32

	mirrorSprintSampleBytes = 512 * 1024
	fastMirrorThresholdMiB  = 6.0
	maxChunkAttempts        = 10
)

// ChunkStallTimeout is the maximum duration a Range read may sit completely
// idle (0 bytes received) before that attempt is aborted and resumed from the
// exact byte offset on the next healthy CDN mirror. Overridable in unit tests.
var ChunkStallTimeout = 20 * time.Second

// UPOSMirrors lists official Bilibili UPOS CDN edge clusters across mainland
// China and overseas Anycast providers that serve identical signed /upgcxcode/ paths.
var UPOSMirrors = []string{
	"upos-sz-mirrorali.bilivideo.com",
	"upos-sz-mirrorcos.bilivideo.com",
	"upos-sz-mirror08c.bilivideo.com",
	"upos-sz-mirror08h.bilivideo.com",
	"upos-sz-mirror08ct.bilivideo.com",
	"upos-sz-mirrorbos.bilivideo.com",
	"upos-sz-mirrorhw.bilivideo.com",
	"upos-sz-estgcos.bilivideo.com",
	"upos-sz-estgoss.bilivideo.com",
	"upos-hz-mirrorakam.akamaized.net",
	"upos-sz-mirroraliov.bilivideo.com",
	"upos-sz-mirrorcosov.bilivideo.com",
}

type mirrorCandidate struct {
	Host  string
	URL   string
	MiBps float64
	Size  int64
}

func extractURLHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Host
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

			tReq := time.Now()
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
			tBody := time.Now()
			n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, mirrorSprintSampleBytes))
			// Blend body transfer time with a small weight on TTFB so cold TLS
			// handshakes do not unfairly penalize nearby high-bandwidth mirrors.
			dt := time.Since(tBody).Seconds() + 0.25*tBody.Sub(tReq).Seconds()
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
//   - Tier 1 probes Bilibili's GeoDNS-assigned primary + backup_url endpoints.
//     If the fastest assigned node already exceeds fastMirrorThresholdMiB (>= 6 MiB/s),
//     it wins immediately without probing distant mirrors.
//   - Tier 2 probes official UPOS mirrors with bounded concurrency (4 at a time)
//     and retains only verified healthy mirrors so mid-file failovers never hit
//     dead or severely throttled endpoints.
func raceTrackMirrors(ctx context.Context, client *http.Client, track *resolvedTrack, referer string, enableMirrors bool) ([]string, string, int64, error) {
	primaryCands := buildCandidateURLs(track, false)
	if len(primaryCands) == 0 {
		return nil, "", 0, errors.New("无可用流地址")
	}

	winners := probeCandidateBatch(ctx, client, primaryCands, referer, 4*time.Second, 3)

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
		var size int64
		var lastErr error
		for _, c := range primaryCands {
			if size, lastErr = probeExactSize(ctx, client, c.URL, referer); lastErr == nil && size > 0 {
				break
			}
		}
		if size <= 0 {
			return nil, "", 0, lastErr
		}
		urls := make([]string, 0, len(primaryCands))
		for _, c := range primaryCands {
			urls = append(urls, c.URL)
		}
		return urls, primaryCands[0].Host, size, nil
	}

	bestMiBps := winners[0].MiBps
	minHealthyMiBps := max(0.4, bestMiBps*0.10)
	primaryHosts := make(map[string]struct{}, len(primaryCands))
	for _, c := range primaryCands {
		primaryHosts[strings.ToLower(c.Host)] = struct{}{}
	}

	seen := make(map[string]struct{}, len(winners)+len(primaryCands))
	orderedURLs := make([]string, 0, 8)
	for _, w := range winners {
		_, isOfficialAssigned := primaryHosts[strings.ToLower(w.Host)]
		if len(orderedURLs) > 0 && !isOfficialAssigned && w.MiBps < minHealthyMiBps {
			continue
		}
		if _, ok := seen[w.URL]; !ok {
			seen[w.URL] = struct{}{}
			orderedURLs = append(orderedURLs, w.URL)
			if len(orderedURLs) >= 8 {
				break
			}
		}
	}
	// Ensure official playurl backup URLs are available if fewer than 2 mirrors passed sprint.
	if len(orderedURLs) < 2 {
		for _, c := range primaryCands {
			if _, ok := seen[c.URL]; !ok {
				seen[c.URL] = struct{}{}
				orderedURLs = append(orderedURLs, c.URL)
			}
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

func alignCandidatesByHost(track *resolvedTrack, preferredHost string, enableMirrors bool) []string {
	cands := buildCandidateURLs(track, enableMirrors)
	var urls []string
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

// mirrorPool tracks live CDN mirror health across all concurrent workers so a
// mirror that degrades or throttles mid-way through a multi-GB video is
// immediately demoted across all workers, and expired signed URLs (HTTP 403/410)
// can be refreshed transparently in flight.
type mirrorPool struct {
	mu        sync.RWMutex
	urls      []string
	hosts     []string
	penalties []int64

	refreshMu sync.Mutex
	refreshed time.Time
	refreshFn func(context.Context) ([]string, error)
}

func newMirrorPool(urls []string, refreshFn func(context.Context) ([]string, error)) *mirrorPool {
	hosts := make([]string, len(urls))
	for i, u := range urls {
		hosts[i] = extractURLHost(u)
	}
	return &mirrorPool{
		urls:      append([]string(nil), urls...),
		hosts:     hosts,
		penalties: make([]int64, len(urls)),
		refreshFn: refreshFn,
	}
}

func (p *mirrorPool) count() int {
	p.mu.RLock()
	n := len(p.urls)
	p.mu.RUnlock()
	return n
}

// pickURL selects the best mirror minimizing:
//  1. localFails[i] (never immediately retry a mirror that already failed on this chunk
//     while untried mirrors remain),
//  2. global penalties[i] (prefer globally healthy mirrors across all 32 workers),
//  3. original Stage-2 speed rank i.
func (p *mirrorPool) pickURL(localFails []int) (targetURL, host string, idx int) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	n := len(p.urls)
	if n == 0 {
		return "", "", -1
	}
	bestIdx := 0
	bestLF := 0
	if len(localFails) > 0 {
		bestLF = localFails[0]
	}
	bestPen := p.penalties[0]
	if bestLF == 0 && bestPen == 0 {
		return p.urls[0], p.hosts[0], 0
	}
	for i := 1; i < n; i++ {
		lf := 0
		if i < len(localFails) {
			lf = localFails[i]
		}
		pen := p.penalties[i]
		if lf < bestLF || (lf == bestLF && pen < bestPen) {
			bestIdx = i
			bestLF = lf
			bestPen = pen
		}
	}
	return p.urls[bestIdx], p.hosts[bestIdx], bestIdx
}

func (p *mirrorPool) bestHost() string {
	_, h, _ := p.pickURL(nil)
	return h
}

func (p *mirrorPool) recordSuccess(idx int) {
	p.mu.RLock()
	needsDecay := idx >= 0 && idx < len(p.penalties) && p.penalties[idx] > 0
	p.mu.RUnlock()
	if !needsDecay {
		return
	}
	p.mu.Lock()
	if idx >= 0 && idx < len(p.penalties) && p.penalties[idx] > 0 {
		p.penalties[idx]--
	}
	p.mu.Unlock()
}

func (p *mirrorPool) recordFailure(idx int, statusCode int) {
	var host string
	p.mu.Lock()
	if idx >= 0 && idx < len(p.penalties) {
		delta := int64(4)
		if statusCode == http.StatusForbidden || statusCode == http.StatusTooManyRequests || statusCode >= 500 {
			delta = 8
		}
		p.penalties[idx] += delta
		if p.penalties[idx] > 200 {
			p.penalties[idx] = 200
		}
		host = p.hosts[idx]
	}
	p.mu.Unlock()
	if host != "" {
		FlushDNSCache(host)
	}
}

func (p *mirrorPool) maybeRefreshSignedURLs(ctx context.Context) bool {
	if p.refreshFn == nil || ctx.Err() != nil {
		return false
	}
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	if !p.refreshed.IsZero() && time.Since(p.refreshed) < 30*time.Second {
		return true
	}
	freshURLs, err := p.refreshFn(ctx)
	if err != nil || len(freshURLs) == 0 {
		return false
	}
	hosts := make([]string, len(freshURLs))
	for i, u := range freshURLs {
		hosts[i] = extractURLHost(u)
	}
	p.mu.Lock()
	p.urls = freshURLs
	p.hosts = hosts
	p.penalties = make([]int64, len(freshURLs))
	p.refreshed = time.Now()
	p.mu.Unlock()
	return true
}

type rangeChunk struct {
	file  *os.File
	pool  *mirrorPool
	start int64
	end   int64
}

type partSpec struct {
	partPath string
	pool     *mirrorPool
	size     int64
}

type openPartTrack struct {
	file       *os.File
	pool       *mirrorPool
	size       int64
	numChunks  int64
	firstChunk int64
}

func chunkForGlobalIndex(tracks []openPartTrack, globalIdx, chunkBytes int64) rangeChunk {
	for i := range tracks {
		t := &tracks[i]
		if globalIdx >= t.firstChunk && globalIdx < t.firstChunk+t.numChunks {
			localIdx := globalIdx - t.firstChunk
			start := localIdx * chunkBytes
			end := start + chunkBytes - 1
			if end >= t.size {
				end = t.size - 1
			}
			return rangeChunk{
				file:  t.file,
				pool:  t.pool,
				start: start,
				end:   end,
			}
		}
	}
	return rangeChunk{}
}

// downloadPartsParallel downloads one or more pre-sized media tracks (e.g. video
// + audio simultaneously) over 32 pooled persistent Keep-Alive workers using an
// O(1)-memory atomic chunk cursor, writing directly via WriteAt.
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
	var totalChunks int64
	var openFiles []*os.File
	var tracks []openPartTrack
	defer func() {
		for _, f := range openFiles {
			_ = f.Close()
		}
	}()

	for _, p := range parts {
		if p.size <= 0 {
			continue
		}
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
		nChunks := (p.size + chunkBytes - 1) / chunkBytes
		tracks = append(tracks, openPartTrack{
			file:       f,
			pool:       p.pool,
			size:       p.size,
			numChunks:  nChunks,
			firstChunk: totalChunks,
		})
		totalChunks += nChunks
		totalBytes += p.size
	}

	if totalChunks == 0 {
		return errors.New("空媒体流")
	}

	workers := maxStreams
	if int64(workers) > totalChunks {
		workers = int(totalChunks)
	}

	dlCtx, cancelDL := context.WithCancel(ctx)
	defer cancelDL()

	var nextChunk atomic.Int64
	var downloaded atomic.Int64
	startTime := time.Now()
	primaryPool := tracks[0].pool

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
			activeHost := winnerHost
			if primaryPool != nil {
				if bh := primaryPool.bestHost(); bh != "" {
					activeHost = bh
				}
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
				CDNHost:    activeHost,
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
			for {
				if dlCtx.Err() != nil {
					return
				}
				idx := nextChunk.Add(1) - 1
				if idx >= totalChunks {
					return
				}
				job := chunkForGlobalIndex(tracks, idx, chunkBytes)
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
		activeHost := winnerHost
		if primaryPool != nil {
			if bh := primaryPool.bestHost(); bh != "" {
				activeHost = bh
			}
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
			CDNHost:    activeHost,
			Streams:    workers,
			Done:       true,
		})
	}
	return nil
}

func backoffSleep(ctx context.Context, attempt int) {
	d := time.Duration(attempt+1) * 150 * time.Millisecond
	if d > 1500*time.Millisecond {
		d = 1500 * time.Millisecond
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// fetchChunkWithFailover streams a Range slice into job.file using:
//   - Per-read stall detection (cancelling ONLY if zero bytes arrive for
//     ChunkStallTimeout, never killing an actively progressing transfer),
//   - Byte-exact sub-chunk resume (advancing curStart by bytes already written
//     so interrupted chunks never roll back or re-download completed bytes),
//   - Live mirror health demotion and automatic HTTP 403 signed-URL refresh.
func fetchChunkWithFailover(
	ctx context.Context,
	client *http.Client,
	job rangeChunk,
	referer string,
	buf []byte,
	downloaded *atomic.Int64,
) error {
	curStart := job.start
	var lastErr error
	stallLimit := ChunkStallTimeout
	if stallLimit <= 0 {
		stallLimit = 20 * time.Second
	}
	localFails := make([]int, max(1, job.pool.count()))
	bumpLocalFail := func(idx int) {
		if idx < 0 {
			return
		}
		if idx >= len(localFails) {
			grown := make([]int, idx+1)
			copy(grown, localFails)
			localFails = grown
		}
		localFails[idx]++
	}

	for attempt := 0; attempt < maxChunkAttempts && curStart <= job.end; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		want := job.end - curStart + 1
		targetURL, targetHost, mirrorIdx := job.pool.pickURL(localFails)
		if targetURL == "" {
			return errors.New("无可用 CDN 镜像地址")
		}

		attCtx, cancelAtt := context.WithCancel(ctx)
		var lastActivityNano atomic.Int64
		lastActivityNano.Store(time.Now().UnixNano())
		var stalled atomic.Bool

		var wdMu sync.Mutex
		var wdStopped bool
		var watchdog *time.Timer
		var checkStall func()
		checkStall = func() {
			wdMu.Lock()
			defer wdMu.Unlock()
			if wdStopped || attCtx.Err() != nil {
				return
			}
			idle := time.Since(time.Unix(0, lastActivityNano.Load()))
			if idle >= stallLimit {
				stalled.Store(true)
				cancelAtt()
				return
			}
			if watchdog != nil {
				watchdog.Reset(stallLimit - idle)
			}
		}
		wdMu.Lock()
		watchdog = time.AfterFunc(stallLimit, checkStall)
		wdMu.Unlock()

		stopWatchdog := func() {
			wdMu.Lock()
			wdStopped = true
			if watchdog != nil {
				watchdog.Stop()
			}
			wdMu.Unlock()
			cancelAtt()
		}

		req, err := http.NewRequestWithContext(attCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			stopWatchdog()
			return err
		}
		req.Header.Set("User-Agent", config.UserAgent)
		req.Header.Set("Referer", referer)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", curStart, job.end))

		resp, err := client.Do(req)
		if err != nil {
			wasStalled := stalled.Load()
			stopWatchdog()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			job.pool.recordFailure(mirrorIdx, 0)
			bumpLocalFail(mirrorIdx)
			if wasStalled {
				lastErr = fmt.Errorf("CDN %s 响应停滞超时", targetHost)
			} else {
				lastErr = err
			}
			backoffSleep(ctx, attempt)
			attempt++
			continue
		}
		lastActivityNano.Store(time.Now().UnixNano())

		if resp.StatusCode != http.StatusPartialContent && !(resp.StatusCode == http.StatusOK && curStart == 0) {
			code := resp.StatusCode
			_ = resp.Body.Close()
			stopWatchdog()
			job.pool.recordFailure(mirrorIdx, code)
			bumpLocalFail(mirrorIdx)
			if code == http.StatusForbidden || code == http.StatusGone {
				if job.pool.maybeRefreshSignedURLs(ctx) {
					clear(localFails)
				}
			}
			lastErr = fmt.Errorf("CDN %s HTTP %d", targetHost, code)
			backoffSleep(ctx, attempt)
			attempt++
			continue
		}

		var attemptWritten int64
		var readErr error
		for attemptWritten < want {
			nr, rerr := resp.Body.Read(buf)
			if nr > 0 {
				lastActivityNano.Store(time.Now().UnixNano())
				toWrite := int64(nr)
				if attemptWritten+toWrite > want {
					toWrite = want - attemptWritten
				}
				if _, werr := job.file.WriteAt(buf[:toWrite], curStart+attemptWritten); werr != nil {
					// Local disk I/O error (e.g. disk full) is fatal; return immediately.
					_ = resp.Body.Close()
					stopWatchdog()
					return werr
				}
				attemptWritten += toWrite
				downloaded.Add(toWrite)
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					break
				}
				readErr = rerr
				break
			}
		}
		if readErr == nil && attemptWritten == want && resp.StatusCode == http.StatusPartialContent {
			// Consume the 0-byte io.EOF marker from Go's io.LimitedReader so
			// net/http recycles this Keep-Alive TLS connection with its TCP cwnd intact.
			_, _ = io.CopyN(io.Discard, resp.Body, 4096)
		}
		_ = resp.Body.Close()
		wasStalled := stalled.Load()
		stopWatchdog()

		// Keep all valid bytes already written via WriteAt and advance curStart!
		curStart += attemptWritten
		if readErr == nil && curStart > job.end {
			job.pool.recordSuccess(mirrorIdx)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		job.pool.recordFailure(mirrorIdx, 0)
		bumpLocalFail(mirrorIdx)
		if wasStalled {
			lastErr = fmt.Errorf("CDN %s 分片传输停滞超时", targetHost)
		} else if readErr != nil {
			lastErr = readErr
		} else {
			lastErr = fmt.Errorf("CDN %s 分片连接提前断开 (剩余 %d bytes)", targetHost, job.end-curStart+1)
		}

		// If this attempt transferred >= 256 KiB of forward progress before dropping,
		// resume immediately without burning a retry slot!
		if attemptWritten < 256*1024 {
			backoffSleep(ctx, attempt)
			attempt++
		}
	}

	if curStart <= job.end {
		if lastErr == nil {
			lastErr = fmt.Errorf("分片未完成 (剩余 %d bytes)", job.end-curStart+1)
		}
		return lastErr
	}
	return nil
}

// runNativeDownload executes the 4-stage native Go high-speed Bilibili pipeline:
//  1. Parallel WBI / PGC playurl API stream resolution (~250ms, zero external tools)
//  2. Two-tier bounded-concurrency multi-cloud UPOS CDN mirror sprint
//  3. 32-stream pooled multi-socket Range download with stall watchdog, sub-chunk resume & mirror failover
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
	apiClient := &http.Client{Transport: tr}

	ref, ok := ParseBiliVideoRef(ctx, rawURL, apiClient)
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
	hasFFmpeg := cfg.FFmpegBin != ""
	media, err := ResolveBiliMedia(ctx, apiClient, ref, cfg.Mode, hasFFmpeg, cookieHdr, referer)
	if err != nil && cfg.Proxy == "@env" && ResolveEnvProxy() != "" && ctx.Err() == nil {
		// Implicit environment proxy failed/timed out reaching Bilibili; fall back to direct connection.
		if directTr, dErr := BuildHTTPTransport("", cfg.Insecure); dErr == nil {
			directClient := &http.Client{Transport: directTr}
			if m2, err2 := ResolveBiliMedia(ctx, directClient, ref, cfg.Mode, hasFFmpeg, cookieHdr, referer); err2 == nil {
				tr.CloseIdleConnections()
				tr = directTr
				apiClient = directClient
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

	// Dedicated multi-socket pooled HTTP/1.1 Keep-Alive client for CDN probing and
	// 32-stream Range transfers (eliminates single-socket HTTP/2 head-of-line blocking
	// and stream-queue starvation on multi-GB downloads).
	cdnClient, cdnTr := NewCDNStreamClient(tr)
	defer cdnTr.CloseIdleConnections()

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
		uList, host, sz, raceErr := raceTrackMirrors(ctx, cdnClient, media.Audio, referer, enableMirrors)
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
		uList, host, sz, raceErr := raceTrackMirrors(ctx, cdnClient, media.Video, referer, enableMirrors)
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
			audioURLs = alignCandidatesByHost(media.Audio, winnerHost, enableMirrors)
			var aErr error
			for _, au := range audioURLs {
				if audioSize, aErr = probeExactSize(ctx, cdnClient, au, referer); aErr == nil && audioSize > 0 {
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

	// Build refresh callbacks in case a multi-hour download outlives CDN URL signature expiry (HTTP 403).
	refreshVideoFn := func(rctx context.Context) ([]string, error) {
		m, rerr := ResolveBiliMedia(rctx, apiClient, ref, cfg.Mode, hasFFmpeg, cookieHdr, referer)
		if rerr != nil || m.Video == nil {
			return nil, fmt.Errorf("refresh video URL failed: %w", rerr)
		}
		return alignCandidatesByHost(m.Video, winnerHost, enableMirrors), nil
	}
	refreshAudioFn := func(rctx context.Context) ([]string, error) {
		m, rerr := ResolveBiliMedia(rctx, apiClient, ref, cfg.Mode, hasFFmpeg, cookieHdr, referer)
		if rerr != nil || m.Audio == nil {
			return nil, fmt.Errorf("refresh audio URL failed: %w", rerr)
		}
		return alignCandidatesByHost(m.Audio, winnerHost, enableMirrors), nil
	}

	// Stage 3/4: Parallel 32-Stream Multi-Socket Range Download
	var parts []partSpec
	var videoPart, audioPart string
	var finalVideoPath, finalAudioPath string

	if cfg.Mode == "a" {
		finalAudioPath = filepath.Join(cfg.AudioDir, media.Title+".m4a")
		audioPart = finalAudioPath + ".part"
		parts = append(parts, partSpec{
			partPath: audioPart,
			pool:     newMirrorPool(audioURLs, refreshAudioFn),
			size:     audioSize,
		})
	} else if media.Progressive {
		finalVideoPath = filepath.Join(cfg.VideoDir, media.Title+".mp4")
		videoPart = finalVideoPath + ".part"
		parts = append(parts, partSpec{
			partPath: videoPart,
			pool:     newMirrorPool(videoURLs, refreshVideoFn),
			size:     videoSize,
		})
	} else {
		finalVideoPath = filepath.Join(cfg.VideoDir, media.Title+".mp4")
		videoPart = filepath.Join(cfg.VideoDir, fmt.Sprintf(".%s.video.m4s.part", media.Title))
		audioPart = filepath.Join(cfg.VideoDir, fmt.Sprintf(".%s.audio.m4s.part", media.Title))
		parts = append(parts,
			partSpec{
				partPath: videoPart,
				pool:     newMirrorPool(videoURLs, refreshVideoFn),
				size:     videoSize,
			},
			partSpec{
				partPath: audioPart,
				pool:     newMirrorPool(audioURLs, refreshAudioFn),
				size:     audioSize,
			},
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
	err = downloadPartsParallel(ctx, cdnClient, parts, referer, winnerHost, cfg.TurboStreams, cfg.TurboChunkSize, emitEv)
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
