# PGOne 工程与测试规范

## 后端目录与分层规范（严格遵循）

1. **横向固定分层，纵向按功能拆文件**（严禁按业务实体拆分子包，避免 Go 循环依赖）：
   - `cmd/pg-one/`：唯一依赖组装与启动入口（`main.go`、`config.go`、`app.go` 及 `agent` 等 CLI 子命令），严禁编写业务逻辑。
   - `internal/httpapi/`：仅处理 HTTP 协议。根包放 `router.go`、`middleware.go`、`static.go`（鉴权/Origin 校验/静态资源）；`routes/<feature>.go` 仅做参数解码、调用 `biz`、返回响应；`reply/` 统一收敛严格 JSON 解码与全局 `error -> HTTP 状态码` 映射。
   - `internal/biz/`：核心业务用例、状态机、后台 Worker 与 DTO（`<feature>.go`）。严禁引入 `httpapi` 或任何 Web 框架包（如 `echo`、`net/http`）。
   - `internal/data/`：本地元数据存储（`sqlite.go`、`migrations/NNNN_<name>.sql`、`<feature>.go`）与外部受管数据源驱动子包（如 `data/postgres/`）。严禁反向依赖 `biz` 或 `httpapi`。
   - `internal/infra/<pkg>/`：与业务模型解耦的纯算法、密码学或受控外部 CLI 适配器（如 `secretbox`、`sqlguard`、`pgbackrest`）。子包之间严禁互相依赖。
   - `web/`：`embed.go`（`-tags embedweb` 嵌入产物）与 `dev.go` 桥接文件 + 前端源码（`src/app`、`src/features/<feature>`、`src/shared`）。

2. **单向依赖与新功能落位**：
   - 依赖流向严格单向：`cmd` -> `httpapi` (`routes` / `reply`) -> `biz` -> `data` + `infra`，禁止包级全局单例。
   - 新增业务模块时，平行新增 `data/migrations/`、`data/<feature>.go`、`biz/<feature>.go`、`httpapi/routes/<feature>.go`，最后在 `router.go` 与 `app.go` 完成挂载注入。

## 测试规范（严格遵循）

1. **统一集中式 `tests/` 目录（仅保留两层测试）**：
   - 仓库内**所有测试统一收敛在顶层 `tests/` 目录**，严格划分为 `tests/integration/`（后端集成测试）与 `tests/e2e/`（全栈 E2E 测试）。
   - **严禁**在 `cmd/`、`internal/`（含 `internal/infra/`）或 `web/src/` 下散落任何 `*_test.go` / `*.spec.ts` / `*.test.ts`，不单独维护零散单元测试或重 Mock 测试。

2. **后端集成测试（`tests/integration/`）**：
   - 由 `harness_test.go` 统一管理套件级共享 PostgreSQL 容器（`TestMain`）、进程内控制面实例（每用例独立 SQLite）与共用测试辅助函数；按功能模块拆分为 `auth`、`servers`、`catalog`、`queries`、`roles`、`tickets`、`backups`、`infra`、`edge_cases` 等测试文件。
   - 基于真实 SQLite 与真实外部目标端到端验证 `httpapi -> biz -> data + infra` 全链路（含密码学加解密、SQL 安全审计、夏令时调度及协议边界）。
   - 运行命令：`go test ./tests/integration/...`（或 `make test-integration` / `make coverage`）

3. **全栈 E2E 测试（`tests/e2e/`）**：
   - 由 `global-setup.ts` 统一构建嵌入前端产物的单二进制（`-tags embedweb`）与套件级共享 PostgreSQL 容器；`fixtures.ts` 为每个用例分配隔离端口、独立 SQLite 目录、API 极速初始化 `workspace` 夹具及受管 `pg-one agent` 子进程；`specs/` 下按业务领域拆分为 `auth`、`servers`、`catalog-sql-tickets`、`roles`、`backups` 独立并发执行。
   - 运行命令：`pnpm --dir tests/e2e test`（或 `make test-e2e` / `make test-all`）
