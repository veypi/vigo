// Package common
// json.go
// Copyright (C) 2025 veypi <i@veypi.com>
// 2025-07-15 16:00
// Distributed under terms of the Apache License 2.0.
package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/veypi/vigo"
	"github.com/veypi/vigo/logv"
)

func JsonResponse(x *vigo.X, data any) error {
	if !x.WroteHeader() {
		x.WriteHeader(200)
	}
	switch v := data.(type) {
	case []byte:
		if x.Header().Get("Content-Type") == "" {
			x.Header().Set("Content-Type", "application/octet-stream")
		}
		_, err := x.Write(v)
		return err
	case string:
		if x.Header().Get("Content-Type") == "" {
			x.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		_, err := x.WriteString(v)
		return err
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		if x.Header().Get("Content-Type") == "" {
			x.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		_, err := fmt.Fprintf(x, "%v", v)
		return err
	}
	return x.JSON(data)
}

func JsonErrorResponse(x *vigo.X, err error) error {
	code := 50000
	status := 500
	message := vigo.ErrInternalServer.Message
	var e *vigo.Error
	// errors.As 解开 fmt.Errorf 等包装链，避免包装后丢失 vigo.Error 的 code
	if errors.As(err, &e) {
		code = e.Code
		status = code
		message = e.Message
		if status > 999 {
			status, _ = strconv.Atoi(strconv.Itoa(status)[:3])
		}
	}
	if status >= 500 {
		logv.Error().Err(err).Str("method", x.Request.Method).Str("path", x.Request.URL.Path).Int("code", code).Msg("request failed")
	}
	if x.Header().Get("Content-Type") == "" {
		x.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	x.WriteHeader(status)
	resp := map[string]any{"code": code, "message": message}
	b, _ := json.Marshal(resp)
	_, err = x.Write(b)
	return err
}
