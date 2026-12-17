package model

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

func lockUser(ctx context.Context, tx pgx.Tx, owner string) error {
	_, err := tx.Exec(ctx, "SELECT id FROM users WHERE id=$1::text::uuid FOR NO KEY UPDATE", owner)
	return err
}

func external(ctx context.Context, tx pgx.Tx, r request) (resource, error) {
	return one[resource](ctx, tx, "SELECT "+modelColumns+` FROM models WHERE owner_id=$1::text::uuid AND type='EXTERNAL'
 AND provider=$2 AND external_model_id=$3 AND deleted_at IS NULL FOR UPDATE`, r.owner, r.provider, r.externalID)
}

func modelCount(ctx context.Context, tx pgx.Tx, owner string) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, "SELECT count(*) FROM models WHERE owner_id=$1::text::uuid AND deleted_at IS NULL", owner).Scan(&n)
	return n, err
}

func insertModel(ctx context.Context, tx pgx.Tx, r request) (resource, error) {
	return one[resource](ctx, tx, `INSERT INTO models(owner_id,type,name,description,category,tags,provider,external_model_id,source_url)
 VALUES($1::text::uuid,$2,$3,coalesce($4,''),coalesce($5,''),coalesce($6::text[],'{}'),$7,$8,coalesce($9,'')) RETURNING `+modelColumns,
		r.owner, r.kind, r.name, r.description, r.category, r.tags, r.provider, r.externalID, r.sourceURL)
}

func updateModel(ctx context.Context, tx pgx.Tx, r request) (resource, error) {
	return one[resource](ctx, tx, `UPDATE models SET name=coalesce($3,name),description=coalesce($4,description),
 category=coalesce($5,category),tags=coalesce($6::text[],tags),source_url=coalesce($7,source_url),
 updated_at=clock_timestamp()`+owned+" RETURNING "+modelColumns, r.owner, r.id, r.name, r.description, r.category, r.tags, r.sourceURL)
}

func versionCount(ctx context.Context, tx pgx.Tx, id string) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, "SELECT count(*) FROM model_versions WHERE model_id=$1::text::uuid AND deleted_at IS NULL", id).Scan(&n)
	return n, err
}

func insertVersion(ctx context.Context, tx pgx.Tx, r request) (version, error) {
	return one[version](ctx, tx, `INSERT INTO model_versions AS v(model_id,label,description,external_version_id)
 VALUES($1::text::uuid,$2,coalesce($3,''),coalesce($4,'')) RETURNING `+versionColumns, r.id, r.label, r.description, r.externalVersion)
}

func updateDraft(ctx context.Context, tx pgx.Tx, r request) (version, error) {
	return one[version](ctx, tx, `UPDATE model_versions v SET label=coalesce($3,label),description=coalesce($4,description),
 external_version_id=coalesce($5,external_version_id),updated_at=clock_timestamp()`+activeVersion+" AND status='DRAFT' RETURNING "+versionColumns,
		r.id, r.versionID, r.label, r.description, r.externalVersion)
}

func publishDraft(ctx context.Context, tx pgx.Tx, r request) (version, error) {
	return one[version](ctx, tx, `UPDATE model_versions v SET status='PUBLISHED',published_at=statement_timestamp(),
 updated_at=statement_timestamp()`+activeVersion+" AND status='DRAFT' RETURNING "+versionColumns, r.id, r.versionID)
}

// 所有增加引用的操作必须先取得父模型行锁。只解除引用的项目删除可并行提交，
// 本事务至多看到尚未解除的旧引用，不会漏掉新引用。
func deleteVersions(ctx context.Context, tx pgx.Tx, r request) error {
	where := " WHERE v.model_id=$1::text::uuid AND v.deleted_at IS NULL"
	args := []any{r.id}
	if r.versionID != "" {
		where = activeVersion
		args = append(args, r.versionID)
	}
	var used bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM model_versions v
 JOIN (SELECT model_version_id FROM project_model_versions UNION ALL SELECT version_id FROM occupied_assets) p ON p.model_version_id=v.id`+where+")", args...).Scan(&used); err != nil {
		return err
	}
	if used {
		return referenced
	}
	if _, err := tx.Exec(ctx, `WITH removed AS (
 UPDATE model_versions v SET deleted_at=statement_timestamp(),updated_at=statement_timestamp()`+where+` RETURNING id
 ) DELETE FROM model_version_files f USING removed WHERE f.model_version_id=removed.id`, args...); err != nil {
		return err
	}
	if r.versionID != "" {
		return nil
	}
	_, err := tx.Exec(ctx, "UPDATE models SET deleted_at=statement_timestamp(),updated_at=statement_timestamp()"+owned, r.owner, r.id)
	return err
}

func manifest(ctx context.Context, tx pgx.Tx, id string) ([]link, error) {
	rows, err := tx.Query(ctx, "SELECT "+linkColumns+linked, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[link])
}

// 与 Data 共用 UUID 升序，与 File 删除共用文件行锁。一个文件可出现在多个逻辑路径。
func lockFiles(ctx context.Context, tx pgx.Tx, owner string, files []link) error {
	ids := make([]string, 0, len(files))
	seen := map[string]bool{}
	for _, f := range files {
		if !seen[f.FileID] {
			ids = append(ids, f.FileID)
			seen[f.FileID] = true
		}
	}
	if len(ids) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `SELECT id FROM files WHERE owner_id=$1::text::uuid AND status='READY'
 AND id=ANY($2::text[]::uuid[]) ORDER BY id FOR UPDATE`, owner, ids)
	if err == nil && tag.RowsAffected() != int64(len(ids)) {
		return fileMissing
	}
	return err
}

func saveLink(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if r.fileID == "" {
		_, err := tx.Exec(ctx, "DELETE FROM model_version_files WHERE model_version_id=$1::text::uuid AND id=$2::text::uuid", r.versionID, r.linkID)
		return nil, err
	}
	if r.linkID == "" {
		f, err := one[link](ctx, tx, `INSERT INTO model_version_files(model_version_id,file_id,path)
 VALUES($1::text::uuid,$2::text::uuid,$3) RETURNING `+linkColumns, r.versionID, r.fileID, r.path)
		return created{f}, err
	}
	return one[link](ctx, tx, `UPDATE model_version_files SET file_id=$3::text::uuid,path=$4
 WHERE model_version_id=$1::text::uuid AND id=$2::text::uuid RETURNING `+linkColumns, r.versionID, r.linkID, r.fileID, r.path)
}

// 先解析版本所属模型，再锁父模型。等待删除事务后必须重新检查有效版本。
func lockReferencedModel(ctx context.Context, tx pgx.Tx, r request) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT m.id::text FROM models m JOIN model_versions v ON v.model_id=m.id
 WHERE m.owner_id=$1::text::uuid AND m.deleted_at IS NULL AND v.id=$2::text::uuid AND v.deleted_at IS NULL
 FOR UPDATE OF m`, r.owner, r.versionID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", versionMissing
	}
	return id, err
}

func referenceCount(ctx context.Context, tx pgx.Tx, r request) (int64, bool, error) {
	var count int64
	var exists bool
	err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE model_version_id=$2::text::uuid)>0
 FROM project_model_versions WHERE project_id=$1::text::uuid`, r.projectID, r.versionID).Scan(&count, &exists)
	return count, exists, err
}

func insertReference(ctx context.Context, tx pgx.Tx, r request) error {
	_, err := tx.Exec(ctx, `INSERT INTO project_model_versions(project_id,model_version_id)
 VALUES($1::text::uuid,$2::text::uuid)`, r.projectID, r.versionID)
	return err
}

func deleteReference(ctx context.Context, tx pgx.Tx, r request) error {
	tag, err := tx.Exec(ctx, "DELETE FROM project_model_versions WHERE project_id=$1::text::uuid AND model_version_id=$2::text::uuid", r.projectID, r.versionID)
	if err == nil && tag.RowsAffected() == 0 {
		return versionMissing
	}
	return err
}
