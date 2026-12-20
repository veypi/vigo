//
// x.go
// Copyright (C) 2024 veypi <i@veypi.com>
// 2024-08-09 13:08
// Distributed under terms of the Apache License 2.0.
//

package vigo

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"runtime"
	"runtime/debug"
	"sync"

	"github.com/veypi/vigo/logv"
)

// v0.8.1：contrib/event 分布式锁按形态定释放策略（one-time 完成即放、周期钉回
// tick 边界、daemon 返回即放），修周期跳拍 / one-time done 顺序 / daemon 重启回归。
// v0.8.0：contrib/event 的 TaskFunc 签名变更为 func(ctx context.Context) error
// （破坏性），分布式锁改用 token 归属 + 续约。
const version = "v0.8.1"

type Param struct {
	Key   string
	Value string
}

type PathParams []Param

func (p PathParams) Get(key string) string {
	v, _ := p.Try(key)
	return v
}

func (p PathParams) Try(key string) (string, bool) {
	for _, entry := range p {
		if entry.Key == key {
			return entry.Value, true
		}
	}
	return "", false
}

// X is the context for the request
type X struct {
	writer       http.ResponseWriter
	Request      *http.Request
	PathParams   PathParams
	matchedRoute *route
	routeVars    map[string]any // 路由级共享变量（只读）
	vars         map[string]any // 请求级会话变量
	fcs          []any
	fcsInfo      []*HandlerInfo
	fid          int
	PipeValue    any
	wroteHeader  bool
	statusCode   int
	maxMemory    int64
}

var _ http.ResponseWriter = &X{}

func (x *X) Stop() {
	x.fid = 99999999
}

func (x *X) Skip(counts ...uint) {
	count := 1
	if len(counts) > 0 {
		count = int(counts[0])
	}
	x.fid += int(count)
}

func (x *X) Next() {
	defer func() {
		if e := recover(); e != nil {
			switch e := e.(type) {
			case error:
				x.handleErr(fmt.Errorf("panic: %w\n%s", e, debug.Stack()))
			default:
				x.handleErr(fmt.Errorf("panic: %v\n%s", e, debug.Stack()))
			}
		}
	}()
	for {
		// args[0] vaild
		var err error

		if x.fid >= len(x.fcs) {
			return
		}
		idx := x.fid
		fc := x.fcs[idx]
		x.fid++

		switch fc := fc.(type) {
		case FuncX2AnyErr:
			x.PipeValue, err = fc(x)
		case FuncErr:
		default:
			logv.Warn().Msgf("unknown func type %T", fc)
		}

		if err != nil {
			if !x.handleErr(err) {
				name := ""
				if len(x.fcsInfo) > idx {
					name = x.fcsInfo[idx].Name
				}
				if name == "" {
					name = runtime.FuncForPC(reflect.ValueOf(fc).Pointer()).Name()
				}
				logv.WithNoCaller.Warn().Msgf("unhandled error in %s: %v", name, err)
			}
			return
		}
	}
}

func (x *X) handleErr(err error) bool {
	if x.fid >= len(x.fcs) {
		return false
	}
	for x.fid < len(x.fcs) {
		fc, ok := x.fcs[x.fid].(FuncErr)
		x.fid++
		if ok {
			err = fc(x, err)
			if err == nil {
				return true
			}
		}
	}
	return false
}

func (x *X) ResponseWriter() http.ResponseWriter {
	return x.writer
}

// SetResponseWriter replaces the underlying http.ResponseWriter.
// Middlewares (e.g. contrib/compress) may wrap the writer and install the
// wrapper here; all subsequent X writes (Write/JSON/String/File/Embed/
// HTMLTemplate/Flush) then go through the replacement.
func (x *X) SetResponseWriter(w http.ResponseWriter) {
	x.writer = w
}

func (x *X) Get(key string) any {
	if x.vars != nil {
		if v, ok := x.vars[key]; ok {
			return v
		}
	}
	if x.routeVars != nil {
		if v, ok := x.routeVars[key]; ok {
			return v
		}
	}
	return x.Request.Context().Value(key)
}

func (x *X) Set(key string, value any) {
	if x.vars == nil {
		x.vars = make(map[string]any, 4)
	}
	x.vars[key] = value
}

func (x *X) Context() context.Context {
	return x.Request.Context()
}

var xPool = sync.Pool{
	New: func() any {
		return &X{
			PathParams: make(PathParams, 0, 10),
		}
	},
}

const (
	requestIDContextKey = "vigo_request_id"
)

func acquire() *X {
	v := xPool.Get()
	x := v.(*X)
	x.maxMemory = 32 << 20
	return x
}

func release(x *X) {
	x.fid = 0
	// 显式清理 slice 底层数组引用的字符串
	// 否则底层的 Param 结构体依然持有字符串引用，阻碍 GC
	for i := range x.PathParams {
		x.PathParams[i] = Param{}
	}
	x.PathParams = x.PathParams[:0]
	x.matchedRoute = nil
	x.Request = nil
	x.writer = nil
	// 清理请求级变量，复用 map 容量
	for k := range x.vars {
		delete(x.vars, k)
	}
	x.fcs = nil
	x.PipeValue = nil
	x.wroteHeader = false
	x.statusCode = 0
	xPool.Put(x)
}

func (x *X) WroteHeader() bool {
	return x.wroteHeader
}

func (x *X) StatusCode() int {
	if x.statusCode == 0 {
		return http.StatusOK
	}
	return x.statusCode
}

func (x *X) RequestID() string {
	if x == nil || x.Request == nil {
		return ""
	}
	if reqID, ok := x.Request.Context().Value(requestIDContextKey).(string); ok {
		return reqID
	}
	return ""
}
