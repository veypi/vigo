//
// static.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the MIT license.
//

// Package static serves read-only static resources from a standard fs.FS:
// GET/HEAD with Range and conditional requests, content-addressed ETags, SPA
// fallback, JSON directory listings and optional search.
//
// The handler is a standard http.Handler; mount it on vigo with vigo.Handler.
// It never writes to the file system — user files belong to vfs.
package static

import (
	"bytes"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp/syntax"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veypi/vigo/logv"
)

const allowMethods = "GET, HEAD, OPTIONS"

// Option configures a Handler.
type Option func(*Handler)

// Handler serves one fs.FS. It is safe for concurrent use; the map passed to
// WithETagCache must not be mutated after NewHandler returns.
type Handler struct {
	fsys fs.FS

	cacheControl     string
	cacheControlFunc func(*http.Request) string
	spaCacheControl  string
	etagCache        map[string]string
	maxDepth         int
	allowSearch      bool

	spaCfg  *spaConfig
	spaOnce sync.Once
	spa     *spaFile

	zeroETags *zeroETagTable
}

// NewHandler returns a handler serving fsys.
//
// The default Cache-Control is "public, max-age=600, must-revalidate": shared
// caches may keep a response for ten minutes and must revalidate afterwards
// (ETags are content addressed, so revalidation never serves a stale version).
func NewHandler(fsys fs.FS, opts ...Option) http.Handler {
	h := &Handler{
		fsys:         fsys,
		cacheControl: "public, max-age=600, must-revalidate",
		zeroETags:    newZeroETagTable(),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// WithCacheControl overrides the Cache-Control header.
func WithCacheControl(v string) Option {
	return func(h *Handler) { h.cacheControl = v }
}

// WithCacheControlFunc selects Cache-Control per request. It takes precedence
// over WithCacheControl; an empty return value falls back to that default.
func WithCacheControlFunc(fn func(*http.Request) string) Option {
	return func(h *Handler) { h.cacheControlFunc = fn }
}

func (h *Handler) cachePolicy(r *http.Request) string {
	if h.cacheControlFunc != nil {
		if value := h.cacheControlFunc(r); value != "" {
			return value
		}
	}
	return h.cacheControl
}

// WithSPACacheControl overrides the policy for every SPA shell response,
// including raw directory requests that resolve to the shell.
func WithSPACacheControl(v string) Option {
	return func(h *Handler) { h.spaCacheControl = v }
}

// WithETagCache injects precomputed ETags keyed by fs path ("a/b.js", "." for
// the root). A hit takes precedence over the computed validator.
func WithETagCache(m map[string]string) Option {
	return func(h *Handler) { h.etagCache = m }
}

// WithMaxDepth allows JSON directory listings up to d levels (?depth= is
// capped by d). The default 0 forbids listings: a directory falls back to the
// SPA shell when one is configured and returns 403 otherwise.
func WithMaxDepth(d int) Option {
	return func(h *Handler) { h.maxDepth = d }
}

// WithSearch enables ?glob= search (see Search).
func WithSearch(v bool) Option {
	return func(h *Handler) { h.allowSearch = v }
}

// WithSPA enables SPA fallback: a browser navigation (see IsRawRequest) to a
// missing path or to a directory serves the shell instead.
//
// content == nil reads name from the handler's FS on first use; content != nil
// is the shell body. resolver != nil renders the shell as a Go template with
// resolver() as data, once, on the first SPA request — use it when template
// values are not known at construction time (e.g. a router prefix).
func WithSPA(name string, content []byte, resolver func() map[string]any) Option {
	return func(h *Handler) {
		h.spaCfg = &spaConfig{name: name, content: content, attrsFn: resolver}
	}
}

// IsRawRequest reports whether the request wants the raw resource and must
// skip the SPA fallback: an X-No-Fallback header, an ?x-no-fallback parameter,
// or an Accept header without text/html (including no Accept at all, as sent
// by curl and component loaders). A browser page navigation is not raw and is
// taken over by the SPA shell.
func IsRawRequest(r *http.Request) bool {
	if r.Header.Get("X-No-Fallback") != "" {
		return true
	}
	if r.URL.Query().Has("x-no-fallback") {
		return true
	}
	accept := r.Header.Get("Accept")
	if accept == "" {
		return true
	}
	return !strings.Contains(accept, "text/html")
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		h.read(w, r, r.Method == http.MethodHead)
	case http.MethodOptions:
		w.Header().Set("Allow", allowMethods)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", allowMethods)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// requestPath maps a URL path to an fs.FS path. One leading and one trailing
// slash are stripped; anything that is not a valid fs path (empty, "." or ".."
// elements, doubled slashes) is rejected instead of being cleaned.
func requestPath(urlPath string) (string, error) {
	name := strings.TrimPrefix(strings.TrimSuffix(urlPath, "/"), "/")
	if name == "" {
		return ".", nil
	}
	if !fs.ValidPath(name) {
		return "", &fs.PathError{Op: "open", Path: urlPath, Err: fs.ErrInvalid}
	}
	return name, nil
}

func (h *Handler) read(w http.ResponseWriter, r *http.Request, head bool) {
	name, err := requestPath(r.URL.Path)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	if glob := r.URL.Query().Get("glob"); glob != "" {
		h.search(w, r, name, glob, head)
		return
	}

	file, err := h.fsys.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && h.spaFile() != nil && !IsRawRequest(r) {
			h.serveSPA(w, r, head)
			return
		}
		writeErrorStatus(w, err)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if info.IsDir() {
		if h.spaFile() != nil && !IsRawRequest(r) {
			h.serveSPA(w, r, head)
			return
		}
		if h.maxDepth <= 0 {
			if h.spaFile() != nil {
				h.serveSPA(w, r, head)
			} else {
				w.WriteHeader(http.StatusForbidden)
			}
			return
		}
		h.serveDir(w, r, name, info, head)
		return
	}

	rs, ok := file.(io.ReadSeeker)
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	etag := h.etag(name, info)
	setCacheHeaders(w, etag, info.ModTime(), h.cachePolicy(r))
	if notModified(r, etag, info.ModTime()) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	// ServeContent handles Range, Content-Type, Content-Length and HEAD.
	http.ServeContent(w, r, info.Name(), info.ModTime(), rs)
}

// writeErrorStatus maps a file system error to a status code without exposing
// the underlying message.
func writeErrorStatus(w http.ResponseWriter, err error) {
	var syntaxErr *syntax.Error
	switch {
	case errors.Is(err, fs.ErrNotExist):
		w.WriteHeader(http.StatusNotFound)
	case errors.Is(err, fs.ErrPermission):
		w.WriteHeader(http.StatusForbidden)
	case errors.Is(err, fs.ErrInvalid), errors.As(err, &syntaxErr):
		w.WriteHeader(http.StatusBadRequest)
	default:
		w.WriteHeader(http.StatusInternalServerError)
	}
}

// =============================================================================
// ETag / conditional requests
// =============================================================================

// contentETagMaxSize bounds the zero-mtime content hash fallback.
const contentETagMaxSize = 32 << 20

// zeroETagTable caches content hash ETags of zero-mtime files (key = path +
// size). Each handler owns a table: two file systems may hold different files
// at the same path and size, and a shared table would cross their ETags.
// go:embed content never changes within a process, so a hit is final.
type zeroETagTable struct {
	mu sync.RWMutex
	m  map[string]string
}

func newZeroETagTable() *zeroETagTable {
	return &zeroETagTable{m: make(map[string]string)}
}

func (t *zeroETagTable) get(key string) (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	v, ok := t.m[key]
	return v, ok
}

func (t *zeroETagTable) set(key, etag string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.m[key] = etag
}

// etag returns the cache validator for name. An injected cache wins; go:embed
// files have a zero mtime, so size+mtime would degenerate into a function of
// size alone and a same-size edit would falsely hit 304 — regular zero-mtime
// files therefore use a content hash.
func (h *Handler) etag(name string, info fs.FileInfo) string {
	if etag, ok := h.etagCache[name]; ok {
		return etag
	}
	if info.Mode().IsRegular() && info.ModTime().IsZero() && info.Size() <= contentETagMaxSize {
		if etag, ok := h.contentETag(name, info.Size()); ok {
			return etag
		}
	}
	return generateETag(info.Size(), info.ModTime())
}

// contentETag reads the whole file to hash it; on a read failure or a size
// mismatch it reports false and the caller falls back to size+mtime.
func (h *Handler) contentETag(name string, size int64) (string, bool) {
	key := name + "\x00" + strconv.FormatInt(size, 10)
	if etag, ok := h.zeroETags.get(key); ok {
		return etag, true
	}
	data, err := fs.ReadFile(h.fsys, name)
	if err != nil || int64(len(data)) != size {
		return "", false
	}
	etag := fmt.Sprintf(`"%x"`, sha1.Sum(data))
	h.zeroETags.set(key, etag)
	return etag, true
}

// generateETag uses nanosecond mtime + size for HTTP cache revalidation only.
func generateETag(size int64, modTime time.Time) string {
	return fmt.Sprintf(`"%d-%d"`, modTime.UnixNano(), size)
}

// notModified looks at If-Modified-Since only when If-None-Match is absent. A
// zero mtime (go:embed) cannot be compared with any IMS — !modTime.After(ims)
// would always hold and every request would be a 304 — so it counts as
// modified.
func notModified(r *http.Request, etag string, modTime time.Time) bool {
	if inm := r.Header.Get("If-None-Match"); inm != "" {
		return inm == etag || inm == "*"
	}
	if ims := r.Header.Get("If-Modified-Since"); ims != "" && !modTime.IsZero() {
		if imsTime, err := http.ParseTime(ims); err == nil {
			return !modTime.After(imsTime)
		}
	}
	return false
}

// setCacheHeaders omits Last-Modified for a zero mtime: writing the zero time
// would mislead every IMS-validating cache in between.
func setCacheHeaders(w http.ResponseWriter, etag string, modTime time.Time, cacheControl string) {
	w.Header().Set("ETag", etag)
	if !modTime.IsZero() {
		w.Header().Set("Last-Modified", modTime.UTC().Format(http.TimeFormat))
	}
	w.Header().Set("Cache-Control", cacheControl)
}

// =============================================================================
// SPA shell
// =============================================================================

// spaConfig is the shell configuration before resolution.
type spaConfig struct {
	name    string
	content []byte                // nil = read from the FS on first use
	attrsFn func() map[string]any // nil = no templating
}

// spaFile holds the resolved shell. When attrsFn is non-nil the content is
// still the raw template and is rendered on the first SPA request.
type spaFile struct {
	name    string
	content []byte
	etag    string
	modTime time.Time

	once    sync.Once
	attrsFn func() map[string]any
}

// spaFile resolves the shell on first use. A shell that cannot be read
// disables the fallback and is logged once.
func (h *Handler) spaFile() *spaFile {
	if h.spaCfg == nil {
		return nil
	}
	h.spaOnce.Do(func() {
		spa, err := resolveSPA(h.fsys, h.spaCfg)
		if err != nil {
			logv.Warn().Msgf("static: SPA %q resolve failed: %v", h.spaCfg.name, err)
			return
		}
		h.spa = spa
	})
	return h.spa
}

func resolveSPA(fsys fs.FS, cfg *spaConfig) (*spaFile, error) {
	spa := &spaFile{name: cfg.name, attrsFn: cfg.attrsFn}
	if cfg.content != nil {
		// In-memory content has no real mtime: the zero value keeps
		// Last-Modified out of the response.
		spa.content = cfg.content
	} else {
		f, err := fsys.Open(cfg.name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		spa.modTime = info.ModTime()
		if spa.content, err = io.ReadAll(f); err != nil {
			return nil, err
		}
	}
	// Content addressed: the shell is already in memory, so hashing costs
	// nothing and every fallback path shares one validator.
	spa.etag = fmt.Sprintf(`"%x"`, sha1.Sum(spa.content))
	return spa, nil
}

// resolveSPALazy renders the shell template once, on the first SPA request.
func resolveSPALazy(spa *spaFile) {
	spa.once.Do(func() {
		if spa.attrsFn == nil {
			return
		}
		tmpl, err := template.New(spa.name).Parse(string(spa.content))
		if err != nil {
			logv.Error().Msgf("static: SPA template parse %q: %v", spa.name, err)
			return
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, spa.attrsFn()); err != nil {
			logv.Error().Msgf("static: SPA template execute %q: %v", spa.name, err)
			return
		}
		spa.content = buf.Bytes()
		spa.etag = fmt.Sprintf(`"%x"`, sha1.Sum(spa.content))
		spa.attrsFn = nil
	})
}

// serveSPA writes the resolved shell; the caller guarantees spa != nil.
func (h *Handler) serveSPA(w http.ResponseWriter, r *http.Request, head bool) {
	spa := h.spa
	resolveSPALazy(spa)
	cacheControl := h.spaCacheControl
	if cacheControl == "" {
		cacheControl = h.cachePolicy(r)
	}
	setCacheHeaders(w, spa.etag, spa.modTime, cacheControl)
	if notModified(r, spa.etag, spa.modTime) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if head {
		w.Header().Set("Content-Length", strconv.Itoa(len(spa.content)))
	}
	w.WriteHeader(http.StatusOK)
	if !head {
		w.Write(spa.content)
	}
}

// =============================================================================
// Directory listing
// =============================================================================

// ItemEntry describes a file or directory in a JSON directory listing.
// Directories include an Items field with their children, allowing recursive nesting.
type ItemEntry struct {
	Name    string      `json:"name"`
	Dir     bool        `json:"dir"`
	Size    int64       `json:"size"`
	Mime    string      `json:"mime"`
	ModTime int64       `json:"mod_time"`
	IsRepo  bool        `json:"is_repo"`
	Branch  string      `json:"branch,omitempty"`
	Items   []ItemEntry `json:"items,omitempty"`
}

// gitRepoInfo reports whether p is a git repository root (.git is a directory)
// and, when it is, the current branch parsed from .git/HEAD
// ("ref: refs/heads/<name>"; detached HEAD or read failure yields no branch).
func gitRepoInfo(fsys fs.FS, p string) (bool, string) {
	gitDir := path.Join(p, ".git")
	info, err := fs.Stat(fsys, gitDir)
	if err != nil || !info.IsDir() {
		return false, ""
	}
	data, err := fs.ReadFile(fsys, path.Join(gitDir, "HEAD"))
	if err != nil {
		return true, ""
	}
	line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	const prefix = "ref: refs/heads/"
	if !strings.HasPrefix(line, prefix) {
		return true, ""
	}
	return true, strings.TrimPrefix(line, prefix)
}

func buildItemTree(fsys fs.FS, p string, info fs.FileInfo, depth int) (*ItemEntry, error) {
	entries, err := readDir(fsys, p)
	if err != nil {
		return nil, err
	}

	items := make([]ItemEntry, 0, len(entries))
	for _, e := range entries {
		if len(e.Name()) > 0 && e.Name()[0] == '.' {
			continue
		}
		item := ItemEntry{Name: e.Name(), Dir: e.IsDir()}
		if childInfo, err := e.Info(); err == nil {
			item.Size = childInfo.Size()
			item.ModTime = childInfo.ModTime().Unix()
			if e.IsDir() {
				item.IsRepo, item.Branch = gitRepoInfo(fsys, path.Join(p, e.Name()))
			} else {
				item.Mime = mime.TypeByExtension(path.Ext(e.Name()))
			}
		}

		if e.IsDir() && depth > 1 {
			subPath := path.Join(p, e.Name())
			if subInfo, err := fs.Stat(fsys, subPath); err == nil {
				if subEntry, err := buildItemTree(fsys, subPath, subInfo, depth-1); err == nil {
					item.Items = subEntry.Items
				}
			}
		}

		items = append(items, item)
	}

	isRepo, branch := gitRepoInfo(fsys, p)
	return &ItemEntry{
		Name:    info.Name(),
		Dir:     true,
		Size:    info.Size(),
		ModTime: info.ModTime().Unix(),
		IsRepo:  isRepo,
		Branch:  branch,
		Items:   items,
	}, nil
}

func readDir(fsys fs.FS, name string) ([]fs.DirEntry, error) {
	if rdfs, ok := fsys.(fs.ReadDirFS); ok {
		return rdfs.ReadDir(name)
	}
	file, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	rdf, ok := file.(fs.ReadDirFile)
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("file does not support ReadDir")}
	}
	return rdf.ReadDir(-1)
}

// depth returns the requested listing depth, clamped to [1, maxDepth].
func (h *Handler) depth(r *http.Request) int {
	depth := 1
	if d, err := strconv.Atoi(r.URL.Query().Get("depth")); err == nil {
		depth = d
	}
	if depth < 1 {
		depth = 1
	}
	if depth > h.maxDepth {
		depth = h.maxDepth
	}
	return depth
}

func (h *Handler) serveDir(w http.ResponseWriter, r *http.Request, name string, info fs.FileInfo, head bool) {
	entry, err := buildItemTree(h.fsys, name, info, h.depth(r))
	if err != nil {
		writeErrorStatus(w, err)
		return
	}
	data, err := json.Marshal(entry)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if !head {
		w.Write(data)
	}
}

// =============================================================================
// Search endpoint
// =============================================================================

// search answers ?glob=… requests. Query parameters: glob (required, file
// path filter), pattern (RE2 content match), limit, ignore_case=true and
// depth (0 = default guard).
func (h *Handler) search(w http.ResponseWriter, r *http.Request, name, glob string, head bool) {
	if !h.allowSearch {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	query := r.URL.Query()
	limit, depth := 0, 0
	for _, q := range []struct {
		key   string
		value *int
	}{{"limit", &limit}, {"depth", &depth}} {
		if raw := query.Get(q.key); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			*q.value = value
		}
	}
	if head {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	results, err := SearchDepth(h.fsys, name, glob, query.Get("pattern"), limit, query.Get("ignore_case") == "true", depth)
	if err != nil {
		writeErrorStatus(w, err)
		return
	}
	data, err := json.Marshal(results)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(data)
}
