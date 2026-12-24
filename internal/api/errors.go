package api

import (
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
)

// mapHumaError 将内部 core.DbError 精确映射为 RFC 9457 HTTP 错误响应（保留全部数据库诊断细节）
func mapHumaError(err error) error {
	if err == nil {
		return nil
	}
	var dbErr *core.DbError
	if !errors.As(err, &dbErr) {
		return huma.Error500InternalServerError(err.Error())
	}

	status := http.StatusInternalServerError
	switch dbErr.Code {
	case core.CodeBadRequest:
		status = http.StatusBadRequest
	case core.CodeUnauthorized:
		status = http.StatusUnauthorized
	case core.CodeForbidden:
		status = http.StatusForbidden
	case core.CodeTooManyReqs:
		status = http.StatusTooManyRequests
	case core.CodeNotFound:
		status = http.StatusNotFound
	case core.CodeConflict:
		status = http.StatusConflict
	case core.CodeUnsupported:
		status = http.StatusNotImplemented
	case core.CodeConnFailed, core.CodeTimeout:
		status = http.StatusBadGateway
	case core.CodeDBServer, core.CodeTxAborted:
		status = http.StatusUnprocessableEntity
	case core.CodeCancelled:
		status = http.StatusRequestTimeout
	}

	msg := dbErr.Message
	if dbErr.Detail != "" {
		msg = msg + " (" + dbErr.Detail + ")"
	}
	if dbErr.Hint != "" {
		msg = msg + " | 提示: " + dbErr.Hint
	}

	detailErr := &huma.ErrorModel{
		Type:   "urn:dbstudio:error:" + string(dbErr.Code),
		Title:  string(dbErr.Code),
		Status: status,
		Detail: msg,
	}
	return detailErr
}
