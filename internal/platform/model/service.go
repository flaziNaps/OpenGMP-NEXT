package model

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

type service struct {
	pool   *pgxpool.Pool
	limits config.Model
}

type operation func(context.Context, request) (any, error)
type action func(context.Context, pgx.Tx, request) (any, error)

func (s service) read(fn action) operation {
	// 父资源、总数与当前页须来自同一快照。
	return s.transaction(pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

func (s service) write(fn action) operation {
	return s.transaction(pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

func (s service) transaction(opts pgx.TxOptions, fn action) operation {
	return func(ctx context.Context, r request) (any, error) {
		var out any
		err := pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
			var e error
			out, e = fn(ctx, tx, r)
			return e
		})
		return out, modelError(err)
	}
}

// 旧外部登记只允许读取及解除项目引用。所有本地模型写操作共用父行锁。
func lockManaged(ctx context.Context, tx pgx.Tx, r request) (resource, error) {
	m, err := findModel(ctx, tx, r, true)
	if err == nil && m.Type != "MANAGED" {
		return resource{}, stateConflict
	}
	return m, err
}

func (s service) create(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if err := lockUser(ctx, tx, r.owner); err != nil {
		return nil, err
	}
	n, err := modelCount(ctx, tx, r.owner)
	if err != nil {
		return nil, err
	}
	if n >= s.limits.ModelsPerUser {
		return nil, modelLimit
	}
	m, err := insertModel(ctx, tx, r)
	return created{m}, err
}

func patch(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	_, err := lockManaged(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	return updateModel(ctx, tx, r)
}

func (s service) newVersion(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	_, err := lockManaged(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	n, err := versionCount(ctx, tx, r.id)
	if err != nil {
		return nil, err
	}
	if n >= s.limits.VersionsPerModel {
		return nil, versionLimit
	}
	v, err := insertVersion(ctx, tx, r)
	return created{v}, err
}

func remove(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if _, err := lockManaged(ctx, tx, r); err != nil {
		return nil, err
	}
	if r.versionID != "" {
		if _, err := findVersion(ctx, tx, r, true); err != nil {
			return nil, err
		}
	}
	return nil, deleteVersions(ctx, tx, r)
}

// 草稿编辑、清单变更与发布共享同一准入点，锁顺序为模型、版本、文件。
func draft(ctx context.Context, tx pgx.Tx, r request) (resource, version, error) {
	m, err := lockManaged(ctx, tx, r)
	if err != nil {
		return m, version{}, err
	}
	v, err := findVersion(ctx, tx, r, true)
	if err == nil && v.Status != "DRAFT" {
		err = stateConflict
	}
	return m, v, err
}

func editVersion(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	_, _, err := draft(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	return updateDraft(ctx, tx, r)
}

func publish(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	m, v, err := draft(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	files, err := manifest(ctx, tx, v.ID)
	if err != nil {
		return nil, err
	}
	// 标识唯一性由包含软删除行的唯一约束保证。
	if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(v.Label) == "" ||
		len(files) == 0 {
		return nil, incomplete
	}
	if err := checkPaths(files); err != nil {
		return nil, err
	}
	if err := lockFiles(ctx, tx, r.owner, files); err != nil {
		return nil, err
	}
	return publishDraft(ctx, tx, r)
}

func (s service) changeFile(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if _, _, err := draft(ctx, tx, r); err != nil {
		return nil, err
	}
	files, err := manifest(ctx, tx, r.versionID)
	if err != nil {
		return nil, err
	}
	if r.linkID != "" {
		found := false
		for i, f := range files {
			if strings.EqualFold(f.ID, r.linkID) {
				files = append(files[:i], files[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			return nil, fileMissing
		}
	} else if int64(len(files)) >= s.limits.FilesPerVersion {
		return nil, fileLimit
	}
	if r.fileID != "" {
		candidate := link{FileID: r.fileID, Path: r.path}
		if err := checkPaths(append(files, candidate)); err != nil {
			return nil, err
		}
		if err := lockFiles(ctx, tx, r.owner, []link{candidate}); err != nil {
			return nil, err
		}
	}
	if _, err := updateDraft(ctx, tx, r); err != nil {
		return nil, err
	}
	return saveLink(ctx, tx, r)
}

func (s service) attach(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	r.versionID = r.ref
	if err := project(ctx, tx, r, true); err != nil {
		return nil, err
	}
	var err error
	var kind string
	r.id, kind, err = lockReferencedModel(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	v, err := findVersion(ctx, tx, r, true)
	if err != nil {
		return nil, err
	}
	if v.Status != "PUBLISHED" {
		return nil, stateConflict
	}
	count, exists, err := referenceCount(ctx, tx, r)
	if err != nil || exists {
		return nil, err
	}
	if kind != "MANAGED" {
		return nil, stateConflict
	}
	if count >= s.limits.VersionsPerProject {
		return nil, projectLimit
	}
	return nil, insertReference(ctx, tx, r)
}

func detach(ctx context.Context, tx pgx.Tx, r request) (any, error) {
	if err := project(ctx, tx, r, true); err != nil {
		return nil, err
	}
	id, _, err := lockReferencedModel(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	r.id = id
	if _, err = findVersion(ctx, tx, r, true); err != nil {
		return nil, err
	}
	return nil, deleteReference(ctx, tx, r)
}
