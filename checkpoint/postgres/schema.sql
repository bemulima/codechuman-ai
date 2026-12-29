-- Apply once using the application's migration tooling and a trusted schema.
CREATE TABLE codechuman_ai_checkpoint_v1 (
    run_key text COLLATE "C" PRIMARY KEY CHECK (run_key ~ '^[0-9a-f]{64}$'),
    fingerprint text COLLATE "C" NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    revision bigint NOT NULL DEFAULT 0 CHECK (revision >= 0),
    lease_until timestamptz,
    step text COLLATE "C" NOT NULL DEFAULT '',
    result_ref text COLLATE "C" NOT NULL DEFAULT ''
        CHECK (octet_length(result_ref) <= 256 AND result_ref ~ '^[a-zA-Z0-9_./:-]*$'),
    done boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (step ~ '^[a-z][a-z0-9_.-]{0,63}$' OR (step = '' AND result_ref = '' AND NOT done)),
    CHECK (NOT done OR lease_until IS NULL)
);
