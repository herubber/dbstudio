import type { components } from './schema';

export type DialectSpec = components['schemas']['Spec'];
export type ConnectionProfile = components['schemas']['ConnectionProfile'];
export type SSLConfig = components['schemas']['SSLConfig'];
export type SSHConfig = components['schemas']['SSHConfig'];
export type ConnTestResult = components['schemas']['ConnTestResult'];
export type Capabilities = components['schemas']['Capabilities'];
export type OpenSessionResult = components['schemas']['OpenResult'];
export type SessionSummary = components['schemas']['SessionSummary'];
export type TxSnapshot = components['schemas']['TxSnapshot'];
export type DatabaseInfo = components['schemas']['DatabaseInfo'];
export type SchemaInfo = components['schemas']['SchemaInfo'];
export type TablespaceInfo = components['schemas']['TablespaceInfo'];
export type ExtensionInfo = components['schemas']['ExtensionInfo'];
export type SessionFeatures = components['schemas']['SessionFeatures'];
export type TableSummary = components['schemas']['TableSummary'];
export type TableSchema = components['schemas']['TableSchema'];
export type StorageParam = components['schemas']['StorageParam'];
export type TablePartitionDef = components['schemas']['TablePartitionDef'];
export type PartitionChildDef = components['schemas']['PartitionChildDef'];
export type ColumnDef = components['schemas']['ColumnDef'];
export type RoutineInfo = components['schemas']['RoutineInfo'];
export type ColumnMeta = components['schemas']['ColumnMeta'];
export type CompletionItem = components['schemas']['CompletionItem'];
export type CompletionResponse = components['schemas']['CompletionResponse'];
export type PageResponse = components['schemas']['PageResponse'];
export type SplitStatementItem = components['schemas']['SplitStatementItem'];
export type EditPlanResult = components['schemas']['EditPlanResult'];
export type EditCandidate = components['schemas']['EditCandidate'];
export type RowChange = components['schemas']['RowChange'];
export type EditPreviewResult = components['schemas']['EditPreviewResult'];
export type EditApplyResult = components['schemas']['EditApplyResult'];
export type DDLPlan = components['schemas']['DDLPlan'];
export type IndexDef = components['schemas']['IndexDef'];
export type ForeignKeyDef = components['schemas']['ForeignKeyDef'];
export type ForeignKeyEdge = components['schemas']['ForeignKeyEdge'];
export type CheckDef = components['schemas']['CheckDef'];
export type ERDiagram = components['schemas']['ERDiagram'];
export type ERNode = components['schemas']['ERNode'];
export type EREdge = components['schemas']['EREdge'];
export type SavedERDiagramSummary = components['schemas']['SavedERDiagramSummary'];
export type SavedERDiagram = components['schemas']['SavedERDiagram'];
export type ERDiagramRevisionSummary = components['schemas']['ERDiagramRevisionSummary'];
export type ERDBDiffResult = components['schemas']['ERDBDiffResult'];
export type ERTableDiffItem = components['schemas']['ERTableDiffItem'];
export type ERPlannedFKDiffItem = components['schemas']['ERPlannedFKDiffItem'];
export type ApplyERDDLResult = components['schemas']['ApplyERDDLResult'];
export type ERExportResult = components['schemas']['ERExportResult'];
export type ERDiagramActionResult = components['schemas']['ERDiagramActionResult'];
export type ERScenario = components['schemas']['ERScenario'];
export type ERScenarioBinding = components['schemas']['ERScenarioBinding'];
export type ERScenarioSampleDataset = components['schemas']['ERScenarioSampleDataset'];
export type ERScenarioStep = components['schemas']['ERScenarioStep'];
export type ERScenarioRowHighlight = components['schemas']['ERScenarioRowHighlight'];
export type ERScenarioIssue = components['schemas']['ERScenarioIssue'];
export type ERScenarioValidationItem = components['schemas']['ERScenarioValidationItem'];
export type ERScenarioValidationReport = components['schemas']['ERScenarioValidationReport'];
export type ERScenarioUpsertResult = components['schemas']['ERScenarioUpsertResult'];
export type ERDiagramCompareResult = components['schemas']['ERDiagramCompareResult'];
export type ERDiagramTableDiff = components['schemas']['ERDiagramTableDiff'];
export type ERLintReport = components['schemas']['ERLintReport'];
export type ERLintIssue = components['schemas']['ERLintIssue'];
export type ERColumnTemplate = components['schemas']['ERColumnTemplate'];
export type ERColumnTemplateColumn = components['schemas']['ERColumnTemplateColumn'];
export type GrantTargetTokenSnapshot = components['schemas']['GrantTargetTokenSnapshot'];
export type APITokenRecord = components['schemas']['APITokenRecord'];
export type APITokenPolicy = components['schemas']['APITokenPolicy'];
export type ConnAccessPolicy = components['schemas']['ConnAccessPolicy'];
export type MCPAuditRecord = components['schemas']['MCPAuditRecord'];
export type DictionaryResult = components['schemas']['DictionaryResult'];
export type SQLHistoryEntry = components['schemas']['SQLHistoryEntry'];
export type SQLSnippet = components['schemas']['SQLSnippet'];
export type JobRecord = components['schemas']['Record'];
export type JobArtifactRef = components['schemas']['ArtifactRef'];
export type JobAuditSummary = components['schemas']['AuditSummary'];
export type TableSyncAudit = components['schemas']['TableSyncAudit'];
export type PostSQLAudit = components['schemas']['PostSQLAudit'];
export type ImportPreviewResult = components['schemas']['ImportPreviewResult'];
export type ColumnMapping = components['schemas']['ColumnMapping'];
export type ColumnTransformRule = components['schemas']['ColumnTransformRule'];
export type ImportRowFilter = components['schemas']['ImportRowFilter'];
export type ImportOrderPlan = components['schemas']['ImportOrderPlan'];
export type BatchImportItem = components['schemas']['BatchImportItem'];
export type LocalUploadFile = components['schemas']['LocalUploadFile'];
export type LocalUploadsResult = components['schemas']['LocalUploadsResult'];
export type BrowseCatalogResult = components['schemas']['BrowseResult'];
export type BackupInspectResult = components['schemas']['BackupInspectResult'];
export type SQLGlotStatus = components['schemas']['SQLGlotStatus'];
export type SchemaCompareReport = components['schemas']['SchemaCompareReport'];
export type SchemaDiffItem = components['schemas']['SchemaDiffItem'];
export type DataCompareReport = components['schemas']['DataCompareReport'];
export type DataTableDiff = components['schemas']['DataTableDiff'];
export type DataRowDiff = components['schemas']['DataRowDiff'];
export type ColumnDiffStat = components['schemas']['ColumnDiffStat'];
export type TemporalColumnRule = components['schemas']['TemporalColumnRule'];
export type CompareOptions = components['schemas']['CompareOptions'];
export type EndpointRef = components['schemas']['EndpointRef'];
export type TableSyncRule = components['schemas']['TableSyncRule'];
export type SyncProfileRecord = components['schemas']['SyncProfileRecord'];
export type DialectQuoteMeta = components['schemas']['DialectQuoteMeta'];
export type CompareColumnMeta = components['schemas']['CompareColumnMeta'];
export type CompareTableMeta = components['schemas']['CompareTableMeta'];
export type InspectCompareTablesResult = components['schemas']['InspectCompareTablesResult'];
export type ValidateWhereItem = components['schemas']['ValidateWhereItem'];
export type ValidateWhereSideResult = components['schemas']['ValidateWhereSideResult'];
export type ValidateWhereItemResult = components['schemas']['ValidateWhereItemResult'];
export type ValidateWhereResult = components['schemas']['ValidateWhereResult'];
export type CellRuleTestRequest = components['schemas']['CellRuleTestRequest'];
export type CellRuleTestResult = components['schemas']['CellRuleTestResult'];
export type DataRowPatchItem = components['schemas']['DataRowPatchItem'];
export type DataTablePatch = components['schemas']['DataTablePatch'];
export type TableRowOverride = components['schemas']['TableRowOverride'];
export type DataRowPatchPreviewResult = components['schemas']['DataRowPatchPreviewResult'];
export type DataRowPatchApplyResult = components['schemas']['DataRowPatchApplyResult'];
export type PatchInspectResult = components['schemas']['PatchInspectResult'];
export type PatchTableMeta = components['schemas']['PatchTableMeta'];
export type PatchApplyRequest = components['schemas']['PatchApplyRequest'];
export type ExplainReport = components['schemas']['ExplainReport'];
export type PlanNode = components['schemas']['PlanNode'];
export type PlanDiagnostic = components['schemas']['PlanDiagnostic'];
export type ActivitySnapshot = components['schemas']['ActivitySnapshot'];
export type ActivitySession = components['schemas']['ActivitySession'];
export type LockEntry = components['schemas']['LockEntry'];
export type UserPrivilegeMatrix = components['schemas']['UserPrivilegeMatrix'];
export type ServerVariablesResult = components['schemas']['ServerVariablesResult'];
export type ScheduledTask = components['schemas']['ScheduledTask'];
export type TaskRunRecord = components['schemas']['TaskRunRecord'];
export type CronValidationResult = components['schemas']['CronValidationResult'];
export type AIProviderProfile = components['schemas']['AIProviderProfile'];
export type ProviderTestResult = components['schemas']['ProviderTestResult'];
export type ChatAgentResponse = components['schemas']['ChatAgentResponse'];
export type ToolTrace = components['schemas']['ToolTrace'];
export type ConnectionDraft = components['schemas']['ConnectionDraft'];
export type AgyCLIStatus = components['schemas']['AgyCLIStatus'];
export type AuthStatus = components['schemas']['Status'];
export type AuthPrincipal = components['schemas']['Principal'];
export type AuthUserRecord = components['schemas']['UserRecord'];
export type AuthAuditEntry = components['schemas']['AuthAuditEntry'];
export type AuthLockoutEntry = components['schemas']['LockoutEntry'];
export type DiskUsage = components['schemas']['DiskUsage'];
export type CompileDiagnostic = components['schemas']['CompileDiagnostic'];
export type RoutineParam = components['schemas']['RoutineParam'];
export type RoutineDetail = components['schemas']['RoutineDetail'];
export type TemplateResult = components['schemas']['TemplateResult'];
export type CompileResult = components['schemas']['CompileResult'];
export type ParamInput = components['schemas']['ParamInput'];
export type ParamOutput = components['schemas']['ParamOutput'];
export type ResultSetPayload = components['schemas']['ResultSetPayload'];
export type ExecuteResult = components['schemas']['ExecuteResult'];
export type ServerNotice = components['schemas']['ServerNotice'];
export type ProbeResult = components['schemas']['ProbeResult'];
export type StackFrame = components['schemas']['StackFrame'];
export type DebugVariable = components['schemas']['Variable'];
export type DebugState = components['schemas']['DebugState'];
export type DebugStartRequest = components['schemas']['StartRequest'];

export interface WireBytes {
  $bytes: string;
  len: number;
}

export function isWireBytes(val: unknown): val is WireBytes {
  return (
    typeof val === 'object' &&
    val !== null &&
    '$bytes' in val &&
    typeof (val as WireBytes).$bytes === 'string'
  );
}

/** 从 Huma RFC 9457 ErrorModel 或常规异常中提取可读中文错误文案 */
export function extractApiError(error: unknown, fallback = '请求失败'): string {
  if (!error) return fallback;
  if (typeof error === 'string') return error;
  if (error instanceof Error) return error.message || fallback;
  if (typeof error === 'object') {
    const obj = error as Record<string, unknown>;
    if (typeof obj.detail === 'string' && obj.detail) return obj.detail;
    if (typeof obj.message === 'string' && obj.message) return obj.message;
    if (typeof obj.title === 'string' && obj.title) return obj.title;
  }
  return fallback;
}
