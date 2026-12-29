package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// runSync CLI 增量同步与只读比对触发器（默认安全 Dry-Run，显式传 --apply 才执行写入；支持 Crontab 无人值守）
func runSync(args []string) int {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	envFile := fs.String("env-file", "", "可选：指定 .env 文件路径（支持逗号分隔多个；留空自动发现 .env 与 .env.secret）")
	dataDir := fs.String("data-dir", "", "本地加密配置库数据目录")
	profileKey := fs.String("profile", "", "已保存的 Sync Profile ID 或名称")
	profileFile := fs.String("profile-file", "", "从本地 JSON 方案文件加载（可与加密库连接组合使用）")
	listOnly := fs.Bool("list", false, "列出全部已保存的增量迁移方案及推荐 CLI/Crontab 命令")
	applyMode := fs.Bool("apply", false, "显式执行写入同步（未传此参数时默认只读 --dry-run）")
	dryRunFlag := fs.Bool("dry-run", false, "仅执行只读比对并打印逐表差异汇总（默认行为）")
	tablesFlag := fs.String("tables", "", "临时覆写要参与的表名列表（逗号分隔）")
	sinceFlag := fs.String("since", "", "替换方案 WHERE 中的 {{since}} 占位符（支持具体时间或相对窗口如 -24h / -7d）")
	exportDiffPath := fs.String("export-diff", "", "将全量差异复核明细导出至指定 .xlsx 或 .csv 文件")
	reportPath := fs.String("report", "", "将只读比对报告或同步审计报告写入指定 .md 或 .json 文件")
	_ = fs.Parse(args)

	if err := loadCLIEnvFiles(*envFile); err != nil {
		fmt.Fprintf(os.Stderr, "加载环境变量文件失败: %v\n", err)
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" {
		*dataDir = storage.DefaultDataDir()
	}

	store, err := storage.Open(*dataDir, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开本地配置库失败: %v\n", err)
		return 1
	}
	defer func() { _ = store.Close() }()
	driver.SetProtectedDataDir(*dataDir)

	ctx := context.Background()
	if *listOnly || (strings.TrimSpace(*profileKey) == "" && strings.TrimSpace(*profileFile) == "") {
		profiles, lErr := store.ListSyncProfiles(ctx)
		if lErr != nil {
			fmt.Fprintf(os.Stderr, "读取增量迁移方案列表失败: %v\n", lErr)
			return 1
		}
		if len(profiles) == 0 {
			fmt.Println("当前未保存任何增量迁移方案。请通过 Web 工作台「双向比对 → 数据比对 → 保存方案」创建，或通过 --profile-file 指定 JSON 文件。")
			return 0
		}
		exe, _ := os.Executable()
		if exe == "" {
			exe = "dbstudio"
		}
		for _, p := range profiles {
			fmt.Printf("[%s] %s\n", p.ID, p.Name)
			if p.Description != "" {
				fmt.Printf("  说明: %s\n", p.Description)
			}
			if p.LastSyncAtMs > 0 {
				fmt.Printf("  上次同步水位线: %s\n", time.UnixMilli(p.LastSyncAtMs).Format("2006-01-02 15:04:05"))
			}
			fmt.Printf("  只读试算: %s sync --data-dir %q --profile %s --dry-run\n", exe, *dataDir, p.ID)
			fmt.Printf("  定时增量: 0 2 * * * %s sync --data-dir %q --profile %s --apply --since -24h\n", exe, *dataDir, p.ID)
		}
		if !*listOnly {
			fmt.Fprintln(os.Stderr, "\n提示：请通过 --profile <id或名称> 或 --profile-file <方案.json> 指定要执行的方案。")
			return 2
		}
		return 0
	}

	// 读取方案 JSON（若来自加密库，一并读取上次同步高水位线 last_sync_at）
	var rawConfig string
	var title string
	var boundProfileID string
	var lastSyncAtMs int64
	if strings.TrimSpace(*profileFile) != "" {
		b, rErr := os.ReadFile(*profileFile)
		if rErr != nil {
			fmt.Fprintf(os.Stderr, "读取方案文件 %s 失败: %v\n", *profileFile, rErr)
			return 1
		}
		rawConfig = string(b)
		title = filepath.Base(*profileFile)
	} else {
		prof, pErr := findSyncProfileByIDOrName(ctx, store, *profileKey)
		if pErr != nil {
			fmt.Fprintf(os.Stderr, "%v\n", pErr)
			return 1
		}
		rawConfig = prof.ConfigJSON
		title = prof.Name
		boundProfileID = prof.ID
		lastSyncAtMs = prof.LastSyncAtMs
	}

	var tablesOverride []string
	if strings.TrimSpace(*tablesFlag) != "" {
		for _, t := range strings.Split(*tablesFlag, ",") {
			if tr := strings.TrimSpace(t); tr != "" {
				tablesOverride = append(tablesOverride, tr)
			}
		}
	}

	syncReq, parsedName, err := compare.ParseSyncProfileConfigWithWatermark(rawConfig, tablesOverride, *sinceFlag, lastSyncAtMs, time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "解析迁移方案配置失败: %v\n", err)
		return 1
	}
	syncReq.ProfileID = boundProfileID
	if parsedName != "" {
		title = parsedName
	}

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	defer sessions.CloseAll(context.Background())

	cat := catalog.NewService(sessions)
	jobMgr := job.NewManager(*dataDir)
	defer jobMgr.Shutdown()
	pipe := pipeline.NewService(sessions, cat, jobMgr, *dataDir)
	cmpSvc := compare.NewService(sessions, cat, jobMgr)
	cmpSvc.SetPipeline(pipe)
	cmpSvc.SetStore(store)

	// 可选：先导出全量差异复核表
	if outDiff := strings.TrimSpace(*exportDiffPath); outDiff != "" {
		fmtStr := "xlsx"
		if strings.HasSuffix(strings.ToLower(outDiff), ".csv") {
			fmtStr = "csv"
		}
		expRec, eErr := cmpSvc.StartDataDiffExportJob(compare.DataDiffExportRequest{
			Source:     syncReq.Source,
			Target:     syncReq.Target,
			Tables:     syncReq.Tables,
			Options:    syncReq.Options,
			TableRules: syncReq.TableRules,
			Transforms: syncReq.Transforms,
			Format:     fmtStr,
		})
		if eErr != nil {
			fmt.Fprintf(os.Stderr, "提交差异复核表导出失败: %v\n", eErr)
			return 1
		}
		if wErr := waitAndCopyJobArtifact(ctx, jobMgr, expRec.ID, outDiff); wErr != nil {
			fmt.Fprintf(os.Stderr, "导出差异复核表失败: %v\n", wErr)
			return 1
		}
		fmt.Printf("[OK] 已导出差异复核表至 %s\n", outDiff)
	}

	// 默认安全只读；只有显式传入 --apply 且未同时传 --dry-run 时才执行写入
	doApply := *applyMode && !*dryRunFlag
	if !doApply {
		rep, cErr := cmpSvc.CompareData(ctx, compare.DataCompareRequest{
			Source:      syncReq.Source,
			Target:      syncReq.Target,
			Tables:      syncReq.Tables,
			MaxDiffRows: 50,
			Options:     syncReq.Options,
			TableRules:  syncReq.TableRules,
			Transforms:  syncReq.Transforms,
		})
		if cErr != nil {
			fmt.Fprintf(os.Stderr, "[FAIL] 只读比对失败: %v\n", cErr)
			return 1
		}
		fmt.Printf("[DRY-RUN] %s (%s -> %s) 耗时 %dms\n", title, rep.SourceDialect, rep.TargetDialect, rep.DurationMs)
		fmt.Printf("汇总: +%d 新增 / ~%d 变更 / %d 目标独有(默认保留)\n", rep.TotalInsert, rep.TotalUpdate, rep.TotalDelete)
		for _, t := range rep.Tables {
			if t.SkippedReason != "" {
				fmt.Printf("  - %-28s [跳过] %s\n", t.Table, t.SkippedReason)
			} else {
				fmt.Printf("  - %-28s 源=%d 目=%d 一致=%d +%d ~%d 保留=%d\n",
					t.Table, t.SourceRows, t.TargetRows, t.IdenticalRows, t.InsertCount, t.UpdateCount, t.DeleteCount)
				for _, w := range t.RuleWarnings {
					fmt.Printf("      [WARN] %s\n", w)
				}
			}
		}
		if rp := strings.TrimSpace(*reportPath); rp != "" {
			if wErr := writeSyncReport(rp, title, rep, nil); wErr != nil {
				fmt.Fprintf(os.Stderr, "写入报告文件 %s 失败: %v\n", rp, wErr)
				return 1
			}
			fmt.Printf("[OK] 已写入只读比对报告至 %s\n", rp)
		}
		return 0
	}

	// 显式 --apply：执行阻塞式增量同步并打印审计结果
	rec, runErr := cmpSvc.RunDataSyncBlocking(ctx, syncReq)
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] 增量同步 [%s] 执行失败: %v\n", title, runErr)
		return 1
	}
	if rec.AuditSummary != nil {
		a := rec.AuditSummary
		fmt.Printf("[OK] 增量同步 [%s] 完成（耗时 %dms）：+%d 新增 / ~%d 变更 / -%d 删除 / %d 保留 / %d 失败\n",
			title, a.DurationMs, a.TotalInserted, a.TotalUpdated, a.TotalDeleted, a.TotalRetained, a.TotalFailed)
		if a.BackupArtifact != "" {
			fmt.Printf("  同步前自动备份: %s\n", a.BackupArtifact)
		}
		for _, t := range a.Tables {
			fmt.Printf("  - %-28s [%s] +%d ~%d -%d 保留=%d 失败=%d (%dms) %s\n",
				t.Table, t.Status, t.InsertCount, t.UpdateCount, t.DeleteCount, t.TargetRetained, t.FailedCount, t.DurationMs, t.Message)
		}
	} else {
		fmt.Printf("[OK] 增量同步 [%s] 完成（任务 %s）\n", title, rec.ID)
	}
	if rp := strings.TrimSpace(*reportPath); rp != "" {
		if wErr := writeSyncReport(rp, title, nil, &rec); wErr != nil {
			fmt.Fprintf(os.Stderr, "写入审计报告文件 %s 失败: %v\n", rp, wErr)
			return 1
		}
		fmt.Printf("[OK] 已写入同步审计报告至 %s\n", rp)
	}
	return 0
}

func findSyncProfileByIDOrName(ctx context.Context, store *storage.Store, key string) (storage.SyncProfileRecord, error) {
	k := strings.TrimSpace(key)
	if p, err := store.GetSyncProfile(ctx, k); err == nil {
		return p, nil
	}
	list, err := store.ListSyncProfiles(ctx)
	if err != nil {
		return storage.SyncProfileRecord{}, err
	}
	for _, p := range list {
		if strings.EqualFold(strings.TrimSpace(p.Name), k) {
			return p, nil
		}
	}
	return storage.SyncProfileRecord{}, fmt.Errorf("未找到 ID 或名称为 %q 的增量迁移方案（可先运行 `dbstudio sync --list` 查看）", k)
}

func waitAndCopyJobArtifact(ctx context.Context, mgr *job.Manager, jobID, dstPath string) error {
	for {
		cur, ok := mgr.Get(jobID)
		if !ok {
			return fmt.Errorf("任务 %s 记录丢失", jobID)
		}
		if cur.Status == job.StatusCompleted {
			break
		}
		if cur.Status == job.StatusFailed || cur.Status == job.StatusCancelled {
			return fmt.Errorf("%s", cur.ErrorMessage)
		}
		select {
		case <-ctx.Done():
			mgr.Cancel(jobID)
			return ctx.Err()
		case <-time.After(80 * time.Millisecond):
		}
	}
	artPath, _, ok := mgr.ArtifactInfo(jobID)
	if !ok {
		return fmt.Errorf("未生成导出文件产物")
	}
	if dir := filepath.Dir(dstPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	in, err := os.Open(artPath)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dstPath)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	_, err = io.Copy(out, in)
	return err
}

func writeSyncReport(dstPath, title string, dryRep *compare.DataCompareReport, syncRec *job.Record) error {
	if dir := filepath.Dir(dstPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	var content []byte
	if strings.HasSuffix(strings.ToLower(dstPath), ".json") {
		var target any = dryRep
		if syncRec != nil {
			target = syncRec
		}
		var err error
		content, err = json.MarshalIndent(target, "", "  ")
		if err != nil {
			return err
		}
		content = append(content, '\n')
	} else {
		if dryRep != nil {
			content = []byte(compare.FormatCompareReportMarkdown(title, dryRep))
		} else if syncRec != nil {
			content = []byte(compare.FormatSyncAuditMarkdown(title, *syncRec))
		}
	}
	return os.WriteFile(dstPath, content, 0o644)
}
