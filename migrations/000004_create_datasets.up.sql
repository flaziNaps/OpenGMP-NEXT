BEGIN;

CREATE TABLE datasets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    name VARCHAR(128) NOT NULL CHECK (name ~ '[^[:space:]]'),
    description VARCHAR(4096) NOT NULL DEFAULT '',
    category VARCHAR(128) NOT NULL DEFAULT '',
    tags VARCHAR(64)[] NOT NULL DEFAULT '{}' CHECK (cardinality(tags) <= 32),
    source VARCHAR(256) NOT NULL DEFAULT '',
    source_url VARCHAR(2048) NOT NULL DEFAULT '',
    license VARCHAR(256) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ
);
CREATE INDEX datasets_active_owner_updated_idx
    ON datasets (owner_id, updated_at DESC, id DESC) WHERE deleted_at IS NULL;

-- 关联不冗余所有者，写入事务锁定两端并核对归属。反向索引用于删除保护。
CREATE TABLE dataset_files (
    dataset_id UUID NOT NULL REFERENCES datasets(id) ON DELETE RESTRICT,
    file_id UUID NOT NULL REFERENCES files(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (dataset_id, file_id)
);
CREATE INDEX dataset_files_reverse ON dataset_files (file_id, dataset_id);

CREATE TABLE project_datasets (
    project_id UUID NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    dataset_id UUID NOT NULL REFERENCES datasets(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (project_id, dataset_id)
);
CREATE INDEX project_datasets_reverse ON project_datasets (dataset_id, project_id);

COMMIT;
