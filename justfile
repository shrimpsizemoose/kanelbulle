version := `git describe --tags --always --dirty 2>/dev/null || echo "dev"`
ldflags := "-X github.com/shrimpsizemoose/kanelbulle/internal/version.Version=" + version

_:
	@just --list

echo-version:
	@echo current version = {{version}}

get-pods:
	kubectl get pods -n kanelbulle

build: build-bot build-server build-exporter

build-bot:
	go build -ldflags "{{ldflags}}" -o bin/bot ./cmd/bot

build-server:
	go build -ldflags "{{ldflags}}" -o bin/server ./cmd/server

build-exporter:
	go build -ldflags "{{ldflags}}" -o bin/exporter ./cmd/exporter

docker-build:
	VERSION={{version}} docker compose build bot server

docker-push:
	VERSION={{version}} docker compose push bot server

clean:
	rm -rf bin/

tell-dependabot-issues:
	@printf "STATE\tSEVERITY\tPACKAGE\tFIXED IN\tSUMMARY\n" | expand -t 12,22,56,66
	@gh api repos/shrimpsizemoose/kanelbulle/dependabot/alerts \
		--jq 'sort_by(.security_advisory.severity | {critical:0,high:1,medium:2,low:3}[.]) | .[] | [.state, .security_advisory.severity, .dependency.package.name, (.security_vulnerability.first_patched_version.identifier // "n/a"), .security_advisory.summary] | @tsv' \
		| expand -t 12,22,56,66

# Disposable PostgreSQL 17 schema/token/event tests; never uses the application database.
test-db:
	go test -tags=integration -count=1 -timeout=5m ./internal/schema ./internal/tokens ./internal/events

# Operator action: start only the isolated local development database.
db-up:
	docker compose -f compose.v2-dev.yaml up -d --wait postgres

# Read the explicitly selected database identity and existing tables. Requires psql.
db-info:
	@PGDATABASE="${KANELBULLE_DATABASE_URL:?Set KANELBULLE_DATABASE_URL explicitly}" psql -X --set=ON_ERROR_STOP=1 --command='SELECT current_database(), current_user;' --command='\dt public.*'

# Operator action: apply the schema once to an empty database. Requires psql.
db-init:
	@PGDATABASE="${KANELBULLE_DATABASE_URL:?Set KANELBULLE_DATABASE_URL explicitly}" psql -X --set=ON_ERROR_STOP=1 --single-transaction --file=sql/schema.sql

# Fast endpoint validation tests; no database connection.
test:
	go test ./internal/tokens ./internal/events ./cmd/server

# Run v2 locally after user-run db-init; requires database URL and service token.
serve:
	go run ./cmd/server
