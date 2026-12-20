package doc

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/veypi/vigo"
)

func newMountedRouter(docFS fstest.MapFS) vigo.Router {
	sub := vigo.NewRouter()
	New(sub, docFS, "")
	root := vigo.NewRouter()
	root.Extend("docs", sub)
	return root
}

func TestMountedFilesDirectoriesAndSearch(t *testing.T) {
	router := newMountedRouter(fstest.MapFS{
		"a.md": {Data: []byte("# A\n")},
	})
	for _, tc := range []struct {
		target   string
		contains string
	}{
		{target: "/docs/a.md?x-no-fallback=1", contains: "# A\n"},
		{target: "/docs/?x-no-fallback=1", contains: `"name":"a.md"`},
		{target: "/docs/?glob=*.md&x-no-fallback=1", contains: `"path":"a.md"`},
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, tc.target, nil)
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), tc.contains) {
			t.Errorf("GET %s = %d body %q, want 200 containing %q", tc.target, recorder.Code, recorder.Body.String(), tc.contains)
		}
	}
}
