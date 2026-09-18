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
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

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
	require.NoError(t, container.CopyFileToContainer(ctx, "../../sql/schema.sql", "/tmp/schema.sql", 0644))
	code, _, err := container.Exec(ctx, []string{"psql", "-U", "test", "-d", "schema_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/schema.sql"}, tcexec.Multiplexed())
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
	_, err = db.ExecContext(ctx, `INSERT INTO enrollments(course_id,student_id) VALUES (1,'unbound')`)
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
	t.Run("upgrade course token prefix", func(t *testing.T) {
		exec(`ALTER TABLE courses DROP COLUMN token_prefix`)
		migration, err := os.ReadFile("../../sql/004_course_token_prefix.sql")
		require.NoError(t, err)
		exec(string(migration))
		var prefix, token string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT token_prefix FROM courses WHERE id=1`).Scan(&prefix))
		require.Equal(t, "knb2-", prefix)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT token FROM student_tokens WHERE enrollment_id=1`).Scan(&token))
		require.Equal(t, "test-token", token)
		for _, invalid := range []string{"", "no_dash", "trailing-\n", "-start-"} {
			_, err := db.ExecContext(ctx, `UPDATE courses SET token_prefix=$1 WHERE id=1`, invalid)
			require.Error(t, err, invalid)
		}
	})

	// Reinitialization must preserve existing data.
	code, _, err = container.Exec(ctx, []string{"psql", "-U", "test", "-d", "schema_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/schema.sql"}, tcexec.Multiplexed())
	require.NoError(t, err)
	require.NotZero(t, code)
	require.Equal(t, 4, scalar(`SELECT count(*) FROM analytics_events`))
	// A late SQL error must roll back earlier DDL.
	body, err := os.ReadFile("../../sql/schema.sql")
	require.NoError(t, err)
	exec(`CREATE DATABASE rollback_test`)
	require.NoError(t, container.CopyToContainer(ctx, append(body, []byte("\nSELECT 1/0;\n")...), "/tmp/failing.sql", 0644))
	code, _, err = container.Exec(ctx, []string{"psql", "-U", "test", "-d", "rollback_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/failing.sql"}, tcexec.Multiplexed())
	require.NoError(t, err)
	require.NotZero(t, code)
	code, _, err = container.Exec(ctx, []string{"psql", "-U", "test", "-d", "rollback_test", "-X", "--set=ON_ERROR_STOP=1", "-c", `DO $$ BEGIN IF EXISTS (SELECT FROM pg_tables WHERE schemaname='public') THEN RAISE EXCEPTION 'partial schema'; END IF; END $$;`}, tcexec.Multiplexed())
	require.NoError(t, err)
	require.Zero(t, code)

	t.Run("upgrade Pank enrollments", func(t *testing.T) {
		exec(`ALTER TABLE enrollments ALTER COLUMN telegram_id DROP NOT NULL,
   ADD COLUMN telegram_username TEXT,
   ADD CONSTRAINT old_identity CHECK(telegram_id IS NOT NULL OR telegram_username IS NOT NULL)`)
		exec(`CREATE UNIQUE INDEX enrollments_unbound_username ON enrollments(course_id,telegram_username) WHERE telegram_id IS NULL`)
		exec(`INSERT INTO enrollments(course_id,student_id,telegram_username) VALUES (1,'pending','pending')`)
		require.NoError(t, container.CopyFileToContainer(ctx, "../../sql/003_punk_enrollments.sql", "/tmp/pank.sql", 0644))
		apply := func() int {
			code, _, err := container.Exec(ctx, []string{"psql", "-U", "test", "-d", "schema_test", "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=/tmp/pank.sql"}, tcexec.Multiplexed())
			require.NoError(t, err)
			return code
		}
		require.NotZero(t, apply())
		require.Equal(t, 1, scalar(`SELECT count(*) FROM information_schema.columns WHERE table_name='enrollments' AND column_name='telegram_username'`))
		exec(`UPDATE enrollments SET telegram_id=789 WHERE student_id='pending'`)
		require.Zero(t, apply())
		require.Zero(t, scalar(`SELECT count(*) FROM information_schema.columns WHERE table_name='enrollments' AND column_name='telegram_username'`))
		require.Equal(t, 1, scalar(`SELECT count(*) FROM student_tokens WHERE token='test-token'`))
		require.Equal(t, 4, scalar(`SELECT count(*) FROM analytics_events`))
		_, err := db.ExecContext(ctx, `INSERT INTO enrollments(course_id,student_id) VALUES (1,'missing-telegram')`)
		require.Error(t, err)
	})
}
