<div align="center">

# DBStudio

**A Modern Cross-Platform Database IDE, Visual Modeler, Heterogeneous Diff/Sync Studio & DBA Workbench**

**Zero-CGO Single Binary · 100% Offline (Zero CDN) · 47 SQL Dialects · Production-Grade Diff/Sync with Exact `.dbpatch` Rollback**

[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](./LICENSE)
[![Go](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![React](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)](https://react.dev/)
[![Platform](https://img.shields.io/badge/Arch-amd64%20%7C%20arm64%20%7C%20loong64-emerald)](#quick-start)

[简体中文](./README.md) · [English](./README_EN.md) · [Changelog](./CHANGELOG.md) · [Contributing](./CONTRIBUTING.md) · [Security](./SECURITY.md)

</div>

---

## Highlights

DBStudio combines a **zero-CGO Go backend** (streaming WebSocket execution engine + OpenAPI 3.1 REST control plane + CLI) with an embedded **React 19 workbench** inside a single self-contained executable:

- **Single Binary & 100% Air-Gapped Ready**: Built with `CGO_ENABLED=0` and all frontend assets bundled inside. Zero runtime dependencies, zero external CDN requests. Native cross-compilation for Linux (`amd64 / arm64 / loong64`), Windows, and macOS.
- **47 Database Dialects**: Pure-Go drivers for MySQL / MariaDB / TiDB / OceanBase / Doris / StarRocks, PostgreSQL / KingbaseES / openGauss / GaussDB, SQL Server, Oracle, Dameng DM8, SQLite, ClickHouse, plus a zero-CGO `purego` ODBC bridge.
- **Bidirectional Schema & Data Compare Studio**:
  - Proven on **6M+ row** concurrent streaming diffs (~68k rows/s), unifying **Database / CSV·XLSX·JSON File / `.dbbak` Archive** sources.
  - Automatic noisy-diff diagnosis (cross-DB timezone shifts, mixed zero-offset rows, sentinel null dates, `\`/`/` path separators, trailing spaces) with cell-level 3-way resolution & live rule sandbox.
  - **High-Throughput Batch Sync & Chunked `.dbpatch` Archives**: Automatic Multi-Row `INSERT` & batch `DELETE IN` with SAVEPOINT fallback on conflict, FK topological ordering + self-referencing & cyclic-FK multi-round convergence. Streams committed changes into zstd-compressed `.dbpatch` chunks (85–95% smaller than raw SQL) supporting **exact LIFO rollback**, **per-table partial rollback**, **cross-environment forward replay**, and **on-demand streaming SQL export**.
  - Resumable `.dbdiff.json.gz` review snapshots with automatic endpoint restoration and mismatch guardrails.
- **Complete Daily SQL, Intelligent Editor & DBA Suite**:
  - **47-Dialect Offline Knowledge Packs + Live Introspection Editor** (CodeMirror 6): Embedded 6 base + 14 differential dialect packs (2,200+ structured functions with docs/examples/pitfalls and server-version compatibility gating, plus hot-overlay `<dataDir>/knowledge/*.json`) combined with runtime live introspection (exact server keywords, installed extensions, stored procedure parameter signatures, FK graph). Features bidirectional scope & CTE completion, FK-aware smart `JOIN ... ON`, nested function Signature Help, rich Hover cards, lightweight linting (dangerous DML without `WHERE`, version-incompatible functions), one-click `SELECT *` expansion (`Alt+E`), and a searchable dialect reference drawer (`Alt+K`).
  - Multi-tab isolated sessions, driver-level query cancellation, explicit transaction toolbar, million-row virtual grid with inline editing.
  - Visual table designer, offline React Flow ER diagram, data dictionary export, 7-in-1 streaming data pipeline (`.dbbak` backup/restore, import/export, copy, transfer), visual EXPLAIN diagnostics, active session/lock monitor, cron scheduler (`dbstudio task-trigger`), and privacy-masked read-only AI assistant.

---

## Screenshots

### SQL Query Workspace & Streaming Result Grid
![Query Workspace](./docs/screenshots/01-query-workspace.png)

### Bidirectional Compare Studio (Diff Attribution & `.dbpatch` Rollback)
![Compare Studio](./docs/screenshots/02-compare-studio.png)

### Offline ER Diagram & Visual EXPLAIN Diagnostics
| Offline ER Diagram | Visual EXPLAIN Plan & Index Hints |
| :---: | :---: |
| ![ER Diagram](./docs/screenshots/03-er-diagram.png) | ![Explain Plan](./docs/screenshots/04-explain-plan.png) |

---

## Quick Start

### Option 1: Prebuilt Single Binary

```bash
tar -xzf dbstudio-*-linux-amd64.tar.gz
cd dbstudio-*
./dbstudio serve --addr 127.0.0.1:8520
# Open http://127.0.0.1:8520
```

Reverse-proxy subpath is natively supported via `--base-path /dbstudio`.

### Option 2: Docker Compose

```bash
docker compose up -d --build
# Open http://127.0.0.1:8520
```

### Option 3: Build from Source

Requires Go 1.24+ and [Bun](https://bun.sh/) (or Node.js 20+ with pnpm):

```bash
bun install --cwd web
make build
./bin/dbstudio serve --addr 127.0.0.1:8520
```

---

## Security Notice

> [!IMPORTANT]
> DBStudio is designed for local workstations or trusted internal ops environments and does not ship built-in multi-user authentication in `v0.1.x`.
> **Never expose `0.0.0.0:8520` directly to the public internet.** Always place shared deployments behind HTTPS + authentication middleware (see [SECURITY.md](./SECURITY.md)).

## License

Licensed under the [Apache License 2.0](./LICENSE). See [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md) for third-party dependencies.
