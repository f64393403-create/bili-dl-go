// Package cookiestore handles Bilibili cookie validation and readiness orchestration.
//
// Single responsibility: determine whether a usable Bilibili cookie file exists,
// and if not, coordinate with cookiesource to create one.
//
// Pure logic — returns ValidationResult / EnsureResult values and never calls
// ui functions directly.
package cookiestore

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/cookiesource"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
)

// Injectable hooks for testing online probes and import orchestration without network.
var (
	HTTPClient     = &http.Client{Timeout: config.NavTimeout}
	NavProbeFn     = navProbe
	ImportCookieFn = cookiesource.ImportCookie
)

// ValidationResult holds the outcome of a cookie validity check.
type ValidationResult struct {
	Valid    bool
	Messages []config.Message
	Uname    string
}

// EnsureResult holds the outcome of the full validate -> import -> re-validate flow.
type EnsureResult struct {
	Ready    bool
	Uname    string
	Messages []config.Message
}

// BiliCookiePath returns the path to cookies_bilibili.txt inside cookieDir (or ConfigDir).
func BiliCookiePath(cookieDir string) string {
	base := cookieDir
	if base == "" {
		base = paths.ConfigDir()
	}
	return filepath.Join(base, config.BiliCookieFilename)
}

// ExtractSessdata returns the SESSDATA value from the first matching bilibili.com line.
// Matches precisely by Netscape column 6 (name == "SESSDATA") and domain column 1.
func ExtractSessdata(lines []string) string {
	for _, rawLine := range lines {
		line := strings.TrimPrefix(rawLine, "#HttpOnly_")
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) >= 7 &&
			strings.Contains(fields[0], "bilibili.com") &&
			fields[5] == "SESSDATA" &&
			fields[6] != "" {
			return fields[6]
		}
	}
	return ""
}

// navProbe queries Bilibili's nav API and classifies failures into:
//   - "network"      : connection / TLS / timeout failure
//   - "http:{code}"  : non-2xx HTTP status (e.g. 412 = anti-bot/WAF)
//   - "badjson"      : non-JSON response body (HTML error page / API change)
func navProbe(sessdata string) (map[string]any, string) {
	req, err := http.NewRequest(http.MethodGet, config.NavAPI, nil)
	if err != nil {
		return nil, "network"
	}
	req.Header.Set("Cookie", "SESSDATA="+sessdata)
	req.Header.Set("User-Agent", config.UserAgent)

	resp, err := HTTPClient.Do(req)
	if err != nil {
		return nil, "network"
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Sprintf("http:%d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "network"
	}

	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, "badjson"
	}
	return data, ""
}

// Validate checks local format and online login status of cookies_bilibili.txt.
// On network/HTTP/JSON probe errors, degrades gracefully to local-only validation.
func Validate(cookieDir string) ValidationResult {
	path := BiliCookiePath(cookieDir)
	if _, err := os.Stat(path); err != nil {
		return ValidationResult{Valid: false}
	}

	lines := cookiesource.ReadLines(path)
	if len(lines) == 0 {
		return ValidationResult{
			Valid: false,
			Messages: []config.Message{
				{Level: "warn", Text: "[提示] Cookie 文件为空"},
			},
		}
	}

	sessdata := ExtractSessdata(lines)
	if sessdata == "" {
		return ValidationResult{
			Valid: false,
			Messages: []config.Message{
				{Level: "warn", Text: "[提示] 未找到 SESSDATA（可能未登录，或 Cookie 已过期）"},
			},
		}
	}

	data, probeErr := NavProbeFn(sessdata)
	if data == nil {
		var cause string
		switch {
		case probeErr == "network":
			cause = "网络/SSL 错误"
		case probeErr == "badjson":
			cause = "B 站返回非 JSON 内容（可能被风控或接口变更）"
		case strings.HasPrefix(probeErr, "http:"):
			cause = fmt.Sprintf("B 站返回 HTTP %s（可能被风控或接口变更）", probeErr[5:])
		default:
			cause = "未知错误"
		}
		return ValidationResult{
			Valid: true,
			Messages: []config.Message{
				{Level: "warn", Text: fmt.Sprintf("[警告] 无法在线验证 Cookie（%s），降级为本地格式校验", cause)},
				{Level: "ok", Text: "[OK] 本地格式校验通过"},
			},
		}
	}

	codeOK := false
	if codeFloat, ok := data["code"].(float64); ok && int(codeFloat) == 0 {
		codeOK = true
	} else if codeInt, ok := data["code"].(int); ok && codeInt == 0 {
		codeOK = true
	}

	if codeOK {
		if inner, ok := data["data"].(map[string]any); ok {
			if isLogin, ok := inner["isLogin"].(bool); ok && isLogin {
				uname := "?"
				if u, ok := inner["uname"].(string); ok && u != "" {
					uname = u
				}
				return ValidationResult{
					Valid: true,
					Messages: []config.Message{
						{Level: "ok", Text: fmt.Sprintf("[OK] Cookie 有效 | 已登录: %s", uname)},
					},
					Uname: uname,
				}
			}
		}
	}

	return ValidationResult{
		Valid: false,
		Messages: []config.Message{
			{Level: "warn", Text: "[提示] 现有 Cookie 已失效（服务端返回未登录）"},
		},
	}
}

// EnsureCookie orchestrates validate -> import -> re-validate as a single domain call.
// If cookies_bilibili.txt itself was manually saved in HTTP Cookie header format,
// it is automatically normalized in-place into Netscape format before validation.
func EnsureCookie(cookieDir string) EnsureResult {
	var msgs []config.Message

	path := BiliCookiePath(cookieDir)
	if existingLines := cookiesource.ReadLines(path); cookiesource.HasHeaderBiliCookies(existingLines) {
		imp := cookiesource.ImportCookieContent(strings.Join(existingLines, "\n"), config.BiliCookieFilename, cookieDir, path)
		msgs = append(msgs, imp.Messages...)
		if imp.Success {
			res := Validate(cookieDir)
			msgs = append(msgs, res.Messages...)
			if res.Valid {
				return EnsureResult{Ready: true, Uname: res.Uname, Messages: msgs}
			}
		}
	} else {
		res := Validate(cookieDir)
		if res.Valid {
			return EnsureResult{Ready: true, Uname: res.Uname, Messages: res.Messages}
		}
		msgs = append(msgs, res.Messages...)
	}

	src := cookiesource.FindSource(cookieDir)
	if src == "" {
		return EnsureResult{Ready: false, Messages: msgs}
	}

	imp := ImportCookieFn(cookieDir, "")
	msgs = append(msgs, imp.Messages...)
	if !imp.Success {
		return EnsureResult{Ready: false, Messages: msgs}
	}

	res2 := Validate(cookieDir)
	msgs = append(msgs, res2.Messages...)
	return EnsureResult{Ready: res2.Valid, Uname: res2.Uname, Messages: msgs}
}
