//go:build integration

package admin

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestCoursesPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := postgres.Run(ctx, "postgres:17-alpine",
		postgres.WithDatabase("admin_test"), postgres.WithUsername("test"), postgres.WithPassword("test"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute)))
	require.NoError(t, err)
	defer func() { require.NoError(t, container.Terminate(context.Background())) }()
	require.NoError(t, container.CopyFileToContainer(ctx, "../../sql/schema.sql", "/tmp/schema.sql", 0644))
	code, _, err := container.Exec(ctx, []string{"psql", "-U", "test", "-d", "admin_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/schema.sql"}, tcexec.Multiplexed())
	require.NoError(t, err)
	require.Zero(t, code)
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()

	handler := NewHandler(db)
	post := func(code, name string) *httptest.ResponseRecorder {
		body := url.Values{"code": {code}, "name": {name}}.Encode()
		r := httptest.NewRequest("POST", "https://admin.example/admin", strings.NewReader(body))
		r.Header.Set("Origin", "https://admin.example")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, fields := range [][2]string{{"", "Title"}, {"DE26", " "}, {strings.Repeat("x", 65), "Title"}, {"DE26", strings.Repeat("я", 201)}, {"bad\x00", "Title"}} {
		require.Equal(t, 400, post(fields[0], fields[1]).Code)
	}
	created := post(" DE26 ", " <script>alert(1)</script> ")
	require.Equal(t, 303, created.Code)
	require.Equal(t, "/admin", created.Header().Get("Location"))
	duplicate := post("DE26", "Повторный курс")
	require.Equal(t, 409, duplicate.Code)
	require.Contains(t, duplicate.Body.String(), "Курс с таким кодом уже существует")
	require.Contains(t, duplicate.Body.String(), "Повторный курс")
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM courses").Scan(&count))
	require.Equal(t, 1, count)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/admin", nil))
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "DE26")
	require.Contains(t, w.Body.String(), "&lt;script&gt;")
	require.NotContains(t, w.Body.String(), "<script>alert(1)</script>")

	t.Run("course labs", func(t *testing.T) {
		var first, second int64
		require.NoError(t, db.QueryRowContext(ctx, "SELECT id FROM courses WHERE code='DE26'").Scan(&first))
		require.NoError(t, db.QueryRowContext(ctx, "INSERT INTO courses(code,display_name) VALUES ('OTHER','Other') RETURNING id").Scan(&second))
		mux := http.NewServeMux()
		mux.Handle("/admin/courses/{course_id}", NewCourseHandler(db))
		request := func(method, id, code, name, origin string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, "https://admin.example/admin/courses/"+id, strings.NewReader(url.Values{"code": {code}, "name": {name}}.Encode()))
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		}
		firstID, secondID := strconv.FormatInt(first, 10), strconv.FormatInt(second, 10)
		require.Contains(t, request("GET", firstID, "", "", "").Body.String(), "Лабораторных пока нет")
		for _, id := range []string{"oops", "0", "999999"} {
			require.Equal(t, 404, request("GET", id, "", "", "").Code)
			require.Equal(t, 404, request("POST", id, "intro", "Title", "https://admin.example").Code)
		}
		require.Equal(t, 403, request("POST", firstID, "intro", "Title", "https://evil.example").Code)
		for _, code := range []string{"", "../escape", "привет", strings.Repeat("x", 65)} {
			require.Equal(t, 400, request("POST", firstID, code, "Title", "https://admin.example").Code)
		}
		require.Equal(t, 400, request("POST", firstID, "intro", " ", "https://admin.example").Code)
		require.Equal(t, 400, request("POST", firstID, "intro", strings.Repeat("я", 201), "https://admin.example").Code)
		created := request("POST", firstID, " intro ", " <script>lab</script> ", "https://admin.example")
		require.Equal(t, 303, created.Code)
		require.Equal(t, "/admin/courses/"+firstID, created.Header().Get("Location"))
		duplicate := request("POST", firstID, "intro", "Duplicate", "https://admin.example")
		require.Equal(t, 409, duplicate.Code)
		require.Contains(t, duplicate.Body.String(), "Duplicate")
		require.Equal(t, 303, request("POST", secondID, "intro", "Other course lab", "https://admin.example").Code)
		page := request("GET", firstID, "", "", "")
		require.Equal(t, 200, page.Code)
		require.Contains(t, page.Body.String(), "&lt;script&gt;lab&lt;/script&gt;")
		require.NotContains(t, page.Body.String(), "Other course lab")
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM labs").Scan(&count))
		require.Equal(t, 2, count)
	})
}
