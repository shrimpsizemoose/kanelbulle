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

	_ "github.com/lib/pq"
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
		require.NotEmpty(t, result.CourseCode)
		require.NotContains(t, res.Body.String(), `"course_id"`)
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

	t.Run("first enrollment and stable token", func(t *testing.T) {
		first := decode(t, post(`{"course_code":"A","telegram_id":101,"student_id":"ivan"}`))
		require.True(t, first.Created)
		require.Equal(t, "A", first.CourseCode)
		require.Equal(t, "ivan", first.StudentID)
		require.Regexp(t, `^knb2-[1-9A-HJ-NP-Za-km-z]{4}(-[1-9A-HJ-NP-Za-km-z]{4}){10}$`, first.Token)
		var created time.Time
		require.NoError(t, db.QueryRowContext(ctx, `SELECT created_at FROM student_tokens WHERE token=$1`, first.Token).Scan(&created))
		// The complete identity must match on every request.
		second := decode(t, post(`{"course_code":"A","telegram_id":101,"student_id":"ivan"}`))
		require.False(t, second.Created)
		require.Equal(t, first.Token, second.Token)
		third := decode(t, post(`{"course_code":"A","student_id":"ivan","telegram_id":101}`))
		require.Equal(t, first.Token, third.Token)
		var after, last time.Time
		var requests int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT created_at,last_requested_at,request_count FROM student_tokens WHERE token=$1`, first.Token).Scan(&after, &last, &requests))
		require.Equal(t, created, after)
		require.False(t, last.Before(created))
		require.Equal(t, 3, requests)
		other := decode(t, post(`{"course_code":"B","student_id":"ivan","telegram_id":101}`))
		require.True(t, other.Created)
		require.Equal(t, "B", other.CourseCode)
		require.Equal(t, "ivan", other.StudentID)
		require.NotEqual(t, first.Token, other.Token)
	})
	t.Run("prefix changes only affect new tokens", func(t *testing.T) {
		exec(`INSERT INTO courses(code,display_name,token_prefix) VALUES ('PREFIX','Prefix','npl-rt1-')`)
		body := `{"course_code":"PREFIX","student_id":"one","telegram_id":901}`
		first := decode(t, post(body))
		require.Regexp(t, `^npl-rt1-[1-9A-HJ-NP-Za-km-z]{4}(-[1-9A-HJ-NP-Za-km-z]{4}){10}$`, first.Token)
		exec(`UPDATE courses SET token_prefix='next-' WHERE code='PREFIX'`)
		require.Equal(t, first.Token, decode(t, post(body)).Token)
		second := decode(t, post(`{"course_code":"PREFIX","student_id":"two","telegram_id":902}`))
		require.True(t, strings.HasPrefix(second.Token, "next-"))
		legacy := "knb2_" + strings.Repeat("a", 64)
		exec(`UPDATE student_tokens SET token=$1 WHERE token=$2`, legacy, first.Token)
		require.Equal(t, legacy, decode(t, post(body)).Token)
	})

	t.Run("existing enrollment without token", func(t *testing.T) {
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_id) VALUES (1,'existing',606)`)
		first := decode(t, post(`{"course_code":"A","student_id":"existing","telegram_id":606}`))
		require.True(t, first.Created)
		require.Equal(t, "A", first.CourseCode)
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE student_id='existing'`))
	})
	t.Run("concurrent requests create exactly one token", func(t *testing.T) {
		const n = 12
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, n)
		for i := 0; i < n; i++ {
			go func() { <-start; results <- post(`{"course_code":"A","telegram_id":202,"student_id":"parallel"}`) }()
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
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE student_id='parallel'`))
		var requests int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT request_count FROM student_tokens WHERE token=$1`, token).Scan(&requests))
		require.Equal(t, n, requests)
	})
	t.Run("competing Telegram identities cannot steal binding", func(t *testing.T) {
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, id := range []int64{303, 304} {
			go func(id int64) {
				<-start
				results <- post(fmt.Sprintf(`{"course_code":"A","telegram_id":%d,"student_id":"race"}`, id))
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

	t.Run("same Telegram ID cannot create two students", func(t *testing.T) {
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, student := range []string{"left", "right"} {
			go func(student string) {
				<-start
				results <- post(fmt.Sprintf(`{"course_code":"A","telegram_id":400,"student_id":%q}`, student))
			}(student)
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
				require.Equal(t, 409, res.Code)
			}
		}
		require.Equal(t, 1, success)
		require.Equal(t, 1, conflict)
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE course_id=1 AND telegram_id=400`))
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE student_id IN ('left','right')`))
	})
	t.Run("lookup errors do not write data", func(t *testing.T) {
		before := count(`SELECT count(*) FROM student_tokens`)
		enrollmentsBefore := count(`SELECT count(*) FROM enrollments`)
		for _, tc := range []struct {
			body   string
			status int
			code   string
		}{
			{`{"course_code":"missing","telegram_id":9,"student_id":"new"}`, 404, "course_not_found"},
			{`{"course_code":"A","telegram_id":9}`, 400, "invalid_request"},
			{`{"course_code":"A","telegram_id":101,"student_id":"different"}`, 409, "binding_conflict"},
			{`{"course_code":"A","telegram_id":9,"student_id":"ivan"}`, 409, "binding_conflict"},
			{`{"course_code":"A","telegram_id":202,"student_id":"ivan"}`, 409, "binding_conflict"},
		} {
			res := post(tc.body)
			require.Equal(t, tc.status, res.Code)
			require.Contains(t, res.Body.String(), tc.code)
		}
		require.Equal(t, before, count(`SELECT count(*) FROM student_tokens`))
		require.Equal(t, enrollmentsBefore, count(`SELECT count(*) FROM enrollments`))
		require.Equal(t, 1, count(`SELECT count(*) FROM enrollments WHERE course_id=1 AND student_id='ivan' AND telegram_id=101`))
		require.Equal(t, 3, count(`SELECT request_count FROM student_tokens t JOIN enrollments e ON e.id=t.enrollment_id WHERE e.course_id=1 AND e.student_id='ivan'`))
	})
	t.Run("failed token insert rolls back enrollment and hides database error", func(t *testing.T) {
		// NOT VALID preserves existing rows but rejects newly generated tokens.
		exec(`ALTER TABLE student_tokens ADD CONSTRAINT simulate_failure CHECK (token NOT LIKE 'knb2-%') NOT VALID`)
		res := post(`{"course_code":"A","telegram_id":505,"student_id":"rollback"}`)
		require.Equal(t, 500, res.Code)
		require.Contains(t, res.Body.String(), "internal_error")
		require.NotContains(t, res.Body.String(), "knb2-")
		require.NotContains(t, res.Body.String(), "simulate_failure")
		require.NotContains(t, res.Body.String(), "test-service")
		require.Zero(t, count(`SELECT count(*) FROM enrollments WHERE student_id='rollback'`))
		exec(`ALTER TABLE student_tokens DROP CONSTRAINT simulate_failure`)
		require.True(t, decode(t, post(`{"course_code":"A","telegram_id":505,"student_id":"rollback"}`)).Created)
	})
	t.Run("rotation", func(t *testing.T) {
		mux.Handle(RotatePath, handler)
		rotate := func(body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", RotatePath, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer test-service")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		}
		exec(`INSERT INTO courses(code,display_name) VALUES ('ROT','Rotation')`)
		body := `{"course_code":"ROT","student_id":"rotate","telegram_id":8001}`
		first := decode(t, post(body))
		exec(`UPDATE courses SET token_prefix='npl-rt1-' WHERE code='ROT'`)
		var before string
		state := func() string {
			var value string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT (to_jsonb(t)-'token')::text FROM student_tokens t JOIN enrollments e ON e.id=t.enrollment_id JOIN courses c ON c.id=e.course_id WHERE c.code='ROT'`).Scan(&value))
			return value
		}
		before = state()
		res := rotate(body)
		replacement := decode(t, res)
		require.NotContains(t, res.Body.String(), `"created"`)
		require.NotContains(t, res.Body.String(), `"rotated"`)
		require.NotEqual(t, first.Token, replacement.Token)
		require.True(t, strings.HasPrefix(replacement.Token, "npl-rt1-"))
		require.Equal(t, before, state())
		require.Equal(t, replacement.Token, decode(t, post(body)).Token)
		next := decode(t, rotate(body))
		require.NotEqual(t, replacement.Token, next.Token)
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_id) SELECT id,'empty',8002 FROM courses WHERE code='ROT'`)
		for _, tc := range []struct {
			body   string
			status int
			code   string
		}{
			{`{"course_code":"MISSING","student_id":"rotate","telegram_id":8001}`, 404, "course_not_found"},
			{`{"course_code":"ROT","student_id":"missing","telegram_id":8003}`, 404, "token_not_found"},
			{`{"course_code":"ROT","student_id":"empty","telegram_id":8002}`, 404, "token_not_found"},
			{`{"course_code":"ROT","student_id":"rotate","telegram_id":8003}`, 409, "binding_conflict"},
			{`{"course_code":"ROT","student_id":"missing","telegram_id":8001}`, 409, "binding_conflict"},
			{`{"course_code":"ROT","student_id":"rotate","telegram_id":8002}`, 409, "binding_conflict"},
		} {
			res := rotate(tc.body)
			require.Equal(t, tc.status, res.Code, res.Body.String())
			require.Contains(t, res.Body.String(), tc.code)
		}
		exec(`ALTER TABLE student_tokens ADD CONSTRAINT rotation_failure CHECK (token NOT LIKE 'npl-rt1-%') NOT VALID`)
		before = state()
		failed := rotate(body)
		require.Equal(t, 500, failed.Code)
		require.NotContains(t, failed.Body.String(), "npl-rt1-")
		require.NotContains(t, failed.Body.String(), "rotation_failure")
		require.Equal(t, before, state())
		exec(`ALTER TABLE student_tokens DROP CONSTRAINT rotation_failure`)
		require.Equal(t, next.Token, decode(t, post(body)).Token)

		start := make(chan struct{})
		rotations := make(chan *httptest.ResponseRecorder, 6)
		issues := make(chan *httptest.ResponseRecorder, 6)
		for i := 0; i < 6; i++ {
			go func() { <-start; rotations <- rotate(body) }()
			go func() { <-start; issues <- post(body) }()
		}
		close(start)
		seen := map[string]bool{}
		for i := 0; i < 6; i++ {
			token := decode(t, <-rotations).Token
			require.False(t, seen[token])
			seen[token] = true
			require.False(t, decode(t, <-issues).Created)
		}
		require.True(t, seen[decode(t, post(body)).Token])
		require.Equal(t, 2, count(`SELECT count(*) FROM enrollments e JOIN courses c ON c.id=e.course_id WHERE c.code='ROT'`))
		require.Equal(t, 1, count(`SELECT count(*) FROM student_tokens t JOIN enrollments e ON e.id=t.enrollment_id JOIN courses c ON c.id=e.course_id WHERE c.code='ROT'`))
	})

}
