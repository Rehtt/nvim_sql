# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

协作约定、验证要求见 [AGENTS.md](./AGENTS.md)（必须遵守：用中文交流、不要过度设计、有不确定的选项先停下来问）。产品行为与交互细节以 [PROJECT.md](./PROJECT.md) 为准，产品范围或架构变化时同步更新它；面向用户的操作说明在 README.md。

## 常用命令

```sh
make build                                   # 生成 Lua 启动器优先使用的 bin/nsql
./install.sh                                 # 用户安装：从 GitHub Releases 下载 latest 到 bin/
go test ./...                                # 全部测试
go test ./cmd/nsql -run TestCompletionContexts -v   # 单个测试
go vet ./... && gofmt -l .
./bin/nsql tmp/demo.nsql                     # 脱离 Neovim 直接运行工作台（也接受 .sqlite3 路径）
```

需要 Go 1.27+、Neovim 0.11+。SQLite 驱动是 `ncruces/go-sqlite3`（wazero，无 cgo），MySQL 驱动是 `go-sql-driver/mysql`，PostgreSQL 驱动是 `jackc/pgx`（用 `pgconn` 和 `pgxpool`）。编辑器的 MySQL 方言用 `vitess.io/vitess` 的 sqlparser（词法与解析），PostgreSQL 方言用 `wasilibs/go-pgquery`（libpg_query 的 wasm 版，无 cgo），SQLite 方言用 `rqlite/sql`。

MySQL 集成测试需要服务，例如 `podman run -d --name nsql-mysql -e MYSQL_ROOT_PASSWORD=nsqltest -p 127.0.0.1:13306:3306 docker.io/library/mysql:8.4`，再 `NSQL_TEST_MYSQL='root:nsqltest@127.0.0.1:13306' go test ./internal/db/mysql ./cmd/nsql`（后者含 MySQL 补全用例）；PostgreSQL 同理：`podman run -d --name nsql-pg -e POSTGRES_PASSWORD=nsqltest -p 127.0.0.1:15432:5432 docker.io/library/postgres:17`，再 `NSQL_TEST_POSTGRES='postgres:nsqltest@127.0.0.1:15432' go test ./internal/db/postgres ./cmd/nsql`。未设置变量时这些测试跳过。`tmp/` 下有本地试用的 `demo.nsql` 和数据库。

## 架构

Lua 只做启动，UI 和内置驱动在 Go TUI 进程里，插件驱动在独立进程里。

- **Lua 启动器**：`ftdetect/nsql.lua` 注册 `.nsql` 文件类型，并用 `BufReadCmd` 把 `*.sqlite3` 变成只读的 `nofile` 入口缓冲区（filetype 也设为 `nsql`）。`ftplugin/nsql.lua` 定义缓冲区级 `:NsqlOpen` 并立即调用 `lua/nvim_sql/init.lua` 的 `open()`。`open()` 用 `vim.schedule` 推迟到 `:edit` 完成后，每次优先使用插件目录下可执行的 `bin/nsql`（Windows 为 `bin/nsql.exe`），否则从 `PATH` 查找 `nsql`，再在新标签页用 `jobstart({程序路径, 配置或数据库的绝对路径}, {term=true})` 启动。进程退出后关闭标签页并回到原窗口。若 TUI 改写了 `.nsql`（如 F2 改 `page_size`）且缓冲区未修改，则重载。`nsql_opening` 缓冲区变量防止重复打开。
- **Go 入口** `cmd/nsql/main.go`：只接受一个路径参数。`.sqlite3` 直接构造配置；否则 `config.go` 读 YAML（sqlite 必填 `path`，相对路径以配置文件目录为基准；mysql、postgres 必填 `user`、`database`，可选 `host`、`port`、`password` 或 `password_env`，postgres 另有可选 `schema`，默认 `public`；`page_size` 可选）。其他符合 `[a-z0-9_-]+` 的 `driver` 为插件驱动，连接参数写在 `options` 映射中。`command` 首项是程序名或路径，按 `PATH` 或配置文件所在目录解析，后续项是参数。省略时先查找 `$XDG_CONFIG_HOME/nsql/drivers/<driver>`（默认系统用户配置目录，Windows 补 `.exe`），再找 `PATH` 中的 `nsql-driver-<driver>`。打开失败时在终端显示错误并等待 `q`，让用户回到编辑器修改配置。
- **数据库抽象** `internal/db/db.go`：工作台只依赖接口。`db.Conn` 必选（`Dialect`/`Schema`、查询游标、关系、列与外键元数据、`SchemaVersion`、`QuoteIdent`/`IdentKey`）；`db.RowEditor`（结果区行编辑）和 `db.SchemaEditor`（建表改表）是可选能力，工作台通过类型断言判断，未实现时相应功能只读或提示不支持。与数据库无关的行草稿逻辑在 `internal/db/rows.go`；SQL 生成、原值核对、保存点内原子应用在驱动 `internal/db/sqlite/`、`internal/db/mysql/` 和 `internal/db/postgres/`。MySQL 和 PostgreSQL 驱动的会话连接执行用户 SQL，元数据走连接池其他连接，因为分页游标打开时同一连接不能再查询。内置驱动在 `cmd/nsql/drivers.go` 的 `drivers` 表注册。插件客户端在 `internal/db/agent`，Go SDK 在 `pkg/nsqlagent`。`.nsql` 的 `ssh` 块由 `internal/sshtunnel` 建立隧道（读 `~/.ssh/config`、ProxyJump、known_hosts），通过驱动 `Options.Dial` 拨号，`OnClose` 在数据库连接关闭后关闭隧道。
- **工作台** `cmd/nsql/`（全部在 `package main`，基于 tview/tcell）：`workbench.go` 组装结构树、SQL 编辑器、结果表格三面板并分发按键；`session.go` 管理分页结果游标；`result_selection.go` 是 Vim 风格选区与复制；`clipboard.go` 通过 `$NVIM` RPC 写寄存器，独立运行时退回终端剪贴板请求；`row_editor.go`、`schema_editor.go`、`dialog.go` 分别是行草稿、建表/改表表单和居中弹窗。
- **元数据共享**：`schema.go` 的 `schemaCatalog` 绑定单个 `db.Conn`，持有关系清单和按 `IdentKey` 缓存的列。结构树和补全读同一个 catalog，`SchemaVersion` 变化或按 `r` 刷新时整体重建，避免旧连接或旧结构的候选残留。
- **方言** `dialect.go`：`sqlDialect` 按 `Conn.Dialect()` 选择词法、结果列解析、标识符引用和候选关键字；MySQL 方言（`dialect.go`）把 vitess token、PostgreSQL 方言（`dialect_pg.go`）把 libpg_query token 映射成 rqlite 的 token 种类，补全逻辑各方言共用。语句切分（`statement_pick.go`）也走它。
- **补全** `completion*.go`：`completion_tokens.go` 用方言词法器切出光标所在语句；`completion_scope.go` 解析 FROM/JOIN（包括光标之后的子句）、别名、子查询、派生表和 CTE 的作用域；`completion.go` 生成候选；`completion_menu.go` 是跟随光标的候选框。

## 分工：Claude 规划编排，Codex 实施

Claude（Opus）负责规划和编排，Codex（`gpt-6.2-sol`，推理强度 high）负责按计划写代码。

- Claude 负责：理解用户意图，阅读相关代码和文档，拆分任务，写出实施计划，把每一步交给 Codex，审查 Codex 的改动，运行验证，决定返工或进入下一步。
- Claude 不直接改业务代码和测试。文档（`CLAUDE.md`、`PROJECT.md`、`ARCHITECTURE.md`）的同步更新可以由 Claude 完成，也可以写进计划交给 Codex。
- 调用方式，在仓库根目录执行：

  ```sh
  codex exec -m gpt-6.2-sol -c model_reasoning_effort="high" \
    --sandbox workspace-write -C . -o /tmp/nsql-codex/<任务名>-last.md - < /tmp/nsql-codex/<任务名>-task.md
  ```

  任务说明和答复文件放在本项目专用目录 `/tmp/nsql-codex/`（先 `mkdir -p`），文件名带上任务名（如 `resize-task.md`、`resize-last.md`），避免与其他项目或并行任务冲突。任务较长时用 Bash 的 `run_in_background` 运行，结束后读 `-o` 指定的文件拿到 Codex 的最终答复。需要接着上一轮继续时用 `codex exec resume <会话 ID>`（ID 在 Codex 输出开头），有其他 Codex 任务并行时不要用 `--last`，它可能接到别的会话上。
- 交给 Codex 的任务说明要自包含，因为 Codex 看不到本次对话：写明目标、涉及的文件、需要遵守的约束（引用本文件和 `AGENTS.md` 的相关条目）、验收标准和要运行的验证命令（如 `make test`、`make lint`）。一次只交一个范围清楚的步骤。
- Codex 完成后，Claude 用 `git diff` 审查改动，自己跑 `make test` 和 `make lint`，不只依赖 Codex 的汇报。发现问题时把具体问题和期望的修改写成新的任务交回 Codex。
- 提交由 Claude 在审查和验证通过后完成，Codex 不提交。

## 测试方式

- 测试用 `t.TempDir()` 建临时 SQLite 库（见 `cmd/nsql/helpers_test.go`、`internal/db/sqlite/helpers_test.go`）。
- 端到端 UI 测试用 `tcell.NewSimulationScreen` 驱动真实 `tview.Application`（`workbench_test.go` 的 `newTerminalTest`），通过排队按键并检查屏幕内容断言；简单按键逻辑直接调用 `w.key(...)`。
- 补全用例以「SQL + 光标位置 + 期望候选」形式写在 `completion_test.go`。
- 启动流程的改动无法靠 Go 测试覆盖，需按 AGENTS.md 手动验证 `nvim demo.nsql`、`:edit demo.nsql`、LazyVim 延迟加载和退出后返回编辑器。
