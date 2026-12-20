package common

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/veypi/vigo"
)

func TestJsonErrorResponseSetsJSONContentType(t *testing.T) {
	r := vigo.NewRouter()
	r.After(JsonResponse, JsonErrorResponse)
	r.Get("/err", func(x *vigo.X) error {
		return errors.New("boom")
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/err", nil)
	r.ServeHTTP(w, req)

	if got := w.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("expected JSON content type, got %q", got)
	}
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "boom") || !strings.Contains(w.Body.String(), `"code":50000`) ||
		!strings.Contains(w.Body.String(), `"message":"internal server error"`) {
		t.Fatalf("unexpected internal error response: %s", w.Body.String())
	}
}

// TestJsonErrorResponseSeparatesMessageAndCause Message 始终公开，cause 始终只进日志；
// 需要公开的调用方说明由业务层显式 WithString。
func TestJsonErrorResponseSeparatesMessageAndCause(t *testing.T) {
	r := vigo.NewRouter()
	r.After(JsonResponse, JsonErrorResponse)
	r.Get("/server", func(x *vigo.X) error {
		return vigo.ErrDatabase.WithError(errors.New("dial tcp 10.0.0.5:3306: connect: connection refused"))
	})
	r.Get("/client", func(x *vigo.X) error {
		return vigo.ErrInvalidArg.WithError(errors.New("field credit_units must be positive"))
	})
	r.Get("/client-public", func(x *vigo.X) error {
		return vigo.ErrInvalidArg.WithString("field credit_units must be positive")
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/server", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
	if body := w.Body.String(); strings.Contains(body, "10.0.0.5") || !strings.Contains(body, `"message":"database error"`) {
		t.Fatalf("server error detail leaked: %s", body)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/client", nil))
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "credit_units") ||
		!strings.Contains(w.Body.String(), `"message":"invalid arg"`) {
		t.Fatalf("client cause must stay internal: %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/client-public", nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "credit_units must be positive") {
		t.Fatalf("explicit public explanation must stay: %d %s", w.Code, w.Body.String())
	}
}

func TestJsonResponseDoesNotOverrideStatusCode(t *testing.T) {
	r := vigo.NewRouter()
	r.After(JsonResponse, JsonErrorResponse)
	r.Get("/created", func(x *vigo.X) (any, error) {
		x.WriteHeader(http.StatusCreated)
		return map[string]string{"ok": "true"}, nil
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/created", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected existing status code to be preserved, got %d", w.Code)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("expected JSON content type, got %q", got)
	}
}
