BEGIN;
SET LOCAL lock_timeout = '5s';

ALTER TABLE character
    ADD COLUMN IF NOT EXISTS action_cooldowns JSONB NOT NULL DEFAULT '{}'::jsonb;

COMMIT;
