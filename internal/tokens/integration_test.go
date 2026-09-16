//go:build integration

package tokens

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestTokenEndpointPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := postgres.Run(ctx, "postgres:17-alpine",
		postgres.WithDatabase("tokens_test"), postgres.WithUsername("test"), postgres.WithPassword("test"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute)))
	require.NoError(t, err)
	defer func() { require.NoError(t, container.Terminate(context.Background())) }()
	require.NoError(t, container.CopyFileToContainer(ctx, "../../sql/schema.sql", "/tmp/schema.sql", 0644))
	code, _, err := container.Exec(ctx, []string{"psql", "-U", "test", "-d", "tokens_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/schema.sql"}, tcexec.Multiplexed())
	require.NoError(t, err)
	require.Zero(t, code)
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(16)
	handler, err := NewHandler(db, "test-service")
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.Handle(Path, handler)
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", Path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-service")
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res
	}
	decode := func(t *testing.T, res *httptest.ResponseRecorder) Result {
		t.Helper()
		require.Equal(t, 200, res.Code, res.Body.String())
		var result Result
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &result))
		return result
	}
	exec := func(query string, args ...any) {
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	count := func(query string) int {
		var n int
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&n))
		return n
	}
	exec(`INSERT INTO courses(code,display_name) VALUES ('A','A'),('B','B')`)

	t.Run("first binding and stable token", func(t *testing.T) {
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'ivan','ivan')`)
		first := decode(t, post(`{"course_id":1,"telegram_id":101,"telegram_username":" @IVAN "}`))
		require.True(t, first.Created)
		require.Equal(t, "ivan", first.StudentID)
		require.Regexp(t, `^knb2_[0-9a-f]{64}$`, first.Token)
		var created time.Time
		require.NoError(t, db.QueryRowContext(ctx, `SELECT created_at FROM student_tokens WHERE token=$1`, first.Token).Scan(&created))
		// Numeric identity wins even if the optional username has changed.
		second := decode(t, post(`{"course_id":1,"telegram_id":101,"telegram_username":"new_name"}`))
		require.False(t, second.Created)
		require.Equal(t, first.Token, second.Token)
		third := decode(t, post(`{"course_id":1,"telegram_id":101}`))
		require.Equal(t, first.Token, third.Token)
		var after, last time.Time
		var requests int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT created_at,last_requested_at,request_count FROM student_tokens WHERE token=$1`, first.Token).Scan(&after, &last, &requests))
		require.Equal(t, created, after)
		require.False(t, last.Before(created))
		require.Equal(t, 3, requests)
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_id) VALUES (2,'ivan.b',101)`)
		other := decode(t, post(`{"course_id":2,"telegram_id":101}`))
		require.True(t, other.Created)
		require.Equal(t, "ivan.b", other.StudentID)
		require.NotEqual(t, first.Token, other.Token)
	})
	t.Run("concurrent requests create exactly one token", func(t *testing.T) {
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'parallel','parallel')`)
		const n = 12
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, n)
		for i := 0; i < n; i++ {
			go func() { <-start; results <- post(`{"course_id":1,"telegram_id":202,"telegram_username":"parallel"}`) }()
		}
		close(start)
		var token string
		created := 0
		for i := 0; i < n; i++ {
			result := decode(t, <-results)
			if result.Created {
				created++
			}
			if token == "" {
				token = result.Token
			}
			require.Equal(t, token, result.Token)
		}
		require.Equal(t, 1, created)
		var requests int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT request_count FROM student_tokens WHERE token=$1`, token).Scan(&requests))
		require.Equal(t, n, requests)
	})
	t.Run("competing Telegram identities cannot steal binding", func(t *testing.T) {
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'race','race')`)
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, id := range []int64{303, 304} {
			go func(id int64) {
				<-start
				results <- post(fmt.Sprintf(`{"course_id":1,"telegram_id":%d,"telegram_username":"race"}`, id))
			}(id)
		}
		close(start)
		success, conflict := 0, 0
		for i := 0; i < 2; i++ {
			res := <-results
			if res.Code == 200 {
				success++
				require.True(t, decode(t, res).Created)
			} else {
				conflict++
				require.Equal(t, 409, res.Code, res.Body.String())
				require.Contains(t, res.Body.String(), "binding_conflict")
			}
		}
		require.Equal(t, 1, success)
		require.Equal(t, 1, conflict)
		require.Equal(t, 1, count(`SELECT count(*) FROM student_tokens t JOIN enrollments e ON e.id=t.enrollment_id WHERE e.student_id='race'`))
	})
	t.Run("same numeric identity does not bind two roster rows", func(t *testing.T) {
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'left','left'),(1,'right','right')`)
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, username := range []string{"left", "right"} {
			go func(username string) {
				<-start
				results <- post(fmt.Sprintf(`{"course_id":1,"telegram_id":400,"telegram_username":%q}`, username))
			}(username)
		}
		close(start)
		one, two := decode(t, <-results), decode(t, <-results)
		require.Equal(t, one.Token, two.Token)
		require.NotEqual(t, one.Created, two.Created)
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE course_id=1 AND telegram_id=400`))
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE student_id IN ('left','right') AND telegram_id IS NULL`))
	})
	t.Run("lookup errors do not write data", func(t *testing.T) {
		before := count(`SELECT count(*) FROM student_tokens`)
		for _, tc := range []struct {
			body   string
			status int
			code   string
		}{
			{`{"course_id":999,"telegram_id":9}`, 404, "course_not_found"},
			{`{"course_id":1,"telegram_id":9}`, 400, "invalid_request"},
			{`{"course_id":1,"telegram_id":9,"telegram_username":"missing"}`, 404, "not_enrolled"},
			{`{"course_id":1,"telegram_id":9,"telegram_username":"ivan"}`, 409, "binding_conflict"},
			{`{"course_id":2,"telegram_id":202,"telegram_username":"parallel"}`, 404, "not_enrolled"},
		} {
			res := post(tc.body)
			require.Equal(t, tc.status, res.Code)
			require.Contains(t, res.Body.String(), tc.code)
		}
		require.Equal(t, before, count(`SELECT count(*) FROM student_tokens`))
	})
	t.Run("failed token insert rolls back first binding and hides database error", func(t *testing.T) {
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'rollback','rollback')`)
		// NOT VALID preserves existing rows but rejects newly generated tokens.
		exec(`ALTER TABLE student_tokens ADD CONSTRAINT simulate_failure CHECK (token NOT LIKE 'knb2_%') NOT VALID`)
		res := post(`{"course_id":1,"telegram_id":505,"telegram_username":"rollback"}`)
		require.Equal(t, 500, res.Code)
		require.Contains(t, res.Body.String(), "internal_error")
		require.NotContains(t, res.Body.String(), "knb2_")
		require.NotContains(t, res.Body.String(), "simulate_failure")
		require.NotContains(t, res.Body.String(), "test-service")
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE student_id='rollback' AND telegram_id IS NULL`))
		exec(`ALTER TABLE student_tokens DROP CONSTRAINT simulate_failure`)
		require.True(t, decode(t, post(`{"course_id":1,"telegram_id":505,"telegram_username":"rollback"}`)).Created)
	})
}
