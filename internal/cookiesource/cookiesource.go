// Package cookiesource handles Bilibili cookie source auto-detection and import.
//
// Single responsibility: find a .txt file containing Bilibili cookie entries
// and extract only those lines into cookies_bilibili.txt.
//
// Pure logic — returns ImportResult values and never calls ui functions directly.
//
// Privacy invariant: only Bilibili-domain cookie lines are extracted; other-site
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
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// ReadLines reads a cookie file's lines, returning nil on I/O error or empty file.
// Invalid UTF-8 sequences are replaced rather than failing.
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

// IsBiliLine reports whether line is a Bilibili cookie entry (not a comment and
// not an other-site cookie). For 7-column Netscape lines, the domain column is
// checked directly so other-site cookies mentioning "bilibili" in values cannot leak.
func IsBiliLine(line string) bool {
	stripped := StripHTTPOnly(line)
	if strings.HasPrefix(stripped, "#") {
		return false
	}
	fields := strings.Split(stripped, "\t")
	if len(fields) >= 7 {
		return strings.Contains(fields[0], "bilibili")
	}
	return strings.Contains(stripped, "bilibili")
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
	for _, c := range cands {
		for _, line := range ReadLines(c) {
			if IsBiliLine(line) {
				return c
			}
		}
	}
	return ""
}

// FindSource scans cookieDir (or ConfigDir if empty) for the first .txt file
// containing Bilibili cookie entries, excluding cookies_bilibili.txt.
func FindSource(cookieDir string) string {
	return firstBiliSource(candidates(cookieDir))
}

func writeFilteredBiliLines(lines []string, srcLabel, srcPath, cookieDir, dest string, prefixMsgs []config.Message) ImportResult {
	msgs := append([]config.Message{}, prefixMsgs...)
	var biliLines []string
	for _, line := range lines {
		if IsBiliLine(line) {
			biliLines = append(biliLines, line)
		}
	}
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

	// Fix Netscape column 2 (domain-match flag): dot-prefixed domains -> TRUE.
	// Also strip #HttpOnly_ prefix that browser extensions add for HttpOnly cookies.
	out := []string{"# Netscape HTTP Cookie File"}
	for _, rawLine := range biliLines {
		line := StripHTTPOnly(rawLine)
		fields := strings.Split(line, "\t")
		if len(fields) >= 7 && strings.HasPrefix(fields[0], ".") && fields[1] != "TRUE" {
			fields[1] = "TRUE"
		}
		out = append(out, strings.Join(fields, "\t"))
	}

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

// ImportCookieContent filters raw Netscape cookie text in memory (retaining only
// Bilibili-domain lines), backs up any existing cookies_bilibili.txt, and writes dest.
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
