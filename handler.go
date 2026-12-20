//
// handler.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the Apache License 2.0.
//

package vigo

import (
	"net/http"
	"strings"
)

// Handler adapts a standard http.Handler to a vigo handler.
//
// The wrapped handler writes through X, so X.WroteHeader and X.StatusCode stay
// accurate for after-middleware, and Flush/Unwrap reach the underlying writer.
// Path mapping is composed with standard tools such as http.StripPrefix:
//
//	router.Any("/fs/cloud/**", auth, vigo.Handler(http.StripPrefix("/fs/cloud", files)))
func Handler(h http.Handler) func(*X) {
	return func(x *X) {
		h.ServeHTTP(x, x.Request)
	}
}

// MountHandler adapts a standard http.Handler to a vigo handler registered on
// router: h sees request paths relative to the router's mount point.
//
// A router may be referenced by more than one mount point. Extend updates its
// parent, so String only describes the latest mount. For the root {path:*}
// route, derive the actual prefix from this request's captured remainder;
// otherwise fall back to String for non-catch-all routes.
//
// 路由匹配前会去掉路径的尾斜杠，故 catch-all 捕获的 path 参数不带尾斜杠；
// 推导前缀时必须对 URL.Path 用同一口径，否则带尾斜杠的请求（如 /fs/a/b/）
// 后缀对不上，前缀退化成整条 URL，内层只看到 "/"（2026-12-18 定位）。
//
//	router := vigo.NewRouter()
//	router.Any("/{path:*}", vigo.MountHandler(router, files))
//	app.Extend("fs", router) // files sees /a/b for a request to /fs/a/b
func MountHandler(router Router, h http.Handler) func(*X) {
	return func(x *X) {
		prefix := router.String()
		root, _ := router.(*route)
		matched := x.matchedRoute
		isRootCatchAll := matched != nil && matched.kind == nodeCatchAll && matched.parent == root && matched.paramName == "path"
		if rest, ok := x.PathParams.Try("path"); ok && isRootCatchAll {
			full := x.Request.URL.Path
			if full != "/" {
				full = strings.TrimSuffix(full, "/")
			}
			prefix = strings.TrimSuffix(full, rest)
			prefix = strings.TrimSuffix(prefix, "/")
		}
		http.StripPrefix(prefix, h).ServeHTTP(x, x.Request)
	}
}
