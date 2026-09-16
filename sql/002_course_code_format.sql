-- Apply once to databases created before the course handle constraint.
ALTER TABLE courses ADD CONSTRAINT courses_code_format
    CHECK (code ~ '^[A-Za-z0-9_-]{1,64}$');
