package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"

	calibrefast "github.com/iotku/CalibreFast"
	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// The page templates and browser assets are built into the binary
// (calibrefast.FS, at the repository root), or read once at startup from
// -assets-dir. Browser assets are held in memory and gzipped once at startup. Browsers may
// cache them forever, because their URLs change whenever their content does:
//
//   - static/dist/: our scripts and styles, made by `go generate`
//     (tools/jsbuild). File names carry a content hash; templates get the
//     current one via {{ asset "name" }}.
//   - static/vendor/<package>@<version>/: third-party libraries, the files
//     as published on npm. Templates and web/ link them by path.

const (
	distDir   = "static/dist"
	vendorDir = "static/vendor"
)

type builtAsset struct {
	body, gz    []byte // gz is nil when compressing doesn't help
	contentType string
}

var (
	assetFiles = map[string]*builtAsset{} // by URL path
	assetNames = map[string]string{}      // dist manifest: asset name -> file name
)

func init() {
	if err := useUI(calibrefast.FS); err != nil {
		panic(fmt.Sprintf("embedded assets: %v (if static/dist/ is missing, run `go generate ./...` and build again)", err))
	}
}

// assetsDir is -assets-dir: a folder with templates/ and static/ (the
// repository root) to read them from instead of the binary's own copy, so
// edits and `go generate` output show after a restart, without a rebuild.
var assetsDir string

// useUI loads the page templates and the browser assets from fsys, which
// has templates/ and static/ at its root: calibrefast.FS, or the folder
// -assets-dir names. It replaces what was loaded before, so it runs only
// before the server takes requests.
func useUI(fsys fs.FS) error {
	t, err := parseTemplates(fsys)
	if err != nil {
		return err
	}
	assetFiles = map[string]*builtAsset{}
	assetNames = map[string]string{}
	if err := loadAssets(fsys, distDir); err != nil {
		return err
	}
	if err := loadVendor(fsys, vendorDir); err != nil {
		return err
	}
	if err := loadVendor(fsys, iconDir); err != nil {
		return err
	}
	templates = t
	return nil
}

// useAssetsDir switches to -assets-dir, if it's set.
func useAssetsDir() error {
	if assetsDir == "" {
		return nil
	}
	if err := useUI(os.DirFS(assetsDir)); err != nil {
		return fmt.Errorf("-assets-dir %s: %w (it should be the repository root, with templates/ and static/)", assetsDir, err)
	}
	slog.Info("assets-dir: templates and static files from", "assets_dir", logsafe.Text(assetsDir))
	return nil
}

func loadAssets(fsys fs.FS, dir string) error {
	m, err := fs.ReadFile(fsys, path.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(m, &assetNames); err != nil {
		return fmt.Errorf("%s/manifest.json: %w", dir, err)
	}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "manifest.json" {
			continue
		}
		body, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		addAsset("/"+dir+"/"+e.Name(), body)
	}
	for name, file := range assetNames {
		if assetFiles["/"+dir+"/"+file] == nil {
			return fmt.Errorf("%s/manifest.json: %s -> %s is missing", dir, name, file)
		}
	}
	return nil
}

// loadVendor loads every file under dir (static/vendor), at its path.
func loadVendor(fsys fs.FS, dir string) error {
	return fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		addAsset("/"+p, body)
		return nil
	})
}

// addAsset holds body for serving at urlPath, gzipped when that's smaller.
func addAsset(urlPath string, body []byte) {
	ext := path.Ext(urlPath)
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		ct = "text/plain; charset=utf-8" // LICENSE files
		if ext == ".map" {
			ct = "application/json"
		}
	}
	a := &builtAsset{body: body, contentType: ct}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = zw.Write(body)
	_ = zw.Close()
	if buf.Len() < len(body) {
		a.gz = buf.Bytes()
	}
	assetFiles[urlPath] = a
}

// assetURL is the template function asset: the URL of a built asset by its
// name ("app-htmx.js", "style.css"). tools/jsbuild builds whatever names
// the templates use.
func assetURL(name string) (string, error) {
	file, ok := assetNames[name]
	if !ok {
		return "", fmt.Errorf("asset %q isn't built; run `go generate ./...` in the repository root", name)
	}
	return "/" + distDir + "/" + file, nil
}

// serveAsset serves /static/dist/, /static/vendor/ and /static/icons/: cached for a year
// (the URL changes with the content), gzipped when the browser accepts it.
func serveAsset(w http.ResponseWriter, r *http.Request) {
	a := assetFiles[r.URL.Path]
	if a == nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.contentType)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Vary", "Accept-Encoding")
	body := a.body
	if a.gz != nil && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		body = a.gz
	}
	h.Set("Content-Length", fmt.Sprint(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// acceptsGzip reports whether Accept-Encoding allows gzip (not "gzip;q=0").
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.TrimSpace(coding) != "gzip" {
			continue
		}
		q := strings.ReplaceAll(params, " ", "")
		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}
	return false
}
