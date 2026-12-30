package mcp

import "github.com/herubber/dbstudio/internal/schemaops"

// 委托 schemaops 共享精简嵌套 JSON Schema 单一事实源，确保 MCP 与内置 AI 助手定义 100% 一致
func DraftTableItemSchema(includePatchFields bool) map[string]any {
	return schemaops.ERDraftTableItemSchema(includePatchFields)
}

func NodeStyleItemSchema() map[string]any {
	return schemaops.ERNodeStyleItemSchema()
}

func RelationItemSchema() map[string]any {
	return schemaops.ERRelationItemSchema()
}

func AnnotationItemSchema() map[string]any {
	return schemaops.ERAnnotationItemSchema()
}

func EROptionsSchema() map[string]any {
	return schemaops.EROptionsSchema()
}

func ExternalTableSourceItemSchema() map[string]any {
	return schemaops.ERExternalTableSourceItemSchema()
}

func ERViewInputSchema() map[string]any {
	return schemaops.ERViewInputSchema()
}
