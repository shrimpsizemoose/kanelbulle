//go:build integration

package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/shrimpsizemoose/kanelbulle/internal/tokens"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestEventEndpointPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := postgres.Run(ctx, "postgres:17-alpine",
		postgres.WithDatabase("events_test"), postgres.WithUsername("test"), postgres.WithPassword("test"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute)))
	require.NoError(t, err)
	defer func() { require.NoError(t, container.Terminate(context.Background())) }()
	require.NoError(t, container.CopyFileToContainer(ctx, "../../sql/schema.sql", "/tmp/schema.sql", 0644))
	code, _, err := container.Exec(ctx, []string{"psql", "-U", "test", "-d", "events_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/schema.sql"}, tcexec.Multiplexed())
	require.NoError(t, err)
	require.Zero(t, code)
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(10)
	exec := func(query string, args ...any) {
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	count := func() int {
		var n int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM analytics_events`).Scan(&n))
		return n
	}
	exec(`INSERT INTO courses(code,display_name) VALUES ('A','A'),('B','B')`)
	exec(`INSERT INTO enrollments(course_id,student_id,telegram_id) VALUES (1,'ivan',123),(2,'ivan',123),(1,'other',456)`)
	exec(`INSERT INTO labs(course_id,code,display_name) VALUES (1,'01','First'),(2,'01','First'),(1,'02','Second')`)
	exec(`INSERT INTO student_tokens(enrollment_id,token) VALUES (1,'student-a'),(2,'student-b'),(3,'student-other')`)
	mux := http.NewServeMux()
	mux.Handle(Path, NewHandler(db))
	send := func(path, token, contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", contentType)
		// Old identity headers must not override the authenticated enrollment.
		req.Header.Set("X-STUDENT", "injected")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res
	}
	const path = "/api/v2/courses/A/labs/01/events"
	const valid = `{"event_type":"000_lab_start","_run_id":"run"}`
	receipt := func(res *httptest.ResponseRecorder) Receipt {
		require.Equal(t, 201, res.Code, res.Body.String())
		require.Equal(t, "application/json", res.Header().Get("Content-Type"))
		var r Receipt
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &r))
		require.Positive(t, r.EventID)
		return r
	}
	t.Run("errors do not insert events", func(t *testing.T) {
		for _, tc := range []struct {
			path, token, contentType, body string
			status                         int
			code                           string
		}{
			{path, "unknown", "application/json", valid, 401, "unauthorized"},
			{"/api/v2/courses/missing/labs/missing/events", "unknown", "application/json", valid, 401, "unauthorized"},
			{path, "service-credential", "application/json", valid, 401, "unauthorized"},
			{"/api/v2/courses/1/labs/01/events", "student-a", "application/json", valid, 403, "course_mismatch"},
			{"/api/v2/courses/a/labs/01/events", "student-a", "application/json", valid, 403, "course_mismatch"},
			{path, "student-b", "application/json", valid, 403, "course_mismatch"},
			{"/api/v2/courses/missing/labs/missing/events", "student-a", "application/json", valid, 403, "course_mismatch"},
			{"/api/v2/courses/A/labs/missing/events", "student-a", "application/json", valid, 404, "lab_not_found"},
			{"/api/v2/courses/bad%20code/labs/01/events", "student-a", "application/json", valid, 400, "invalid_request"},
			{path, "student-a", "text/plain", valid, 415, "unsupported_media_type"},
			{path, "student-a", "application/json", `{"event_type":"start"}`, 400, "invalid_request"},
			{path, "student-a", "application/json", valid + strings.Repeat(" ", 64*1024), 413, "request_too_large"},
		} {
			res := send(tc.path, tc.token, tc.contentType, tc.body)
			require.Equal(t, tc.status, res.Code, res.Body.String())
			require.Contains(t, res.Body.String(), `"code":"`+tc.code+`"`)
			require.NotContains(t, res.Body.String(), tc.token)
		}
		require.Zero(t, count())
	})
	t.Run("full document and repeated events preserved", func(t *testing.T) {
		document := ` { "event_type":"custom.step", "_run_id":"run", "local_datetime":"2026-09-16 12:00:00 +0000 UTC m=+1.23", "_version":"v1", "_sha":"abc", "n":9007199254740993, "course_id":2, "student_id":"other", "nested":{"done":false} } `
		before := time.Now().UTC()
		first := receipt(send(path, "student-a", "application/json; charset=utf-8", document))
		second := receipt(send(path, "student-a", "application/json", document))
		require.NotEqual(t, first.EventID, second.EventID)
		require.WithinDuration(t, before, first.ReceivedAt, 5*time.Second)
		var raw, run, eventType string
		var course, enrollment, lab int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT document::text,run_id,event_type,course_id,enrollment_id,lab_id FROM analytics_events WHERE id=$1`, first.EventID).Scan(&raw, &run, &eventType, &course, &enrollment, &lab))
		require.Equal(t, document, raw)
		require.Equal(t, "run", run)
		require.Equal(t, "custom.step", eventType)
		require.Equal(t, 1, course)
		require.Equal(t, 1, enrollment)
		require.Equal(t, 1, lab)
		finish, err := FirstFinish(ctx, db, 1, 1)
		require.NoError(t, err)
		require.Nil(t, finish)
	})
	t.Run("first finish wins without a start; later events retained", func(t *testing.T) {
		first := receipt(send(path, "student-a", "application/json", `{"event_type":"100_lab_finish","_run_id":"run","local_datetime":"2099-01-01"}`))
		receipt(send(path, "student-a", "application/json", valid))
		later := receipt(send(path, "student-a", "application/json", `{"event_type":"100_lab_finish","_run_id":"another-run","local_datetime":"1900-01-01"}`))
		finish, err := FirstFinish(ctx, db, 1, 1)
		require.NoError(t, err)
		require.Equal(t, first, *finish)
		require.Equal(t, 5, count())
		// Simultaneous server timestamps use the event ID, not client metadata.
		exec(`UPDATE analytics_events SET received_at=$1 WHERE id=$2`, first.ReceivedAt, later.EventID)
		finish, err = FirstFinish(ctx, db, 1, 1)
		require.NoError(t, err)
		require.Equal(t, first.EventID, finish.EventID)
		for _, pair := range [][2]int64{{2, 2}, {3, 1}, {1, 3}} {
			missing, err := FirstFinish(ctx, db, pair[0], pair[1])
			require.NoError(t, err)
			require.Nil(t, missing)
		}
	})
	t.Run("concurrent retries remain separate events", func(t *testing.T) {
		const n = 8
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, n)
		before := count()
		for i := 0; i < n; i++ {
			go func() { <-start; results <- send(path, "student-a", "application/json", valid) }()
		}
		close(start)
		ids := map[int64]bool{}
		for i := 0; i < n; i++ {
			r := receipt(<-results)
			require.False(t, ids[r.EventID])
			ids[r.EventID] = true
		}
		require.Equal(t, before+n, count())
	})
	t.Run("failed insert is not acknowledged and leaks no payload", func(t *testing.T) {
		before := count()
		exec(`ALTER TABLE analytics_events ADD CONSTRAINT fail_test CHECK (event_type <> 'fail') NOT VALID`)
		res := send(path, "student-a", "application/json", `{"event_type":"fail","_run_id":"run","secret":"do-not-return"}`)
		require.Equal(t, 500, res.Code)
		require.Contains(t, res.Body.String(), "internal_error")
		require.NotContains(t, res.Body.String(), "do-not-return")
		require.NotContains(t, res.Body.String(), "fail_test")
		require.Equal(t, before, count())
		exec(`ALTER TABLE analytics_events DROP CONSTRAINT fail_test`)
	})

	t.Run("Punk token to Trekker events by course code", func(t *testing.T) {
		exec(`INSERT INTO courses(code,display_name) VALUES ('DE26_test-1','Integration')`)
		exec(`INSERT INTO labs(course_id,code,display_name) SELECT id,'intro','Intro' FROM courses WHERE code='DE26_test-1'`)
		handler, err := tokens.NewHandler(db, "service-secret")
		require.NoError(t, err)
		mux.Handle(tokens.Path, handler)
		mux.Handle(tokens.RotatePath, handler)
		issue := func(course string) *httptest.ResponseRecorder {
			body, _ := json.Marshal(map[string]any{"course_code": course, "student_id": "integration.student", "telegram_id": 9001})
			return send(tokens.Path, "service-secret", "application/json", string(body))
		}
		response := issue("DE26_test-1")
		require.Equal(t, 200, response.Code, response.Body.String())
		var issued tokens.Result
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &issued))
		require.Equal(t, "DE26_test-1", issued.CourseCode)
		require.True(t, issued.Created)
		require.NotContains(t, response.Body.String(), `"course_id"`)
		event := receipt(send("/api/v2/courses/DE26_test-1/labs/intro/events", issued.Token, "application/json", `{"event_type":"100_lab_finish","_run_id":"integration"}`))
		var enrollmentID, labID int64
		var student, course string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT e.id,l.id,e.student_id,c.code FROM analytics_events a
   JOIN enrollments e ON e.id=a.enrollment_id JOIN courses c ON c.id=a.course_id JOIN labs l ON l.id=a.lab_id WHERE a.id=$1`, event.EventID).Scan(&enrollmentID, &labID, &student, &course))
		require.Equal(t, "integration.student", student)
		require.Equal(t, "DE26_test-1", course)
		require.Equal(t, 403, send(path, issued.Token, "application/json", valid).Code)
		exec(`UPDATE courses SET code='DE27' WHERE code='DE26_test-1'`)
		require.Equal(t, 404, issue("DE26_test-1").Code)
		repeated := issue("DE27")
		require.Equal(t, 200, repeated.Code)
		var after tokens.Result
		require.NoError(t, json.Unmarshal(repeated.Body.Bytes(), &after))
		require.Equal(t, "DE27", after.CourseCode)
		require.Equal(t, issued.Token, after.Token)
		require.False(t, after.Created)
		require.Equal(t, 403, send("/api/v2/courses/DE26_test-1/labs/intro/events", issued.Token, "application/json", valid).Code)
		receipt(send("/api/v2/courses/DE27/labs/intro/events", issued.Token, "application/json", valid))
		rotated := send(tokens.RotatePath, "service-secret", "application/json", `{"course_code":"DE27","student_id":"integration.student","telegram_id":9001}`)
		require.Equal(t, 200, rotated.Code)
		var replacement tokens.RotationResult
		require.NoError(t, json.Unmarshal(rotated.Body.Bytes(), &replacement))
		require.Equal(t, 401, send("/api/v2/courses/DE27/labs/intro/events", issued.Token, "application/json", valid).Code)
		newEvent := receipt(send("/api/v2/courses/DE27/labs/intro/events", replacement.Token, "application/json", valid))
		var newEnrollment int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT enrollment_id FROM analytics_events WHERE id=$1`, newEvent.EventID).Scan(&newEnrollment))
		require.Equal(t, enrollmentID, newEnrollment)
		finish, err := FirstFinish(ctx, db, enrollmentID, labID)
		require.NoError(t, err)
		require.Equal(t, event.EventID, finish.EventID)
	})
}
