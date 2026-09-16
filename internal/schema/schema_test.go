//go:build integration

package schema

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Only a disposable container DSN is used, never application configuration.
func TestSchema(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	container, err := postgres.Run(ctx, "postgres:17-alpine",
		postgres.WithDatabase("schema_test"), postgres.WithUsername("test"), postgres.WithPassword("test"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute)))
	require.NoError(t, err)
	defer func() { require.NoError(t, container.Terminate(context.Background())) }()
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	// Exercise the same psql flags and SQL file as just db-init.
	require.NoError(t, container.CopyFileToContainer(ctx, "../../docs/v2/schema.sql", "/tmp/schema.sql", 0644))
	code, _, err := container.Exec(ctx, []string{"psql", "-U", "test", "-d", "schema_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/schema.sql"})
	require.NoError(t, err)
	require.Zero(t, code)
	exec := func(query string, args ...any) {
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	scalar := func(query string) int {
		var n int
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&n))
		return n
	}
	exec(`INSERT INTO courses(code,display_name) VALUES ('A','A'),('B','B')`)
	exec(`INSERT INTO enrollments(course_id,student_id,telegram_id) VALUES (1,'ivan',123),(2,'ivan',123)`)
	_, err = db.ExecContext(ctx, `INSERT INTO enrollments(course_id,student_id,telegram_id) VALUES (1,'other',123)`)
	require.Error(t, err)
	exec(`INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'pending','someone')`)
	_, err = db.ExecContext(ctx, `INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'duplicate','someone')`)
	require.Error(t, err)
	exec(`INSERT INTO labs(course_id,code,display_name) VALUES (1,'01','First'),(2,'01','First')`)
	for _, ids := range []string{"1,2,1", "1,1,2"} {
		_, err = db.ExecContext(ctx, `INSERT INTO analytics_events(course_id,enrollment_id,lab_id,run_id,event_type,document) VALUES (`+ids+`,'run','custom','{}')`)
		require.Error(t, err)
	}
	document := `{ "_run_id": "run", "local_datetime": "arbitrary", "custom": {"large": 9007199254740993} }`
	for _, event := range []string{"100_lab_finish", "custom", "100_lab_finish", "000_lab_start"} {
		exec(`INSERT INTO analytics_events(course_id,enrollment_id,lab_id,run_id,event_type,document) VALUES (1,1,1,'run',$1,$2)`, event, document)
	}
	require.Equal(t, 4, scalar(`SELECT count(*) FROM analytics_events`))
	var stored string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT document::text FROM analytics_events ORDER BY id LIMIT 1`).Scan(&stored))
	require.Equal(t, document, stored)
	exec(`INSERT INTO student_tokens(enrollment_id,token) VALUES (1,'test-token')`)
	_, err = db.ExecContext(ctx, `INSERT INTO student_tokens(enrollment_id,token) VALUES (1,'another-token')`)
	require.Error(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO student_tokens(enrollment_id,token) VALUES (2,'test-token')`)
	require.Error(t, err)
	// A second initialization fails rather than replacing existing data.
	code, _, err = container.Exec(ctx, []string{"psql", "-U", "test", "-d", "schema_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/schema.sql"})
	require.NoError(t, err)
	require.NotZero(t, code)
	require.Equal(t, 4, scalar(`SELECT count(*) FROM analytics_events`))
	// A late SQL error must roll back earlier DDL, as promised by the recipe.
	body, err := os.ReadFile("../../docs/v2/schema.sql")
	require.NoError(t, err)
	exec(`CREATE DATABASE rollback_test`)
	require.NoError(t, container.CopyToContainer(ctx, append(body, []byte("\nSELECT 1/0;\n")...), "/tmp/failing.sql", 0644))
	code, _, err = container.Exec(ctx, []string{"psql", "-U", "test", "-d", "rollback_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/failing.sql"})
	require.NoError(t, err)
	require.NotZero(t, code)
	code, _, err = container.Exec(ctx, []string{"psql", "-U", "test", "-d", "rollback_test", "-X", "--set=ON_ERROR_STOP=1", "-c", `DO $$ BEGIN IF EXISTS (SELECT FROM pg_tables WHERE schemaname='public') THEN RAISE EXCEPTION 'partial schema'; END IF; END $$;`})
	require.NoError(t, err)
	require.Zero(t, code)
}
