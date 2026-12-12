package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Colors are written out only in web/css/tokens.css; every other stylesheet
// uses its semantic tokens (var(--bg-surface), var(--accent), …), so a theme
// is one more block of values there. The reader keeps its own page themes
// (reader.css), and a book's placeholder cover is a hue from the server
// (hsl(var(--cover-hue) …)).
func TestNoRawColorsOutsideTokens(t *testing.T) {
	atRoot(t)
	files, _ := filepath.Glob("web/*.css")
	more, _ := filepath.Glob("web/css/*.css")
	files = append(files, more...)
	more, _ = filepath.Glob("web/css/*/*.css")
	files = append(files, more...)

	allowed := map[string]bool{"web/css/tokens.css": true, "web/reader.css": true}
	raw := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\((?:[^v]|v[^a])|:\s*(?:white|black)\s*;`)
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)
	for _, f := range files {
		if allowed[filepath.ToSlash(f)] {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := comment.ReplaceAllStringFunc(string(b), func(c string) string {
			return strings.Repeat("\n", strings.Count(c, "\n"))
		})
		for i, line := range strings.Split(src, "\n") {
			if raw.MatchString(line) {
				t.Errorf("%s:%d: a color outside web/css/tokens.css (use a token): %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// Pages take their styles from web/*.css (built into static/dist/), not
// <style> blocks: one place to look, cached, and themed by the tokens.
func TestNoStyleBlocksInTemplates(t *testing.T) {
	atRoot(t)
	files, _ := filepath.Glob("templates/*.html")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "<style") {
			t.Errorf("%s has a <style> block; put it in web/ (e.g. web/css/pages/)", f)
		}
	}
}

// cssFiles lists every stylesheet in web/, comments blanked out (newlines
// kept, so line numbers still match).
func cssFiles(t *testing.T) map[string]string {
	t.Helper()
	files, _ := filepath.Glob("web/*.css")
	more, _ := filepath.Glob("web/css/*.css")
	files = append(files, more...)
	more, _ = filepath.Glob("web/css/*/*.css")
	files = append(files, more...)
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)
	out := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.ToSlash(f)] = comment.ReplaceAllStringFunc(string(b), func(c string) string {
			return strings.Repeat("\n", strings.Count(c, "\n"))
		})
	}
	return out
}

// Transitions and animations take their durations from the motion tokens in
// web/css/tokens.css (--duration-*, --transition-*), so the app's pace is set
// in one place (docs/DESIGN.md#motion). animation-delay may be a raw offset:
// staggers are relative to a token, not a pace of their own.
func TestMotionUsesTokens(t *testing.T) {
	atRoot(t)
	// A declaration may run over several lines, up to its ";" or "}".
	decl := regexp.MustCompile(`(?m)^\s*(?:transition|animation)(?:-duration)?\s*:([^;}]*)`)
	raw := regexp.MustCompile(`(?:^|[\s,(])(?:\d*\.\d*[1-9]\d*|0*[1-9]\d*)m?s\b`) // 0s is fine: "at once"
	for f, src := range cssFiles(t) {
		if f == "web/css/tokens.css" {
			continue
		}
		for _, m := range decl.FindAllStringSubmatchIndex(src, -1) {
			if value := src[m[2]:m[3]]; raw.MatchString(value) {
				line := strings.Count(src[:m[0]], "\n") + 1
				t.Errorf("%s:%d: a raw duration (use var(--duration-*) or var(--transition-*) from tokens.css): %s", f, line, strings.Join(strings.Fields(src[m[0]:m[1]]), " "))
			}
		}
	}
}

// A stylesheet that moves things (keyframes, or a transform / translate /
// scale / rotate transition) says what happens under prefers-reduced-motion:
// movement goes, short fades may stay (docs/DESIGN.md#motion).
func TestReducedMotionCovered(t *testing.T) {
	atRoot(t)
	moves := regexp.MustCompile(`@keyframes|(?:transition|animation)\s*:[^;}]*\b(?:transform|translate|scale|rotate)\b`)
	for f, src := range cssFiles(t) {
		if moves.MatchString(src) && !strings.Contains(src, "prefers-reduced-motion") {
			t.Errorf("%s animates movement but has no @media (prefers-reduced-motion: reduce) block", f)
		}
	}
}
