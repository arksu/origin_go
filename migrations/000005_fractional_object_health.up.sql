-- Use the updated server with a fresh or explicitly reset development database.
-- NULL is reserved for special dropped items; definition-backed objects require
-- an explicitly saved HP value. There is no definition-based backfill.
BEGIN;

SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    -- Avoid revalidating an already upgraded table on the first tracked startup.
    IF EXISTS (SELECT FROM pg_attribute
               WHERE attrelid = 'object'::regclass AND attname = 'hp'
                 AND atttypid = 'double precision'::regtype) THEN
        RETURN;
    END IF;

    ALTER TABLE object
        DROP CONSTRAINT IF EXISTS object_hp_check,
        ALTER COLUMN hp TYPE DOUBLE PRECISION USING hp::double precision,
        ADD CONSTRAINT object_hp_check
            CHECK (hp >= 0 AND hp < 'Infinity'::double precision);
END $$;

COMMIT;
