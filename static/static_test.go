//
// static_test.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the MIT license.
//

package static

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

func do(h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// =============================================================================
// Ported unit contracts
// =============================================================================

// TestIsRawRequest raw/SPA 回落判定契约：X-No-Fallback 头、?x-no-fallback、
// Accept 不含 text/html（含无 Accept 的 curl/组件 loader）→ raw 原样资源；
// 浏览器页面导航（Accept: text/html、无上述标记）→ 非 raw，由 SPA 壳接管。
func TestIsRawRequest(t *testing.T) {
	cases := []struct {
		name string
		url  string
		hdr  map[string]string
		want bool
	}{
		{"no accept header (curl/loader)", "/x.html", nil, true},
		{"star accept (fetch default)", "/x.html", map[string]string{"Accept": "*/*"}, true},
		{"json accept", "/x.html", map[string]string{"Accept": "application/json"}, true},
		{"x-no-fallback header", "/x.html", map[string]string{"Accept": "text/html", "X-No-Fallback": "1"}, true},
		{"x-no-fallback query", "/x.html?x-no-fallback=1", map[string]string{"Accept": "text/html"}, true},
		{"browser navigation", "/x.html?id=3", map[string]string{"Accept": browserAccept}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", c.url, nil)
			for k, v := range c.hdr {
				r.Header.Set(k, v)
			}
			if got := IsRawRequest(r); got != c.want {
				t.Errorf("IsRawRequest(%q, %v) = %v, want %v", c.url, c.hdr, got, c.want)
			}
		})
	}
}

// TestGitRepoInfo 仓库探测与分支解析：.git 为目录 → 仓库成立；HEAD 为
// "ref: refs/heads/<name>" 时给出分支名；detached HEAD / HEAD 缺失 / .git
// 为文件（worktree/submodule 形态）→ 分支为空或不识别为仓库；
// buildItemTree 输出同字段（目录列表 JSON 形态）。
func TestGitRepoInfo(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("repo/.git/HEAD", "ref: refs/heads/feature/x\n")
	write("det/.git/HEAD", "0123456789abcdef0123456789abcdef01234567\n")
	write("nohead/.git/config", "")
	write("plain/a.txt", "x")
	write("wt/.git", "gitdir: /elsewhere\n")

	fsys := os.DirFS(root)
	cases := []struct {
		path   string
		repo   bool
		branch string
	}{
		{"repo", true, "feature/x"},
		{"det", true, ""},
		{"nohead", true, ""},
		{"plain", false, ""},
		{"wt", false, ""},
	}
	for _, c := range cases {
		repo, branch := gitRepoInfo(fsys, c.path)
		if repo != c.repo || branch != c.branch {
			t.Errorf("gitRepoInfo(%q) = (%v, %q), want (%v, %q)", c.path, repo, branch, c.repo, c.branch)
		}
	}

	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := buildItemTree(fsys, ".", info, 1)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range entry.Items {
		if it.Name != "repo" {
			continue
		}
		found = true
		if !it.IsRepo || it.Branch != "feature/x" {
			t.Errorf("listing repo: is_repo=%v branch=%q, want true/feature/x", it.IsRepo, it.Branch)
		}
	}
	if !found {
		t.Fatal("listing: repo entry not found")
	}
}

// TestZeroMtimeETagIsContentAddressed go:embed 文件 mtime 恒为零：etag 必须是
// 内容哈希——同尺寸不同内容要给出不同 etag（否则 304 假命中发旧内容），
// 相同内容跨 FS 一致。
func TestZeroMtimeETagIsContentAddressed(t *testing.T) {
	a := fstest.MapFS{"app.js": &fstest.MapFile{Data: []byte("aaaa")}}
	b := fstest.MapFS{"app.js": &fstest.MapFile{Data: []byte("bbbb")}}
	info, err := a.Stat("app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().IsZero() {
		t.Fatalf("fixture mtime should be zero, got %v", info.ModTime())
	}
	ea := NewHandler(a).(*Handler).etag("app.js", info)
	eb := NewHandler(b).(*Handler).etag("app.js", info)
	if ea == eb {
		t.Fatalf("same-size different content share etag %q", ea)
	}
	h := NewHandler(a).(*Handler)
	first := h.etag("app.js", info)
	if got := h.etag("app.js", info); got != first || got != ea {
		t.Fatalf("etag unstable across calls: %q vs %q", got, ea)
	}
	if legacy := generateETag(info.Size(), info.ModTime()); ea == legacy {
		t.Fatalf("etag %q fell back to size+mtime", ea)
	}
	// 外部注入表优先。
	injected := NewHandler(a, WithETagCache(map[string]string{"app.js": `"injected"`})).(*Handler)
	if got := injected.etag("app.js", info); got != `"injected"` {
		t.Fatalf("ETagCache ignored: %q", got)
	}
}

// TestSetCacheHeadersZeroMtime 零 mtime 不输出 Last-Modified（零值时间会让
// CDN/代理误判）；非零 mtime 照常输出。
func TestSetCacheHeadersZeroMtime(t *testing.T) {
	w := httptest.NewRecorder()
	setCacheHeaders(w, `"x"`, time.Time{}, "public, max-age=0, must-revalidate")
	if got := w.Header().Get("Last-Modified"); got != "" {
		t.Errorf("zero mtime wrote Last-Modified %q", got)
	}
	if got := w.Header().Get("ETag"); got != `"x"` {
		t.Errorf("ETag = %q", got)
	}

	mod := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	w = httptest.NewRecorder()
	setCacheHeaders(w, `"y"`, mod, "no-cache")
	if got := w.Header().Get("Last-Modified"); got != mod.Format(http.TimeFormat) {
		t.Errorf("Last-Modified = %q, want %q", got, mod.Format(http.TimeFormat))
	}
}

// TestSpaETagIsContentHash SPA 壳（含 attrsFn 模板渲染）一律内容寻址 etag；
// 内存内容没有真实 mtime，modTime 保持零值（不输出 Last-Modified）。
func TestSpaETagIsContentHash(t *testing.T) {
	mk := func(scoped string) *spaFile {
		s := &spaFile{
			name:    "root.html",
			content: []byte("<i>{{.scoped}}</i>"),
			attrsFn: func() map[string]any { return map[string]any{"scoped": scoped} },
		}
		resolveSPALazy(s)
		return s
	}
	a := mk("/page")
	if want := fmt.Sprintf(`"%x"`, sha1.Sum(a.content)); a.etag != want {
		t.Fatalf("lazy spa etag = %q, want content hash %q", a.etag, want)
	}
	if mk("/other").etag == a.etag {
		t.Error("different rendered content must not share etag")
	}
	if mk("/page").etag != a.etag {
		t.Error("same rendered content must give stable etag")
	}
	if !a.modTime.IsZero() {
		t.Errorf("lazy resolve must not invent mtime, got %v", a.modTime)
	}

	spa, err := resolveSPA(nil, &spaConfig{name: "root.html", content: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	if !spa.modTime.IsZero() {
		t.Errorf("in-memory spa content must have zero mtime, got %v", spa.modTime)
	}
	if want := fmt.Sprintf(`"%x"`, sha1.Sum([]byte("x"))); spa.etag != want {
		t.Errorf("spa etag = %q, want %q", spa.etag, want)
	}
}

// TestDefaultCacheControl 只读静态 handler 默认可被共享缓存存 10 分钟，过期回源校验。
func TestDefaultCacheControl(t *testing.T) {
	h := NewHandler(fstest.MapFS{}).(*Handler)
	if h.cacheControl != "public, max-age=600, must-revalidate" {
		t.Errorf("default Cache-Control = %q", h.cacheControl)
	}
	if got := NewHandler(fstest.MapFS{}, WithCacheControl("no-store")).(*Handler).cacheControl; got != "no-store" {
		t.Errorf("WithCacheControl = %q", got)
	}
}

func TestCacheControlFunc(t *testing.T) {
	const immutable = "public, max-age=31536000, immutable"
	policy := func(r *http.Request) string {
		if !IsRawRequest(r) {
			return "no-cache"
		}
		if r.URL.Query().Get("__v") == "v1" {
			return immutable
		}
		return ""
	}
	h := NewHandler(
		siteFS(),
		WithCacheControl("no-store"),
		WithCacheControlFunc(policy),
		WithSPA("root.html", []byte("shell"), nil),
		WithSPACacheControl("no-cache"),
	)

	versioned := do(h, http.MethodGet, "/assets/app.js?__v=v1", nil)
	if got := versioned.Header().Get("Cache-Control"); got != immutable {
		t.Fatalf("versioned Cache-Control = %q", got)
	}
	etag := versioned.Header().Get("ETag")
	if etag == "" {
		t.Fatal("versioned response missing ETag")
	}

	head := do(h, http.MethodHead, "/assets/app.js?__v=v1", nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Cache-Control") != immutable {
		t.Errorf("versioned HEAD = %d body=%d Cache-Control=%q", head.Code, head.Body.Len(), head.Header().Get("Cache-Control"))
	}

	revalidated := do(h, http.MethodGet, "/assets/app.js?__v=v1", map[string]string{"If-None-Match": etag})
	if revalidated.Code != http.StatusNotModified {
		t.Fatalf("versioned revalidation = %d, want 304", revalidated.Code)
	}
	if got := revalidated.Header().Get("Cache-Control"); got != immutable {
		t.Errorf("304 Cache-Control = %q", got)
	}
	if got := revalidated.Header().Get("ETag"); got != etag {
		t.Errorf("304 ETag = %q, want %q", got, etag)
	}

	if got := do(h, http.MethodGet, "/assets/app.js?__v=old", nil).Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("empty policy result must use fallback, got %q", got)
	}

	shell := do(h, http.MethodGet, "/missing?__v=v1", map[string]string{"Accept": browserAccept})
	if shell.Code != http.StatusOK || shell.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("SPA = %d Cache-Control=%q", shell.Code, shell.Header().Get("Cache-Control"))
	}
	shell304 := do(h, http.MethodGet, "/missing?__v=v1", map[string]string{
		"Accept": browserAccept, "If-None-Match": shell.Header().Get("ETag"),
	})
	if shell304.Code != http.StatusNotModified || shell304.Header().Get("Cache-Control") != "no-cache" || shell304.Header().Get("ETag") == "" {
		t.Errorf("SPA 304 = %d headers=%v", shell304.Code, shell304.Header())
	}
	rawDir := do(h, http.MethodGet, "/assets?__v=v1", nil)
	if rawDir.Code != http.StatusOK || rawDir.Body.String() != "shell" || rawDir.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("raw directory SPA = %d body=%q Cache-Control=%q", rawDir.Code, rawDir.Body.String(), rawDir.Header().Get("Cache-Control"))
	}
}

// TestNotModifiedZeroMtime 零 mtime 下 If-Modified-Since 不得恒 304；
// If-None-Match 仍照常命中。
func TestNotModifiedZeroMtime(t *testing.T) {
	r := httptest.NewRequest("GET", "/app.js", nil)
	r.Header.Set("If-Modified-Since", "Sun, 13 Dec 2026 10:00:00 GMT")
	if notModified(r, `"x"`, time.Time{}) {
		t.Error("zero mtime + IMS must not be treated as not modified")
	}

	r = httptest.NewRequest("GET", "/app.js", nil)
	r.Header.Set("If-None-Match", `"x"`)
	if !notModified(r, `"x"`, time.Time{}) {
		t.Error("If-None-Match hit must be not modified")
	}

	old := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	r = httptest.NewRequest("GET", "/app.js", nil)
	r.Header.Set("If-Modified-Since", old.Add(time.Hour).Format(http.TimeFormat))
	if !notModified(r, `"x"`, old) {
		t.Error("older file + newer IMS must be not modified")
	}
}

// =============================================================================
// HTTP behaviour
// =============================================================================

func siteFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":     &fstest.MapFile{Data: []byte("<h1>home</h1>"), Mode: 0o644, ModTime: time.Unix(1000, 0)},
		"assets/app.js":  &fstest.MapFile{Data: []byte("console.log('hi')\n"), Mode: 0o644, ModTime: time.Unix(2000, 0)},
		"assets/app.css": &fstest.MapFile{Data: []byte("body{margin:0}"), Mode: 0o644, ModTime: time.Unix(2000, 0)},
		"docs/guide.md":  &fstest.MapFile{Data: []byte("# guide\n"), Mode: 0o644, ModTime: time.Unix(3000, 0)},
		".hidden/secret": &fstest.MapFile{Data: []byte("s"), Mode: 0o644, ModTime: time.Unix(3000, 0)},
		"repo/.git/HEAD": &fstest.MapFile{Data: []byte("ref: refs/heads/main\n"), Mode: 0o644, ModTime: time.Unix(3000, 0)},
	}
}

func TestHandlerFile(t *testing.T) {
	h := NewHandler(siteFS())

	w := do(h, "GET", "/assets/app.js", nil)
	if w.Code != http.StatusOK || w.Body.String() != "console.log('hi')\n" {
		t.Fatalf("GET = %d %q", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("Content-Type = %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "public, max-age=600, must-revalidate" {
		t.Errorf("Cache-Control = %q", cc)
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	if lm := w.Header().Get("Last-Modified"); lm == "" {
		t.Error("missing Last-Modified for a file with mtime")
	}

	// HEAD: same headers, no body.
	head := do(h, "HEAD", "/assets/app.js", nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("HEAD = %d body=%d", head.Code, head.Body.Len())
	}
	if head.Header().Get("ETag") != etag {
		t.Errorf("HEAD ETag = %q, want %q", head.Header().Get("ETag"), etag)
	}

	// Conditional revalidation.
	if got := do(h, "GET", "/assets/app.js", map[string]string{"If-None-Match": etag}); got.Code != http.StatusNotModified {
		t.Errorf("If-None-Match = %d, want 304", got.Code)
	}
	if got := do(h, "GET", "/assets/app.js", map[string]string{"If-None-Match": `"other"`}); got.Code != http.StatusOK {
		t.Errorf("If-None-Match miss = %d, want 200", got.Code)
	}

	// Range.
	rng := do(h, "GET", "/assets/app.js", map[string]string{"Range": "bytes=0-3"})
	if rng.Code != http.StatusPartialContent || rng.Body.String() != "cons" {
		t.Errorf("Range = %d %q", rng.Code, rng.Body.String())
	}

	// Trailing slash on a file is not a different resource.
	if got := do(h, "GET", "/assets/app.js/", nil); got.Code != http.StatusOK {
		t.Errorf("trailing slash = %d, want 200", got.Code)
	}

	if got := do(h, "GET", "/nope.js", nil); got.Code != http.StatusNotFound {
		t.Errorf("missing file = %d, want 404", got.Code)
	}
}

func TestHandlerETagCacheAndZeroMtime(t *testing.T) {
	embedLike := fstest.MapFS{
		"a.js": &fstest.MapFile{Data: []byte("aaaa")},
		"b.js": &fstest.MapFile{Data: []byte("bbbb")},
	}
	h := NewHandler(embedLike)
	ea := do(h, "GET", "/a.js", nil).Header().Get("ETag")
	eb := do(h, "GET", "/b.js", nil).Header().Get("ETag")
	if ea == "" || ea == eb {
		t.Fatalf("zero-mtime etags must be content addressed: %q vs %q", ea, eb)
	}
	if lm := do(h, "GET", "/a.js", nil).Header().Get("Last-Modified"); lm != "" {
		t.Errorf("zero mtime wrote Last-Modified %q", lm)
	}

	injected := NewHandler(embedLike, WithETagCache(map[string]string{"a.js": `"v1"`}))
	w := do(injected, "GET", "/a.js", nil)
	if w.Header().Get("ETag") != `"v1"` {
		t.Errorf("injected ETag = %q", w.Header().Get("ETag"))
	}
	if got := do(injected, "GET", "/a.js", map[string]string{"If-None-Match": `"v1"`}); got.Code != http.StatusNotModified {
		t.Errorf("injected ETag revalidation = %d, want 304", got.Code)
	}
}

func TestHandlerSPA(t *testing.T) {
	shell := func() map[string]any { return map[string]any{"scoped": "/app"} }
	h := NewHandler(siteFS(), WithSPA("root.html", []byte("<i>{{.scoped}}</i>"), shell))

	// Browser navigation to a missing path → rendered shell.
	w := do(h, "GET", "/page/1", map[string]string{"Accept": browserAccept})
	if w.Code != http.StatusOK || w.Body.String() != "<i>/app</i>" {
		t.Fatalf("navigation = %d %q", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("shell Content-Type = %q", ct)
	}
	// Raw clients still get the real answer.
	if got := do(h, "GET", "/page/1", nil); got.Code != http.StatusNotFound {
		t.Errorf("raw missing = %d, want 404", got.Code)
	}
	if got := do(h, "GET", "/page/1", map[string]string{"Accept": browserAccept, "X-No-Fallback": "1"}); got.Code != http.StatusNotFound {
		t.Errorf("X-No-Fallback = %d, want 404", got.Code)
	}
	if got := do(h, "GET", "/page/1?x-no-fallback=1", map[string]string{"Accept": browserAccept}); got.Code != http.StatusNotFound {
		t.Errorf("?x-no-fallback = %d, want 404", got.Code)
	}
	// A real file wins over the shell even for navigation.
	if got := do(h, "GET", "/assets/app.js", map[string]string{"Accept": browserAccept}); got.Body.String() != "console.log('hi')\n" {
		t.Errorf("file under navigation = %q", got.Body.String())
	}
	// Directory + navigation → shell; raw directory without listings → shell
	// (no listing is configured) with the shell validator.
	nav := do(h, "GET", "/assets", map[string]string{"Accept": browserAccept})
	if nav.Code != http.StatusOK || nav.Body.String() != "<i>/app</i>" {
		t.Fatalf("dir navigation = %d %q", nav.Code, nav.Body.String())
	}
	raw := do(h, "GET", "/assets", nil)
	if raw.Code != http.StatusOK || raw.Body.String() != "<i>/app</i>" {
		t.Fatalf("raw dir without listing = %d %q", raw.Code, raw.Body.String())
	}
	// HEAD on the shell: headers only, Content-Length set.
	head := do(h, "HEAD", "/page/1", map[string]string{"Accept": browserAccept})
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("shell HEAD = %d body=%d", head.Code, head.Body.Len())
	}
	if got := head.Header().Get("Content-Length"); got != strconv.Itoa(len("<i>/app</i>")) {
		t.Errorf("shell HEAD Content-Length = %q", got)
	}
	// Revalidation of the rendered shell.
	if got := do(h, "GET", "/page/1", map[string]string{"Accept": browserAccept, "If-None-Match": nav.Header().Get("ETag")}); got.Code != http.StatusNotModified {
		t.Errorf("shell revalidation = %d, want 304", got.Code)
	}
}

func TestHandlerSPAFromFS(t *testing.T) {
	// content == nil reads the shell from the handler's own FS.
	h := NewHandler(siteFS(), WithSPA("index.html", nil, nil))
	w := do(h, "GET", "/missing", map[string]string{"Accept": browserAccept})
	if w.Code != http.StatusOK || w.Body.String() != "<h1>home</h1>" {
		t.Fatalf("shell from FS = %d %q", w.Code, w.Body.String())
	}
	// A shell that cannot be read disables the fallback instead of failing.
	missing := NewHandler(siteFS(), WithSPA("absent.html", nil, nil))
	if got := do(missing, "GET", "/missing", map[string]string{"Accept": browserAccept}); got.Code != http.StatusNotFound {
		t.Errorf("unresolvable shell = %d, want 404", got.Code)
	}
}

func decodeListing(t *testing.T, w *httptest.ResponseRecorder) ItemEntry {
	t.Helper()
	var entry ItemEntry
	if err := json.Unmarshal(w.Body.Bytes(), &entry); err != nil {
		t.Fatalf("listing decode: %v (%q)", err, w.Body.String())
	}
	return entry
}

func TestHandlerDirListing(t *testing.T) {
	// No listing configured and no shell: directories are forbidden.
	if got := do(NewHandler(siteFS()), "GET", "/assets", nil); got.Code != http.StatusForbidden {
		t.Errorf("dir without listing = %d, want 403", got.Code)
	}

	h := NewHandler(siteFS(), WithMaxDepth(2), WithSPA("index.html", nil, nil))
	w := do(h, "GET", "/", nil)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("root listing = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	root := decodeListing(t, w)
	if !root.Dir {
		t.Fatal("root entry must be a directory")
	}
	names := map[string]ItemEntry{}
	for _, it := range root.Items {
		names[it.Name] = it
	}
	if _, ok := names[".hidden"]; ok {
		t.Error("hidden entries must be skipped")
	}
	if assets := names["assets"]; !assets.Dir || len(assets.Items) != 0 {
		t.Errorf("assets = %+v, want dir without children at the default depth 1", assets)
	}
	if repo := names["repo"]; !repo.IsRepo || repo.Branch != "main" {
		t.Errorf("repo = %+v, want is_repo with branch main", repo)
	}
	if app := names["assets"]; len(app.Items) > 0 && app.Items[0].Mime == "" {
		t.Error("file entries must carry a mime type")
	}

	// ?depth= adds one level per value; it is capped by WithMaxDepth.
	two := decodeListing(t, do(h, "GET", "/?depth=2", nil))
	for _, it := range two.Items {
		if it.Name != "assets" {
			continue
		}
		if len(it.Items) != 2 {
			t.Errorf("depth=2: %+v, want 2 children", it)
		}
		for _, child := range it.Items {
			if child.Mime == "" {
				t.Errorf("file entry %q must carry a mime type", child.Name)
			}
		}
	}
	deep := decodeListing(t, do(h, "GET", "/?depth=99", nil))
	for _, it := range deep.Items {
		if it.Name == "assets" && len(it.Items) != 2 {
			t.Errorf("depth cap broken: %+v", it)
		}
		if it.Name == "docs" && len(it.Items) != 1 {
			t.Errorf("depth cap broken for docs: %+v", it)
		}
	}
	shallow := decodeListing(t, do(h, "GET", "/?depth=1", nil))
	for _, it := range shallow.Items {
		if it.Name == "assets" && len(it.Items) != 0 {
			t.Errorf("depth=1 must not include children: %+v", it)
		}
	}

	// Raw directory request under a shell-enabled handler still lists.
	if got := do(h, "GET", "/assets", nil); got.Code != http.StatusOK {
		t.Errorf("raw dir listing = %d", got.Code)
	}
	// HEAD: headers only, Content-Length matches the JSON body.
	body := do(h, "GET", "/", nil)
	head := do(h, "HEAD", "/", nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("listing HEAD = %d body=%d", head.Code, head.Body.Len())
	}
	if got, want := head.Header().Get("Content-Length"), strconv.Itoa(body.Body.Len()); got != want {
		t.Errorf("listing HEAD Content-Length = %q, want %q", got, want)
	}
}

func TestHandlerSearch(t *testing.T) {
	off := NewHandler(siteFS())
	if got := do(off, "GET", "/?glob=**/*.js", nil); got.Code != http.StatusForbidden {
		t.Errorf("search disabled = %d, want 403", got.Code)
	}

	h := NewHandler(siteFS(), WithSearch(true))
	w := do(h, "GET", "/?glob=**/*.js", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("glob search = %d", w.Code)
	}
	var matches []SearchMatch
	if err := json.Unmarshal(w.Body.Bytes(), &matches); err != nil {
		t.Fatalf("search decode: %v (%q)", err, w.Body.String())
	}
	if len(matches) != 1 || matches[0].Path != "assets/app.js" {
		t.Fatalf("glob matches = %+v", matches)
	}

	w = do(h, "GET", "/?glob=**/*.js&pattern=console", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &matches); err != nil {
		t.Fatalf("grep decode: %v", err)
	}
	if len(matches) != 1 || matches[0].LineNum != 1 || matches[0].Column != 1 {
		t.Fatalf("grep matches = %+v", matches)
	}

	if got := do(h, "GET", "/?glob=*&pattern=%5Bunclosed", nil); got.Code != http.StatusBadRequest {
		t.Errorf("invalid regex = %d, want 400", got.Code)
	}
	if got := do(h, "GET", "/?glob=*&limit=abc", nil); got.Code != http.StatusBadRequest {
		t.Errorf("invalid limit = %d, want 400", got.Code)
	}
	if got := do(h, "GET", "/?glob=*&depth=-1", nil); got.Code != http.StatusBadRequest {
		t.Errorf("invalid depth = %d, want 400", got.Code)
	}
	if got := do(h, "GET", "/nope?glob=*", nil); got.Code != http.StatusNotFound {
		t.Errorf("search on missing path = %d, want 404", got.Code)
	}
	head := do(h, "HEAD", "/?glob=**/*.js", nil)
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Errorf("search HEAD = %d body=%d", head.Code, head.Body.Len())
	}
	// An empty glob is not a search request.
	if got := do(h, "GET", "/?glob=", nil); got.Code != http.StatusForbidden {
		t.Errorf("empty glob must fall through to the directory policy, got %d", got.Code)
	}
}

func TestHandlerMethodsAndPaths(t *testing.T) {
	h := NewHandler(siteFS(), WithMaxDepth(1))

	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH", "MKCOL"} {
		w := do(h, method, "/assets/app.js", nil)
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != allowMethods {
			t.Errorf("%s = %d Allow=%q, want 405 %q", method, w.Code, w.Header().Get("Allow"), allowMethods)
		}
	}
	opt := do(h, "OPTIONS", "/assets/app.js", nil)
	if opt.Code != http.StatusNoContent || opt.Header().Get("Allow") != allowMethods {
		t.Errorf("OPTIONS = %d Allow=%q", opt.Code, opt.Header().Get("Allow"))
	}

	// No silent normalization: invalid fs paths are rejected.
	for _, target := range []string{"/assets/../index.html", "/assets//app.js", "/./index.html", "/assets/./app.js"} {
		if got := do(h, "GET", target, nil); got.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", target, got.Code)
		}
	}
}

func TestRequestPath(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"/", ".", true},
		{"", ".", true},
		{"/a/b.js", "a/b.js", true},
		{"/a/b.js/", "a/b.js", true},
		{"/a//b.js", "", false},
		{"/a/../b.js", "", false},
		{"/./a.js", "", false},
		{"//a.js", "", false},
	}
	for _, c := range cases {
		got, err := requestPath(c.in)
		if (err == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("requestPath(%q) = (%q, %v), want (%q, ok=%v)", c.in, got, err, c.want, c.ok)
		}
	}
}

func TestHandlerOpenErrors(t *testing.T) {
	denied := &errFS{fsys: siteFS(), err: &fs.PathError{Op: "open", Path: "x", Err: fs.ErrPermission}}
	if got := do(NewHandler(denied), "GET", "/assets/app.js", nil); got.Code != http.StatusForbidden {
		t.Errorf("permission = %d, want 403", got.Code)
	}
	broken := &errFS{fsys: siteFS(), err: errors.New("boom")}
	if got := do(NewHandler(broken), "GET", "/assets/app.js", nil); got.Code != http.StatusInternalServerError {
		t.Errorf("unknown error = %d, want 500", got.Code)
	}
}

// errFS fails every Open with err.
type errFS struct {
	fsys fs.FS
	err  error
}

func (f *errFS) Open(name string) (fs.File, error) { return nil, f.err }
