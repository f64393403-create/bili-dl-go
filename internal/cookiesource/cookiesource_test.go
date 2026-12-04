package cookiesource_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/cookiesource"
	"github.com/f64393403-create/bili-dl-go/internal/cookiestore"
)

func sampleCookieData(t *testing.T) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "sample_cookies_all.txt")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("failed reading sample cookies: %v", err)
	}
	return b
}

func TestExtractDropsOtherSites(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "cookies_export.txt")
	if err := os.WriteFile(src, sampleCookieData(t), 0o644); err != nil {
		t.Fatal(err)
	}

	res := cookiesource.ImportCookie(tmp, "")
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}

	outPath := cookiestore.BiliCookiePath(tmp)
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("output cookie file missing: %v", err)
	}
	content := string(raw)

	for _, want := range []string{"SESSDATA", "bili_jct", "DedeUserID"} {
		if !strings.Contains(content, want) {
			t.Errorf("missing expected Bilibili cookie %q", want)
		}
	}
	for _, forbidden := range []string{"other_secret", "example.org", "SHOULD_BE_DROPPED"} {
		if strings.Contains(content, forbidden) {
			t.Errorf("other-site secret leaked: %q", forbidden)
		}
	}
}

func TestDotDomainFixedToTrue(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "cookies_export.txt"), sampleCookieData(t), 0o644)
	cookiesource.ImportCookie(tmp, "")

	raw, _ := os.ReadFile(cookiestore.BiliCookiePath(tmp))
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if strings.HasPrefix(fields[0], ".") && fields[1] != "TRUE" {
			t.Fatalf("dot-domain column 2 not fixed to TRUE: %q", line)
		}
	}
}

func TestExtractSessdataAfterImport(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "cookies_export.txt"), sampleCookieData(t), 0o644)
	cookiesource.ImportCookie(tmp, "")

	lines := cookiesource.ReadLines(cookiestore.BiliCookiePath(tmp))
	sess := cookiestore.ExtractSessdata(lines)
	if !strings.Contains(sess, "abc") {
		t.Fatalf("expected SESSDATA containing 'abc', got %q", sess)
	}
}

func TestImportEmptyDirAndNoBiliLines(t *testing.T) {
	tmp := t.TempDir()
	if res := cookiesource.ImportCookie(tmp, ""); res.Success {
		t.Fatal("expected failure on empty dir")
	}

	_ = os.WriteFile(
		filepath.Join(tmp, "other_cookies.txt"),
		[]byte("# Netscape HTTP Cookie File\n.example.com\tTRUE\t/\tTRUE\t0\tfoo\tbar\n"),
		0o644,
	)
	if res := cookiesource.ImportCookie(tmp, ""); res.Success {
		t.Fatal("expected failure when no bilibili lines exist")
	}
}

func TestAnyTxtFilenameDetected(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "random_name.txt"), sampleCookieData(t), 0o644)
	res := cookiesource.ImportCookie(tmp, "")
	if !res.Success {
		t.Fatal("expected random_name.txt to be detected")
	}
	if _, err := os.Stat(cookiestore.BiliCookiePath(tmp)); err != nil {
		t.Fatalf("output missing: %v", err)
	}
}

func TestBackupCreatedOnOverwrite(t *testing.T) {
	tmp := t.TempDir()
	dst := cookiestore.BiliCookiePath(tmp)
	_ = os.WriteFile(dst, []byte("# old\n.bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tOLD\n"), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, "cookies_export.txt"), sampleCookieData(t), 0o644)

	cookiesource.ImportCookie(tmp, "")
	matches, _ := filepath.Glob(filepath.Join(tmp, "cookies_bilibili.txt.bak_*"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 backup file, got %v", matches)
	}
	bakData, _ := os.ReadFile(matches[0])
	if !strings.Contains(string(bakData), "OLD") {
		t.Fatalf("backup missing OLD content: %q", string(bakData))
	}
}

func TestHTTPOnlyPrefixKeptAndStripped(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "cookies_export.txt"), sampleCookieData(t), 0o644)
	cookiesource.ImportCookie(tmp, "")

	raw, _ := os.ReadFile(cookiestore.BiliCookiePath(tmp))
	content := string(raw)
	if !strings.Contains(content, "Cookie_HttpOnly") || !strings.Contains(content, "this_should_be_kept") {
		t.Fatalf("HttpOnly cookie missing: %q", content)
	}
	if strings.Contains(content, "#HttpOnly_") {
		t.Fatalf("#HttpOnly_ prefix was not stripped: %q", content)
	}
}

func TestBiliOutputIgnoredAndWWWBilibiliKept(t *testing.T) {
	tmp := t.TempDir()
	out := cookiestore.BiliCookiePath(tmp)
	_ = os.WriteFile(out, []byte(".bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tOLD\n"), 0o600)
	if res := cookiesource.ImportCookie(tmp, ""); res.Success {
		t.Fatal("cookies_bilibili.txt itself must never be used as a source")
	}

	_ = os.WriteFile(filepath.Join(tmp, "cookies_export.txt"), sampleCookieData(t), 0o644)
	cookiesource.ImportCookie(tmp, "")
	raw, _ := os.ReadFile(out)
	if !strings.Contains(string(raw), "SessionOnly") || !strings.Contains(string(raw), "www.bilibili.com") {
		t.Fatalf("expected www.bilibili.com entry preserved: %q", string(raw))
	}
}

func TestFindSourceAndReadLinesEdgeCases(t *testing.T) {
	tmp := t.TempDir()
	if got := cookiesource.FindSource(filepath.Join(tmp, "nope")); got != "" {
		t.Fatalf("expected empty on missing dir, got %q", got)
	}
	_ = os.WriteFile(filepath.Join(tmp, "other.txt"), []byte(".example.com\tTRUE\t/\tFALSE\t0\tfoo\tbar\n"), 0o644)
	if got := cookiesource.FindSource(tmp); got != "" {
		t.Fatalf("expected empty when only non-bili cookies present, got %q", got)
	}

	src := filepath.Join(tmp, "z_bili.txt")
	_ = os.WriteFile(src, sampleCookieData(t), 0o644)
	if got := cookiesource.FindSource(tmp); got != src {
		t.Fatalf("got %q, want %q", got, src)
	}

	origRead := cookiesource.ReadFileFn
	cookiesource.ReadFileFn = func(string) ([]byte, error) { return nil, errors.New("boom") }
	t.Cleanup(func() { cookiesource.ReadFileFn = origRead })
	if lines := cookiesource.ReadLines(src); len(lines) != 0 {
		t.Fatalf("expected nil/empty slice on I/O error, got %v", lines)
	}
}

func TestImportMultipleCandidatesAndWriteFails(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "a.txt"), []byte(".example.com\tTRUE\t/\tFALSE\t0\tfoo\tbar\n"), 0o644)
	_ = os.WriteFile(filepath.Join(tmp, "b.txt"), sampleCookieData(t), 0o644)

	res := cookiesource.ImportCookie(tmp, "")
	if !res.Success {
		t.Fatal("expected import success")
	}
	foundCount := false
	for _, m := range res.Messages {
		if strings.Contains(m.Text, "2 个") {
			foundCount = true
		}
	}
	if !foundCount {
		t.Fatalf("expected multi-candidate message in %+v", res.Messages)
	}

	origWrite := cookiesource.WriteFileFn
	cookiesource.WriteFileFn = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	t.Cleanup(func() { cookiesource.WriteFileFn = origWrite })

	resFail := cookiesource.ImportCookie(tmp, "")
	if resFail.Success {
		t.Fatal("expected write failure")
	}
	foundErr := false
	for _, m := range resFail.Messages {
		if strings.Contains(m.Text, "无法写入") {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatalf("expected write error message in %+v", resFail.Messages)
	}
}

func TestIsBiliLineAndStripHTTPOnly(t *testing.T) {
	if !cookiesource.IsBiliLine(".bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tx") {
		t.Fatal("expected bilibili line true")
	}
	if cookiesource.IsBiliLine("# Netscape HTTP Cookie File") {
		t.Fatal("expected comment line false")
	}
	if cookiesource.IsBiliLine(".example.com\tTRUE\t/\tFALSE\t0\tfoo\tbar") {
		t.Fatal("expected other-site line false")
	}
	if cookiesource.IsBiliLine(".example.com\tTRUE\t/\tFALSE\t0\tutm_source\tbilibili") {
		t.Fatal("other-site cookie mentioning bilibili in value must be rejected")
	}
	if got := cookiesource.StripHTTPOnly("#HttpOnly_.bilibili.com"); got != ".bilibili.com" {
		t.Fatalf("got %q", got)
	}
}

func TestImportCookieContent(t *testing.T) {
	tmp := t.TempDir()
	if res := cookiesource.ImportCookieContent("   \r\n", "", tmp, ""); res.Success {
		t.Fatal("expected failure on empty content")
	}
	res := cookiesource.ImportCookieContent(string(sampleCookieData(t)), "drag_drop.txt", tmp, "")
	if !res.Success || res.Count == 0 {
		t.Fatalf("expected ImportCookieContent success, got %+v", res)
	}
	raw, err := os.ReadFile(cookiestore.BiliCookiePath(tmp))
	if err != nil || strings.Contains(string(raw), "SHOULD_BE_DROPPED") || !strings.Contains(string(raw), "SESSDATA") {
		t.Fatalf("privacy filter failed on ImportCookieContent: %q, err=%v", string(raw), err)
	}
}

func sampleHeaderCookieData(t *testing.T) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "sample_cookie_header.txt")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("failed reading sample header cookies: %v", err)
	}
	return b
}

func TestImportHTTPCookieHeaderFormat(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "cookie.txt")
	if err := os.WriteFile(src, sampleHeaderCookieData(t), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := cookiesource.FindSource(tmp); got != src {
		t.Fatalf("FindSource failed on cookie.txt header format: got %q, want %q", got, src)
	}

	res := cookiesource.ImportCookie(tmp, "")
	if !res.Success || res.Count != 19 {
		t.Fatalf("expected 19 cookies imported from cookie.txt, got %+v", res)
	}

	outPath := cookiestore.BiliCookiePath(tmp)
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("missing cookies_bilibili.txt: %v", err)
	}
	content := string(raw)
	if !strings.HasPrefix(content, "# Netscape HTTP Cookie File\n") {
		t.Fatalf("missing Netscape magic header: %q", content)
	}

	lines := cookiesource.ReadLines(outPath)
	for _, line := range lines {
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 7 {
			t.Fatalf("expected exact 7 Netscape columns, got %d in %q", len(fields), line)
		}
		if fields[0] != ".bilibili.com" || fields[1] != "TRUE" || fields[2] != "/" || fields[3] != "FALSE" || fields[4] != "0" {
			t.Fatalf("unexpected Netscape metadata columns in %q", line)
		}
	}

	if sess := cookiestore.ExtractSessdata(lines); sess != "sample_sess%2C1800000000%2C12345%2A81SampleToken_Value" {
		t.Fatalf("unexpected extracted SESSDATA: %q", sess)
	}
	for _, want := range []string{
		`bmg_af_sc` + "\t" + `{"none":{"on":1,"def":"i1.hdslb.com"},"sgp":{"on":1,"def":"i1-sgp.hdslb.com"}}`,
		`cmci9xde` + "\t" + `U2FsdGVkX1+SampleBase64ValueWithPlus/Slash==`,
		`rpdid` + "\t" + `|(k|R~RlJJYm0J'u~))kJ)JR)`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("complex cookie value corrupted or missing: want %q in:\n%s", want, content)
		}
	}
}

func TestHeaderPrefixesBOMQuotesDedupAndPrivacy(t *testing.T) {
	// 1. Privacy: non-Bilibili Cookie headers & URLs must be rejected even if values mention bilibili or SESSDATA
	for _, rejected := range []string{
		"sessionid=secret123; csrftoken=abc; utm_source=bilibili",
		"other_cookie=SESSDATA; theme=dark",
		"https://www.bilibili.com/video/BV1xx411c7mD?SESSDATA=1",
		`mode = "a"`,
		"Set-Cookie: SESSDATA=evil; Domain=.example.com; Path=/; HttpOnly",
	} {
		if cookiesource.IsBiliLine(rejected) {
			t.Fatalf("expected non-bilibili line to be rejected: %q", rejected)
		}
		tmp := t.TempDir()
		if res := cookiesource.ImportCookieContent(rejected, "bad.txt", tmp, ""); res.Success {
			t.Fatalf("expected ImportCookieContent failure for %q", rejected)
		}
	}

	// 2. UTF-8 BOM, Cookie:/Set-Cookie: prefixes, outer quotes, and duplicate key deduplication
	tmp := t.TempDir()
	varied := "\uFEFF" + strings.Join([]string{
		`"Cookie: buvid3=b3; SESSDATA=; PVID=1;"`,
		`Set-Cookie: SESSDATA=final_sess; Domain=.bilibili.com; Path=/; HttpOnly; Secure`,
		`Set-Cookie: other_secret=drop_me; Domain=.example.com; Path=/`,
		`'bili_jct=csrf_ok; empty_val='`,
	}, "\r\n")
	res := cookiesource.ImportCookieContent(varied, "devtools.txt", tmp, "")
	if !res.Success {
		t.Fatalf("expected ImportCookieContent success on varied header formats, got %+v", res)
	}
	lines := cookiesource.ReadLines(cookiestore.BiliCookiePath(tmp))
	if got := cookiestore.ExtractSessdata(lines); got != "final_sess" {
		t.Fatalf("expected deduplicated SESSDATA 'final_sess', got %q", got)
	}
	raw, _ := os.ReadFile(cookiestore.BiliCookiePath(tmp))
	if strings.Contains(string(raw), "drop_me") {
		t.Fatalf("other-domain Set-Cookie leaked: %s", string(raw))
	}
	if !strings.Contains(string(raw), "bili_jct\tcsrf_ok") || !strings.Contains(string(raw), "empty_val\t\n") {
		t.Fatalf("expected bili_jct and empty_val preserved: %s", string(raw))
	}

	// 3. Candidate selection prefers file containing SESSDATA over guest buvid3-only file
	candDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(candDir, "a_guest.txt"), []byte("buvid3=only_device_id; PVID=1"), 0o644)
	loggedPath := filepath.Join(candDir, "z_cookie.txt")
	_ = os.WriteFile(loggedPath, []byte("buvid3=dev; SESSDATA=logged_in_sess; bili_jct=1"), 0o644)
	if got := cookiesource.FindSource(candDir); got != loggedPath {
		t.Fatalf("expected FindSource to prefer candidate with SESSDATA (%q), got %q", loggedPath, got)
	}

	// 4. HasHeaderBiliCookies distinguishes raw header files from Netscape files
	if !cookiesource.HasHeaderBiliCookies([]string{"buvid3=1; SESSDATA=abc"}) {
		t.Fatal("expected HasHeaderBiliCookies true on raw header")
	}
	if cookiesource.HasHeaderBiliCookies([]string{".bilibili.com\tTRUE\t/\tFALSE\t0\tSESSDATA\tabc"}) {
		t.Fatal("expected HasHeaderBiliCookies false on Netscape lines")
	}
}
