ALTER TABLE courses
    ADD COLUMN token_prefix TEXT NOT NULL DEFAULT 'knb2-'
    CONSTRAINT courses_token_prefix_format CHECK (token_prefix ~ '^[A-Za-z0-9][A-Za-z0-9-]{0,30}-$');
