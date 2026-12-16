BEGIN;
SET LOCAL lock_timeout = '5s';

-- KO deadlines remain runtime-only.
ALTER TABLE character
    ADD COLUMN IF NOT EXISTS is_lying BOOLEAN NOT NULL DEFAULT false;

COMMIT;
