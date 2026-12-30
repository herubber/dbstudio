package query

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

func TestRunReadOnlyBatch_SQLiteSuccessIsolationAndGuard(t *testing.T) {
	ctx := context.Background()
	reg := driver.NewDefaultRegistry()
	dbPath := filepath.Join(t.TempDir(), "batch_ro.db")
	prof := core.ConnectionProfile{
		ConnID:   "c-ro-batch",
		Name:     "ro-batch",
		Driver:   core.DialectSQLite,
		FilePath: dbPath,
	}
	conn, err := reg.Open(ctx, prof)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecPlain(ctx, `
		CREATE TABLE biz_customers (id INTEGER PRIMARY KEY, name TEXT, phone TEXT, status INTEGER);
		INSERT INTO biz_customers VALUES (1, '示例用户A', '555-0101', 1), (2, '示例用户B', '555-0102', 2);
	`); err != nil {
		t.Fatalf("初始化数据失败: %v", err)
	}

	// 1. 正常多条巡检（含 1 条故意查不存在表，验证不影响后续查询）+ 敏感列脱敏
	res, err := RunReadOnlyBatch(ctx, conn, ReadOnlyBatchRequest{
		Dialect: core.DialectSQLite,
		Queries: []ReadOnlyBatchItem{
			{Name: "total", SQL: "SELECT COUNT(*) AS cnt FROM biz_customers"},
			{Name: "missing_tbl", SQL: "SELECT * FROM non_existent_table_xyz"},
			{Name: "sample", SQL: "SELECT id, name, phone FROM biz_customers ORDER BY id", Limit: 2},
		},
		MaskCell: func(colName, raw string) string {
			if strings.EqualFold(colName, "phone") {
				return "***MASKED***"
			}
			return raw
		},
	})
	if err != nil {
		t.Fatalf("RunReadOnlyBatch 失败: %v", err)
	}
	if !res.ReadOnlyTx || res.TotalQueries != 3 || res.SucceededCount != 2 || res.FailedCount != 1 {
		t.Fatalf("批次汇总不符合预期: %+v", res)
	}
	if res.Results[0].Status != "ok" || res.Results[0].RowCount != 1 {
		t.Fatalf("第 1 条查询应成功: %+v", res.Results[0])
	}
	if res.Results[1].Status != "error" || res.Results[1].Error == "" {
		t.Fatalf("第 2 条不存在表应单条报错: %+v", res.Results[1])
	}
	if res.Results[2].Status != "ok" || res.Results[2].RowCount != 2 {
		t.Fatalf("第 3 条查询不应受第 2 条报错影响: %+v", res.Results[2])
	}
	if got := res.Results[2].Rows[0][2]; got != "***MASKED***" {
		t.Fatalf("期望 phone 被脱敏，实际: %v", got)
	}

	// 2. 任一条夹带写操作必须前置全量拦截
	_, writeErr := RunReadOnlyBatch(ctx, conn, ReadOnlyBatchRequest{
		Dialect: core.DialectSQLite,
		Queries: []ReadOnlyBatchItem{
			{Name: "ok_one", SQL: "SELECT 1"},
			{Name: "evil_write", SQL: "DELETE FROM biz_customers WHERE id = 1"},
		},
	})
	if writeErr == nil {
		t.Fatalf("夹带 DELETE 语句的批量只读巡检必须被拦截")
	}
}
