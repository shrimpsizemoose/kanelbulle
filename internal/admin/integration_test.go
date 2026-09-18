//go:build integration

package admin

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		body := url.Values{"code": {code}, "name": {name}, "token_prefix": {"knb2-"}}.Encode()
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
		mux.Handle("/admin/courses/{course_code}", NewCourseHandler(db))
		request := func(method, id, code, name, origin string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, "https://admin.example/admin/courses/"+id, strings.NewReader(url.Values{"code": {code}, "name": {name}, "token_prefix": {"knb2-"}}.Encode()))
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		}
		firstID, secondID := "DE26", "OTHER"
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

	t.Run("YAML preview and atomic apply", func(t *testing.T) {
		var courseID, labID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO courses(code,display_name) VALUES ('Y26','Before') RETURNING id`).Scan(&courseID))
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO labs(course_id,code,display_name) VALUES ($1,'keep','Keep') RETURNING id`, courseID).Scan(&labID))
		_, err := db.ExecContext(ctx, `INSERT INTO labs(course_id,code,display_name) VALUES ($1,'omit','Omitted')`, courseID)
		require.NoError(t, err)
		mux := http.NewServeMux()
		mux.Handle("/admin/courses/{course_code}", NewCourseHandler(db))
		mux.Handle("/admin/courses/{course_code}/labs/{lab_code}", NewLabHandler(db))
		request := func(path, action, text, version string, hx bool) *httptest.ResponseRecorder {
			method := "POST"
			if action == "" {
				method = "GET"
			}
			r := httptest.NewRequest(method, "https://admin.example"+path, strings.NewReader(url.Values{"action": {action}, "yaml": {text}, "version": {version}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "https://admin.example")
			if hx {
				r.Header.Set("HX-Request", "true")
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		}
		var title string
		source := request("/admin/courses/Y26", "", "", "", false)
		require.Equal(t, 200, source.Code)
		require.Contains(t, source.Body.String(), "code: Y26")
		snapshot := func() string {
			c := course{}
			require.NoError(t, db.QueryRowContext(ctx, `SELECT code,display_name,token_prefix FROM courses WHERE id=$1`, courseID).Scan(&c.Code, &c.Name, &c.TokenPrefix))
			rows, err := db.QueryContext(ctx, `SELECT id,code,display_name FROM labs WHERE course_id=$1 ORDER BY code`, courseID)
			require.NoError(t, err)
			labs, err := scanLabs(rows)
			require.NoError(t, err)
			return documentVersion(encodeCourse(c, labs))
		}
		version := snapshot()
		proposed := fmt.Sprintf("code: Y27\ntoken_prefix: npl-rt1-\nname: After\nlabs:\n - {id: %d, code: renamed, name: Renamed}\n - {code: new, name: New}\n", labID)

		preview := request("/admin/courses/Y26", "yaml-preview", proposed, "", true)
		require.Equal(t, 200, preview.Code)
		require.Contains(t, preview.Body.String(), "Добавить new")
		require.NotContains(t, preview.Body.String(), "<!doctype")
		require.Contains(t, preview.Body.String(), version)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT display_name FROM courses WHERE id=$1`, courseID).Scan(&title))
		require.Equal(t, "Before", title)
		collision := strings.Replace(proposed, "Y27", "DE26", 1)
		response := request("/admin/courses/Y26", "yaml-apply", collision, version, false)
		require.Contains(t, response.Body.String(), "Курс с таким кодом уже существует")
		require.NoError(t, db.QueryRowContext(ctx, `SELECT display_name FROM labs WHERE id=$1`, labID).Scan(&title))
		require.Equal(t, "Keep", title)
		applied := request("/admin/courses/Y26", "yaml-apply", proposed, version, false)
		require.Equal(t, 303, applied.Code)
		var prefix string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT token_prefix FROM courses WHERE id=$1`, courseID).Scan(&prefix))
		require.Equal(t, "npl-rt1-", prefix)
		require.Equal(t, "/admin/courses/Y27", applied.Header().Get("Location"))
		require.Equal(t, 404, request("/admin/courses/Y26", "", "", "", false).Code)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM labs WHERE course_id=$1`, courseID).Scan(&count))
		require.Equal(t, 3, count)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT display_name FROM labs WHERE id=$1`, labID).Scan(&title))
		require.Equal(t, "Renamed", title)
		stale := request("/admin/courses/Y27", "yaml-apply", proposed, version, false)
		require.Contains(t, stale.Body.String(), "Курс изменился после предпросмотра")
		labPage := request("/admin/courses/Y27/labs/renamed", "", "", "", false)
		require.Equal(t, 200, labPage.Code)
		require.Contains(t, labPage.Body.String(), "Renamed")
		require.Equal(t, 404, request("/admin/courses/OTHER/labs/renamed", "", "", "", false).Code)
		// A failure after the course update must roll back the whole document.
		currentVersion := snapshot()
		_, err = db.ExecContext(ctx, `ALTER TABLE labs ADD CONSTRAINT reject_failure CHECK(code <> 'failure')`)
		require.NoError(t, err)
		failed := request("/admin/courses/Y27", "yaml-apply", "code: Y28\ntoken_prefix: knb2-\nname: Broken\nlabs:\n - {code: failure, name: Failure}", currentVersion, false)
		require.Contains(t, failed.Body.String(), "Ничего не применено")
		require.NoError(t, db.QueryRowContext(ctx, `SELECT code FROM courses WHERE id=$1`, courseID).Scan(&title))
		require.Equal(t, "Y27", title)
		var storedCode string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT code FROM labs WHERE id=$1`, labID).Scan(&storedCode))
		require.Equal(t, "renamed", storedCode)
		unknown := request("/admin/courses/Y27", "yaml-preview", "code: Y27\ntoken_prefix: knb2-\nname: After\nlabs:\n - {id: 999999, code: unknown, name: Unknown}", "", true)
		require.Contains(t, unknown.Body.String(), "не принадлежит этому курсу")
		var foreignID int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM labs WHERE course_id<>$1 LIMIT 1`, courseID).Scan(&foreignID))
		foreign := request("/admin/courses/Y27", "yaml-preview", fmt.Sprintf("code: Y27\ntoken_prefix: knb2-\nname: After\nlabs:\n - {id: %d, code: foreign, name: Foreign}", foreignID), "", true)
		require.Contains(t, foreign.Body.String(), "не принадлежит этому курсу")
		noID := request("/admin/courses/Y27", "yaml-preview", "code: Y27\ntoken_prefix: knb2-\nname: After\nlabs:\n - {code: renamed, name: Existing}", "", true)
		require.Contains(t, noID.Body.String(), "уже занят")
		deleteRequest := func(code string, id int64, confirm, origin string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "https://admin.example/admin/courses/Y27/labs/"+code, strings.NewReader(url.Values{"lab_id": {fmt.Sprint(id)}, "confirm": {confirm}}.Encode()))
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		}
		require.Equal(t, 400, deleteRequest("renamed", labID, "", "https://admin.example").Code)
		require.Equal(t, 400, deleteRequest("renamed", foreignID, "delete", "https://admin.example").Code)
		require.Equal(t, 403, deleteRequest("renamed", labID, "delete", "https://evil.example").Code)
		var enrollmentID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO enrollments(course_id,student_id,telegram_id) VALUES ($1,'yaml-student',999) RETURNING id`, courseID).Scan(&enrollmentID))
		_, err = db.ExecContext(ctx, `INSERT INTO analytics_events(course_id,enrollment_id,lab_id,run_id,event_type,document) VALUES ($1,$2,$3,'run','100_lab_finish','{}')`, courseID, enrollmentID, labID)
		require.NoError(t, err)
		require.Equal(t, 409, deleteRequest("renamed", labID, "delete", "https://admin.example").Code)
		withEvents := request("/admin/courses/Y27/labs/renamed", "", "", "", false)
		require.Contains(t, withEvents.Body.String(), "Удаление недоступно")
		require.NotContains(t, withEvents.Body.String(), "type=\"submit\"")
		// Renaming keeps the lab ID referenced by the finish event.
		rename := fmt.Sprintf("code: Y27\ntoken_prefix: knb2-\nname: After\nlabs:\n - {id: %d, code: final_name, name: Final}", labID)
		require.Equal(t, 303, request("/admin/courses/Y27", "yaml-apply", rename, snapshot(), false).Code)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT l.code FROM analytics_events e JOIN labs l ON l.id=e.lab_id WHERE e.lab_id=$1`, labID).Scan(&storedCode))
		require.Equal(t, "final_name", storedCode)
		var omittedID int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM labs WHERE course_id=$1 AND code='omit'`, courseID).Scan(&omittedID))
		deleted := deleteRequest("omit", omittedID, "delete", "https://admin.example")
		require.Equal(t, 303, deleted.Code)
		require.Equal(t, "/admin/courses/Y27", deleted.Header().Get("Location"))
		require.Equal(t, 404, request("/admin/courses/Y27/labs/omit", "", "", "", false).Code)

	})
}
