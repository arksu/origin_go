BEGIN;

SET LOCAL lock_timeout = '5s';

-- Alter the partitioned parent so every region partition preserves uint32 quality.
DO $$
BEGIN
    -- Avoid revalidating an already upgraded table on the first tracked startup.
    IF EXISTS (SELECT FROM pg_attribute
               WHERE attrelid = 'object'::regclass AND attname = 'quality'
                 AND atttypid = 'bigint'::regtype) THEN
        RETURN;
    END IF;

    ALTER TABLE object
        DROP CONSTRAINT IF EXISTS object_quality_check,
        ALTER COLUMN quality TYPE BIGINT USING quality::bigint,
        ADD CONSTRAINT object_quality_check
            CHECK (quality BETWEEN 0 AND 4294967295);
END $$;

COMMIT;
