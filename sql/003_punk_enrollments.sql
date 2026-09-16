-- Apply once to an existing v2 database. Unbound rows must be resolved first.
ALTER TABLE enrollments
    ALTER COLUMN telegram_id SET NOT NULL,
    DROP COLUMN telegram_username;
