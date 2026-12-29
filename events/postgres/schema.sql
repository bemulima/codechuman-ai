-- Optional migration. Install after memory/postgres/schema.sql in the same
-- trusted schema and transaction. Only committed changes become visible.
CREATE TABLE codechuman_ai_outbox_v1 (
    slot_id text COLLATE "C" NOT NULL CHECK (slot_id ~ '^[0-9a-f]{64}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    status text COLLATE "C" NOT NULL CHECK (status IN ('confirmed','revoked','forgotten')),
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    attempt bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (slot_id,revision)
);
CREATE INDEX codechuman_ai_outbox_ready_v1 ON codechuman_ai_outbox_v1(available_at);

CREATE FUNCTION codechuman_ai_notify_v1() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    INSERT INTO codechuman_ai_outbox_v1 (slot_id,revision,status)
        VALUES (NEW.slot_id,NEW.revision,NEW.status);
    RETURN NEW;
END;
$$;

CREATE TRIGGER codechuman_ai_change_v1
    AFTER INSERT OR UPDATE OF revision ON codechuman_ai_memory_v1
    FOR EACH ROW EXECUTE FUNCTION codechuman_ai_notify_v1();

-- Seed existing slots without copying values, origins or evidence.
INSERT INTO codechuman_ai_outbox_v1 (slot_id,revision,status)
    SELECT slot_id,revision,status FROM codechuman_ai_memory_v1
    ON CONFLICT DO NOTHING;
