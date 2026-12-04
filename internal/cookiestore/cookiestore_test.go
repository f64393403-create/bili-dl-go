package cookiestore_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/cookiesource"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func resetCookieStoreHooks(t *testing.T) {
	t.Helper()
	origClient := cookiestore.HTTPClient
	origProbe := cookiestore.NavProbeFn
	origImport := cookiestore.ImportCookieFn
	t.Cleanup(func() {
		cookiestore.HTTPClient = origClient
		cookiestore.NavProbeFn = origProbe
		cookiestore.ImportCookieFn = origImport
	})
}

func makeCookieDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	out := cookiestore.BiliCookiePath(d)
	if err := os.WriteFile(out, []byte(".bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tabc%2C123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestValidateMissingEmptyAndNoSessdata(t *testing.T) {
	tmp := t.TempDir()
	res := cookiestore.Validate(tmp)
	if res.Valid || len(res.Messages) != 0 {
		t.Fatalf("expected invalid with 0 messages on missing file, got %+v", res)
	}

	out := cookiestore.BiliCookiePath(tmp)
	_ = os.WriteFile(out, []byte(""), 0o600)
	if res := cookiestore.Validate(tmp); res.Valid {
		t.Fatal("expected invalid on empty file")
	}

	_ = os.WriteFile(out, []byte(".bilibili.com\tTRUE\t/\tFALSE\t0\tother_cookie\tval\n"), 0o600)
	if res := cookiestore.Validate(tmp); res.Valid {
		t.Fatal("expected invalid when SESSDATA missing")
	}
}

func TestNavProbeViaHTTPTransport(t *testing.T) {
	resetCookieStoreHooks(t)
	d := makeCookieDir(t)

	// 1. 200 OK logged in + verify browser User-Agent and Cookie header sent
	var gotUA, gotCookie string
	cookiestore.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotUA = r.Header.Get("User-Agent")
			gotCookie = r.Header.Get("Cookie")
			body, _ := json.Marshal(map[string]any{
				"code": 0,
				"data": map[string]any{"isLogin": true, "uname": "alice"},
			})
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}
	res := cookiestore.Validate(d)
	if !res.Valid || res.Uname != "alice" {
		t.Fatalf("expected logged in as alice, got %+v", res)
	}
	if gotUA != config.UserAgent {
		t.Fatalf("expected browser UA %q, got %q", config.UserAgent, gotUA)
	}
	if !strings.HasPrefix(gotCookie, "SESSDATA=abc") {
		t.Fatalf("unexpected Cookie header %q", gotCookie)
	}

	// 2. HTTP 412 anti-bot -> degrades to valid=true with "HTTP 412" message
	cookiestore.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 412,
				Body:       io.NopCloser(strings.NewReader("Precondition Failed")),
			}, nil
		}),
	}
	res412 := cookiestore.Validate(d)
	if !res412.Valid || !hasMsg(res412.Messages, "HTTP 412") {
		t.Fatalf("expected HTTP 412 degradation, got %+v", res412)
	}

	// 3. Network error -> degrades to valid=true with "网络" message
	cookiestore.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection timeout")
		}),
	}
	resNet := cookiestore.Validate(d)
	if !resNet.Valid || !hasMsg(resNet.Messages, "网络") {
		t.Fatalf("expected network degradation, got %+v", resNet)
	}

	// 4. HTML non-JSON -> degrades with "非 JSON", not "网络"
	cookiestore.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader("<html>Error</html>")),
			}, nil
		}),
	}
	resBadJSON := cookiestore.Validate(d)
	if !resBadJSON.Valid || !hasMsg(resBadJSON.Messages, "非 JSON") || hasMsg(resBadJSON.Messages, "网络") {
		t.Fatalf("expected badjson degradation, got %+v", resBadJSON)
	}
}

func TestValidateNotLoggedInAndMissingUname(t *testing.T) {
	resetCookieStoreHooks(t)
	d := makeCookieDir(t)

	cookiestore.NavProbeFn = func(string) (map[string]any, string) {
		return map[string]any{"code": -101, "data": map[string]any{}}, ""
	}
	if res := cookiestore.Validate(d); res.Valid {
		t.Fatal("expected invalid when server returns code -101")
	}

	cookiestore.NavProbeFn = func(string) (map[string]any, string) {
		return map[string]any{"code": 0, "data": map[string]any{"isLogin": true}}, ""
	}
	res := cookiestore.Validate(d)
	if !res.Valid || res.Uname != "?" {
		t.Fatalf("expected fallback uname '?', got %+v", res)
	}
}

func TestExtractSessdataPrecision(t *testing.T) {
	if got := cookiestore.ExtractSessdata([]string{"www.bilibili.com\tFALSE\t/\tFALSE\t0\tSESSDATA\twww_sess"}); got != "www_sess" {
		t.Fatalf("got %q", got)
	}
	if got := cookiestore.ExtractSessdata([]string{".example.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tevil"}); got != "" {
		t.Fatalf("expected other domain dropped, got %q", got)
	}
	if got := cookiestore.ExtractSessdata([]string{".bilibili.com\tTRUE\t/\tFALSE\t0\tother_cookie\tSESSDATA"}); got != "" {
		t.Fatalf("expected value mentioning SESSDATA not matched, got %q", got)
	}
	if got := cookiestore.ExtractSessdata([]string{".bilibili.com\tTRUE\t/"}); got != "" {
		t.Fatalf("expected short line skipped, got %q", got)
	}
}

func TestEnsureCookieOrchestration(t *testing.T) {
	resetCookieStoreHooks(t)

	// 1. No source -> Ready=false
	emptyDir := t.TempDir()
	if res := cookiestore.EnsureCookie(emptyDir); res.Ready {
		t.Fatal("expected Ready=false when no cookie and no source exist")
	}

	// 2. Existing valid cookie -> skips ImportCookie
	validDir := makeCookieDir(t)
	cookiestore.NavProbeFn = func(string) (map[string]any, string) {
		return map[string]any{"code": 0, "data": map[string]any{"isLogin": true, "uname": "u"}}, ""
	}
	importCalled := false
	cookiestore.ImportCookieFn = func(string, string) cookiesource.ImportResult {
		importCalled = true
		return cookiesource.ImportResult{Success: true}
	}
	resValid := cookiestore.EnsureCookie(validDir)
	if !resValid.Ready || importCalled {
		t.Fatalf("expected Ready=true without calling import, got Ready=%v importCalled=%v", resValid.Ready, importCalled)
	}

	// 3. Import from source -> re-validate -> Ready=true
	impDir := t.TempDir()
	sample, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sample_cookies_all.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(impDir, "export.txt"), sample, 0o644)
	cookiestore.ImportCookieFn = cookiesource.ImportCookie
	resImp := cookiestore.EnsureCookie(impDir)
	if !resImp.Ready || len(resImp.Messages) == 0 {
		t.Fatalf("expected Ready=true after importing source, got %+v", resImp)
	}

	// 4. Source found but ImportCookie fails -> Ready=false
	failDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(failDir, "s.txt"), sample, 0o644)
	cookiestore.ImportCookieFn = func(string, string) cookiesource.ImportResult {
		return cookiesource.ImportResult{
			Success:  false,
			Messages: []config.Message{{Level: "error", Text: "bad"}},
		}
	}
	if resFail := cookiestore.EnsureCookie(failDir); resFail.Ready {
		t.Fatal("expected Ready=false when ImportCookie fails")
	}

	// 5. cookie.txt in HTTP Cookie header format -> imported into Netscape and validated
	hdrDir := t.TempDir()
	hdrSample, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sample_cookie_header.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(hdrDir, "cookie.txt"), hdrSample, 0o644)
	cookiestore.ImportCookieFn = cookiesource.ImportCookie
	resHdr := cookiestore.EnsureCookie(hdrDir)
	if !resHdr.Ready {
		t.Fatalf("expected Ready=true for cookie.txt header format, got %+v", resHdr)
	}

	// 6. Raw HTTP Cookie header saved directly as cookies_bilibili.txt -> normalized in-place
	directDir := t.TempDir()
	directPath := cookiestore.BiliCookiePath(directDir)
	_ = os.WriteFile(directPath, hdrSample, 0o600)
	resDirect := cookiestore.EnsureCookie(directDir)
	if !resDirect.Ready {
		t.Fatalf("expected Ready=true when cookies_bilibili.txt contains raw header cookies, got %+v", resDirect)
	}
	converted, _ := os.ReadFile(directPath)
	if !strings.HasPrefix(string(converted), "# Netscape HTTP Cookie File\n") {
		t.Fatalf("expected cookies_bilibili.txt converted to Netscape format, got %q", string(converted))
	}
}

func hasMsg(msgs []config.Message, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Text, sub) {
			return true
		}
	}
	return false
}
