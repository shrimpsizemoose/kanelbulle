version := `git describe --tags --always --dirty 2>/dev/null || echo "dev"`

_:
	@just --list

echo-version:
	@echo current version = {{version}}

build:
	go build -o bin/server ./cmd/server

docker-build:
	VERSION={{version}} docker compose build server

docker-push:
	VERSION={{version}} docker compose push server

clean:
	rm -rf bin/

tell-dependabot-issues:
	@printf "STATE\tSEVERITY\tPACKAGE\tFIXED IN\tSUMMARY\n" | expand -t 12,22,56,66
	@gh api repos/shrimpsizemoose/kanelbulle/dependabot/alerts \
		--jq 'sort_by(.security_advisory.severity | {critical:0,high:1,medium:2,low:3}[.]) | .[] | [.state, .security_advisory.severity, .dependency.package.name, (.security_vulnerability.first_patched_version.identifier // "n/a"), .security_advisory.summary] | @tsv' \
		| expand -t 12,22,56,66

# Disposable PostgreSQL 17 schema/token/event tests; never uses the application database.
test-db:
	go test -tags=integration -count=1 -timeout=5m ./...

# Operator action: start only the isolated local development database.
db-up:
	docker compose -f compose.v2-dev.yaml up -d --wait postgres

# Read the explicitly selected database identity and existing tables. Requires psql.
db-info:
	@psql --dbname="${KANELBULLE_DATABASE_URL:?Set KANELBULLE_DATABASE_URL explicitly}" -X --set=ON_ERROR_STOP=1 --command='SELECT current_database(), current_user;' --command='\dt public.*'

# Operator action: apply the schema once to an empty database. Requires psql.
db-init:
	@psql --dbname="${KANELBULLE_DATABASE_URL:?Set KANELBULLE_DATABASE_URL explicitly}" -X --set=ON_ERROR_STOP=1 --single-transaction --file=sql/schema.sql

# Fast endpoint validation tests; no database connection.
test:
	go test ./...

# Run v2 locally after user-run db-init; requires database URL and service token.
serve:
	go run ./cmd/server

# Apply the course handle constraint to an existing database once.
db-course-codes:
	@psql --dbname="${KANELBULLE_DATABASE_URL:?Set KANELBULLE_DATABASE_URL explicitly}" -X --set=ON_ERROR_STOP=1 --single-transaction --file=sql/002_course_code_format.sql

# Require numeric Telegram bindings and remove obsolete username matching.
db-pank-enrollments:
	@psql --dbname="${KANELBULLE_DATABASE_URL:?Set KANELBULLE_DATABASE_URL explicitly}" -X --set=ON_ERROR_STOP=1 --single-transaction --file=sql/003_punk_enrollments.sql

# Set the default prefix for existing courses; existing tokens remain unchanged.
db-token-prefix:
	@psql --dbname="${KANELBULLE_DATABASE_URL:?Set KANELBULLE_DATABASE_URL explicitly}" -X --set=ON_ERROR_STOP=1 --single-transaction --file=sql/004_course_token_prefix.sql
