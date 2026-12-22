package main

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Options from the environment: CF_<NAME>, between the command line and
// the config file; the one-off tasks never come from it.
func TestApplyOptionsEnv(t *testing.T) {
	newFlags := func() (*flag.FlagSet, *string, *string, *bool, *string) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		base := fs.String("basedir", "", "")
		port := fs.String("port", "8080", "")
		writes := fs.Bool("allow-writes", false, "")
		user := fs.String("create-user", "", "")
		fs.String("config", "", "")
		return fs, base, port, writes, user
	}
	conf := filepath.Join(t.TempDir(), "calibrefast.conf")
	if err := os.WriteFile(conf, []byte("basedir = /from/file\nport = 7070\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CF_BASEDIR", "/from/env")
	t.Setenv("CF_ALLOW_WRITES", "true")
	t.Setenv("CF_CREATE_USER", "mallory") // never from the environment
	t.Setenv("CF_PORT", "")               // empty: not set

	fs, base, port, writes, user := newFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyOptions(fs, conf); err != nil {
		t.Fatal(err)
	}
	if *base != "/from/env" || *port != "7070" || !*writes || *user != "" {
		t.Fatalf("got basedir=%q port=%q allow-writes=%v create-user=%q; want the env's basedir over the file's, the file's port, writes on, no user",
			*base, *port, *writes, *user)
	}

	// The command line wins over both; CF_CONFIG names the file.
	t.Setenv("CF_CONFIG", conf)
	fs, base, port, _, _ = newFlags()
	if err := fs.Parse([]string{"-basedir", "/from/flag"}); err != nil {
		t.Fatal(err)
	}
	if err := applyOptions(fs, ""); err != nil {
		t.Fatal(err)
	}
	if *base != "/from/flag" || *port != "7070" {
		t.Fatalf("got basedir=%q port=%q; want the flag's basedir and the file's port (via CF_CONFIG)", *base, *port)
	}

	// A bad value names the variable.
	t.Setenv("CF_ALLOW_WRITES", "maybe")
	fs, _, _, _, _ = newFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyOptions(fs, ""); err == nil || !strings.Contains(err.Error(), "CF_ALLOW_WRITES") {
		t.Fatalf("error %v, want one naming CF_ALLOW_WRITES", err)
	}
}

// No option's variable is one of the secrets' (CF_GOOGLE_BOOKS_KEY,
// CF_GITHUB_CLIENT_ID, …): a new flag mustn't take over one by its name.
func TestOptionEnvNamesDontClash(t *testing.T) {
	atRoot(t)
	src, err := os.ReadFile("server/main.go")
	if err != nil {
		t.Fatal(err)
	}
	flags := regexp.MustCompile(`flag\.(?:String|Bool|Int|Int64|Duration)(?:Var)?\((?:&\w+, )?"([a-z0-9-]+)"`).FindAllSubmatch(src, -1)
	if len(flags) < 20 {
		t.Fatalf("found %d flags in server/main.go; the pattern is out of date", len(flags))
	}
	secrets := map[string]bool{}
	files, _ := filepath.Glob("server/*.go")
	getenv := regexp.MustCompile(`Getenv\("(CF_[A-Z0-9_]+)"\)`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range getenv.FindAllSubmatch(b, -1) {
			secrets[string(m[1])] = true
		}
	}
	if !secrets["CF_GOOGLE_BOOKS_KEY"] {
		t.Fatal("CF_GOOGLE_BOOKS_KEY not found: the Getenv pattern is out of date")
	}
	for _, m := range flags {
		name := envName(string(m[1]))
		if secrets[name] || strings.HasSuffix(name, "_CLIENT_ID") || strings.HasSuffix(name, "_CLIENT_SECRET") {
			t.Errorf("-%s would be set by %s, which is a secret's variable", m[1], name)
		}
	}
}

// "-public false" would otherwise open the library and drop every option
// after it.
func TestStrayArgumentRefused(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	public := fs.Bool("public", false, "")
	if err := fs.Parse([]string{"-public", "false", "-no-lookups"}); err != nil {
		t.Fatal(err)
	}
	if err := applyOptions(fs, ""); err == nil || !strings.Contains(err.Error(), "false") {
		t.Errorf("-public false (public %v): %v, want refused", *public, err)
	}
}
