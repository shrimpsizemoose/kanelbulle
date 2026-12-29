package progress

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func testMux(t *testing.T, db *sql.DB) *http.ServeMux {
	t.Helper()
	handler, err := NewHandler(db, "service-secret")
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle(Path, handler)
	return mux
}

func TestProgressErrors(t *testing.T) {
	_, err := NewHandler(nil, "  ")
	require.Error(t, err)
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	mux := testMux(t, db)
	for _, tc := range []struct {
		method, code, auth string
		status             int
	}{
		{"POST", "A", "", 405},
		{"GET", "A", "", 401},
		{"GET", "A", "Bearer student-token", 401},
		{"GET", "A", "service-secret", 401},
		{"GET", "bad%2Fcode", "Bearer service-secret", 400},
		{"GET", "A", "Bearer service-secret", 500},
	} {
		req := httptest.NewRequest(tc.method, "/internal/v2/courses/"+tc.code+"/progress", nil)
		req.Header.Set("Authorization", tc.auth)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		require.Equal(t, tc.status, res.Code)
		require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
		require.NotContains(t, res.Body.String(), "service-secret")
		require.NotContains(t, res.Body.String(), "student-token")
		require.NotContains(t, res.Body.String(), "database is closed")
	}
}
