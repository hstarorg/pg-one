# pg-one 技术规格

| 项目 | 决策 |
| --- | --- |
| 状态 | v0.2 · 后端目录评审稿 |
| 产品范围 | [PRD](./PRD.md) 中的单管理员、以 DB Server 为第一层级的 PostgreSQL 管理工具 |
| Web 后端 | Go 1.27.4、Echo v5、pgx v5、SQLite（`database/sql` + `modernc.org/sqlite`） |
| Web 前端 | React、TypeScript、Vite、React Router、TanStack Query、Tailwind CSS 4、shadcn/ui 和 CodeMirror 6。包管理器为 pnpm 12.28.0 |
| 交付 | 一个仓库、一套版本、一个 Go 二进制程序（默认运行 Web 控制面，子命令 `pg-one agent` 作为数据库侧备份执行端运行）。生产环境由 Echo 同源提供前端、管理接口及 Agent Pull 接口 |

## 1. 运行方式

浏览器访问一个 pg-one 地址。Go 主进程同时提供 Web 界面、`/api/v1`、定时调度、SQL 工单后台 worker 及备份任务分发队列。SQLite 放在应用自己的本地持久化卷中，业务数据继续保存在各目标 PostgreSQL 中。首版运行一个 pg-one 控制面实例，可管理多个异机或同机 DB Server。

```text
浏览器 ── HTTPS ── pg-one (Web 控制面)
                  ├─ Echo ──────── React 页面、管理接口与 /api/v1/agent/* Pull 接口
                  ├─ SQLite ────── 配置、历史、工单、任务租约、Agent 状态与备份计划
                  ├─ pgx ───────── 目标 PostgreSQL 的管理连接与只读查询连接
                  └─ 调度器 ────── 定时生成备份任务入队，唤醒长轮询等待中的 Agent
                                         ▲
                                         │ 出站 HTTP(S) 长轮询 Pull (Bearer Token)
                                         │ 领取任务 / 心跳续租 & 取消信号 / 上报 JSON 结果
                                         │
                  pg-one agent (部署于目标 PostgreSQL 主机 / 同机进程)
                  └─ os/exec ───── 本机 pgBackRest CLI ──► 本地磁盘 / 直推 S3
```

- **开发**：Vite 提供热更新并代理 `/api` 到 Echo。前后端代码分别构建，浏览器走同源路径。
- **生产**：多阶段镜像先构建 Vite，再将 `web/dist` 通过 `go:embed` 编入 Go 程序。Echo 提供静态资源，并为前端页面深链接返回 `index.html`。`/api`、`/healthz` 和不存在的静态资源正常返回相应状态。控制面容器保持轻量纯 Go 运行，无需安装 Node.js 或 `pgbackrest`。
- **备份接入（Agent Pull 模式）**：在目标 PostgreSQL 所在主机（或共享 PG 数据卷的同机容器）以 `./pg-one agent --server-url=... --token=...` 启动受限执行端。Agent 仅发起出站 HTTP(S) 请求连接控制面，数据库主机无需开放额外入站端口或配置跨机 mTLS 证书。Agent 在本地生成受控 `pgbackrest.conf` 并调用 `pgbackrest` CLI，备份数据直接从数据库主机写向挂载磁盘或对象存储（S3），不绕经控制面。部署者负责准备 PostgreSQL 数据目录读取权限与 `archive_command` WAL 归档。备份或 Agent 尚未配置时，Web 管理和 SQL 查询仍正常可用。
- **应用存储**：SQLite 使用本地持久化目录，启用 WAL、外键检查和有限的锁等待；每条连接应用连接级设置。写事务保持短小，外部数据库连接和 Agent 长轮询等待均放在 SQLite 事务之外。备份应用元数据时使用 SQLite 一致性备份接口，应用密钥单独保管。

参考 [Echo 静态资源](https://echo.labstack.com/guide/static-files/) · [Vite 后端集成](https://vite.dev/guide/backend-integration.html) · [SQLite WAL](https://www.sqlite.org/wal.html)。

### 1.1 部署控制面和保存应用数据

```sh
docker run -d --name pg-one --restart unless-stopped \
  -p 127.0.0.1:5000:8080 \
  -v pg-one-data:/data \
  ghcr.io/hstarorg/pg-one:latest
```

镜像基于标准 Ubuntu 26.04，包含嵌入 Web 产物的 PGOne 二进制程序与 CA 证书，使用 UID 10001 运行。`/data` 持久化 SQLite 和自动生成的加密密钥。首次访问 `http://localhost:5000` 时创建管理员，再登记 PostgreSQL Server。本机已有 PostgreSQL 时，Docker Desktop 可连接 `host.docker.internal`，Linux 可以在启动容器时添加 `--add-host=host.docker.internal:host-gateway`。连接同一 Docker 网络中的 PostgreSQL 时可使用其容器名。

发布版本遵循 SemVer 2.0.0，采用 `MAJOR.MINOR.PATCH`。兼容的错误修复递增 PATCH，兼容的新功能递增 MINOR，稳定 API 的不兼容变更递增 MAJOR。`0.x` 为初始开发阶段。 [SemVer 2.0.0](https://semver.org/)

在 GitHub Actions 的 Release 工作流中手动选择发布分支，输入版本号（如 `0.0.2` 或 `v0.0.2`）。工作流完整校验 SemVer 的版本号、预发布标识和构建元数据。运行标题显示输入的版本号，已存在的 Git 标签会拒绝重复发布。镜像通过启动、管理员初始化和持久化验证后发布 GHCR 版本标签 `0.0.2`，正式版本同时更新 `latest`。预发布镜像使用 `0.0.2-rc.1` 等版本标签。镜像发布成功后自动为此次构建的 Git 提交创建并推送 `v0.0.2` 标签。构建元数据（如 `0.0.2+build.1`）在 Git 标签与 OCI 版本元数据中保留，在 Docker 镜像标签中使用下划线表示加号（`0.0.2_build.1`）。

镜像支持 `linux/amd64` 和 `linux/arm64`。Go 构建阶段采用官方 Alpine 镜像。发布时在两种原生架构的 GitHub Actions Runner 上并行构建，每个架构独立复用构建缓存，按摘要上传单一架构镜像清单并验证启动与持久化。关闭默认构建证明及 SBOM 输出，两种架构验证通过后合并为带版本标签的多架构索引。每个版本由这个索引和两个必要的架构镜像组成。Dockerfile 也支持本地交叉编译。GHCR 首次创建的包默认为私有，需要在 Package settings 中将可见性设置为 Public，才能匿名拉取。 [GitHub Container Registry](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry)

镜像与 Git 标签发布成功后，使用 `git-cliff` 和仓库的 `cliff.toml` 从 Git 历史生成当前版本的变更说明。以 Conventional Commits 分类功能、修复、性能、重构、构建与文档。GitHub Release 和仓库根目录 `CHANGELOG.md` 使用同一份变更说明，版本记录追加在默认分支文件顶部。工作流自动提交该文件，版本标签对应实际构建的提交。 [Changelog](../CHANGELOG.md)

升级时拉取所需标签的最新镜像，停止并删除旧容器，再执行上面的启动命令，复用 `pg-one-data` 数据卷。也可以使用 `docker build -t pg-one .` 从源码构建，将启动命令中的镜像名替换为 `pg-one`。

远程部署时将 HTTPS 反向代理指向 `127.0.0.1:5000`，并在启动命令中增加 `-e PGONE_PUBLIC_ORIGIN=https://pg-one.example.com`，设置为浏览器实际访问的地址。

在可访问持久化卷的环境中，用 SQLite 的在线备份命令生成一致性快照。下面的路径以应用数据卷挂载到 `/data`、快照目标挂载到 `/backup` 为例。 [SQLite 在线备份](https://www.sqlite.org/backup.html)

```sh
sqlite3 /data/pg-one.sqlite ".backup /backup/pg-one.sqlite"
sqlite3 /backup/pg-one.sqlite "PRAGMA quick_check;"
```

单独备份用于加密连接凭据的原始 `PGONE_SECRET_KEY`，或在未注入该变量时单独保管 `/data/master.key`。恢复演练时，将快照和原密钥放入新卷，并在启动控制面前隔离生产数据库和 Agent 的网络。应用启动会恢复已排队工单并加载备份计划。恢复进程需要读写卷中的 SQLite，容器内运行 UID 为 `10001`。在隔离环境检查管理员登录、历史和凭据解密。

### 1.2 部署 Agent 与验证恢复

1. 在 PostgreSQL 主机安装与集群兼容的 pgBackRest，使用同版本的 `pg-one` 二进制。用拥有 `PGDATA` 访问权限的 PostgreSQL 系统用户运行 Agent，为它准备可写的工作目录。磁盘仓库使用数据库主机上的持久化路径。S3 仓库先创建 bucket，再通过服务环境注入密钥，或为 Agent 配置 IAM 身份。
2. 在当前 Server 的备份页生成令牌，通过运行服务的环境注入 `PGONE_AGENT_TOKEN`，再启动 Agent。下面的 `PGDATA`、端口与 Unix socket 路径以 PostgreSQL 17 的 Debian 安装为例。

```sh
pg-one agent \
  --server-url=https://pg-one.example.com \
  --work-dir=/var/lib/pg-one-agent \
  --pg-data=/var/lib/postgresql/17/main \
  --pg-port=5432 --pg-user=postgres --pg-socket=/var/run/postgresql
```

3. 在 Web 端保存仓库和 stanza。在 PostgreSQL 启用 `wal_level=replica` 或 `logical`、`archive_mode=on`，需要时重启应用配置。令 `archive_command` 使用同一 stanza 和 Agent 工作目录。回到备份页执行初始化和校验，确认 WAL 能进入仓库，先完成一次全量，再启用差异备份计划。 [pgBackRest 接入指南](https://pgbackrest.org/user-guide.html)

```conf
archive_command = 'pgbackrest --config=/var/lib/pg-one-agent/pgbackrest.conf --stanza=production archive-push %p'
```

4. 在隔离实例中准备同大版本的 PostgreSQL、空数据目录和仓库读权限。按备份详情的标签恢复，启动时设置 `archive_mode=off`，抽样查询应用数据，并在 Web 记录演练结果。 [pgBackRest 恢复指南](https://pgbackrest.org/user-guide.html#restore)

也可为 Agent 添加 `--allow-restore-drills`，在备份详情触发自动隔离演练。Agent 主机的 PATH 需包含与源集群同大版本的 `postgres` 和 `psql`，工作目录需位于源 `PGDATA` 之外，并有容纳一份恢复副本的空间。任务用私有 Unix socket 启动恢复实例，关闭归档，访问 `postgres` 数据库确认恢复完成，然后关闭实例并清理临时文件。演练会记录这个核对结果，业务抽样可另行记录。

以下验收使用临时 PostgreSQL、真实 pgBackRest 和本地 HTTPS S3 服务，分别验证磁盘和 S3 的全量、定时差异、隔离恢复及保留策略。当前已验证 PostgreSQL 17、pgBackRest 2.60.1 和 VersityGW 1.7.0。运行需要 Docker、Go、OpenSSL 和支持 SigV4 的 curl。

```sh
docker build -t pg-one:pgbackrest-test \
  -f tests/integration/pgbackrest.Dockerfile tests/integration
PGONE_TEST_PGBACKREST_IMAGE=pg-one:pgbackrest-test \
  go test -count=1 -v -run '^TestPGBackRestPhysicalBackupAndRestoreIntegration$' ./tests/integration/...
```

## 2. 前端结构与交互

### 2.1 页面与路径

| 路径（省略公共前缀时以 `/servers/:serverId` 为起点） | 页面 |
| --- | --- |
| `/setup`、`/login`、`/` | 应用打开时按管理员状态选路。无管理员进入 `/setup` 并用用户名和密码初始化，有管理员且无会话时进入 `/login`。登录后进入最近使用的 Server，起步阶段显示 Server 空状态 |
| `/account` | 查看当前账户、修改密码、退出登录 |
| `/servers/new`、`/servers/:serverId` | 新增和测试连接、Server 概览 |
| `/databases`、`/databases/:databaseId` | 数据库列表与创建、Schema 和对象树、Schema 创建 |
| `/databases/:databaseId/relations/:relationOid?tab=structure` | 表或视图详情，`tab=data` 打开数据页 |
| `/roles`、`/roles/:roleOid` | 角色列表、登录属性、成员关系、对象权限和授权操作 |
| `/sql` | SQL 工作台，多标签编辑、查询结果、查询历史 |
| `/tickets`、`/tickets/new`、`/tickets/:ticketId` | 工单列表、起草与直接执行、详情与状态时间线 |
| `/backups`、`/backups/:runId` | 仓库、计划、任务、备份集及恢复指引 |
| `/settings` | 编辑连接、轮换凭据、查看操作事件和停用接入 |

### 2.2 状态与数据访问

- **Server 上下文**以 URL 为准。切换 Server 更新路由和数据请求，查询缓存键包含 `serverId` 和适用的 `databaseId`。最近使用的 Server ID 可存在浏览器本地。工单草稿、SQL 标签固定创建时的目标，切换页面不会修改目标。
- **对象浏览**采用左侧对象树、主区「结构 / 数据」标签。对象按需加载，结构、预览与概览分别处理加载、空列表、无权限和连接失败。结构表和数据网格共用基础表格样式，结果网格使用虚拟滚动。筛选、排序和分页状态保留在对象页，切换条件后重置页码。
- **SQL 工作台**用 CodeMirror 6 显示 PostgreSQL 语法、选区与对象补全。编辑内容、标签和结果放在页面会话内存，刷新后通过已提交工单、草稿和查询历史恢复。结果按列声明及二维值数组渲染，保留同名列的顺序。查询日志保存执行元数据和可保留的 SQL，页面结果不写入浏览器持久化存储。
- **任务视图**用 TanStack Query 轮询处于排队、执行或取消中的任务；到终态停止。白屏重载后按工单、备份记录或任务 ID 恢复状态。写入成功后刷新受影响的 Server、Database 或对象目录缓存。
- **网络层**由一个 TypeScript 请求模块处理同源 Cookie、请求取消和统一错误体。业务模块按功能注册数据请求，登录失效跳转登录页；目标失效需要重新打开或复核目标。

### 2.3 前端目录

```text
web/
├── components.json
├── index.html
├── package.json
├── pnpm-lock.yaml
├── tsconfig.json
├── vite.config.ts
├── dev.go
├── embed.go
└── src/
    ├── main.tsx
    ├── app/
    │   ├── App.tsx                  # QueryClient 和 Router 装配
    │   ├── router.tsx               # 页面路由、会话状态和访问控制
    │   └── Shell.tsx                # 页面外壳和顶部导航
    ├── features/
    │   ├── auth/
    │   │   ├── api.ts               # 认证接口和请求类型
    │   │   ├── session.ts           # TanStack Query 会话读取及缓存更新
    │   │   ├── AuthPage.tsx         # 初始化和登录页
    │   │   └── AccountPage.tsx      # 改密和退出页
    │   └── servers/
    │       └── ServersPage.tsx      # 登录后的 Server 首页
    ├── shared/
    │   ├── api/client.ts            # 同源 fetch 和统一错误处理
    │   └── ui/                     # shadcn 组件和共用页面面板
    │       ├── button.tsx
    │       ├── card.tsx
    │       ├── input.tsx
    │       ├── label.tsx
    │       └── Panel.tsx
    └── styles/index.css             # Tailwind 入口、主题变量和页面布局
```

`app/` 组装路由和会话边界，`features/` 承载页面和功能接口，`shared/` 供多个功能复用。Server 管理、工单和备份等页面随对应接口实现接入。

Vite 使用 Tailwind 插件，并从 TypeScript 配置解析 `@/` 别名。`components.json` 指定 shadcn 组件生成到 `src/shared/ui/`，认证页面复用这些组件，颜色等主题变量集中在 `styles/index.css`。

## 3. 数据模型

### 3.1 存储归属与标识

| 数据 | 事实来源 | SQLite 保存的内容 |
| --- | --- | --- |
| Database、Schema、表、视图、角色、ACL 和业务行 | 目标 PostgreSQL 的目录及数据 | Database 标识映射、用于定位历史的目标快照 |
| pg-one 管理员、工单、历史、执行状态和计划 | 本地 SQLite | 结构化记录和配置 |
| 备份集、依赖链与 WAL | pgBackRest 仓库 | 最近一次观察到的备份集元数据、执行结果、恢复演练记录 |

SQLite 标识使用 Go 端生成的文本 UUID；工单另有单安装递增编号。时间使用 UTC Unix 毫秒整数，计划单独保存 IANA 时区。本文的 `JSON` 列逻辑上是有固定结构的 JSON，物理类型为 `TEXT`，常用筛选字段独立建列。状态用 `CHECK` 约束，外键默认限制级联删除；历史随资源停用保留。

一个 `server_id` 绑定一个 PostgreSQL 集群。管理连接和查询连接使用同一 Server 的主机配置。注册时探测并在有权限时保存 PostgreSQL 集群标识，备份接入必须核对这一标识。更换地址时，已有集群标识必须匹配；无法验证的新地址走新 Server 注册。恢复出的物理克隆也可能拥有相同标识，接入已知克隆时新建 Server。数据库使用 `server_id + pg_database.oid` 维护映射，名称用于显示及连接；连接后重新验证当前库 OID。连续刷新中确认已消失的数据库映射退役，重新出现时建立新 ID。对象使用所在 Database 下的 OID、名称及类型，执行前复核界面明确选定的对象。任意 SQL 中的间接依赖及目录采样间隔内的对象替换无法完整追踪。目录读取失败时保留已有映射并标记过期。

```mermaid
erDiagram
    admins ||--o{ sessions : signs_in
    servers ||--o{ server_connections : configures
    servers ||--o{ database_refs : discovers
    servers ||--o{ tickets : owns
    database_refs ||--o{ tickets : targets
    servers ||--o{ jobs : runs
    tickets o|--o| jobs : queues
    servers ||--o{ query_history : queries
    servers ||--o{ audit_events : records
    servers ||--o| backup_agents : binds
    servers ||--o{ backup_repositories : configures
    backup_repositories ||--o{ backup_schedules : schedules
    backup_repositories ||--o{ backup_runs : records
    backup_repositories ||--o{ backup_sets : observes
    jobs ||--o| backup_runs : backs_up
    backup_sets ||--o{ restore_drills : verifies
```

### 3.2 账户、连接与目录

| 表 | 关键列 | 约束与生命周期 |
| --- | --- | --- |
| `admins` | `id, username, password_hash, created_at, password_changed_at` | 固定单例主键。无管理员时接受初始化，创建成功后关闭初始化入口。密码使用 Argon2id |
| `sessions` | `id, admin_id, token_hash, expires_at, revoked_at, created_at` | `token_hash` 唯一；会话令牌只发给浏览器 Cookie，注销和改密撤销会话 |
| `servers` | `id, name, host, port, maintenance_database, system_identifier?, target_revision, created_at, retired_at?` | Server ID 在显示名更新和口令轮换时稳定；主机、端口或已验证身份变化时更新目标修订号。停用后只允许访问保留的历史 |
| `server_connections` | `id, server_id, purpose, username, credential_ciphertext?, credential_ref?, tls_mode, ca_ref?, revision` | `UNIQUE(server_id,purpose)`，用途为 `admin` 或 `query`。口令密文和外部凭据引用二选一；轮换时关闭旧连接池 |
| `database_refs` | `id, server_id, postgres_oid, name, owner_name, last_seen_at, retired_at?` | 活跃记录上对 `(server_id,postgres_oid)` 建部分唯一索引；对子表提供 `UNIQUE(server_id,id)`，复合外键约束跨 Server 归属 |

Server 接入是 Biz 用例。添加、测试和停用实例，选择连接身份及判断目标是否匹配，都由 `biz` 决定。接入 Server 后，`data/postgres` 负责用 pgx 拨号、读取探测结果、执行 SQL 和管理连接池。池按 Server、连接用途、Database 和配置版本区分。查询池使用配置的查询角色，管理池用于目录和管理操作。权限变更后从 PostgreSQL 重新查询授权来源。

### 3.3 工单、任务与历史

| 表 | 关键列 | 约束与生命周期 |
| --- | --- | --- |
| `tickets` | `id, number, server_id, database_id, kind, source, title, reason, sql_text, revision, submitted_at?, job_id?, target_snapshot?, created_by, created_at, updated_at` | `number` 唯一，`job_id` 唯一，`source` 区分 `manual`、`ui_catalog`、`ui_role`。草稿用修订号防覆盖；提交后标题、原因、脱敏后 SQL、目标和执行身份固定。草稿与已提交由 `submitted_at` 区分，执行状态从 `jobs` 读取 |
| `jobs` | `id, server_id, database_id?, kind, status, actor_type, actor_id?, operation_key, request_hash, payload, target_snapshot, available_at, claimed_at?, lease_id?, lease_owner?, lease_expires_at?, cancel_requested_at?, finished_at?, result?, error_code?, error_summary?, created_at` | `UNIQUE(server_id,kind,operation_key)`。类型包括 `ticket`、`admin_action`、`backup`。带 Database 的任务使用复合外键；工单关联同 Server 的任务。结果存语句序号、命令标签、影响行数、提交标识和失败阶段 |
| `query_history` | `id, server_id, database_id, admin_id, kind, sql_text?, target_snapshot, status, duration_ms?, returned_rows?, truncated?, error_code?, created_at, finished_at?` | 类型为 `sql` 或 `preview`；表预览记录目标及视图动作，历史默认保留 30 天 |
| `audit_events` | `id, server_id?, database_id?, job_id?, actor_type, actor_id?, action, outcome, target_snapshot?, detail, created_at` | 追加式记录，覆盖登录、连接配置、数据库与权限管理、工单状态、调度及人工核对；按任务可查询时间线。事件详情使用字段白名单 |

**目标快照**至少包含 Server ID、显示名、目标修订号、已验证的集群标识、Database ID/OID/名称、执行角色及用户明确选择的对象引用。任务执行前与实时目标比对。改名或角色变化后的待执行任务进入目标变更处理，用户核对后可重新提交。凭据轮换允许同一角色使用新凭据。历史快照始终使用提交时的值。

所有目标 PostgreSQL 的写操作统一收归工单（`tickets`）与单 Server 串行任务队列（`jobs`）执行：目录管理（建库 `CREATE DATABASE` 走 `autocommit` 模式、建 Schema）与角色授权管理（建角色、改密、启停登录、模板授权、撤权）保持原 UI 入口，后端统一生成带来源标记（`source IN ('manual', 'ui_catalog', 'ui_role')`）的工单记录并入队等待结果返回。涉及设置口令的操作在 `tickets.sql_text` 中固定持久化脱敏占位符 `'********'`，执行所需的真实 SCRAM 验证串仅用 `secretbox`（AES-256-GCM）短期加密存于任务执行密文字段，worker 执行结束或取消的同一 SQLite 事务内立即擦除密文。通用手工工单继续拒绝提交含明文 `PASSWORD` 的语句并引导走角色管理入口。快照、结果和事件均不保存 DSN、口令、业务行或未脱敏的原始错误。

主要索引包含 `jobs(status,available_at,created_at)`、`jobs(server_id,created_at)`、`tickets(server_id,database_id,created_at)`、`audit_events(job_id,created_at)`、`audit_events(server_id,created_at)` 和 `query_history(server_id,database_id,created_at)`。历史以时间加 ID 游标分页。

### 3.4 备份与执行端（Agent）

| 表 | 关键列 | 约束与生命周期 |
| --- | --- | --- |
| `backup_agents` | `id, server_id, token_hash, token_prefix, status, hostname?, pgbackrest_version?, pg_data_path?, last_seen_at?, rotated_at, created_at` | `UNIQUE(server_id)`，`UNIQUE(token_hash)`。每个 Server 绑定一条执行端凭证记录；平台仅保存随机令牌（如 `pga_<random>`）的 SHA-256 哈希与脱敏前缀，明文仅在生成或轮换时展示一次。每次轮询或心跳刷新 `last_seen_at` 与环境元数据 |
| `backup_repositories` | `id, server_id, stanza, repo_number, kind, config, credential_ref?, retention_full, wal_archive_ok, status, verified_at?, last_info_at?, last_error?, retired_at?` | 单 Server 同时只有一个非退役活动仓库，按状态建部分唯一索引。已激活仓库的物理位置变更时创建新记录，沿用原仓库调整保留策略时更新配置。磁盘配置含 Agent 本地持久化路径；S3 配置含 Bucket、Region、前缀及可选 Endpoint，S3 密钥优先引用 Agent 主机环境变量或 IAM 角色。历史保留被替换的仓库记录 |
| `backup_schedules` | `id, server_id, repository_id, backup_type, week_days, local_time, timezone, enabled, next_run_at?, updated_at` | 每个仓库每种备份类型最多一条计划；同槽位冲突时 Full 优先。过期槽位记录跳过摘要 |
| `backup_runs` | `id, server_id, repository_id, job_id, schedule_id?, scheduled_for?, source, action, requested_type?, actual_type?, backup_set_id?, repository_snapshot, log_excerpt?, skip_reason?` | `job_id` 唯一且必填，任务状态从 `jobs` 读取；`action` 区分 `verify`、`stanza_create`、`backup`、`sync_info`；`UNIQUE(schedule_id,scheduled_for)` 防止计划重复提交 |
| `backup_sets` | `id, server_id, repository_id, label, backup_type, parent_label?, started_at, stopped_at?, size_bytes?, repo_size_bytes?, archive_start?, archive_stop?, availability, observed_at` | `UNIQUE(repository_id,label)`。由 Agent 上报的 `pgbackrest info --output=json` 快照全量对齐；只有成功读取对应仓库完整列表后，才将此前存在、本次未返回的备份集标为 `expired` |
| `restore_drills` | `id, server_id, backup_set_id, verified_by, verified_at, outcome, notes` | 演练记录关联具体备份集，保留多次演练及失败结果 |

备份表使用复合外键保证 Server 归属，任务（`jobs`）和执行记录（`backup_runs`）在同一 SQLite 事务中创建。调度索引为 `backup_schedules(enabled,next_run_at)`，列表索引为 `backup_runs(server_id,created_at)` 和 `backup_sets(repository_id,started_at)`。Agent 离线或仓库不可达时，保留最后一次成功观察数据并显示读取时间（标注缓存状态）。pgBackRest 仓库是保留链的事实来源，控制面 SQLite 保存结构化调度与观测元数据。 [pgBackRest 命令参考](https://pgbackrest.org/command.html)

## 4. 执行与一致性

### 4.1 查询和预览

查询模块验证单条只读语句，使用 PostgreSQL 语法树处理语句分类和风险校验，可采用 `pg_query_go` 并在构建镜像中编译 CGO。选定库后通过低权限查询角色开启 `READ ONLY` 事务，同时依靠数据库权限、语句超时及行数和字节数限制。查询工作台按 PRD 默认限制 30 秒、1,000 行、10 MiB。 [pg_query_go](https://github.com/pganalyze/pg_query_go) · [PostgreSQL 事务设置](https://www.postgresql.org/docs/current/sql-set-transaction.html)

- 查询由 HTTP 发起，客户端生成查询 ID，服务端按会话、目标和查询 ID 注册运行记录。显式取消或请求断开会触发 context 取消，从 PostgreSQL 返回结果后更新历史。返回列元数据、二维行数组、耗时和截断原因。`NULL` 保持为 JSON `null`，超出 JavaScript 安全整数范围的整数和精确数值以字符串传输。
- 预览接受结构化筛选和排序字段。依据目标列类型生成参数化 SQL，标识符来自已验证目录。按主键追加稳定排序，使用受控分页并多取一行计算 `hasMore`；无稳定键时给出提示。可复制 SQL 通过结构化条件按 PostgreSQL 语法安全生成，业务值不参与标识符拼接。

### 4.2 提交、执行和取消

1. **提交**：Echo 从路由取得 Server ID，加载并校验数据库及工单归属。客户端发送草稿修订号和 `Idempotency-Key`。在同一 SQLite 事务中固定草稿、插入 `queued` 任务和操作事件。请求重复且指纹一致时返回原任务；同键不同内容返回 `409`。
2. **领取**：worker 使用短 SQLite 写事务原子切换状态，写入执行者和每次领取唯一的租约标识。续约和写入结果时都校验该标识，避免过期任务覆盖现有状态。对同一 Server 的有副作用管理、工单和备份任务串行执行，查询可独立继续。任务进程持有自己的 context，关闭页面不会取消已提交任务。
3. **执行**：复核目标后按原顺序运行 SQL。工单在 PostgreSQL 的一个事务中运行可事务化的语句，成功后提交；任一失败完整回滚。专用的 `CREATE DATABASE` 等操作按 PostgreSQL 的实际事务限制执行。任务与 SQLite 之间不存在分布式原子提交。
4. **记录**：收到明确提交结果后在一个 SQLite 事务内写任务结果及审计事件。运行租约失效、PostgreSQL 提交响应丢失或进程崩溃时，把已领取的写任务标记为 `needs_reconciliation`。未领取任务可继续执行。人工核对以追加事件保留结论，修复用新任务。
5. **取消**：排队中可直接转 `cancelled`。运行中先记录取消请求，再触发取消信号；仅在确认没有副作用时标记已取消。若提交已完成则记录成功，无法确认时进入待核对。

任务状态为 `queued`、`running`、`succeeded`、`failed`、`cancelled`、`skipped`、`needs_reconciliation`。工单额外显示草稿。管理写入必须先持久化操作意图再执行。工单持久化任务后直接进入执行队列，无审批。

### 4.3 备份调度、Agent Pull 协议与 pgBackRest

1. **Agent 鉴权与单实例隔离**：
   - Agent 请求统一携带 `Authorization: Bearer pga_<token>`（不走浏览器 Cookie，豁免浏览器 `Origin` 中间件，独立挂载于 `/api/v1/agent` 路由组）。
   - 服务端计算 SHA-256 定位唯一的 `backup_agents.server_id`。Agent 仅能领取和上报该 `server_id` 下的 `kind = 'backup'` 任务，与 Web 管理会话严格隔离。令牌轮换后旧令牌立即失效。
2. **长轮询拉取任务（Long-Polling Claim）**：
   - Agent 循环请求 `POST /api/v1/agent/jobs/claim`，顺带上报主机名、`pgbackrest --version` 和配置的 `PGDATA` 路径，服务端刷新 `last_seen_at`（默认 60 秒内有请求视为 `online`）。
   - 若当前无待执行备份任务，请求在服务端内存监听该 `server_id` 的唤醒通道并挂起最多 **25 秒**，超时无任务返回 `204 No Content`。
   - 当手动操作（初始化 stanza / 校验仓库 / 手动备份 / 刷新 `info`）或定时调度器产生新任务时，立即唤醒挂起请求：在短 SQLite 事务中检查同 Server 无活跃 `running` 写任务，原子切换为 `running`、签发唯一 `lease_id` 与 **60 秒**租约，返回结构化任务载荷（包含枚举 `action`、期望 PostgreSQL `system_identifier`、`stanza` 及结构化 `repoConfig`）。
3. **本地受控执行与心跳续租（Heartbeat & Cancel）**：
   - `pg-one agent` 收到任务后，先核对本地 PostgreSQL 的 `system_identifier`（可通过 `pg_controldata` 或本地 PG 连接核对）与平台下发快照一致，防止误绑错误实例；随后在 Agent 工作目录渲染受控 `pgbackrest.conf`，以固定参数数组启动 `pgbackrest`（支持 `stanza-create`、`check`、`backup --type=full|diff`、`info --output=json`），绝不拼接 Shell。
   - 执行期间 Agent 每 **15 秒**调用 `POST /api/v1/agent/jobs/{jobId}/heartbeat` 校验 `lease_id` 并续期 60 秒，可附带脱敏进度摘要。若管理员在 Web 端点击取消，心跳响应返回 `cancelRequested: true`，Agent 立即向本地 `pgbackrest` 子进程发送 `SIGTERM` 终止执行。
4. **结果上报、备份集同步与失联核对（Complete & Reconciliation）**：
   - 命令结束后，Agent 自动执行一次 `pgbackrest --stanza=<name> info --output=json`，调用 `POST /api/v1/agent/jobs/{jobId}/complete` 一次性提交命令退出状态、脱敏错误摘要及最新结构化 `info` JSON。
   - 控制面校验 `lease_id` 后，在同一 SQLite 事务中对齐 `backup_sets`、关联本次新生成的备份集 ID（`backup` 动作必须能在 `info` 中确认生成了对应备份集才算 `succeeded`）、更新 `backup_repositories` 状态（含 `wal_archive_ok`、`last_info_at`）并终结 `jobs` 与写入 `audit_events`。
   - **租约超时与防重跑**：若 Agent 断网或崩溃导致 `lease_expires_at` 过期，后台巡检将该 `running` 备份任务置为 `needs_reconciliation`（结果待核对），**绝不自动重发备份**；同时暂停该 Server 后续自动备份，直到 Agent 恢复上线同步最新 `info` 快照或管理员完成核对。
5. **定时调度与生命周期**：
   - 调度器在事务内登记当前计划触发、匹配活动仓库配置和下一次触发时刻。保存计划时预览下次运行。同一日的夏令时重复时刻只执行一次，不存在的当地时刻记为跳过。进程停机错过的时间段记审计摘要，从下一未来时间恢复。到点若同 Server 已有任务运行或处于待核对阻塞态，记录 `skipped` 执行记录及原因。
   - 计划或仓库修改只影响后续新建任务；仓库切换后目标失效的旧排队任务结为 `skipped`。Server 停用需先解决活跃任务。恢复指引与演练记录直接关联观察到的 `backup_sets` 快照。

## 5. HTTP 接口

`internal/httpapi/router.go` 统一装配 Echo 路由树，声明 `/api/v1`、公开与登录后分组，以及各组使用的中间件。`internal/httpapi/routes/` 按业务功能注册具体方法和相对路径，每个文件包含本功能的路由及处理函数，作用类似 Express 的 feature router。处理函数读取路径参数和请求体，调用 `internal/biz`，并通过 `reply/` 返回响应。业务模块使用 Go 标准 `context.Context` 与业务类型。

| 范围 | 首版接口 |
| --- | --- |
| 初始化与登录 | `POST /setup`、`POST /session`、`GET /session`、`DELETE /session`、`PUT /account/password` |
| Server | `GET/POST /servers`、`GET /servers/retired`、`POST /server-connection-tests`、`GET/PATCH/DELETE /servers/{serverId}` |
| 目录 | Server 下 `GET/POST /databases`。Database 下 `GET/POST /schemas`、`GET /relations`（`columns=true` 返回用于编辑器补全的列名）、`GET /relations/{oid}`、`POST /relations/{oid}/preview` |
| 角色与授权 | Server 下 `GET/POST /roles`、`GET/PATCH /roles/{oid}`，显式成员关系、密码重置、授权与撤权动作路径 |
| 查询 | Database 下 `POST /queries` 返回限定结果（`explain: true` 返回估算计划），`POST /queries/{queryId}/cancel` 请求取消。Server 下 `GET /query-history`、`GET/POST /saved-queries`、`DELETE /saved-queries/{queryId}` |
| 工单与任务 | Server 下 `GET/POST /tickets`、`GET/PATCH /tickets/{ticketId}`、`POST /tickets/{ticketId}/execute`、`GET /jobs/{jobId}`、`POST /jobs/{jobId}/cancel`、`GET /audit-events` |
| 备份（Web 端） | Server 下 `GET/POST /backup/agent-token`、`GET/PUT /backup/repository`、`POST /backup/repository/verify`、`GET/PUT /backup/schedules`、`GET/POST /backup/runs`（`restore_drill` 支持自动隔离演练）、`GET /backup/sets`、`POST /backup/sets/{setId}/drills`（记录人工演练） |
| 备份（Agent Pull） | `/api/v1/agent` 下（Bearer Token 鉴权）：`POST /heartbeat`、`POST /jobs/claim`（长轮询最多 25s）、`POST /jobs/{jobId}/heartbeat`、`POST /jobs/{jobId}/complete` |

表中路径均位于 `/api/v1`，Server 下指 `/servers/{serverId}`，Database 下再拼接 `/databases/{databaseId}`。任务提交返回 `202 Accepted`，附 `jobId` 和 `Location`。示例错误字段为 `code, message, requestId, fieldErrors?`，常见错误码包括 `target_changed`、`connection_failed`、`insufficient_privilege`、`idempotency_conflict`。响应保持脱敏。

首版采用服务端 Session。浏览器用 HttpOnly、SameSite Cookie 携带随机会话令牌，HTTPS 部署加 Secure。服务端在 SQLite 中按令牌哈希查找会话并校验期限和撤销状态，退出时撤销当前会话，改密时撤销该管理员的所有会话。所有浏览器写请求经过统一中间件，要求唯一的 `Origin` 与应用地址完全一致；反向代理部署时配置浏览器访问的 `PGONE_PUBLIC_ORIGIN`。`GET` 和 `HEAD` 只用于读取。凭据加密主密钥从部署端注入，用户日志、请求日志和任务摘要均屏蔽口令、令牌及原始连接串。 [OWASP 来源校验](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html#using-standard-headers-to-verify-origin)

## 6. 仓库布局

请求路径和 Go 包依赖采用 **HTTP API（Controller）→ Biz（BLL）→ Data（DAL）**。worker 和调度器通过同一套业务用例执行持久任务。所有依赖在 `cmd/pg-one` 组装，唯一的应用构建入口是 `./cmd/pg-one`。以下为一体化骨架与管理员登录的起步文件清单。

### 6.1 后端目录与文件

起步阶段只实现管理员初始化和登录闭环。业务逻辑放在 `biz/auth.go`，`data/sqlite.go` 打开并迁移应用数据库，返回标准 `*sql.DB`。管理员和会话的 SQL 放在 `data/auth.go`，使用同一个数据库客户端。建表 SQL 独立保存，随 Go 程序嵌入。

```text
pg-one/
├── go.mod
├── go.sum
├── Dockerfile                         # 构建 Vite、编译 Go、准备运行镜像
├── cmd/
│   └── pg-one/
│       ├── main.go                    # CLI 入口：默认启动 Web 控制面，`pg-one agent` 启动备份执行端
│       ├── config.go                  # 监听地址、数据目录、密钥来源、执行上限
│       ├── app.go                     # 组装控制面依赖、执行迁移、启动 Echo / Worker / 调度器
│       └── agent.go                   # `pg-one agent` 子命令：出站长轮询 Pull、心跳续租与调用 infra/pgbackrest
├── internal/
│   ├── httpapi/
│   │   ├── router.go                  # 公共前缀、路由组、健康检查、功能路由挂载
│   │   ├── router_test.go             # 鉴权、错误响应和深链接
│   │   ├── middleware.go              # 会话认证、Origin 校验、请求 ID 与请求体限制
│   │   ├── static.go                  # 嵌入资源和 SPA 深链接回退
│   │   ├── reply/
│   │   │   ├── json.go                # 共用 JSON 响应
│   │   │   └── errors.go              # 错误码、HTTP 状态与脱敏响应
│   │   └── routes/
│   │       └── auth.go                # 初始化、登录、改密和注销
│   ├── biz/
│   │   └── auth.go                    # 初始化、密码校验、会话与改密
│   └── data/
│       ├── sqlite.go                 # 打开 SQLite、运行迁移、返回 *sql.DB
│       ├── auth.go                   # 使用数据库客户端读写管理员与会话
│       └── migrations/
│           └── 0001_auth.sql          # 管理员与会话表
├── web/
│   ├── embed.go                       # embedweb 构建标签下提供 web/dist
│   ├── dev.go                         # 开发构建提供空资源，Vite 单独启动
│   └── src/                           # 前端页面和功能模块，见第 2 节
└── docs/
    ├── PRD.md
    └── spec.md
```

普通 Go 构建选用 `web/dev.go`，`Assets()` 返回空资源。开发时运行 `go run ./cmd/pg-one` 和 `pnpm --dir web dev`，由 Vite 提供页面、热更新和 API 代理。生产先运行 `pnpm --dir web build` 生成 `web/dist`，再用 `go build -tags embedweb -o pg-one ./cmd/pg-one` 选用 `web/embed.go` 将静态资源嵌入二进制。后端测试与对应包同目录。

### 6.2 依赖和事务归属

| 路径 | 负责的决定或实现 |
| --- | --- |
| `httpapi` | 根包负责路由组、中间件和静态文件。`routes/` 拥有具体端点与请求结构，向 Biz 传业务输入和标准 `context.Context`。`reply/` 持有响应格式和错误映射 |
| `biz` | 用例、权限范围、目标校验和状态转换。Server 注册、连接测试、凭据轮换和连接用途也属于这一层 |
| `data/postgres` | 接入 Server 时加入。用 pgx 建连与复用连接，读取实例身份和系统目录，执行 SQL，并管理 PostgreSQL 事务 |
| `data/sqlite.go` | SQLite 客户端入口，负责连接配置和迁移，返回 `*sql.DB` |
| `data/auth.go` | 认证存储，实现 Biz 所需的管理员与会话读写。密码更新和会话撤销在一个事务内完成 |
| `infra` | 随功能加入 pgBackRest、SQL 解析和凭据加密适配器。语句是否允许执行、备份是否成功由 Biz 判定 |

- `data` 定义自己的持久化记录，`biz` 可引用这些记录并转换成业务对象。`cmd/pg-one/app.go` 创建 `*data.AuthStore` 并传给认证用例，认证测试使用真实 SQLite。HTTP 层只接收 Biz 暴露的会话信息，密码哈希和会话令牌哈希保留在 Biz 内部及存储层。
- **路由注册**：`router.go` 建立公开和登录后路由组，由 `routes/auth.go` 分别注册登录与改密等端点。根包导入 `routes` 和 `reply`，`routes` 使用 `reply` 与 Biz 用例。Echo 的全局错误处理器使用 `reply/errors.go` 的映射。
- **登录链路**：`httpapi/routes/auth.go` 调用 `biz/auth.go` 处理登录和会话。`cmd/pg-one/app.go` 将由数据库客户端创建的认证存储注入 Biz。
- **Server 接入链路**：路由调用 Biz 执行连接测试。Biz 校验表单、确定连接用途，并将参数交给 pgx 适配器探测。适配器返回数据库身份和错误，Biz 决定是否注册或更新 Server。
- **后续用例**：工单的提交、入队与审计由 SQLite 原子写入，控制面 worker 通过 PostgreSQL 适配器执行变更。SQL 默认通过只读事务运行（可选独立低权限查询连接）。物理备份由控制面入队并通过 `/api/v1/agent/*` 供数据库侧 `pg-one agent` 拉取，由 Agent 调用 `infra/pgbackrest` 执行本地 `pgbackrest` CLI 并回传结构化结果。

## 7. 实现顺序与验收

1. **一体化骨架**：Echo、前端路由、嵌入式资源、SQLite 迁移和管理员登录。验收生产镜像可直接打开深链接，未知接口返回 JSON 404。
2. **目录与查询**：Server 接入、只读事务与可选独立查询角色、对象浏览、SQL 工作台。验收两台 Server 的同名库与同名表不会串用，角色受限、结果截断和查询取消均可验证。
3. **权限与工单**：类型化管理动作、工单（含 `SET ROLE` 执行身份与两步确认执行）、队列与审计。用真实 PostgreSQL 验证事务失败回滚，模拟提交响应丢失、取消与提交竞争、进程重启及重复请求。分别验证同 Server 的跨库关联与跨 Server 的非法关联会被拒绝。
4. **备份（Agent Pull 模式）**：`pg-one agent` 子命令与 Token 绑定、长轮询领取与心跳取消、`infra/pgbackrest` 受控配置与 CLI 调用、仓库接入（磁盘与 S3）、定时调度和历史。覆盖跨 Server Token 越权拒绝、Agent 失联租约过期转待核对、重连同步 `info`、仓库切换、定时任务去重，以及隔离恢复指引与演练记录。

当前设计假设 pg-one 控制面单实例运行、SQLite 位于本地持久化卷，各目标 PostgreSQL 主机部署同版本 `pg-one agent` 访问本地数据目录与 `pgbackrest`。
