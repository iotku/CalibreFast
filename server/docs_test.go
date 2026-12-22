package main

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// docsFiles are the repository's Markdown files (path from the root, text)
// and every source file's path, by name.
func docsFiles(t *testing.T) (docs map[string]string, sources map[string][]string) {
	t.Helper()
	docs, sources = map[string]string{}, map[string][]string{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(p)
		if d.IsDir() {
			if rel == "data" || rel == "pages" || rel == "TestData" || rel != "." && strings.HasPrefix(d.Name(), ".") && rel != ".github" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		sources[d.Name()] = append(sources[d.Name()], rel)
		if strings.HasSuffix(rel, ".md") {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			docs[rel] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if docs["README.md"] == "" {
		t.Fatal("README.md not found")
	}
	return docs, sources
}

// Every command-line option is in the README, for whoever runs a server.
func TestDocsListEveryFlag(t *testing.T) {
	docs, sources := docsFiles(t)
	option := regexp.MustCompile(`\bflag\.[A-Z]\w*\((?:&?[\w.]+, )?"([\w-]+)"`)
	seen := 0
	for _, paths := range sources {
		for _, p := range paths {
			if path.Dir(p) != "server" || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				continue
			}
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range option.FindAllStringSubmatch(string(b), -1) {
				seen++
				if !regexp.MustCompile("`-" + regexp.QuoteMeta(m[1]) + "[ `=]").MatchString(docs["README.md"]) {
					t.Errorf("README.md doesn't document -%s", m[1])
				}
			}
		}
	}
	if seen < 40 {
		t.Errorf("found only %d options in server/*.go: has the way they're declared changed?", seen)
	}
}

var (
	mdLink    = regexp.MustCompile(`\]\(([^)\s]+)\)|(?:src|href)="([^"]+)"`)
	mdHeading = regexp.MustCompile(`(?m)^#{1,6} +(.+?)\s*$`)
	mdCode    = regexp.MustCompile("`([^`\n]+)`")
	mdFence   = regexp.MustCompile("(?ms)^\\s*```.*?^\\s*```")
	testName  = regexp.MustCompile(`^(?:Test|Benchmark|Fuzz)[A-Z]\w+$`)
	srcName   = regexp.MustCompile(`^[\w./-]+\.(?:go|ts|css|html|sh|sql|service|socket)$`)
	slugDrop  = regexp.MustCompile(`[^\p{L}\p{N}\s_-]`)
)

// headingSlug is the anchor GitHub gives a heading.
func headingSlug(h string) string {
	h = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`).ReplaceAllString(h, "$1")
	return strings.ReplaceAll(slugDrop.ReplaceAllString(strings.ToLower(h), ""), " ", "-")
}

// Links between the documents lead somewhere, heading included.
func TestDocsLinks(t *testing.T) {
	docs, _ := docsFiles(t)
	anchors := map[string]map[string]bool{}
	for name, text := range docs {
		anchors[name] = map[string]bool{}
		for _, m := range mdHeading.FindAllStringSubmatch(mdFence.ReplaceAllString(text, ""), -1) {
			anchors[name][headingSlug(m[1])] = true
		}
	}
	for name, text := range docs {
		for _, m := range mdLink.FindAllStringSubmatch(mdFence.ReplaceAllString(text, ""), -1) {
			link := m[1] + m[2]
			if strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:") {
				continue
			}
			file, anchor, _ := strings.Cut(link, "#")
			target := name
			if file != "" {
				target = path.Join(path.Dir(name), file)
			}
			if _, err := os.Stat(target); err != nil {
				t.Errorf("%s links to %s, which doesn't exist", name, link)
			} else if a := anchors[target]; anchor != "" && a != nil && !a[anchor] {
				t.Errorf("%s links to %s: no such heading", name, link)
			}
		}
	}
}

// The tests and source files the documents name exist.
func TestDocsNamesExist(t *testing.T) {
	docs, sources := docsFiles(t)
	tests := map[string]bool{}
	fn := regexp.MustCompile(`(?m)^func ((?:Test|Benchmark|Fuzz)\w+)\(`)
	for name, paths := range sources {
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, p := range paths {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range fn.FindAllStringSubmatch(string(b), -1) {
				tests[m[1]] = true
			}
		}
	}
	for doc, text := range docs {
		for _, m := range mdCode.FindAllStringSubmatch(mdFence.ReplaceAllString(text, ""), -1) {
			name := m[1]
			switch {
			case testName.MatchString(name) && !tests[name]:
				t.Errorf("%s names %s, which doesn't exist", doc, name)
			case srcName.MatchString(name) && !strings.Contains(name, "NNN"): // flowNNNN.css: any number
				_, err := os.Stat(name)
				found := err == nil
				for _, p := range sources[path.Base(name)] {
					found = found || p == name || strings.HasSuffix(p, "/"+strings.TrimLeft(name, "./"))
				}
				if !found {
					t.Errorf("%s names %s, which doesn't exist", doc, name)
				}
			}
		}
	}
}
