# Changelog

## 0.2.0 - 2027-01-01

### Features

- (web) Add i18n core infrastructure and locale dictionaries
- (web) Add language switcher and localize shell, auth, and server views
- (web) Localize catalog, roles, sql workbench, tickets, and backups
- (tests) Add Playwright V8 frontend coverage reporting
- (web) Add password visibility toggle and copy feedback in create role modal

### Bug Fixes

- (web) Harden clipboard copy and client ID generation under plain HTTP

## 0.1.0 - 2026-12-29

### Features

- (queries,servers,backups,roles) Add cursor pagination, audit filters, and revoke grant validation
- (web) Fix negative CSV export, add group role memberships UI, and wire cursor pagination

### Bug Fixes

- (httpapi,cmd) Support per-route JSON body limits and embed tzdata
- (biz,httpapi) Drain workers and long-polls on shutdown and cancel disconnected queued actions
- (backups,agent) Retry completion reports, track WAL state transitions, and unblock reconciliation
- (sqlguard) Block quoted and nested escapes while allowing reserved-like column names
- (auth,servers) Add auth audit events, per-IP login rate limiting, and probe path/IP guards

### Performance

- (postgres,roles) Cache bounded pgx connection pools and optimize role permission checks
- (data,agent) Add SQLite indexes, background retention sweep, and agent log pruning
- (httpapi,web,catalog) Enable HTTP gzip, split entry bundle, virtualize grids, and add typed preview filters

### Refactoring

- (backend) Remove zero-mock interfaces, dead methods, and stdlib reinventions
- (data,biz) Deduplicate job/audit SQL, rollback handling, endpoints, and mirrored DTOs
- (web) Use backend SQL review, useInfiniteQuery, nested route guard, and prune dead UI
- (web) Deduplicate server probe cards, virtual result grids, and job controls
- (tests) Share test helpers and pgBackRest CLI simulator

### Documentation

- Add Docker Compose quick start example

## 0.0.2 - 2026-12-19

### Build

- Enforce SemVer for release versions
- Publish numeric image tags without extra manifests
- Generate and maintain release changelogs

## 0.0.1 - 2026-12-19

### Features

- Improve setup flow
- Improve web UI
- (web) Add PGOne brand logo and sticky top navigation
- (web) Add mock PostgreSQL server registration, probe, and switcher UI
- (auth) Lower minimum administrator password length to 8 characters
- (web) Add Badge, Dialog, DropdownMenu, Tabs, and Textarea UI components
- (web) Integrate setup/login session flow, account dropdown, and fluid shell
- (web) Upgrade server overview dashboard and workspace state
- (web) Add multi-level database object tree, roles & grants, and SQL workbench
- (web) Add Bytebase-style change tickets, pgBackRest backups, and server settings
- (servers) Implement PostgreSQL server management and encrypted connection probing
- (catalog) Implement live PostgreSQL database catalog, schema creation, and read-only data preview
- (sql) Implement read-only SQL workbench, live query cancellation, and query history
- (settings) Add live connection testing and persisted audit events
- (roles) Implement PostgreSQL role management, SCRAM-SHA-256 credentials, and app authorization templates
- (tickets) Implement DDL/DML change tickets, SQL policy review, and persistent transactional job worker
- (tickets) Enforce SET ROLE execution identity and default schema search_path
- (web) Streamline tickets into two-step review and execution workflow
- (sql) Add read-only session mode selector defaulting to admin READ ONLY transaction
- (tickets) Add keyset cursor pagination to ticket list
- (pgbackrest) Add controlled config renderer, CLI runner, and DST schedule calculator
- (backups) Implement backup control plane, scheduler, and agent pull protocol
- (agent) Implement pg-one agent outbound pull subcommand and backup integration tests
- (web) Connect pgBackRest backups, agent onboarding, schedules, and restore drills
- (tickets) Add source tags, ephemeral encrypted job secrets, and system action runner
- (roles,catalog) Route all database write actions through tagged ticket queue with redacted passwords
- (web) Display ticket origin badges, filter by source, and verify redacted password SQL
- (servers) Expose read-only history for retired servers
- (sql) Add PostgreSQL highlighting and schema completion
- (sql) Export query results as CSV
- (sql) Show estimated PostgreSQL execution plans
- (sql) Save queries with their database context
- (backups) Run isolated restore drills from the web

### Bug Fixes

- (sql) Keep queries bound to their selected database
- (backups) Verify physical backup and restore with pgBackRest

### Performance

- (catalog) Load objects when databases are opened

### Refactoring

- (web) Switch UI primitives from radix-ui to Base UI
- (postgres) Remove legacy direct write methods superseded by ticket queue

### Build

- Add Ubuntu container build
- Provision pnpm explicitly for Node 26
- Add manual multi-platform image releases
- Parallelize native image releases

### Documentation

- Add deployment and backup recovery instructions
- Clarify automated restore drill acceptance
