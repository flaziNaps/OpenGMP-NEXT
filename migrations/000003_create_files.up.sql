BEGIN;

-- 单行部署标识与独占存储根目录配对，禁止将空目录当成原有对象库恢复。
CREATE TABLE file_storage (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    id UUID NOT NULL DEFAULT gen_random_uuid(),
    bound BOOLEAN NOT NULL DEFAULT FALSE
);
INSERT INTO file_storage DEFAULT VALUES;

CREATE TABLE file_usage (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE RESTRICT,
    used_bytes BIGINT NOT NULL DEFAULT 0 CHECK (used_bytes >= 0),
    reserved_bytes BIGINT NOT NULL DEFAULT 0 CHECK (reserved_bytes >= 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (used_bytes <= 9223372036854775807 - reserved_bytes)
);

CREATE TABLE files (
    id UUID PRIMARY KEY,
    owner_id UUID NOT NULL REFERENCES file_usage(user_id) ON DELETE RESTRICT,
    storage_key UUID NOT NULL UNIQUE CHECK (storage_key <> id),
    original_name VARCHAR(255) NOT NULL CHECK (original_name <> ''),
    name VARCHAR(255) NOT NULL CHECK (name <> ''),
    media_type VARCHAR(255) NOT NULL,
    size_bytes BIGINT CHECK (size_bytes >= 0),
    sha256 TEXT CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    reserved_bytes BIGINT NOT NULL CHECK (reserved_bytes >= 0),
    status TEXT NOT NULL CHECK (status IN ('UPLOADING','READY','FAILED','DELETING','DELETED')),
    failure_code VARCHAR(64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    CHECK (status = 'UPLOADING' OR reserved_bytes = 0),
    CHECK ((status = 'DELETED') = (deleted_at IS NOT NULL)),
    CHECK ((status IN ('READY','DELETING','DELETED')) = (size_bytes IS NOT NULL)),
    CHECK ((size_bytes IS NULL) = (sha256 IS NULL))
);
CREATE INDEX files_ready_page ON files (owner_id, updated_at DESC, id DESC) WHERE status = 'READY';
CREATE INDEX files_pending ON files (id) WHERE status IN ('UPLOADING','DELETING');

COMMIT;
