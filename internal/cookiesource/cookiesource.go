// Package cookiesource handles Bilibili cookie source auto-detection and import.
//
// Single responsibility: find a .txt file (or raw text) containing Bilibili
// cookie entries — either Netscape HTTP Cookie File lines or semicolon-delimited
// HTTP Cookie header strings (key=value; ...) — and write normalized Netscape
// entries into cookies_bilibili.txt.
//
// Pure logic — returns ImportResult values and never calls ui functions directly.
//
// Privacy invariant: only Bilibili cookie entries are extracted; other-site
// cookies are never parsed, stored, or sent anywhere.
package cookiesource

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
)

// Injectable filesystem hooks for testing I/O error branches.
var (
	ReadFileFn  = os.ReadFile
	WriteFileFn = os.WriteFile
)

// biliSignatureCookieNames are Bilibili-specific cookie keys used to confirm
// that a domainless HTTP Cookie header string originates from bilibili.com
// rather than an unrelated site.
var biliSignatureCookieNames = map[string]struct{}{
	"SESSDATA":          {},
	"bili_jct":          {},
	"DedeUserID":        {},
	"DedeUserID__ckMd5": {},
	"bili_ticket":       {},
	"buvid3":            {},
	"buvid4":            {},
	"buvid_fp":          {},
	"LIVE_BUVID":        {},
}

type cookiePair struct {
	Name  string
	Value string
}

// ImportResult holds the outcome of a cookie import attempt.
type ImportResult struct {
	Success  bool
	Messages []config.Message
	Count    int
	Source   string
}

func normalizeTextLines(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	text = strings.TrimPrefix(text, "\uFEFF")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// ReadLines reads a cookie file's lines, returning nil on I/O error or empty file.
// Invalid UTF-8 sequences are replaced rather than failing, and UTF-8 BOM is stripped.
func ReadLines(path string) []string {
	raw, err := ReadFileFn(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	return normalizeTextLines(raw)
}

// StripHTTPOnly removes the "#HttpOnly_" prefix that browser extensions add.
func StripHTTPOnly(line string) string {
	return strings.TrimPrefix(line, "#HttpOnly_")
}

// isCookieToken checks whether s is a valid RFC 2616 / RFC 6265 cookie-name token.
func isCookieToken(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b <= 0x20 || b >= 0x7F {
			return false
		}
		switch b {
		case '(', ')', '<', '>', '@', ',', ';', ':', '\\', '"', '/', '[', ']', '?', '=', '{', '}':
			return false
		}
	}
	return true
}

func isBiliSignatureCookieName(name string) bool {
	_, ok := biliSignatureCookieNames[name]
	return ok
}

func sanitizeCookieValue(val string) string {
	val = strings.TrimSpace(val)
	val = strings.ReplaceAll(val, "\t", "")
	val = strings.ReplaceAll(val, "\r", "")
	val = strings.ReplaceAll(val, "\n", "")
	return val
}

// parseHeaderLine parses semicolon-delimited HTTP Cookie header pairs (key=value; ...)
// or a Set-Cookie header line. Tab-delimited Netscape lines and comments return nil.
func parseHeaderLine(line string) []cookiePair {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.Contains(trimmed, "\t") {
		return nil
	}

	if len(trimmed) >= 2 {
		if (strings.HasPrefix(trimmed, "\"") && strings.HasSuffix(trimmed, "\"")) ||
			(strings.HasPrefix(trimmed, "'") && strings.HasSuffix(trimmed, "'") && strings.Contains(trimmed[1:len(trimmed)-1], "=")) {
			trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
		}
	}

	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "set-cookie:") {
		rest := strings.TrimSpace(trimmed[len("set-cookie:"):])
		segs := strings.Split(rest, ";")
		if len(segs) == 0 {
			return nil
		}
		for _, attr := range segs[1:] {
			k, v, ok := strings.Cut(strings.TrimSpace(attr), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "domain") {
				if !strings.Contains(strings.ToLower(v), "bilibili") {
					return nil
				}
			}
		}
		name, val, ok := strings.Cut(strings.TrimSpace(segs[0]), "=")
		if !ok || !isCookieToken(name) {
			return nil
		}
		return []cookiePair{{Name: name, Value: sanitizeCookieValue(val)}}
	}

	if strings.HasPrefix(lower, "cookie:") {
		trimmed = strings.TrimSpace(trimmed[len("cookie:"):])
	}

	segs := strings.Split(trimmed, ";")
	var pairs []cookiePair
	for _, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		name, val, ok := strings.Cut(seg, "=")
		if !ok || !isCookieToken(name) {
			continue
		}
		pairs = append(pairs, cookiePair{
			Name:  name,
			Value: sanitizeCookieValue(val),
		})
	}
	return pairs
}

// IsBiliLine reports whether line is a Bilibili cookie entry (not a comment and
// not an other-site cookie). For 7-column Netscape lines, the domain column is
// checked directly; for HTTP Cookie header lines, Bilibili signature cookie names
// are matched so other-site cookies mentioning "bilibili" in values cannot leak.
func IsBiliLine(line string) bool {
	stripped := StripHTTPOnly(line)
	if strings.HasPrefix(stripped, "#") {
		return false
	}
	fields := strings.Split(stripped, "\t")
	if len(fields) >= 7 {
		return strings.Contains(fields[0], "bilibili")
	}
	for _, p := range parseHeaderLine(line) {
		if isBiliSignatureCookieName(p.Name) {
			return true
		}
	}
	return false
}

// HasHeaderBiliCookies reports whether lines contain HTTP Cookie header-formatted
// Bilibili cookies without any 7-column Netscape Bilibili entries.
func HasHeaderBiliCookies(lines []string) bool {
	hasHeader := false
	for _, rawLine := range lines {
		stripped := StripHTTPOnly(rawLine)
		if strings.HasPrefix(stripped, "#") {
			continue
		}
		fields := strings.Split(stripped, "\t")
		if len(fields) >= 7 && strings.Contains(fields[0], "bilibili") {
			return false
		}
		for _, p := range parseHeaderLine(rawLine) {
			if isBiliSignatureCookieName(p.Name) {
				hasHeader = true
			}
		}
	}
	return hasHeader
}

func hasSessdataInLines(lines []string) bool {
	for _, rawLine := range lines {
		stripped := StripHTTPOnly(rawLine)
		if strings.HasPrefix(stripped, "#") {
			continue
		}
		fields := strings.Split(stripped, "\t")
		if len(fields) >= 7 {
			if strings.Contains(fields[0], "bilibili") && fields[5] == "SESSDATA" && fields[6] != "" {
				return true
			}
			continue
		}
		for _, p := range parseHeaderLine(rawLine) {
			if p.Name == "SESSDATA" && p.Value != "" {
				return true
			}
		}
	}
	return false
}

func extractBiliNetscapeLines(lines []string) []string {
	var out []string
	netscapeNames := make(map[string]struct{})
	var headerPairs []cookiePair
	hasBiliHeader := false

	for _, rawLine := range lines {
		stripped := StripHTTPOnly(rawLine)
		if strings.HasPrefix(stripped, "#") {
			continue
		}
		fields := strings.Split(stripped, "\t")
		if len(fields) >= 7 {
			if strings.Contains(fields[0], "bilibili") {
				// Fix Netscape column 2 (domain-match flag): dot-prefixed domains -> TRUE.
				if strings.HasPrefix(fields[0], ".") && fields[1] != "TRUE" {
					fields[1] = "TRUE"
				}
				netscapeNames[fields[5]] = struct{}{}
				out = append(out, strings.Join(fields, "\t"))
			}
			continue
		}

		pairs := parseHeaderLine(rawLine)
		for _, p := range pairs {
			if isBiliSignatureCookieName(p.Name) {
				hasBiliHeader = true
			}
			headerPairs = append(headerPairs, p)
		}
	}

	if hasBiliHeader {
		idxByName := make(map[string]int, len(headerPairs))
		var deduped []cookiePair
		for _, p := range headerPairs {
			if _, exists := netscapeNames[p.Name]; exists {
				continue
			}
			if idx, seen := idxByName[p.Name]; seen {
				if p.Value != "" || deduped[idx].Value == "" {
					deduped[idx].Value = p.Value
				}
				continue
			}
			idxByName[p.Name] = len(deduped)
			deduped = append(deduped, p)
		}
		for _, p := range deduped {
			out = append(out, fmt.Sprintf(".bilibili.com\tTRUE\t/\tFALSE\t0\t%s\t%s", p.Name, p.Value))
		}
	}

	return out
}

func resolveDir(cookieDir string) string {
	if cookieDir != "" {
		return cookieDir
	}
	return paths.ConfigDir()
}

func candidates(cookieDir string) []string {
	base := resolveDir(cookieDir)
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".txt") && name != config.BiliCookieFilename {
			out = append(out, filepath.Join(base, name))
		}
	}
	sort.Strings(out)
	return out
}

func firstBiliSource(cands []string) string {
	firstAny := ""
	for _, c := range cands {
		lines := ReadLines(c)
		isBili := false
		for _, line := range lines {
			if IsBiliLine(line) {
				isBili = true
				break
			}
		}
		if !isBili {
			continue
		}
		if hasSessdataInLines(lines) {
			return c
		}
		if firstAny == "" {
			firstAny = c
		}
	}
	return firstAny
}

// FindSource scans cookieDir (or ConfigDir if empty) for the first .txt file
// containing Bilibili cookie entries, excluding cookies_bilibili.txt.
func FindSource(cookieDir string) string {
	return firstBiliSource(candidates(cookieDir))
}

func writeFilteredBiliLines(lines []string, srcLabel, srcPath, cookieDir, dest string, prefixMsgs []config.Message) ImportResult {
	msgs := append([]config.Message{}, prefixMsgs...)
	biliLines := extractBiliNetscapeLines(lines)
	if len(biliLines) == 0 {
		msgs = append(msgs, config.Message{
			Level: "error",
			Text:  fmt.Sprintf("[错误] %s 中未找到任何 bilibili 条目", srcLabel),
		})
		return ImportResult{Success: false, Messages: msgs, Source: srcPath}
	}

	dst := dest
	if dst == "" {
		dst = filepath.Join(resolveDir(cookieDir), config.BiliCookieFilename)
	}
	if _, err := os.Stat(dst); err == nil {
		bak := fmt.Sprintf("%s.bak_%s", dst, time.Now().Format("20060102_150405"))
		if existing, readErr := os.ReadFile(dst); readErr == nil {
			_ = os.WriteFile(bak, existing, 0o600)
		}
	}

	out := append([]string{"# Netscape HTTP Cookie File"}, biliLines...)

	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := WriteFileFn(dst, []byte(strings.Join(out, "\n")+"\n"), 0o600); err != nil {
		msgs = append(msgs, config.Message{
			Level: "error",
			Text:  fmt.Sprintf("[错误] 无法写入 Cookie 文件 %s: %v", dst, err),
		})
		return ImportResult{Success: false, Messages: msgs, Count: len(biliLines), Source: srcPath}
	}

	msgs = append(msgs, config.Message{
		Level: "ok",
		Text:  fmt.Sprintf("[摄取] 已提取 %d 条 B 站 Cookie -> %s", len(biliLines), filepath.Base(dst)),
	})
	return ImportResult{Success: true, Messages: msgs, Count: len(biliLines), Source: srcPath}
}

// ImportCookieContent filters raw Netscape or HTTP Cookie header text in memory
// (retaining only Bilibili cookies), backs up any existing cookies_bilibili.txt,
// and writes normalized Netscape entries to dest.
func ImportCookieContent(rawContent, sourceLabel, cookieDir, dest string) ImportResult {
	label := strings.TrimSpace(sourceLabel)
	if label == "" {
		label = "导入内容"
	}
	lines := normalizeTextLines([]byte(rawContent))
	if len(lines) == 0 {
		return ImportResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: "[错误] 导入的 Cookie 内容为空"},
			},
		}
	}
	prefix := []config.Message{
		{Level: "info", Text: fmt.Sprintf("[摄取] 正在从 %s 提取 B 站 Cookie...", label)},
	}
	return writeFilteredBiliLines(lines, label, label, cookieDir, dest, prefix)
}

// ImportCookie auto-detects a source .txt file, extracts only Bilibili entries,
// normalizes Netscape column 2, backs up any existing output, and writes dest
// (defaulting to cookies_bilibili.txt inside cookieDir).
func ImportCookie(cookieDir, dest string) ImportResult {
	cands := candidates(cookieDir)
	src := firstBiliSource(cands)
	if src == "" {
		return ImportResult{
			Success: false,
			Messages: []config.Message{
				{Level: "error", Text: "[错误] 未找到包含 B 站 Cookie 的 .txt 文件"},
			},
		}
	}

	var msgs []config.Message
	srcName := filepath.Base(src)
	if len(cands) > 1 {
		msgs = append(msgs, config.Message{
			Level: "info",
			Text:  fmt.Sprintf("[摄取] 发现 %d 个 Cookie 文件，已使用 %s", len(cands), srcName),
		})
	} else {
		msgs = append(msgs, config.Message{
			Level: "info",
			Text:  fmt.Sprintf("[摄取] 发现 %s，正在提取 B 站 Cookie...", srcName),
		})
	}

	return writeFilteredBiliLines(ReadLines(src), srcName, src, cookieDir, dest, msgs)
}
