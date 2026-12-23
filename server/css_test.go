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
// web/css/scales.css (--duration-*, --transition-*), so the app's pace is set
// in one place (docs/DESIGN.md#motion). animation-delay may be a raw offset:
// staggers are relative to a token, not a pace of their own.
func TestMotionUsesTokens(t *testing.T) {
	atRoot(t)
	// A declaration may run over several lines, up to its ";" or "}".
	decl := regexp.MustCompile(`(?m)^\s*(?:transition|animation)(?:-duration)?\s*:([^;}]*)`)
	raw := regexp.MustCompile(`(?:^|[\s,(])(?:\d*\.\d*[1-9]\d*|0*[1-9]\d*)m?s\b`) // 0s is fine: "at once"
	for f, src := range cssFiles(t) {
		if scaleFiles[f] {
			continue
		}
		for _, m := range decl.FindAllStringSubmatchIndex(src, -1) {
			if value := src[m[2]:m[3]]; raw.MatchString(value) {
				line := strings.Count(src[:m[0]], "\n") + 1
				t.Errorf("%s:%d: a raw duration (use var(--duration-*) or var(--transition-*) from scales.css): %s", f, line, strings.Join(strings.Fields(src[m[0]:m[1]]), " "))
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

// :has() rules that make a browser check every book on the page again
// (docs/FIRETV.md, "Speed"): on any move of the focus or pointer, when it
// looks for a :focus or :hover, and on any card drawn, when it's on the page
// itself and styles something inside it.
func TestNoPageWideHas(t *testing.T) {
	atRoot(t)
	state := regexp.MustCompile(`:has\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*?:(?:focus|hover|active)`)
	page := regexp.MustCompile(`(?m)(?:^|[\s,])(?:html|body|:root):has\((?:[^()]|\([^()]*\))*\)[ >+~]+[^\s{,]`)
	for f, src := range cssFiles(t) {
		for _, bad := range []*regexp.Regexp{state, page} {
			for _, m := range bad.FindAllStringIndex(src, -1) {
				t.Errorf("%s:%d: slow on every page of books (use :focus-within, a sibling, or a class): %s", f, strings.Count(src[:m[0]], "\n")+1, strings.TrimSpace(src[m[0]:m[1]]))
			}
		}
	}
}

// The files that define the scales; the tests below check every other one.
var scaleFiles = map[string]bool{"web/css/scales.css": true, "web/css/tokens.css": true}

// declarations returns each declaration of the given properties in src (a
// regexp alternation), possibly over several lines, with its line number.
func declarations(src, props string) (values []string, lines []int) {
	decl := regexp.MustCompile(`(?m)(?:^|[{;])\s*(?:` + props + `)\s*:([^;}]*)`)
	for _, m := range decl.FindAllStringSubmatchIndex(src, -1) {
		values = append(values, strings.Join(strings.Fields(src[m[2]:m[3]]), " "))
		lines = append(lines, strings.Count(src[:m[2]], "\n")+1)
	}
	return values, lines
}

// Stacking is decided in one place: layers above the page are the --z-*
// tokens in web/css/scales.css, in order. Inside a component, small raw
// values (up to 10) are fine. The reader keeps its own --z-reader-* layers.
func TestZIndexUsesLayers(t *testing.T) {
	atRoot(t)
	big := regexp.MustCompile(`^-?(?:1[1-9]|[2-9]\d|\d{3,})$`)
	for f, src := range cssFiles(t) {
		if scaleFiles[f] {
			continue
		}
		values, lines := declarations(src, "z-index")
		for i, v := range values {
			if big.MatchString(v) {
				t.Errorf("%s:%d: z-index %s (use a --z-* layer from scales.css)", f, lines[i], v)
			}
		}
	}
}

// Corners come from the --radius-* scale; 0, 50% (a circle) and inherit are
// the only raw values.
func TestRadiusUsesTokens(t *testing.T) {
	atRoot(t)
	ok := regexp.MustCompile(`^(?:0|50%|inherit|var\(--radius-[a-z]+\))$`)
	for f, src := range cssFiles(t) {
		if scaleFiles[f] {
			continue
		}
		values, lines := declarations(src, `border(?:-[a-z]+)*-radius`)
		for i, v := range values {
			for _, part := range strings.Fields(strings.ReplaceAll(v, "/", " ")) {
				if !ok.MatchString(part) {
					t.Errorf("%s:%d: border-radius %s (use a --radius-* token)", f, lines[i], v)
					break
				}
			}
		}
	}
}

// Media queries use the breakpoints listed in scales.css; a min-width may
// take the next pixel to pair with a max-width.
func TestBreakpointsOnScale(t *testing.T) {
	atRoot(t)
	width := regexp.MustCompile(`\((?:min|max)-width:\s*(\d+)px\)`)
	allowed := map[string]bool{"480": true, "481": true, "640": true, "641": true, "768": true, "769": true, "900": true, "901": true, "1200": true, "1201": true}
	for f, src := range cssFiles(t) {
		for _, m := range width.FindAllStringSubmatchIndex(src, -1) {
			if px := src[m[2]:m[3]]; !allowed[px] {
				line := strings.Count(src[:m[0]], "\n") + 1
				t.Errorf("%s:%d: breakpoint %spx is off the scale (480, 640, 768, 900, 1200)", f, line, px)
			}
		}
	}
}

// Text sizes come from the --font-size-* scale, or are em/% relative to
// their parent. A cover placeholder's text sizes with its card (cqi).
func TestFontSizeUsesTokens(t *testing.T) {
	atRoot(t)
	ok := regexp.MustCompile(`^(?:var\(--font-size-[a-z0-9]+\)|inherit|[\d.]+(?:em|%)|clamp\([^)]*cqi[^)]*\)|calc\(var\(--[a-z-]+\) \* var\(--[a-z-]+\)\))(?: !important)?$`)
	for f, src := range cssFiles(t) {
		if scaleFiles[f] {
			continue
		}
		values, lines := declarations(src, "font-size")
		for i, v := range values {
			if !ok.MatchString(v) {
				t.Errorf("%s:%d: font-size %s (use a --font-size-* token, or em)", f, lines[i], v)
			}
		}
	}
}

// Every var(--x) a stylesheet uses without a fallback is defined in what its
// page loads: the entry's own @imports, plus style.css for the entries that
// load after it. (The reader once used the app's motion tokens without
// importing them, and its transitions quietly stopped.) Properties that
// scripts or templates set (--drag-over, --cover-hue, …) count as defined.
func TestCSSVarsDefined(t *testing.T) {
	atRoot(t)
	files := cssFiles(t)
	importRe := regexp.MustCompile(`@import\s+"([^"]+)"`)
	defRe := regexp.MustCompile(`(--[\w-]+)\s*:`)
	useRe := regexp.MustCompile(`var\((--[\w-]+)\s*([,)])`)
	var closure func(f string, seen map[string]bool)
	closure = func(f string, seen map[string]bool) {
		if seen[f] {
			return
		}
		seen[f] = true
		for _, m := range importRe.FindAllStringSubmatch(files[f], -1) {
			closure(filepath.ToSlash(filepath.Join(filepath.Dir(f), m[1])), seen)
		}
	}
	var scripts strings.Builder
	for _, pattern := range []string{"web/*.ts", "templates/*.html"} {
		names, _ := filepath.Glob(pattern)
		for _, n := range names {
			b, err := os.ReadFile(n)
			if err != nil {
				t.Fatal(err)
			}
			scripts.Write(b)
		}
	}
	setElsewhere := scripts.String()
	standalone := map[string]bool{"web/style.css": true, "web/auth.css": true, "web/reader.css": true}
	entries, _ := filepath.Glob("web/*.css")
	for _, entry := range entries {
		entry = filepath.ToSlash(entry)
		seen := map[string]bool{}
		closure(entry, seen)
		if !standalone[entry] {
			closure("web/style.css", seen)
		}
		defined := map[string]bool{}
		for f := range seen {
			for _, m := range defRe.FindAllStringSubmatch(files[f], -1) {
				defined[m[1]] = true
			}
		}
		for f := range seen {
			if f == "web/style.css" && entry != f {
				continue
			}
			for _, m := range useRe.FindAllStringSubmatchIndex(files[f], -1) {
				name, end := files[f][m[2]:m[3]], files[f][m[4]:m[5]]
				if end == "," || defined[name] || strings.Contains(setElsewhere, name) {
					continue
				}
				line := strings.Count(files[f][:m[0]], "\n") + 1
				t.Errorf("%s:%d: var(%s) is not defined for %s", f, line, name, entry)
			}
		}
	}
}

// Selectors Level 4 forbids nesting :has() inside :has() (even via :not()):
// browsers drop the entire rule silently, while bundlers pass it through.
func TestNoNestedHas(t *testing.T) {
	atRoot(t)
	for f, src := range cssFiles(t) {
		hasDepth := 0
		var hasStack []int
		parenDepth := 0
		for i := 0; i < len(src); i++ {
			if strings.HasPrefix(src[i:], ":has(") {
				if hasDepth > 0 {
					line := strings.Count(src[:i], "\n") + 1
					t.Errorf("%s:%d: nested :has() is invalid CSS and silently ignored by browsers", f, line)
				}
				parenDepth++
				hasStack = append(hasStack, parenDepth)
				hasDepth++
				i += len(":has(") - 1
				continue
			}
			switch src[i] {
			case '(':
				parenDepth++
			case ')':
				if len(hasStack) > 0 && hasStack[len(hasStack)-1] == parenDepth {
					hasStack = hasStack[:len(hasStack)-1]
					hasDepth--
				}
				if parenDepth > 0 {
					parenDepth--
				}
			}
		}
	}
}
