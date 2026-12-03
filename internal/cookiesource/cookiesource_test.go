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
