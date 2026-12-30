package compare

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

// SQLGlotStatus 描述可选离线 sqlglot-worker 插件的探测状态（零强制依赖，缺失时优雅降级）
type SQLGlotStatus struct {
	Available bool   `json:"available"`
	Command   string `json:"command,omitempty"`
	Version   string `json:"version,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// SQLGlotPlugin 可选外部 Python sqlglot 转译增强插件（用于异构视图/表达式 DDL 辅助转译）
type SQLGlotPlugin struct {
	mu     sync.RWMutex
	probed bool
	status SQLGlotStatus
}

// NewSQLGlotPlugin 构造可选 sqlglot-worker 插件句柄（延迟探测，绝不影响主进程启动速度）
func NewSQLGlotPlugin() *SQLGlotPlugin {
	return &SQLGlotPlugin{}
}

// Status 返回 sqlglot-worker 可用性状态（带进程内缓存）
func (p *SQLGlotPlugin) Status(ctx context.Context) SQLGlotStatus {
	p.mu.RLock()
	if p.probed {
		st := p.status
		p.mu.RUnlock()
		return st
	}
	p.mu.RUnlock()

	st := probeSQLGlot(ctx)
	p.mu.Lock()
	p.status = st
	p.probed = true
	p.mu.Unlock()
	return st
}

// Transpile 若本机存在可用的 python3+sqlglot 或 DBSTUDIO_SQLGLOT_CMD，则调用其将 SQL 从源方言转译至目标方言
func (p *SQLGlotPlugin) Transpile(ctx context.Context, sqlText string, srcDialect, dstDialect core.DialectId) (string, bool, error) {
	st := p.Status(ctx)
	if !st.Available {
		return "", false, nil
	}
	srcName := toSQLGlotDialect(srcDialect)
	dstName := toSQLGlotDialect(dstDialect)
	if srcName == "" || dstName == "" || srcName == dstName {
		return sqlText, false, nil
	}

	tCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// 通过 stdin 传入 JSON 请求，避免任意 SQL 字符触发命令行注入
	reqPayload, err := json.Marshal(map[string]string{
		"sql":   sqlText,
		"read":  srcName,
		"write": dstName,
	})
	if err != nil {
		return "", false, err
	}

	const pyScript = `import json, sys, sqlglot
req = json.loads(sys.stdin.read())
out = sqlglot.transpile(req["sql"], read=req["read"], write=req["write"], pretty=True)
sys.stdout.write(json.dumps({"sql": ";\n".join(out)}))`

	var cmd *exec.Cmd
	if custom := strings.TrimSpace(os.Getenv("DBSTUDIO_SQLGLOT_CMD")); custom != "" {
		cmd = exec.CommandContext(tCtx, custom)
	} else {
		cmd = exec.CommandContext(tCtx, st.Command, "-c", pyScript)
	}
	cmd.Stdin = bytes.NewReader(reqPayload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", false, fmt.Errorf("sqlglot-worker 转译失败: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	var resp struct {
		SQL string `json:"sql"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return "", false, fmt.Errorf("sqlglot-worker 输出解析失败: %w", err)
	}
	if strings.TrimSpace(resp.SQL) == "" {
		return "", false, nil
	}
	return resp.SQL, true, nil
}

func probeSQLGlot(ctx context.Context) SQLGlotStatus {
	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	if custom := strings.TrimSpace(os.Getenv("DBSTUDIO_SQLGLOT_CMD")); custom != "" {
		if path, err := exec.LookPath(custom); err == nil {
			return SQLGlotStatus{
				Available: true,
				Command:   path,
				Version:   "custom-worker",
			}
		}
		return SQLGlotStatus{
			Available: false,
			Reason:    fmt.Sprintf("已配置 DBSTUDIO_SQLGLOT_CMD=%q 但不可执行，已自动降级为内置纯 Go 规则引擎", custom),
		}
	}

	candidates := []string{"python3", "python"}
	for _, bin := range candidates {
		path, err := exec.LookPath(bin)
		if err != nil {
			continue
		}
		cmd := exec.CommandContext(pCtx, path, "-c", "import sqlglot; print(getattr(sqlglot, '__version__', 'installed'))")
		out, err := cmd.Output()
		if err == nil {
			return SQLGlotStatus{
				Available: true,
				Command:   path,
				Version:   strings.TrimSpace(string(out)),
			}
		}
	}

	return SQLGlotStatus{
		Available: false,
		Reason:    "未检测到本机 Python sqlglot 插件，当前以纯 Go 零依赖内置方言映射引擎运行（可选安装 sqlglot 或设置 DBSTUDIO_SQLGLOT_CMD 启用增强转译）",
	}
}

func toSQLGlotDialect(d core.DialectId) string {
	switch d.Family() {
	case core.FamilyMySQLLike:
		return "mysql"
	case core.FamilyPGLike:
		return "postgres"
	case core.FamilyTSQL:
		return "tsql"
	case core.FamilySQLite:
		return "sqlite"
	case core.FamilyOracleLike:
		return "oracle"
	case core.FamilyClickHouse:
		return "clickhouse"
	default:
		return ""
	}
}
