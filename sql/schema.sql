-- Apply once to an empty database via just db-init.
CREATE TABLE courses (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code TEXT NOT NULL UNIQUE CONSTRAINT courses_code_format CHECK (code ~ '^[A-Za-z0-9_-]{1,64}$'),
    display_name TEXT NOT NULL CHECK (length(btrim(display_name)) BETWEEN 1 AND 200)
);

CREATE TABLE enrollments (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    course_id BIGINT NOT NULL REFERENCES courses(id),
    student_id TEXT NOT NULL CHECK (length(student_id) BETWEEN 1 AND 128 AND student_id = btrim(student_id)),
    telegram_id BIGINT CHECK (telegram_id > 0),
    telegram_username TEXT CHECK (
        telegram_username ~ '^[a-z0-9_]{1,64}$'
    ),
    CHECK (telegram_id IS NOT NULL OR telegram_username IS NOT NULL),
    UNIQUE (course_id, student_id),
    UNIQUE (course_id, telegram_id),
    UNIQUE (course_id, id)
);

-- Bound usernames are metadata; only unbound matches must be unique.
CREATE UNIQUE INDEX enrollments_unbound_username
    ON enrollments (course_id, telegram_username) WHERE telegram_id IS NULL;

CREATE TABLE labs (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    course_id BIGINT NOT NULL REFERENCES courses(id),
    code TEXT NOT NULL CHECK (code ~ '^[A-Za-z0-9_-]{1,64}$'),
    display_name TEXT NOT NULL CHECK (length(btrim(display_name)) BETWEEN 1 AND 200),
    UNIQUE (course_id, code),
    UNIQUE (course_id, id)
);

CREATE TABLE student_tokens (
    enrollment_id BIGINT PRIMARY KEY REFERENCES enrollments(id),
    token TEXT NOT NULL UNIQUE CHECK (length(token) > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    last_requested_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    request_count BIGINT NOT NULL DEFAULT 1 CHECK (request_count > 0)
);

CREATE TABLE analytics_events (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    course_id BIGINT NOT NULL,
    enrollment_id BIGINT NOT NULL,
    lab_id BIGINT NOT NULL,
    run_id TEXT NOT NULL CHECK (length(run_id) BETWEEN 1 AND 128 AND run_id = btrim(run_id)),
    event_type TEXT NOT NULL CHECK (length(event_type) BETWEEN 1 AND 128 AND event_type = btrim(event_type)),
    received_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    -- JSON preserves the original text, unlike JSONB.
    document JSON NOT NULL CHECK (json_typeof(document) = 'object'),
    FOREIGN KEY (course_id, enrollment_id) REFERENCES enrollments(course_id, id),
    FOREIGN KEY (course_id, lab_id) REFERENCES labs(course_id, id)
);

CREATE INDEX analytics_events_course_history ON analytics_events(course_id, id DESC);
CREATE INDEX analytics_events_lab_history ON analytics_events(course_id, lab_id, id DESC);
CREATE INDEX analytics_events_enrollment_history ON analytics_events(enrollment_id, id DESC);
CREATE INDEX analytics_events_run_history ON analytics_events(enrollment_id, lab_id, run_id, id);
CREATE INDEX analytics_events_first_finish
    ON analytics_events(enrollment_id, lab_id, received_at, id)
    WHERE event_type = '100_lab_finish';
