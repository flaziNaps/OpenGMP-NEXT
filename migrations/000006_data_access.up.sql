BEGIN;
CREATE TABLE data_access (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 owner_id uuid NOT NULL REFERENCES users(id),
 digest bytea NOT NULL UNIQUE CHECK(octet_length(digest)=32),
 expires_at timestamptz NOT NULL,
 state text NOT NULL DEFAULT 'PREPARING' CHECK(state IN ('PREPARING','GRANTED','RELEASED')),
 runtime_key text UNIQUE,
 recovery bytea NOT NULL CHECK(octet_length(recovery)=32),
 container_id text,
 disabled boolean NOT NULL DEFAULT false,
 changed_at timestamptz NOT NULL DEFAULT now(),
 CHECK (state <> 'GRANTED' OR (runtime_key IS NOT NULL AND container_id IS NOT NULL))
);
CREATE TABLE access_entries (
 access_id uuid NOT NULL REFERENCES data_access(id),
 file_id uuid NOT NULL REFERENCES files(id),
 dataset_id uuid REFERENCES datasets(id),
 version_id uuid REFERENCES model_versions(id),
 path text NOT NULL,
 size_bytes bigint NOT NULL CHECK(size_bytes>=0),
 sha256 text NOT NULL,
 PRIMARY KEY(access_id,path)
);
CREATE INDEX ON access_entries(file_id);
CREATE INDEX ON access_entries(dataset_id);
CREATE INDEX ON access_entries(version_id);
CREATE INDEX ON data_access(expires_at) WHERE state='PREPARING' AND runtime_key IS NULL;
CREATE VIEW occupied_assets AS SELECT e.* FROM access_entries e JOIN data_access a ON a.id=e.access_id WHERE a.state<>'RELEASED';

-- 核查历史只保留状态与关联，不记录请求头、读取令牌或恢复摘要。
CREATE TABLE access_events (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 access_id uuid NOT NULL REFERENCES data_access(id),
 happened_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 state text NOT NULL,
 disabled boolean NOT NULL,
 runtime_key text,
 container_id text
);
CREATE FUNCTION record_access_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO access_events(access_id,state,disabled,runtime_key,container_id)
 VALUES(NEW.id,NEW.state,NEW.disabled,NEW.runtime_key,NEW.container_id);
 RETURN NEW;
END;
$$;
CREATE TRIGGER access_changes AFTER INSERT OR UPDATE ON data_access
 FOR EACH ROW EXECUTE FUNCTION record_access_event();
COMMIT;
