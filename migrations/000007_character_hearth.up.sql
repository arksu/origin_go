BEGIN;

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS character_hearth
(
	character_id BIGINT PRIMARY KEY
		REFERENCES character (id) ON DELETE RESTRICT,
	object_region INT NOT NULL,
	object_id BIGINT NOT NULL,
	CONSTRAINT character_hearth_object_unique UNIQUE (object_region, object_id),
	CONSTRAINT character_hearth_object_fk FOREIGN KEY (object_region, object_id)
		REFERENCES object (region, id) ON DELETE RESTRICT
);

COMMIT;
