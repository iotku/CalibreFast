package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every notification kind is worded by web/notice-text.ts (the bell's menu
// and system notifications) and by notifications.html. A kind missing from
// noticeText fell to its default, which once said "Saved book added" for
// anything: a starred tag's books were announced as saved ones.
func TestNoticeTextKinds(t *testing.T) {
	atRoot(t)
	read := func(f string) string {
		t.Helper()
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	kinds := regexp.MustCompile(`(?m)^\s*notify\w+\s*=\s*"(\w+)"`).FindAllStringSubmatch(read("server/notifications.go"), -1)
	if len(kinds) < 5 {
		t.Fatalf("found only %d notification kinds in notifications.go", len(kinds))
	}
	ts, page := read("web/notice-text.ts"), read("templates/notifications.html")
	for _, k := range kinds {
		if !strings.Contains(ts, `case "`+k[1]+`":`) {
			t.Errorf("web/notice-text.ts: no case for %q", k[1])
		}
		if k[1] != notifyPlaceholderAdded && !strings.Contains(page, `eq .Kind "`+k[1]+`"`) { // the page's {{ else }}
			t.Errorf("templates/notifications.html: no branch for %q", k[1])
		}
	}
}
