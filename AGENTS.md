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

1. **集中式 `tests/` 目录**：
   - 所有集成测试和端到端测试必须放在顶层 `tests/` 目录（`tests/integration/` 与 `tests/e2e/`）。
   - 严禁在 `cmd/`、`internal/{httpapi,biz,data}/` 或 `web/src/` 中散落常规 HTTP 路由、业务流程或 UI 组件的 `*_test.go` / `*.spec.ts`。

2. **极简单元测试（仅限特殊纯工具）**：
   - 禁止为常规 CRUD、控制器（`httpapi`）或数据存储（`data`）编写细粒度单元测试或重 Mock 测试。
   - `internal/` 内的单元测试仅保留给非平凡的纯算法/工具逻辑（如 `internal/infra/` 下的 SQL 词法/安全分类、密码学信封加解密、夏令时调度计算）。

3. **后端集成测试（`tests/integration/`）**：
   - 基于真实 SQLite 与真实外部目标（PostgreSQL / pgBackRest）端到端验证 `httpapi -> biz -> data` 全链路（状态码、Cookie、Origin/CSRF、事务与持久化）。
   - 运行命令：`go test ./tests/integration/...`

4. **全栈 E2E 测试（`tests/e2e/`）**：
   - 使用 Playwright 驱动编译后的真实单二进制（`-tags embedweb` 嵌入 `web/dist`）与每用例隔离的 SQLite 数据目录，覆盖所有用户可见核心工作流。
   - 运行命令：`pnpm --dir tests/e2e test`
