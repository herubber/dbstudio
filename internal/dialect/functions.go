package dialect

import (
	"github.com/herubber/dbstudio/internal/core"
)

// FunctionSig 补全与文档悬停所需的精简 SQL 函数签名（兼容旧调用方，底层统一读取全量知识包）
type FunctionSig struct {
	Name       string `json:"name"`
	InsertText string `json:"insert_text"`
	Detail     string `json:"detail"`
	Note       string `json:"note,omitempty"`
}

// FunctionsFor 返回指定方言解析后的全部函数精简签名（按名称排序）
func FunctionsFor(id core.DialectId) []FunctionSig {
	pack := KnowledgePackFor(id)
	out := make([]FunctionSig, 0, len(pack.Functions))
	for _, fn := range pack.Functions {
		detail := fn.Name + "()"
		insertText := fn.Name + "()"
		if len(fn.Overloads) > 0 {
			if fn.Overloads[0].Signature != "" {
				detail = fn.Overloads[0].Signature
			}
			if fn.Overloads[0].InsertText != "" {
				insertText = fn.Overloads[0].InsertText
			}
		}
		out = append(out, FunctionSig{
			Name:       fn.Name,
			InsertText: insertText,
			Detail:     detail,
			Note:       fn.Summary,
		})
	}
	return out
}
