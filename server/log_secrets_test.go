package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// secretWords: a log key, or a name in a logged value, made of one of these
// words may be a secret (docs/SECURITY.md: never log passwords, session
// tokens, sync keys, one-time links or OAuth codes).
var secretWords = map[string]bool{
	"token": true, "tokens": true, "password": true, "passwords": true, "passwd": true,
	"secret": true, "secrets": true, "code": true, "codes": true, "key": true, "keys": true,
	"cookie": true, "cookies": true, "otp": true, "credential": true, "credentials": true,
}

// logNameAllowed: whole names that contain such a word but aren't secrets.
var logNameAllowed = map[string]bool{
	"status_code": true, // an HTTP status
	"StatusCode":  true,
}

// slogLevelCall: the slog functions that log a line (msg, then key-value
// pairs), with or without a context.
var slogLevelCall = regexp.MustCompile(`^(Debug|Info|Warn|Error)(Context)?$|^Log(Attrs)?$`)

// slogAttrCall: slog's attribute constructors (key, value).
var slogAttrCall = regexp.MustCompile(`^(String|Int|Int64|Uint64|Float64|Bool|Time|Duration|Any|Group)$`)

// nameWords splits a name into lower-case words: "syncKey" and "sync_key"
// are both sync, key.
func nameWords(name string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(name)
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && i > 0 && (unicode.IsLower(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return words
}

// secretName: name looks like it holds a secret.
func secretName(name string) bool {
	if logNameAllowed[name] {
		return false
	}
	for _, w := range nameWords(name) {
		if secretWords[w] {
			return true
		}
	}
	return false
}

// logCallSecrets lists the keys and the names in the values of the log
// calls in src that look like secrets ("file.go:12: key \"token\"").
func logCallSecrets(t *testing.T, fset *token.FileSet, file *ast.File) []string {
	t.Helper()
	var found []string
	report := func(n ast.Node, what string) {
		p := fset.Position(n.Pos())
		found = append(found, filepath.Base(p.Filename)+":"+strconv.Itoa(p.Line)+": "+what)
	}
	// checkValue reports the names a logged value is made of.
	checkValue := func(e ast.Expr) {
		ast.Inspect(e, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				// An Attr inside the call is checked on its own, below.
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "slog" && slogAttrCall.MatchString(sel.Sel.Name) {
						return false
					}
				}
			case *ast.Ident:
				if secretName(x.Name) {
					report(x, "value "+x.Name)
				}
			}
			return true
		})
	}
	// checkPairs checks key-value arguments: a string literal in a key's
	// place is a key; anything else is a value (or an Attr).
	checkPairs := func(args []ast.Expr) {
		for _, a := range args {
			if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				k, _ := strconv.Unquote(lit.Value)
				if secretName(k) {
					report(lit, "key "+strconv.Quote(k))
				}
				continue
			}
			checkValue(a)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var pkg, fn string
		switch f := call.Fun.(type) {
		case *ast.SelectorExpr:
			if id, ok := f.X.(*ast.Ident); ok {
				pkg, fn = id.Name, f.Sel.Name
			}
		case *ast.Ident:
			fn = f.Name
		}
		args := call.Args
		switch {
		case pkg == "slog" && slogLevelCall.MatchString(fn):
			// [ctx,] [level,] msg, args...
			skip := 1
			if strings.HasSuffix(fn, "Context") {
				skip = 2
			}
			if strings.HasPrefix(fn, "Log") {
				skip = 3
			}
			if len(args) > skip {
				checkPairs(args[skip:])
			}
		case pkg == "slog" && slogAttrCall.MatchString(fn):
			checkPairs(args)
		case pkg == "" && fn == "fatal":
			if len(args) > 1 {
				checkPairs(args[1:])
			}
		case pkg == "log" && strings.HasPrefix(fn, "Print") || pkg == "log" && strings.HasPrefix(fn, "Fatal"):
			for _, a := range args {
				if _, lit := a.(*ast.BasicLit); !lit {
					checkValue(a)
				}
			}
		}
		return true
	})
	return found
}

// No log call in the server passes a value, or uses a key, named like a
// secret: passwords, session tokens, sync keys, one-time links, OAuth
// codes never go into the log (logging.go, docs/SECURITY.md).
func TestNoSecretsInLogCalls(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files: %v", err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range logCallSecrets(t, fset, f) {
			t.Errorf("%s: may log a secret; log something that identifies it instead (a user, an id)", hit)
		}
	}
}

// The check itself finds what it should, and lets through what it should.
func TestLogSecretsCheck(t *testing.T) {
	src := `package main
func f() {
	slog.Info("signed in", "user", u.Username, "token", tok)        // key
	slog.InfoContext(ctx, "sync", "user", name, "k", u.SyncKey)    // value
	slog.Error("oauth", slog.String("state", oauthCode))           // attr value
	fatal("config", "password", pw)                                // fatal's key
	log.Printf("link %s", oneTimeToken)                            // old-style value
	slog.Info("engine", "status_code", res.StatusCode, "err", err) // fine
	slog.Info("comic", "book", ref, "format", format)              // fine
}`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := logCallSecrets(t, fset, f)
	want := []string{`x.go:3: key "token"`, `x.go:4: value SyncKey`, `x.go:5: value oauthCode`, `x.go:6: key "password"`, `x.go:7: value oneTimeToken`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("found\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for name, want := range map[string]bool{"syncKey": true, "sync_key": true, "APIKey": true, "status_code": false, "keep": false, "monkey": false, "uuid": false} {
		if secretName(name) != want {
			t.Errorf("secretName(%q) = %v", name, !want)
		}
	}
}
