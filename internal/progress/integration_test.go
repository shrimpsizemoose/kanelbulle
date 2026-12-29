//go:build integration

package progress

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestProgressPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := postgres.Run(ctx, "postgres:17-alpine",
		postgres.WithDatabase("progress_test"), postgres.WithUsername("test"), postgres.WithPassword("test"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute)))
	require.NoError(t, err)
	defer func() { require.NoError(t, container.Terminate(context.Background())) }()
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	schema, err := os.ReadFile("../../sql/schema.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(schema))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO courses(id,code,display_name) OVERRIDING SYSTEM VALUE
		VALUES (1,'A','A'),(2,'B','B'),(3,'C','C');
		INSERT INTO labs(id,course_id,code,display_name) OVERRIDING SYSTEM VALUE
		VALUES (1,1,'00','First'),(2,1,'01','Second'),(3,2,'00','Other');
		INSERT INTO enrollments(id,course_id,student_id,telegram_id) OVERRIDING SYSTEM VALUE
		VALUES (1,1,'ivan',123),(2,1,'idle',456),(3,2,'ivan',123),(4,1,'petr',789);
		INSERT INTO student_tokens(enrollment_id,token) VALUES (1,'student-token');
	`)
	require.NoError(t, err)
	mux := testMux(t, db)
	get := func(code string, status int) string {
		req := httptest.NewRequest("GET", "/internal/v2/courses/"+code+"/progress", nil)
		req.Header.Set("Authorization", "Bearer service-secret")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		require.Equal(t, status, res.Code)
		require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
		return res.Body.String()
	}
	require.JSONEq(t, `{"course_code":"C","labs":[],"progress":[]}`, get("C", 200))
	require.JSONEq(t, `{"course_code":"A","labs":[{"code":"00","name":"First"},{"code":"01","name":"Second"}],"progress":[]}`, get("A", 200))
	get("missing", 404)
	_, err = db.ExecContext(ctx, `
		INSERT INTO analytics_events(course_id,lab_id,enrollment_id,run_id,event_type,received_at,document) VALUES
		(1,1,1,'r1','100_lab_finish','2026-01-01 10:00:00+03','{"private":true}'),
		(1,1,1,'r1','100_lab_finish','2026-01-01 11:00:00+03','{}'),
		(1,1,1,'r2','000_lab_start','2026-01-01 12:00:00+03','{}'),
		(1,2,1,'r1','step','2026-01-01 13:00:00+03','{}'),
		(1,1,4,'r1','000_lab_start','2026-01-01 14:00:00+03','{}'),
		(2,3,3,'r1','100_lab_finish','2026-01-01 14:00:00+03','{}');
	`)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"course_code":"A",
		"labs":[{"code":"00","name":"First"},{"code":"01","name":"Second"}],
		"progress":[
			{"student_id":"ivan","lab_code":"00","event_count":3,"runs":2,"first_finish_at":"2026-01-01T07:00:00Z","last_event_at":"2026-01-01T09:00:00Z"},
			{"student_id":"petr","lab_code":"00","event_count":1,"runs":1,"first_finish_at":null,"last_event_at":"2026-01-01T11:00:00Z"},
			{"student_id":"ivan","lab_code":"01","event_count":1,"runs":1,"first_finish_at":null,"last_event_at":"2026-01-01T10:00:00Z"}
		]
	}`, get("A", 200))
}
