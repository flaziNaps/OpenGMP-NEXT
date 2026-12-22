-- 仅用于空库的交付基线，等价于旧链完成 000007 后的有效结构。
BEGIN;
CREATE TABLE data_access (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id uuid NOT NULL REFERENCES users(id),
    digest bytea NOT NULL UNIQUE CHECK (octet_length(digest)=32),
    expires_at timestamptz NOT NULL,
    closed_at timestamptz
);
-- 历史清单不占用文件，只随授权级联清除。
CREATE TABLE access_entries (
    access_id uuid NOT NULL REFERENCES data_access(id) ON DELETE CASCADE,
    file_id uuid NOT NULL,
    path text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes>=0),
    sha256 text NOT NULL,
    PRIMARY KEY (access_id,path)
);
CREATE INDEX ON access_entries(file_id);
CREATE INDEX access_retention ON data_access ((coalesce(closed_at, expires_at)));
COMMIT;
