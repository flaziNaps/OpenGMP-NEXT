package data

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

type service struct {
	pool   *pgxpool.Pool
	limits config.Data
}

// 写入按项目、数据集、文件顺序取锁。等待结束后用独立语句读取新的已提交快照。
// 提交结果不明时只返回错误，禁止猜测提交状态并反向删除资产。
func (s service) write(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

func (s service) create(ctx context.Context, r request) (any, error) {
	var result dataset
	err := s.write(ctx, func(tx pgx.Tx) error {
		// 仅创建需要先锁用户。NO KEY UPDATE 串行化同用户创建，兼容外键的 KEY SHARE。
		// 其他操作取得项目、数据集或文件锁后都不再请求该用户锁。
		count, err := lockUserAndCount(ctx, tx, r.owner)
		if err != nil {
			return err
		}
		if count >= s.limits.DatasetsPerUser {
			return userLimit
		}
		if int64(len(r.files)) > s.limits.FilesPerDataset {
			return fileLimit
		}
		r.id, err = insertDataset(ctx, tx, r)
		if err != nil {
			return err
		}
		if err := lockFiles(ctx, tx, r); err != nil {
			return err
		}
		if err := insertFiles(ctx, tx, r); err != nil {
			return err
		}
		result, err = find(ctx, tx, r.owner, r.id)
		return err
	})
	return result, err
}

func (s service) patch(ctx context.Context, r request) (any, error) {
	var result dataset
	err := s.write(ctx, func(tx pgx.Tx) error {
		if err := updateMetadata(ctx, tx, r); err != nil {
			return err
		}
		var err error
		result, err = find(ctx, tx, r.owner, r.id)
		return err
	})
	return result, err
}

func (s service) remove(ctx context.Context, r request) (any, error) {
	return nil, s.write(ctx, func(tx pgx.Tx) error {
		if err := lockMutable(ctx, tx, r); err != nil {
			return err
		}
		if err := markDeleted(ctx, tx, r); err != nil {
			return err
		}
		return clearFiles(ctx, tx, r.id)
	})
}

func (s service) add(ctx context.Context, r request) (any, error) {
	return nil, s.changeFiles(ctx, r, false)
}

func (s service) replace(ctx context.Context, r request) (any, error) {
	return nil, s.changeFiles(ctx, r, true)
}

func (s service) unlink(ctx context.Context, r request) (any, error) {
	return nil, s.write(ctx, func(tx pgx.Tx) error {
		if err := lockMutable(ctx, tx, r); err != nil {
			return err
		}
		count, overlap, err := fileCounts(ctx, tx, r.id, []string{r.fileID})
		if err != nil {
			return err
		}
		if overlap == 0 {
			return fileMissing
		}
		if count == 1 {
			return lastFile
		}
		if err := deleteLink(ctx, tx, r); err != nil {
			return err
		}
		return touch(ctx, tx, r)
	})
}

func (s service) changeFiles(ctx context.Context, r request, replace bool) error {
	return s.write(ctx, func(tx pgx.Tx) error {
		if err := lockMutable(ctx, tx, r); err != nil {
			return err
		}
		if err := lockFiles(ctx, tx, r); err != nil {
			return err
		}
		count, overlap, err := fileCounts(ctx, tx, r.id, r.files)
		if err != nil {
			return err
		}
		next := int64(len(r.files))
		if !replace {
			if overlap > 0 {
				return duplicateFile
			}
			next += count
		}
		if next > count && next > s.limits.FilesPerDataset {
			return fileLimit
		}
		if replace {
			if err := clearFiles(ctx, tx, r.id); err != nil {
				return err
			}
		}
		if err := insertFiles(ctx, tx, r); err != nil {
			return err
		}
		return touch(ctx, tx, r)
	})
}

func (s service) attach(ctx context.Context, r request) (any, error) {
	return nil, s.write(ctx, func(tx pgx.Tx) error {
		if err := checkProject(ctx, tx, r, true); err != nil {
			return err
		}
		if err := lockDataset(ctx, tx, r.owner, r.dataset); err != nil {
			return err
		}
		count, linked, err := referenceCounts(ctx, tx, r)
		if err != nil {
			return err
		}
		if linked > 0 {
			return duplicateDataset
		}
		if count >= s.limits.DatasetsPerProject {
			return projectLimit
		}
		// 已引用数据集的组成不可变。项目锁稳定引用集合，候选数据集锁稳定新增文件集合。
		before, after, err := measure(ctx, tx, r, r.dataset)
		if err != nil {
			return err
		}
		if !AllowsUsage(before, after, s.limits.ProjectQuota) {
			return quotaLimit
		}
		return insertReference(ctx, tx, r)
	})
}

// AllowsUsage 判断项目新增引用后的逻辑字节数是否获准。降额后仍允许零增量引用。
func AllowsUsage(before, after, limit int64) bool {
	return after <= limit || after == before
}

func (s service) detach(ctx context.Context, r request) (any, error) {
	return nil, s.write(ctx, func(tx pgx.Tx) error {
		if err := checkProject(ctx, tx, r, true); err != nil {
			return err
		}
		if err := lockDataset(ctx, tx, r.owner, r.datasetID); err != nil {
			return err
		}
		return deleteReference(ctx, tx, r)
	})
}
