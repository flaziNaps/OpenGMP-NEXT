// Package data 管理个人科研数据集、文件组成及私人项目的逻辑容量。
package data

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/flaziNaps/OpenGMP-NEXT/internal/platform/config"
)

type problem string

func (p problem) Error() string { return string(p) }

const (
	invalidRequest    problem = "invalid_dataset_request"
	invalidParameters problem = "invalid_dataset_parameters"
	projectMissing    problem = "project_not_found"
	datasetMissing    problem = "dataset_not_found"
	fileMissing       problem = "file_not_found"
	referenced        problem = "dataset_referenced"
	lastFile          problem = "dataset_last_file"
	duplicateFile     problem = "file_already_linked"
	duplicateDataset  problem = "dataset_already_linked"
	userLimit         problem = "dataset_limit_exceeded"
	fileLimit         problem = "dataset_file_limit_exceeded"
	projectLimit      problem = "project_dataset_limit_exceeded"
	quotaLimit        problem = "project_quota_exceeded"
)

type request struct {
	owner, id, fileID, datasetID string
	limit, offset                int64
	input
}

type endpoint func(context.Context, request) (any, error)

// Register 将数据集接口挂到已启用认证和写请求保护的 API 组。
// owner 提供本地用户编号，数据库异常交给平台统一处理。
func Register(api *gin.RouterGroup, pool *pgxpool.Pool, limits config.Data, owner func(*gin.Context) string, databaseFailure func(*gin.Context, error)) {
	s := service{pool, limits}
	route := func(method, path string, kind bodyKind, list bool, fn endpoint) {
		api.Handle(method, path, func(c *gin.Context) {
			r := request{owner: owner(c), id: c.Param("id"), fileID: c.Param("fileId"), datasetID: c.Param("datasetId")}
			if r.owner == "" {
				c.AbortWithStatusJSON(401, gin.H{"error": "authentication_required"})
				return
			}
			err := r.parse(c, kind, list)
			var out any
			if err == nil {
				out, err = fn(c.Request.Context(), r)
			}
			if err != nil {
				var p problem
				if errors.Is(err, pgx.ErrNoRows) {
					err = datasetMissing
				}
				if !errors.As(err, &p) {
					databaseFailure(c, err)
					return
				}
				status := http.StatusConflict
				switch p {
				case invalidRequest, invalidParameters:
					status = 400
				case projectMissing, datasetMissing, fileMissing:
					status = 404
				}
				c.AbortWithStatusJSON(status, gin.H{"error": p})
				return
			}
			if out == nil {
				c.Status(204)
			} else if kind == createBody {
				c.JSON(201, out)
			} else {
				c.JSON(200, out)
			}
		})
	}
	const datasets = "/datasets"
	const item = datasets + "/:id"
	const files = item + "/files"
	const refs = "/projects/:id/datasets"
	route("POST", datasets, createBody, false, s.create)
	route("GET", datasets, noBody, true, s.list)
	route("GET", item, noBody, false, s.detail)
	route("PATCH", item, patchBody, false, s.patch)
	route("DELETE", item, noBody, false, s.remove)
	route("GET", files, noBody, true, s.files)
	route("POST", files, filesBody, false, s.add)
	route("PUT", files, filesBody, false, s.replace)
	route("DELETE", files+"/:fileId", noBody, false, s.unlink)
	route("GET", refs, noBody, true, s.list)
	route("GET", refs+"/quota", noBody, false, s.quota)
	route("POST", refs, referenceBody, false, s.attach)
	route("DELETE", refs+"/:datasetId", noBody, false, s.detach)
}

func (r *request) parse(c *gin.Context, kind bodyKind, list bool) error {
	for _, p := range c.Params {
		if !validID(p.Value) {
			return invalidParameters
		}
	}
	if list {
		var err error
		r.limit, r.offset, err = pagination(c.Request.URL.RawQuery)
		if err != nil {
			return err
		}
	} else if c.Request.URL.RawQuery != "" {
		return invalidParameters
	}
	if kind == noBody {
		if c.Request.ContentLength != 0 {
			return invalidRequest
		}
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	if err != nil {
		return invalidRequest
	}
	r.input, err = decode(body, kind)
	return err
}
