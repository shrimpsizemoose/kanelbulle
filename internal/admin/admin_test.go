package admin

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRejectForeignOrigin(t *testing.T) {
	for _, origin := range []string{"", "null", "https://other.example", "https://admin.example.evil"} {
		r := httptest.NewRequest("POST", "https://admin.example/admin", strings.NewReader("code=DE26&name=Data"))
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		NewHandler(nil).ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("origin %q: status %d", origin, w.Code)
		}
	}
}
