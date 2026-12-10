-- 在同一事务内创建项目表和列表索引。
BEGIN;

CREATE TABLE projects (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- 项目归属本地账号。限制删除仍拥有项目的用户，防止级联清除项目记录。
    owner_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    name VARCHAR(128) NOT NULL CHECK (name ~ '[^[:space:]]'),
    description TEXT NOT NULL DEFAULT '' CHECK (char_length(description) <= 4096),
    type VARCHAR(32) NOT NULL CHECK (type IN ('harness', 'gee')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- 非空时保留记录，通过查询条件将项目从列表和详情中排除。
    deleted_at TIMESTAMPTZ
);

-- 按用户和更新时间支持项目列表，以 UUID 作为同一时间戳下的次级排序键。
CREATE INDEX projects_active_owner_updated_idx
    ON projects (owner_id, updated_at DESC, id DESC)
    WHERE deleted_at IS NULL;

COMMIT;
