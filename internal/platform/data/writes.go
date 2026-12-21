package data

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func lockUserAndCount(ctx context.Context, tx pgx.Tx, owner string) (int64, error) {
	var one int
	if err := tx.QueryRow(ctx, "SELECT 1 FROM users WHERE id=$1::text::uuid FOR NO KEY UPDATE", owner).Scan(&one); err != nil {
		return 0, err
	}
	var count int64
	err := tx.QueryRow(ctx, "SELECT count(*)"+personal, owner).Scan(&count)
	return count, err
}

func insertDataset(ctx context.Context, tx pgx.Tx, r request) (string, error) {
	err := tx.QueryRow(ctx, `INSERT INTO datasets(owner_id,name,description,category,tags,source,source_url,license)
 VALUES($1::text::uuid,$2,coalesce($3,''),coalesce($4,''),coalesce($5::text[],'{}'),coalesce($6,''),coalesce($7,''),coalesce($8,'')) RETURNING id::text`,
		r.owner, r.name, r.description, r.category, r.tags, r.source, r.sourceURL, r.license).Scan(&r.id)
	return r.id, err
}

func updateMetadata(ctx context.Context, tx pgx.Tx, r request) error {
	// UPDATE 自身取得数据集行锁，省略字段沿用加锁后的当前值。
	tag, err := tx.Exec(ctx, `UPDATE datasets SET name=coalesce($3,name),description=coalesce($4,description),
 category=coalesce($5,category),tags=coalesce($6::text[],tags),source=coalesce($7,source),
 source_url=coalesce($8,source_url),license=coalesce($9,license),updated_at=clock_timestamp()`+active,
		r.owner, r.id, r.name, r.description, r.category, r.tags, r.source, r.sourceURL, r.license)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return datasetMissing
	}
	return nil
}

func lockDataset(ctx context.Context, tx pgx.Tx, owner, id string) error {
	var one int
	return tx.QueryRow(ctx, "SELECT 1 FROM datasets"+active+" FOR UPDATE", owner, id).Scan(&one)
}

// 与签发共用数据集锁，等待后重查活跃占用。普通项目引用只限制删除。
func lockUnoccupied(ctx context.Context, tx pgx.Tx, r request) error {
	if err := lockDataset(ctx, tx, r.owner, r.id); err != nil {
		return err
	}
	var occupied bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM occupied_assets WHERE dataset_id=$1::text::uuid)", r.id).Scan(&occupied); err != nil {
		return err
	}
	if occupied {
		return referenced
	}
	return nil
}

func checkUnreferenced(ctx context.Context, tx pgx.Tx, id string) error {
	var linked bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM project_datasets WHERE dataset_id=$1::text::uuid)", id).Scan(&linked); err != nil {
		return err
	}
	if linked {
		return referenced
	}
	return nil
}

func markDeleted(ctx context.Context, tx pgx.Tx, r request) error {
	_, err := tx.Exec(ctx, "UPDATE datasets SET deleted_at=clock_timestamp(),updated_at=clock_timestamp()"+active, r.owner, r.id)
	return err
}

// 只有新增的引用需要与文件删除互斥。移除时，删除方在提交前仍能看到旧关联。
// 按数据库 UUID 顺序锁定全部输入，等待期间状态改变的文件会被 READY 谓词排除。
func lockFiles(ctx context.Context, tx pgx.Tx, r request) error {
	tag, err := tx.Exec(ctx, `SELECT id FROM files WHERE owner_id=$1::text::uuid AND status='READY'
 AND id=ANY($2::text[]::uuid[]) ORDER BY id FOR UPDATE`, r.owner, r.files)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(r.files)) {
		return fileMissing
	}
	return nil
}

func insertFiles(ctx context.Context, tx pgx.Tx, r request) error {
	_, err := tx.Exec(ctx, `INSERT INTO dataset_files(dataset_id,file_id)
 SELECT $1::text::uuid,unnest($2::text[]::uuid[])`, r.id, r.files)
	return err
}

func clearFiles(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "DELETE FROM dataset_files WHERE dataset_id=$1::text::uuid", id)
	return err
}

func fileCounts(ctx context.Context, tx pgx.Tx, id string, ids []string) (int64, int64, error) {
	var count, overlap int64
	err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE file_id=ANY($2::text[]::uuid[]))
 FROM dataset_files WHERE dataset_id=$1::text::uuid`, id, ids).Scan(&count, &overlap)
	return count, overlap, err
}

func deleteLink(ctx context.Context, tx pgx.Tx, r request) error {
	_, err := tx.Exec(ctx, "DELETE FROM dataset_files WHERE dataset_id=$1::text::uuid AND file_id=$2::text::uuid", r.id, r.fileID)
	return err
}

func touch(ctx context.Context, tx pgx.Tx, r request) error {
	_, err := tx.Exec(ctx, "UPDATE datasets SET updated_at=clock_timestamp()"+active, r.owner, r.id)
	return err
}

func referenceCounts(ctx context.Context, tx pgx.Tx, r request) (int64, int64, error) {
	var count, linked int64
	err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE dataset_id=$2::text::uuid)
 FROM project_datasets WHERE project_id=$1::text::uuid`, r.id, r.dataset).Scan(&count, &linked)
	return count, linked, err
}

func insertReference(ctx context.Context, tx pgx.Tx, r request) error {
	_, err := tx.Exec(ctx, "INSERT INTO project_datasets(project_id,dataset_id) VALUES($1::text::uuid,$2::text::uuid)", r.id, r.dataset)
	return err
}

func deleteReference(ctx context.Context, tx pgx.Tx, r request) error {
	_, err := tx.Exec(ctx, "DELETE FROM project_datasets WHERE project_id=$1::text::uuid AND dataset_id=$2::text::uuid", r.id, r.datasetID)

	return err
}
