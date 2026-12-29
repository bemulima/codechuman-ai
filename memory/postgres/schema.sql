-- Optional application migration. Use the same trusted schema on every connection.
-- There is one current row per logical slot, without a historical value log.
CREATE TABLE codechuman_ai_memory_v1 (
    slot_id text COLLATE "C" PRIMARY KEY CHECK (slot_id ~ '^[0-9a-f]{64}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    status text COLLATE "C" NOT NULL CHECK (status IN ('confirmed', 'revoked', 'forgotten')),
    origin_digest text COLLATE "C" NOT NULL,
    source_ref text COLLATE "C" NOT NULL,
    source_revision bigint NOT NULL,
    consent_ref text COLLATE "C" NOT NULL,
    ticket_digest text COLLATE "C" NOT NULL,
    expires_ms bigint NOT NULL,
    value_json text NOT NULL,
    CHECK (
        (status = 'confirmed'
          AND origin_digest ~ '^[0-9a-f]{64}$' AND ticket_digest ~ '^[0-9a-f]{64}$'
          AND source_ref ~ '^[a-zA-Z0-9_./:-]{1,128}$' AND source_revision > 0
          AND consent_ref ~ '^[a-zA-Z0-9_./:-]{1,128}$'
          AND expires_ms BETWEEN 1 AND 253402300799999
          AND octet_length(value_json) BETWEEN 1 AND 4096)
        OR
        (status IN ('revoked', 'forgotten') AND revision >= 2
          AND origin_digest = '' AND source_ref = '' AND source_revision = 0
          AND consent_ref = '' AND ticket_digest = '' AND expires_ms = 0
          AND value_json = '')
    )
);
