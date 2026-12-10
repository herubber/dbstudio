package core

import "fmt"

// ErrorCode 统一稳定应用错误码（前后端契约共享）
type ErrorCode string

const (
	CodeBadRequest  ErrorCode = "BAD_REQUEST"
	CodeNotFound    ErrorCode = "NOT_FOUND"
	CodeConflict    ErrorCode = "CONFLICT"
	CodeUnsupported ErrorCode = "UNSUPPORTED"
	CodeConnFailed  ErrorCode = "CONN_FAILED"
	CodeDBServer    ErrorCode = "DB_SERVER"
	CodeTxAborted   ErrorCode = "TX_ABORTED"
	CodeCancelled   ErrorCode = "QRY_CANCELLED"
	CodeTimeout     ErrorCode = "TIMEOUT"
	CodeInternal    ErrorCode = "INTERNAL_ERROR"
)

// DbError 全系统统一结构化错误模型，强制保留数据库底层诊断证据（禁止丢弃 detail/hint/对象定位）
type DbError struct {
	Code            ErrorCode `json:"code"`
	Message         string    `json:"message"`
	SQLState        string    `json:"sql_state,omitempty"`
	VendorCode      int       `json:"vendor_code,omitempty"`
	Detail          string    `json:"detail,omitempty"`
	Hint            string    `json:"hint,omitempty"`
	Schema          string    `json:"schema,omitempty"`
	Table           string    `json:"table,omitempty"`
	Column          string    `json:"column,omitempty"`
	Constraint      string    `json:"constraint,omitempty"`
	EncodingSuspect bool      `json:"encoding_suspect,omitempty"`
	Retryable       bool      `json:"retryable,omitempty"`
	Cause           error     `json:"-"`
}

// Error 实现标准 error 接口，保留关键定位上下文
func (e *DbError) Error() string {
	if e == nil {
		return ""
	}
	if e.Detail != "" {
		return fmt.Sprintf("[%s] %s (%s)", e.Code, e.Message, e.Detail)
	}
	return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

// Unwrap 支持 errors.Is / errors.As 链式解包
func (e *DbError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// NewError 构造基础结构化错误
func NewError(code ErrorCode, message string, cause error) *DbError {
	return &DbError{
		Code:    code,
		Message: message,
		Cause:   cause,
	}
}
