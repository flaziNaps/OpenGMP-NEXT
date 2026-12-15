BEGIN;

CREATE TABLE models (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id UUID NOT NULL REFERENCES users(id),
    type TEXT NOT NULL CHECK (type IN ('MANAGED','EXTERNAL')),
    name VARCHAR(128) NOT NULL CHECK (name ~ '[^[:space:]]'),
    description VARCHAR(4096) NOT NULL DEFAULT '',
    category VARCHAR(128) NOT NULL DEFAULT '',
    tags VARCHAR(64)[] NOT NULL DEFAULT '{}' CHECK (cardinality(tags) <= 32),
    provider VARCHAR(128) NOT NULL DEFAULT '',
    external_model_id VARCHAR(512) NOT NULL DEFAULT '',
    source_url VARCHAR(2048) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at TIMESTAMPTZ,
    CHECK ((type='EXTERNAL' AND provider ~ '[^[:space:]]' AND external_model_id ~ '[^[:space:]]')
        OR (type='MANAGED' AND provider='' AND external_model_id='' AND source_url=''))
);
CREATE UNIQUE INDEX models_external_identity ON models(owner_id,provider,external_model_id)
    WHERE deleted_at IS NULL AND type='EXTERNAL';
CREATE INDEX models_active_page ON models(owner_id,updated_at DESC,id DESC) WHERE deleted_at IS NULL;

CREATE TABLE model_versions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    model_id UUID NOT NULL REFERENCES models(id),
    label VARCHAR(64) NOT NULL CHECK (label ~ '[^[:space:]]'),
    status TEXT NOT NULL DEFAULT 'DRAFT' CHECK (status IN ('DRAFT','PUBLISHED')),
    description VARCHAR(4096) NOT NULL DEFAULT '',
    external_version_id VARCHAR(512) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    CHECK ((status='PUBLISHED') = (published_at IS NOT NULL)),
    -- 软删除保留版本标识。
    UNIQUE (model_id,label)
);
CREATE INDEX model_versions_active_page ON model_versions(model_id,updated_at DESC,id DESC)
    WHERE deleted_at IS NULL;

CREATE TABLE model_version_files (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    model_version_id UUID NOT NULL REFERENCES model_versions(id),
    file_id UUID NOT NULL REFERENCES files(id),
    path TEXT COLLATE "C" NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 1024),
    UNIQUE (model_version_id,path)
);
CREATE INDEX model_version_files_reverse ON model_version_files(file_id);

CREATE TABLE project_model_versions (
    project_id UUID NOT NULL REFERENCES projects(id),
    model_version_id UUID NOT NULL REFERENCES model_versions(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id,model_version_id)
);
CREATE INDEX project_model_versions_reverse ON project_model_versions(model_version_id);

COMMIT;
