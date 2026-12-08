package downloader

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
)

// BiliAPIBaseURL is injectable so unit tests can point WBI & playurl queries at
// a local httptest.Server without touching real network endpoints.
var BiliAPIBaseURL = "https://api.bilibili.com"

var (
	reBVID = regexp.MustCompile(`(BV[0-9A-Za-z]{10})`)
	reAVID = regexp.MustCompile(`(?:^|[^0-9A-Za-z])av([0-9]{1,15})(?:$|[^0-9A-Za-z])`)
	reEPID = regexp.MustCompile(`(?:^|[^0-9A-Za-z])ep([0-9]{1,15})(?:$|[^0-9A-Za-z])`)
	reSSID = regexp.MustCompile(`(?:^|[^0-9A-Za-z])ss([0-9]{1,15})(?:$|[^0-9A-Za-z])`)
)

// Standard Bilibili WBI mixin permutation table.
var wbiMixinTab = [64]int{
	46, 47, 18, 2, 53, 8, 23, 32, 15, 50, 10, 31, 58, 3, 45, 35,
	27, 43, 5, 49, 33, 9, 42, 19, 29, 28, 14, 39, 12, 38, 41, 13,
	37, 48, 7, 16, 24, 55, 40, 61, 26, 17, 0, 1, 60, 51, 30, 4,
	22, 25, 54, 21, 56, 59, 6, 63, 57, 62, 11, 36, 20, 34, 44, 52,
}

var (
	wbiCacheMu     sync.Mutex
	wbiCachedImg   string
	wbiCachedSub   string
	wbiCachedAPI   string
	wbiCachedUntil time.Time
)

// ResetWBICache clears cached WBI keys (used in unit tests).
func ResetWBICache() {
	wbiCacheMu.Lock()
	wbiCachedImg = ""
	wbiCachedSub = ""
	wbiCachedAPI = ""
	wbiCachedUntil = time.Time{}
	wbiCacheMu.Unlock()
}

type resolvedTrack struct {
	ID        int
	Codecs    string
	Bandwidth int64
	Width     int
	Height    int
	BaseURL   string
	BackupURL []string
}

type resolvedMedia struct {
	BVID        string
	CID         int64
	Title       string
	QualityDesc string
	Video       *resolvedTrack // nil in audio-only ("a") mode
	Audio       *resolvedTrack // nil if progressive single-file MP4 fallback
	Progressive bool           // true when Video holds a pre-muxed durl MP4
}

type parsedVideoRef struct {
	BVID string
	AID  string
	EPID string
	SSID string
	Page int
}

// ParseBiliVideoRef extracts a BV ID, av numeric ID, or Bangumi ep/ss ID and ?p=
// page index from rawURL. Shortlinks like b23.tv are resolved via HTTP redirect.
func ParseBiliVideoRef(ctx context.Context, rawURL string, client *http.Client) (parsedVideoRef, bool) {
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return parsedVideoRef{}, false
	}

	if strings.Contains(strings.ToLower(target), "b23.tv/") && client != nil {
		if resolved, err := resolveShortURL(ctx, target, client); err == nil && resolved != "" {
			target = resolved
		}
	}

	page := 1
	if u, err := url.Parse(target); err == nil {
		if pStr := u.Query().Get("p"); pStr != "" {
			if pNum, convErr := strconv.Atoi(pStr); convErr == nil && pNum >= 1 {
				page = pNum
			}
		}
	}

	if m := reBVID.FindStringSubmatch(target); len(m) == 2 {
		return parsedVideoRef{BVID: m[1], Page: page}, true
	}
	if m := reEPID.FindStringSubmatch(target); len(m) == 2 {
		return parsedVideoRef{EPID: m[1], Page: page}, true
	}
	if m := reSSID.FindStringSubmatch(target); len(m) == 2 {
		return parsedVideoRef{SSID: m[1], Page: page}, true
	}
	if m := reAVID.FindStringSubmatch(target); len(m) == 2 {
		return parsedVideoRef{AID: m[1], Page: page}, true
	}
	return parsedVideoRef{}, false
}

func resolveShortURL(ctx context.Context, shortURL string, client *http.Client) (string, error) {
	rctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	noRedir := *client
	noRedir.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, shortURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", config.UserAgent)
	resp, err := noRedir.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "" {
		return loc, nil
	}
	return "", errors.New("no redirect location")
}

var coreAuthCookies = map[string]struct{}{
	"SESSDATA":          {},
	"bili_jct":          {},
	"DedeUserID":        {},
	"DedeUserID__ckMd5": {},
	"buvid3":            {},
	"buvid4":            {},
	"buvid_fp":          {},
	"b_nut":             {},
	"bili_ticket":       {},
	"_uuid":             {},
	"sid":               {},
	"CURRENT_FNVAL":     {},
	"CURRENT_QUALITY":   {},
}

func cleanHeaderValue(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// cookieHeaderFromNetscape reads cookies_bilibili.txt into a single HTTP Cookie
// header string ("k1=v1; k2=v2") stripped of any control octets.
func cookieHeaderFromNetscape(path string) string {
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return ""
	}
	var pairs []string
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "#HttpOnly_"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) >= 7 && fields[5] != "" {
			k := cleanHeaderValue(strings.TrimSpace(fields[5]))
			v := cleanHeaderValue(strings.TrimSpace(fields[6]))
			if k != "" {
				pairs = append(pairs, k+"="+v)
			}
		}
	}
	return strings.Join(pairs, "; ")
}

func compactAuthCookieHeader(cookieHdr string) string {
	if cookieHdr == "" {
		return ""
	}
	var kept []string
	for _, seg := range strings.Split(cookieHdr, ";") {
		seg = strings.TrimSpace(seg)
		name, val, ok := strings.Cut(seg, "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if _, isCore := coreAuthCookies[name]; isCore {
			kept = append(kept, name+"="+strings.TrimSpace(val))
		}
	}
	if len(kept) == 0 {
		return cookieHdr
	}
	return strings.Join(kept, "; ")
}

func stemFromWBIURL(u string) string {
	idx := strings.LastIndex(u, "/")
	if idx != -1 {
		u = u[idx+1:]
	}
	if dot := strings.Index(u, "."); dot != -1 {
		u = u[:dot]
	}
	return u
}

// SignWBI signs query parameters using Bilibili's WBI imgKey + subKey MD5 mixin.
func SignWBI(params map[string]string, imgKey, subKey string, nowUnix int64) string {
	orig := imgKey + subKey
	var mb strings.Builder
	for _, idx := range wbiMixinTab {
		if idx < len(orig) {
			mb.WriteByte(orig[idx])
		}
	}
	mixin := mb.String()
	if len(mixin) > 32 {
		mixin = mixin[:32]
	}

	cp := make(map[string]string, len(params)+1)
	for k, v := range params {
		cp[k] = v
	}
	cp["wts"] = strconv.FormatInt(nowUnix, 10)

	keys := make([]string, 0, len(cp))
	for k := range cp {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var qb strings.Builder
	for i, k := range keys {
		if i > 0 {
			qb.WriteByte('&')
		}
		cleanVal := strings.Map(func(r rune) rune {
			if strings.ContainsRune("!'()*", r) {
				return -1
			}
			return r
		}, cp[k])
		qb.WriteString(url.QueryEscape(k))
		qb.WriteByte('=')
		qb.WriteString(url.QueryEscape(cleanVal))
	}
	qs := qb.String()
	sum := md5.Sum([]byte(qs + mixin))
	return qs + "&w_rid=" + hex.EncodeToString(sum[:])
}

func biliAPIGet(ctx context.Context, client *http.Client, endpoint, cookieHdr, referer string) ([]byte, error) {
	var targetHost string
	if u, err := url.Parse(endpoint); err == nil {
		targetHost = u.Hostname()
	}

	timeouts := [3]time.Duration{10 * time.Second, 12 * time.Second, 15 * time.Second}
	var h11Client *http.Client
	defer func() {
		if h11Client != nil {
			if tr, ok := h11Client.Transport.(*http.Transport); ok {
				tr.CloseIdleConnections()
			}
		}
	}()

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		activeClient := client
		activeCookies := cookieHdr
		if attempt >= 1 {
			FlushDNSCache(targetHost)
			if strings.HasPrefix(strings.ToLower(endpoint), "https://") {
				if h11Client == nil {
					baseTr, _ := client.Transport.(*http.Transport)
					h11Client = NewHTTP11FallbackClient(baseTr)
				}
				activeClient = h11Client
			}
			if attempt >= 2 {
				activeCookies = compactAuthCookieHeader(cookieHdr)
			}
		}

		rctx, cancel := context.WithTimeout(ctx, timeouts[attempt])
		req, err := http.NewRequestWithContext(rctx, http.MethodGet, endpoint, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("User-Agent", config.UserAgent)
		req.Header.Set("Referer", referer)
		req.Header.Set("Accept", "application/json, text/plain, */*")
		if activeCookies != "" {
			req.Header.Set("Cookie", activeCookies)
		}

		resp, err := activeClient.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			time.Sleep(time.Duration(attempt+1) * 120 * time.Millisecond)
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			code := resp.StatusCode
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("HTTP %d", code)
			// Retry transient 5xx / 429 / 412 statuses; return permanent 4xx immediately.
			if code == http.StatusTooManyRequests || code == http.StatusPreconditionFailed || code >= 500 {
				time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
				continue
			}
			return nil, lastErr
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		cancel()
		if readErr == nil {
			return body, nil
		}
		lastErr = readErr
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		time.Sleep(time.Duration(attempt+1) * 120 * time.Millisecond)
	}
	return nil, lastErr
}

func fetchWBIKeys(ctx context.Context, client *http.Client, apiBase, cookieHdr, referer string) (string, string, error) {
	wbiCacheMu.Lock()
	if wbiCachedImg != "" && wbiCachedSub != "" && wbiCachedAPI == apiBase && time.Now().Before(wbiCachedUntil) {
		ik, sk := wbiCachedImg, wbiCachedSub
		wbiCacheMu.Unlock()
		return ik, sk, nil
	}
	wbiCacheMu.Unlock()

	raw, err := biliAPIGet(ctx, client, strings.TrimRight(apiBase, "/")+"/x/web-interface/nav", cookieHdr, referer)
	if err != nil {
		return "", "", err
	}
	var nav struct {
		Data struct {
			WbiImg struct {
				ImgURL string `json:"img_url"`
				SubURL string `json:"sub_url"`
			} `json:"wbi_img"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &nav); err != nil {
		return "", "", err
	}
	ik := stemFromWBIURL(nav.Data.WbiImg.ImgURL)
	sk := stemFromWBIURL(nav.Data.WbiImg.SubURL)
	if len(ik) < 16 || len(sk) < 16 {
		return "", "", errors.New("未获取到有效的 WBI 密钥")
	}

	wbiCacheMu.Lock()
	wbiCachedImg = ik
	wbiCachedSub = sk
	wbiCachedAPI = apiBase
	wbiCachedUntil = time.Now().Add(30 * time.Minute)
	wbiCacheMu.Unlock()
	return ik, sk, nil
}

// SanitizeFilename converts characters forbidden on Windows/macOS/Linux filesystems
// into full-width equivalents so filenames remain readable and valid across OSes.
func SanitizeFilename(title string) string {
	repl := strings.NewReplacer(
		"/", "／",
		"\\", "＼",
		":", "：",
		"*", "＊",
		"?", "？",
		"\"", "＂",
		"<", "＜",
		">", "＞",
		"|", "｜",
	)
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, title)
	cleaned = strings.TrimSpace(repl.Replace(cleaned))
	cleaned = strings.TrimRight(cleaned, ". ")
	if cleaned == "" {
		return "bilibili_video"
	}
	// Guard against overly long UTF-8 filenames (>200 bytes before extension).
	for len(cleaned) > 200 {
		runes := []rune(cleaned)
		cleaned = string(runes[:len(runes)-1])
	}
	return strings.TrimSpace(cleaned)
}

func codecRank(codecs string) int {
	c := strings.ToLower(codecs)
	switch {
	case strings.HasPrefix(c, "avc1"):
		return 3 // Universal H.264 MP4 hardware playback everywhere
	case strings.HasPrefix(c, "hev1"), strings.HasPrefix(c, "hvc1"):
		return 2
	case strings.HasPrefix(c, "av01"):
		return 1
	default:
		return 0
	}
}

func resolvePGCEpisode(ctx context.Context, client *http.Client, apiBase string, ref parsedVideoRef, cookieHdr, referer string) (bvid string, aid int64, cid int64, epID int64, title string, err error) {
	q := "ep_id=" + url.QueryEscape(ref.EPID)
	if ref.EPID == "" {
		q = "season_id=" + url.QueryEscape(ref.SSID)
	}
	raw, err := biliAPIGet(ctx, client, apiBase+"/pgc/view/web/season?"+q, cookieHdr, referer)
	if err != nil {
		return "", 0, 0, 0, "", err
	}
	var season struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Result  struct {
			SeasonTitle string `json:"season_title"`
			Episodes    []struct {
				ID        int64  `json:"id"`
				AID       int64  `json:"aid"`
				BVID      string `json:"bvid"`
				CID       int64  `json:"cid"`
				Title     string `json:"title"`
				LongTitle string `json:"long_title"`
				ShareCopy string `json:"share_copy"`
			} `json:"episodes"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &season); err != nil {
		return "", 0, 0, 0, "", err
	}
	if season.Code != 0 || len(season.Result.Episodes) == 0 {
		return "", 0, 0, 0, "", fmt.Errorf("番剧信息解析失败 code=%d (%s)", season.Code, season.Message)
	}

	wantEP, _ := strconv.ParseInt(ref.EPID, 10, 64)
	chosen := season.Result.Episodes[0]
	if wantEP > 0 {
		for _, ep := range season.Result.Episodes {
			if ep.ID == wantEP {
				chosen = ep
				break
			}
		}
	} else if ref.Page > 1 && ref.Page <= len(season.Result.Episodes) {
		chosen = season.Result.Episodes[ref.Page-1]
	}

	epTitle := chosen.ShareCopy
	if epTitle == "" {
		epTitle = strings.TrimSpace(season.Result.SeasonTitle + " " + chosen.Title + " " + chosen.LongTitle)
	}
	return chosen.BVID, chosen.AID, chosen.CID, chosen.ID, epTitle, nil
}

// ResolveBiliMedia queries Bilibili's view/PGC + WBI playurl APIs in parallel (~250ms)
// to resolve direct DASH video/audio URLs and backup mirrors natively in Go.
func ResolveBiliMedia(ctx context.Context, client *http.Client, ref parsedVideoRef, mode string, hasFFmpeg bool, cookieHdr, referer string) (*resolvedMedia, error) {
	apiBase := strings.TrimRight(BiliAPIBaseURL, "/")

	var (
		cid   int64
		bvid  string
		aid   string
		epID  int64
		title string
	)

	if ref.EPID != "" || ref.SSID != "" {
		var aidNum int64
		var pgcErr error
		bvid, aidNum, cid, epID, title, pgcErr = resolvePGCEpisode(ctx, client, apiBase, ref, cookieHdr, referer)
		if pgcErr != nil {
			return nil, pgcErr
		}
		if aidNum > 0 {
			aid = strconv.FormatInt(aidNum, 10)
		}
	}

	var (
		imgKey, subKey string
		wbiErr         error
		viewRaw        []byte
		viewErr        error
		wg             sync.WaitGroup
	)

	if cid == 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			imgKey, subKey, wbiErr = fetchWBIKeys(ctx, client, apiBase, cookieHdr, referer)
		}()

		viewQuery := "bvid=" + url.QueryEscape(ref.BVID)
		if ref.BVID == "" {
			viewQuery = "aid=" + url.QueryEscape(ref.AID)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			viewRaw, viewErr = biliAPIGet(ctx, client, apiBase+"/x/web-interface/view?"+viewQuery, cookieHdr, referer)
		}()
		wg.Wait()

		if viewErr != nil {
			return nil, viewErr
		}
		if wbiErr != nil {
			return nil, wbiErr
		}
	}

	if cid == 0 {
		var view struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				BVID  string `json:"bvid"`
				Title string `json:"title"`
				CID   int64  `json:"cid"`
				Pages []struct {
					Page int    `json:"page"`
					CID  int64  `json:"cid"`
					Part string `json:"part"`
				} `json:"pages"`
			} `json:"data"`
		}
		if err := json.Unmarshal(viewRaw, &view); err != nil {
			return nil, err
		}
		if view.Code != 0 || view.Data.CID == 0 {
			return nil, fmt.Errorf("view API code=%d (%s)", view.Code, view.Message)
		}

		bvid = view.Data.BVID
		aid = ref.AID
		cid = view.Data.CID
		title = view.Data.Title
		if len(view.Data.Pages) > 1 && ref.Page >= 1 {
			for _, pg := range view.Data.Pages {
				if pg.Page == ref.Page && pg.CID != 0 {
					cid = pg.CID
					if pg.Part != "" && pg.Part != title {
						title = fmt.Sprintf("%s_p%d_%s", title, pg.Page, pg.Part)
					} else if ref.Page > 1 {
						title = fmt.Sprintf("%s_p%d", title, pg.Page)
					}
					break
				}
			}
		}
	}

	// If ffmpeg is unavailable and video output is needed, request progressive MP4 (fnval=1).
	fnval := "4048"
	if mode != "a" && !hasFFmpeg {
		fnval = "1"
	}

	var playRaw []byte
	var err error
	if epID > 0 {
		pgcQuery := fmt.Sprintf("cid=%d&ep_id=%d&qn=127&fnval=%s&fnver=0&fourk=1", cid, epID, fnval)
		playRaw, err = biliAPIGet(ctx, client, apiBase+"/pgc/player/web/playurl?"+pgcQuery, cookieHdr, referer)
	}
	if len(playRaw) == 0 {
		if imgKey == "" || subKey == "" {
			imgKey, subKey, err = fetchWBIKeys(ctx, client, apiBase, cookieHdr, referer)
			if err != nil {
				return nil, err
			}
		}
		params := map[string]string{
			"cid":   strconv.FormatInt(cid, 10),
			"qn":    "127",
			"fnval": fnval,
			"fnver": "0",
			"fourk": "1",
		}
		if bvid != "" {
			params["bvid"] = bvid
		} else {
			params["avid"] = aid
		}
		signedQuery := SignWBI(params, imgKey, subKey, time.Now().Unix())
		playRaw, err = biliAPIGet(ctx, client, apiBase+"/x/player/wbi/playurl?"+signedQuery, cookieHdr, referer)
		if err != nil {
			return nil, err
		}
	}

	type dashPayload struct {
		AcceptQuality     []int    `json:"accept_quality"`
		AcceptDescription []string `json:"accept_description"`
		Durl              []struct {
			URL       string   `json:"url"`
			BackupURL []string `json:"backup_url"`
		} `json:"durl"`
		Dash struct {
			Video []struct {
				ID        int      `json:"id"`
				BaseURL   string   `json:"base_url"`
				BackupURL []string `json:"backup_url"`
				Bandwidth int64    `json:"bandwidth"`
				Codecs    string   `json:"codecs"`
				Width     int      `json:"width"`
				Height    int      `json:"height"`
			} `json:"video"`
			Audio []struct {
				ID        int      `json:"id"`
				BaseURL   string   `json:"base_url"`
				BackupURL []string `json:"backup_url"`
				Bandwidth int64    `json:"bandwidth"`
				Codecs    string   `json:"codecs"`
			} `json:"audio"`
		} `json:"dash"`
	}

	var play struct {
		Code    int         `json:"code"`
		Message string      `json:"message"`
		Data    dashPayload `json:"data"`
		Result  dashPayload `json:"result"`
	}
	if err := json.Unmarshal(playRaw, &play); err != nil {
		return nil, err
	}
	if play.Code != 0 {
		return nil, fmt.Errorf("playurl API code=%d (%s)", play.Code, play.Message)
	}

	payload := play.Data
	if len(payload.Dash.Video) == 0 && len(payload.Dash.Audio) == 0 && len(payload.Durl) == 0 {
		payload = play.Result
	}

	out := &resolvedMedia{
		BVID:  bvid,
		CID:   cid,
		Title: SanitizeFilename(title),
	}

	// Progressive durl fallback (e.g. older videos or missing ffmpeg).
	if (len(payload.Dash.Video) == 0 || !hasFFmpeg) && len(payload.Durl) == 1 && mode != "a" {
		out.Progressive = true
		out.Video = &resolvedTrack{
			BaseURL:   payload.Durl[0].URL,
			BackupURL: payload.Durl[0].BackupURL,
		}
		return out, nil
	}

	if mode != "a" {
		if len(payload.Dash.Video) == 0 {
			return nil, errors.New("未找到可用的 DASH 视频流")
		}
		vids := payload.Dash.Video
		sort.SliceStable(vids, func(i, j int) bool {
			if vids[i].ID != vids[j].ID {
				return vids[i].ID > vids[j].ID
			}
			ri, rj := codecRank(vids[i].Codecs), codecRank(vids[j].Codecs)
			if ri != rj {
				return ri > rj
			}
			return vids[i].Bandwidth > vids[j].Bandwidth
		})
		bv := vids[0]
		out.Video = &resolvedTrack{
			ID:        bv.ID,
			Codecs:    bv.Codecs,
			Bandwidth: bv.Bandwidth,
			Width:     bv.Width,
			Height:    bv.Height,
			BaseURL:   bv.BaseURL,
			BackupURL: bv.BackupURL,
		}
		for idx, qn := range payload.AcceptQuality {
			if qn == bv.ID && idx < len(payload.AcceptDescription) {
				out.QualityDesc = payload.AcceptDescription[idx]
				break
			}
		}
		if out.QualityDesc == "" && bv.Width > 0 && bv.Height > 0 {
			out.QualityDesc = fmt.Sprintf("%dx%d", bv.Width, bv.Height)
		}
	}

	if len(payload.Dash.Audio) > 0 {
		auds := payload.Dash.Audio
		// Prefer AAC (mp4a) streams sorted by highest bitrate so M4A remuxing is lossless.
		sort.SliceStable(auds, func(i, j int) bool {
			iAAC := strings.HasPrefix(strings.ToLower(auds[i].Codecs), "mp4a")
			jAAC := strings.HasPrefix(strings.ToLower(auds[j].Codecs), "mp4a")
			if iAAC != jAAC {
				return iAAC
			}
			return auds[i].Bandwidth > auds[j].Bandwidth
		})
		ba := auds[0]
		out.Audio = &resolvedTrack{
			ID:        ba.ID,
			Codecs:    ba.Codecs,
			Bandwidth: ba.Bandwidth,
			BaseURL:   ba.BaseURL,
			BackupURL: ba.BackupURL,
		}
	} else if mode == "a" {
		return nil, errors.New("未找到可用的 DASH 音频流")
	}

	return out, nil
}
