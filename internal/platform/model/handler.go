// Package model 管理用户私有模型、版本、逻辑文件清单和项目引用。
package model

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

type problem string

func (p problem) Error() string { return string(p) }

const (
	invalidRequest    problem = "invalid_model_request"
	invalidParameters problem = "invalid_model_parameters"
	modelMissing      problem = "model_not_found"
	versionMissing    problem = "model_version_not_found"
	projectMissing    problem = "project_not_found"
	fileMissing       problem = "file_not_found"
	stateConflict     problem = "model_version_state_conflict"
	pathConflict      problem = "model_path_conflict"
	referenced        problem = "model_version_referenced"
	labelConflict     problem = "model_version_label_conflict"
	incomplete        problem = "model_version_incomplete"
	modelLimit        problem = "model_limit_exceeded"
	versionLimit      problem = "model_version_limit_exceeded"
	fileLimit         problem = "model_file_limit_exceeded"
	projectLimit      problem = "project_model_version_limit_exceeded"
)

type request struct {
	owner, id, versionID, linkID, projectID, term string
	limit, offset                                 int64
	input
}

type action func(context.Context, pgx.Tx, request) (any, error)

// Register 在已启用会话、Origin 和 CSRF 检查的路由组注册模型接口。
// owner 返回本地用户编号，数据库异常由平台统一处理。
func Register(api *gin.RouterGroup, pool *pgxpool.Pool, limits config.Model, owner func(*gin.Context) string, databaseFailure func(*gin.Context, error)) {
	s := service{limits}
	const models = "/models"
	const item = models + "/:id"
	const versions = item + "/versions"
	const versionPath = versions + "/:versionId"
	const files = versionPath + "/files"
	const refs = "/projects/:id/model-versions"
	route := func(method, path string, kind bodyKind, list bool, fn action) {
		api.Handle(method, path, func(c *gin.Context) {
			r := request{owner: owner(c), id: c.Param("id"), versionID: c.Param("versionId"), linkID: c.Param("linkId")}
			if r.owner == "" {
				c.AbortWithStatusJSON(401, gin.H{"error": "authentication_required"})
				return
			}
			if strings.HasPrefix(path, refs) {
				r.projectID, r.id = r.id, ""
			}
			err := r.parse(c, kind, list, path == models)
			var out any
			if err == nil {
				opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
				// 父资源、总数与当前页须来自同一快照。
				if method == "GET" {
					opts = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
				}
				err = pgx.BeginTxFunc(c.Request.Context(), pool, opts, func(tx pgx.Tx) error {
					var e error
					out, e = fn(c.Request.Context(), tx, r)
					return e
				})
			}
			if err != nil {
				var p problem
				var dbErr *pgconn.PgError
				if errors.As(err, &dbErr) && dbErr.Code == "23505" && dbErr.ConstraintName == "model_versions_model_id_label_key" {
					err = labelConflict
				}
				if !errors.As(err, &p) {
					databaseFailure(c, err)
					return
				}
				status := http.StatusConflict
				switch p {
				case invalidRequest, invalidParameters:
					status = 400
				case modelMissing, versionMissing, projectMissing, fileMissing:
					status = 404
				}
				c.AbortWithStatusJSON(status, gin.H{"error": p})
				return
			}
			switch v := out.(type) {
			case nil:
				c.Status(204)
			case created:
				c.JSON(201, v.value)
			default:
				c.JSON(200, out)
			}
		})
	}
	route("POST", models, createModel, false, s.create)
	route("GET", models, noBody, true, listModels)
	route("GET", item, noBody, false, detail)
	route("PATCH", item, patchModel, false, patch)
	route("DELETE", item, noBody, false, remove)
	route("POST", versions, createVersion, false, s.newVersion)
	route("GET", versions, noBody, true, listVersions)
	route("GET", versionPath, noBody, false, versionDetail)
	route("PATCH", versionPath, patchVersion, false, editVersion)
	route("DELETE", versionPath, noBody, false, remove)
	route("POST", versionPath+"/publish", noBody, false, publish)
	route("GET", files, noBody, true, listFiles)
	route("POST", files, fileBody, false, s.changeFile)
	route("PUT", files+"/:linkId", fileBody, false, s.changeFile)
	route("DELETE", files+"/:linkId", noBody, false, s.changeFile)
	route("GET", refs, noBody, true, listReferences)
	route("POST", refs, refBody, false, s.attach)
	route("DELETE", refs+"/:versionId", noBody, false, detach)
}

type created struct{ value any }

func (r *request) parse(c *gin.Context, kind bodyKind, list, search bool) error {
	for _, p := range c.Params {
		if !validID(p.Value) {
			return invalidParameters
		}
	}
	if err := r.query(c.Request.URL.RawQuery, list, search); err != nil {
		return err
	}
	if kind == noBody {
		if c.Request.ContentLength != 0 {
			return invalidRequest
		}
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10))
	if err != nil {
		return invalidRequest
	}
	return r.decode(body, kind)
}
