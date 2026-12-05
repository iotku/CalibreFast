package koreader

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/iotku/CalibreFast/pkg/koreader/koreadertest"
)

func writeTestEPUB(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "book.epub")
	if err := os.WriteFile(path, koreadertest.EPUB(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseXPointer(t *testing.T) {
	for xp, want := range map[string]struct {
		frag  int
		steps int
	}{
		"/body/DocFragment[11]/body/div/p[7]/text().123":             {11, 3},
		"/body[1]/DocFragment[11]/body[1]/div[1]/p[7]/text()[1].123": {11, 3},
		"/body/DocFragment[20]/body/p[22]/img.0":                     {20, 3},
		"/body/DocFragment[3]":                                       {3, 0},
		"/body/DocFragment[3].0":                                     {3, 0},
		"/body/DocFragment[3]/body/div/text()[2].5/p":                {3, 2},
	} {
		frag, steps, ok := parseXPointer(xp)
		if !ok || frag != want.frag || len(steps) != want.steps {
			t.Errorf("%s: %d %v %v", xp, frag, steps, ok)
		}
	}
	for _, bad := range []string{"", "56", "/html/body", "/body/DocFragment[0]", "/body/Fragment[2]/p"} {
		if _, _, ok := parseXPointer(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestXPointerToCFI(t *testing.T) {
	path := writeTestEPUB(t)
	for xp, want := range map[string]string{
		// DocFragment[2] is ch2: the third itemref, since the second has no
		// manifest entry. In ch2, <body> is /4, its <div> /4, and the third
		// <p> is the div's fourth element: /8.
		"/body/DocFragment[2]/body/div/p[3]/text().5":             "epubcfi(/6/6!/4/4/8)",
		"/body[1]/DocFragment[2]/body[1]/div[1]/p[3]/text()[1].5": "epubcfi(/6/6!/4/4/8)",
		"/body/DocFragment[2]/body/div/p[3]/img.0":                "epubcfi(/6/6!/4/4/8/2)",
		"/body/DocFragment[2]/body/div/blockquote/p":              "epubcfi(/6/6!/4/4/6/2)",
		"/body/DocFragment[3]/body/section/p[2]":                  "epubcfi(/6/8!/4/2/4)",
		"/body/DocFragment[1]":                                    "epubcfi(/6/2!/4)",
		// A path that doesn't match the file keeps what resolved…
		"/body/DocFragment[2]/body/div/p[9]": "epubcfi(/6/6!/4/4)",
		// …or falls back to the chapter's start.
		"/body/DocFragment[2]/article/p": "epubcfi(/6/6!/4)",
	} {
		got, err := XPointerToCFI(path, xp)
		if err != nil || got != want {
			t.Errorf("%s → %s, %v; want %s", xp, got, err, want)
		}
	}
	for _, bad := range []string{"/body/DocFragment[4]", "12"} {
		if got, err := XPointerToCFI(path, bad); err == nil {
			t.Errorf("%s → %s", bad, got)
		}
	}
}

func TestCFIToXPointer(t *testing.T) {
	path := writeTestEPUB(t)
	for cfi, want := range map[string]string{
		"epubcfi(/6/6[c2ref]!/4/4[x]/8/1:3)": "/body/DocFragment[2]/body/div/p[3]",
		"epubcfi(/6/6!/4/4/2/1:0)":           "/body/DocFragment[2]/body/div/p[1]",
		"epubcfi(/6/6!/4/2[c2]/1:0)":         "/body/DocFragment[2]/body/h1",
		"epubcfi(/6/6!/4/4/6/2/1:2)":         "/body/DocFragment[2]/body/div/blockquote/p",
		"epubcfi(/6/8!/4/2/4/1:0)":           "/body/DocFragment[3]/body/section/p[2]",
		"epubcfi(/6/2!/4/2,/1:0,/1:3)":       "/body/DocFragment[1]/body/p",
		"epubcfi(/6/6!/4/4/40)":              "/body/DocFragment[2]/body/div",
		"epubcfi(/6/6!/2/2)":                 "/body/DocFragment[2]", // in <head>
		"epubcfi(/6/6!)":                     "/body/DocFragment[2]",
	} {
		got, err := CFIToXPointer(path, cfi)
		if err != nil || got != want {
			t.Errorf("%s → %s, %v; want %s", cfi, got, err, want)
		}
	}
	// The itemref missing from the manifest has no DocFragment.
	for _, bad := range []string{"epubcfi(/6/4!/4/2)", "epubcfi(/6/20!/4)", "56", "epubcfi(/6/7!/4)"} {
		if got, err := CFIToXPointer(path, bad); err == nil {
			t.Errorf("%s → %s", bad, got)
		}
	}
}

func TestPositionRoundTrip(t *testing.T) {
	path := writeTestEPUB(t)
	for _, xp := range []string{
		"/body/DocFragment[2]/body/div/p[4]",
		"/body/DocFragment[2]/body/h1",
		"/body/DocFragment[3]/body/section/p[1]",
	} {
		cfi, err := XPointerToCFI(path, xp)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := CFIToXPointer(path, cfi); err != nil || back != xp {
			t.Errorf("%s → %s → %s, %v", xp, cfi, back, err)
		}
	}
}

// With KOREADER_TEST_DATA set (see TestPartialMD5KOReaderFixtures), convert
// a position in KOReader's leaves.epub both ways.
func TestPositionKOReaderFixture(t *testing.T) {
	dir := os.Getenv("KOREADER_TEST_DATA")
	if dir == "" {
		t.Skip("KOREADER_TEST_DATA not set")
	}
	path := filepath.Join(dir, "leaves.epub")
	// Chapter 11's <body> holds h2, div, p, div; the first div holds <br>s.
	xp := "/body/DocFragment[11]/body/div[1]/br[7].0"
	cfi, err := XPointerToCFI(path, xp)
	if err != nil || cfi != "epubcfi(/6/22!/4/4/14)" {
		t.Fatalf("%s → %s, %v", xp, cfi, err)
	}
	if back, err := CFIToXPointer(path, cfi); err != nil || back != "/body/DocFragment[11]/body/div[1]/br[7]" {
		t.Errorf("back: %s, %v", back, err)
	}
}

func TestPageCount(t *testing.T) {
	file := writeTestEPUB(t)
	// Body text only (not <title>), white space runs between blocks not
	// counted, each chapter starting a page: 3, 48 and 2 characters.
	for _, c := range []struct{ per, want int }{{1, 53}, {10, 1 + 5 + 1}, {1600, 3}} {
		if n, err := PageCount(file, c.per); err != nil || n != c.want {
			t.Errorf("PageCount(%d) = %d, %v; want %d", c.per, n, err, c.want)
		}
	}
}
