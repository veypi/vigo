//
// handler.go
// Copyright (C) 2026 veypi <i@veypi.com>
//
// Distributed under terms of the MIT license.
//

package vigo

import "net/http"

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
// router: h sees request paths relative to the router's mount point. The
// prefix is router.String(), which is only known once the router is mounted,
// so it is stripped per request — the same mapping http.StripPrefix applies
// with a fixed prefix.
//
//	router := vigo.NewRouter()
//	router.Any("/{path:*}", vigo.MountHandler(router, files))
//	app.Extend("fs", router) // files sees /a/b for a request to /fs/a/b
func MountHandler(router Router, h http.Handler) func(*X) {
	return func(x *X) {
		http.StripPrefix(router.String(), h).ServeHTTP(x, x.Request)
	}
}
