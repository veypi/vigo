//
// handler_test.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the Apache License 2.0.
//

package vigo

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// deadlineWriter is a recorder that supports the optional deadline methods
// http.ResponseController looks for behind Unwrap.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadlineSet bool
}

func (w *deadlineWriter) SetWriteDeadline(time.Time) error {
	w.deadlineSet = true
	return nil
}

func (w *deadlineWriter) SetReadDeadline(time.Time) error { return nil }

// TestHandlerAdapter 标准 http.Handler 经 vigo.Handler 挂载：路径映射用
// http.StripPrefix 组合，响应原样写出，且 X 的 wroteHeader/statusCode 对
// after 中间件保持准确。
func TestHandlerAdapter(t *testing.T) {
	var gotPath string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("X-Inner", "1")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("body"))
	})

	var wrote bool
	var status int
	r := NewRouter()
	r.Any("/mount/{path:*}", Handler(http.StripPrefix("/mount", inner)))
	r.After(func(x *X) error {
		wrote = x.WroteHeader()
		status = x.StatusCode()
		return nil
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("PUT", "/mount/a/b.txt", nil))
	if w.Code != http.StatusTeapot || w.Body.String() != "body" || w.Header().Get("X-Inner") != "1" {
		t.Fatalf("response = %d %q X-Inner=%q", w.Code, w.Body.String(), w.Header().Get("X-Inner"))
	}
	if gotPath != "/a/b.txt" {
		t.Errorf("inner path = %q, want /a/b.txt", gotPath)
	}
	if !wrote || status != http.StatusTeapot {
		t.Errorf("after middleware saw wrote=%v status=%d, want true/%d", wrote, status, http.StatusTeapot)
	}
}

// TestMountHandler 挂载点相对路径：router 被 Extend 到前缀之后才确定，
// 标准 handler 看到的是剥掉 router.String() 的路径。
func TestMountHandler(t *testing.T) {
	var gotPath string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	})

	sub := NewRouter()
	sub.Any("/{path:*}", MountHandler(sub, inner))
	root := NewRouter()
	root.Extend("nested/fs", sub)

	for _, tc := range []struct{ target, want string }{
		{"/nested/fs/a/b.txt", "/a/b.txt"},
		{"/nested/fs", ""},
	} {
		w := httptest.NewRecorder()
		root.ServeHTTP(w, httptest.NewRequest("GET", tc.target, nil))
		if w.Code != http.StatusOK || gotPath != tc.want {
			t.Errorf("GET %s = %d inner path %q, want 200 %q", tc.target, w.Code, gotPath, tc.want)
		}
	}
}

func TestMountHandlerOnlyDerivesPrefixForRootCatchAll(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		target  string
		want    string
	}{
		{"/files/{path}", "/mount/files/a.txt", "/files/a.txt"},
		{"/assets/{path:*}", "/mount/assets/a/b.txt", "/assets/a/b.txt"},
	} {
		var gotPath string
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		})
		sub := NewRouter()
		sub.Get(tc.pattern, MountHandler(sub, inner))
		root := NewRouter()
		root.Extend("mount", sub)
		w := httptest.NewRecorder()
		root.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if w.Code != http.StatusOK || gotPath != tc.want {
			t.Errorf("GET %s = %d inner path %q, want 200 %q", tc.target, w.Code, gotPath, tc.want)
		}
	}
}

func TestMountHandlerSharedRouter(t *testing.T) {
	var gotPath string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	})

	sub := NewRouter()
	sub.Any("/{path:*}", MountHandler(sub, inner))
	root := NewRouter()
	root.Extend("first/fs", sub)
	root.Extend("second/fs", sub)
	if got := sub.String(); got != "/second/fs" {
		t.Fatalf("shared router latest mount = %q, want /second/fs", got)
	}

	for _, tc := range []struct {
		target string
		want   string
	}{
		{"/first/fs/a.txt", "/a.txt"},
		{"/second/fs/b.txt", "/b.txt"},
	} {
		w := httptest.NewRecorder()
		root.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if w.Code != http.StatusOK || gotPath != tc.want {
			t.Errorf("GET %s = %d inner path %q, want 200 %q", tc.target, w.Code, gotPath, tc.want)
		}
	}
}

// TestHandlerAdapterResponseController 标准 handler 通过 X 写出的同时，
// http.ResponseController 仍能经 Unwrap 触达底层 writer 的可选能力。
func TestHandlerAdapterResponseController(t *testing.T) {
	var flushErr, deadlineErr error
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Status first: a flush commits the header, like a real server.
		w.WriteHeader(http.StatusNoContent)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		} else {
			flushErr = http.ErrNotSupported
		}
		deadlineErr = http.NewResponseController(w).SetWriteDeadline(time.Now())
	})

	r := NewRouter()
	r.Get("/x", Handler(inner))

	rec := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if flushErr != nil {
		t.Errorf("Flush through X: %v", flushErr)
	}
	if deadlineErr != nil {
		t.Errorf("SetWriteDeadline through X: %v", deadlineErr)
	}
	if !rec.deadlineSet {
		t.Error("deadline did not reach the underlying writer")
	}
	if rec.Code != http.StatusNoContent {
		t.Errorf("status = %d", rec.Code)
	}
}
