# nvim_sql

在 Neovim 中打开 `.sqlite3` 数据库文件或 `.nsql` 连接配置，即可在独立标签页中进入终端数据库工作台。左侧浏览 SQLite、MySQL 或 PostgreSQL 的表和视图，右侧编写 SQL 并分页查看结果，退出后回到原来的编辑器窗口。

## 功能

- 支持 SQLite（直接打开数据库文件或用配置连接）、MySQL 和 PostgreSQL
- 三面板工作台：结构树、SQL 编辑器、分页结果表格
- SQL 编辑器采用 Vim 按键，提供上下文补全，能识别别名、子查询、派生表和 CTE
- 结果区支持 Vim 风格的选区复制，写入 Neovim 寄存器和系统剪贴板，也可导出整个结果为 CSV、JSON、INSERT 语句或 XLSX
- 在结果中批量修改、新增、删除行，应用前可预览 SQL，失败时整批回滚
- 在结构树中建表、改表，修改表注释和列注释
- 数据库逻辑由 Go 程序实现，SQLite 驱动无需 cgo；兼容原生 Neovim 和 LazyVim 按文件类型延迟加载

## 依赖

- Neovim 0.11 或更高版本
- `curl`，用于从 GitHub Releases 下载 `bin/nsql`；从源码构建时需要 Go 1.27 或更高版本和 Make

## 安装

### lazy.nvim / LazyVim

在 Neovim 配置目录的 `lua/plugins/nsql.lua` 中添加：

```lua
return {
  { "Rehtt/nvim_sql", ft = "nsql", build = "./install.sh" },
}
```

安装或更新插件时会自动下载最新 Release 中对应平台的 `nsql`。

### 原生 Neovim

克隆到 Neovim 的 packages 目录并下载程序：

```sh
git clone https://github.com/Rehtt/nvim_sql ~/.local/share/nvim/site/pack/plugins/start/nvim_sql
~/.local/share/nvim/site/pack/plugins/start/nvim_sql/install.sh
```

更新插件后再运行一次 `install.sh` 即可获取最新版本。

### 用 go install 安装

使用 Go 1.27 或更高版本安装 `nsql` 时，可以省略上面的 `build` 配置或 `install.sh` 步骤。

```sh
go install github.com/Rehtt/nvim_sql/cmd/nsql@latest
```

程序默认安装到 `$(go env GOPATH)/bin`，设置了 `GOBIN` 时安装到它指定的目录。请将安装目录加入 Neovim 的 `PATH`。插件优先使用插件目录下可执行的 `bin/nsql`（Windows 为 `bin/nsql.exe`），否则使用 `PATH` 中的 `nsql`。

### Windows

`install.sh` 需要在 Git Bash 等 POSIX shell 中运行。也可以从 [Releases](https://github.com/Rehtt/nvim_sql/releases/latest) 下载 `nsql-windows-amd64.exe` 或 `nsql-windows-arm64.exe`，放到插件目录下并命名为 `bin/nsql.exe`。

使用本地源码时，也可以在 `init.lua` 中把仓库路径加入 `runtimepath`，然后在仓库根目录运行 `make build`：

```lua
vim.opt.runtimepath:prepend("/path/to/nvim_sql")
```

从源码构建的程序位于插件目录下的 `bin/nsql`。可以从任意工作目录打开数据库或配置文件。

## 目录

- [快速上手](#快速上手)
- [插件驱动](#插件驱动)
- [SQL 自动补全](#sql-自动补全)
- [SQL 编辑器的 Vim 按键](#sql-编辑器的-vim-按键)
- [浏览、翻页和设置](#浏览翻页和设置)
- [复制查询结果](#复制查询结果)
- [导出查询结果](#导出查询结果)
- [在结果中批量编辑行](#在结果中批量编辑行)
- [从结构树建表和改表](#从结构树建表和改表)
- [开发](#开发)

## 快速上手

### 直接打开 SQLite 数据库

运行 `nvim demo.sqlite3`，或在 Neovim 中执行 `:edit demo.sqlite3`，即可浏览表、执行 SQL。带空格的路径可用 `nvim "data/demo one.sqlite3"` 打开。工作台直接连接该文件，文件尚不存在时会创建数据库。按 `q` 退出后会回到只读的数据库入口缓冲区，可用 `:NsqlOpen` 再次打开。直接打开时默认每页 100 行，按 F2 修改的行数仅在本次会话生效。

### 用 `.nsql` 配置连接

在一个新目录里新建 `demo.nsql`，保存以下 YAML 配置。`driver` 和 `path` 必填，`page_size` 可省略，默认每页 100 行。

```yaml
driver: sqlite
path: ./demo.db
page_size: 100
```

运行 `nvim demo.nsql`，或在已有窗口执行 `:edit demo.nsql`。工作台会显示已连接的数据库路径。`path` 可以是绝对路径，也可以相对于配置文件所在目录。数据库文件不存在时会自动创建，父目录需要已存在。

#### 连接 MySQL

`driver: mysql` 时不用 `path`，改填连接字段。`user` 和 `database` 必填，`host` 默认 `127.0.0.1`，`port` 默认 `3306`。密码二选一：`password` 直接写明文，或用 `password_env` 指定从哪个环境变量读取（推荐，配置文件里不出现密码）。

```yaml
driver: mysql
host: 127.0.0.1
port: 3306
user: app
password_env: MYSQL_PWD
database: shop
```

结构树、补全、行编辑和建表改表只针对 `database` 指定的库。MySQL 的 DDL 会隐式提交事务，因此在 `BEGIN` 之后无法应用结构修改，需先提交或回滚；行编辑在事务中仍可使用，应用后由你决定提交或回滚。

#### 连接 PostgreSQL

`driver: postgres` 的字段与 MySQL 相同，`port` 默认 `5432`，另有可选的 `schema`，默认 `public`。

```yaml
driver: postgres
host: 127.0.0.1
port: 5432
user: app
password_env: PGPASSWORD
database: shop
schema: public
```

结构树、补全、行编辑和建表改表只针对 `schema` 指定的 schema，不带限定的表名也按它解析。PostgreSQL 的 DDL 支持事务，在 `BEGIN` 之后也能应用结构修改，随外层事务提交或回滚。程序使用 libpg_query 解析 SQL，会让 `bin/nsql` 增大约 6 MB。只差大小写的带引号名字（如 `"A"` 和 `"a"`）在补全中视为同一个。

#### 经 SSH 隧道连接

MySQL 和 PostgreSQL 可以加 `ssh` 块，经跳板机连接数据库。此时 `host` 填跳板机能访问到的数据库地址。

```yaml
driver: mysql
host: 10.0.0.5
user: app
password_env: MYSQL_PWD
database: shop
ssh:
  host: bastion                     # 必填，主机名或 ~/.ssh/config 中的别名
  port: 22                          # 可选
  user: deploy                      # 可选
  identity_file: ~/.ssh/id_ed25519  # 可选，相对路径从配置文件目录解析
  password_env: SSH_PWD             # 可选，或用 password；也用作加密私钥的口令
```

留空的 `port`、`user` 和私钥从 `~/.ssh/config` 读取。只读取 `HostName`、`Port`、`User`、`IdentityFile`、`UserKnownHostsFile` 和目标主机的 `ProxyJump`（可列多级，跳板自身的 `ProxyJump` 不生效），不展开 `%h` 等变量，`ProxyCommand` 不支持。认证依次尝试 ssh-agent（`$SSH_AUTH_SOCK`）、私钥（未指定时尝试 `~/.ssh/id_ed25519`、`id_ecdsa`、`id_rsa`）和密码。主机密钥按 `~/.ssh/known_hosts` 校验，未记录的主机会报错，需要先用 `ssh` 登录一次。在连接表单中，展开「高级选项」后选中「SSH 隧道」按 Enter 或单击，就能在单独的页面填写这些字段。

### 第一次查询

打开时焦点在结构树。按 `Tab` 进入 SQL 编辑器，粘贴下面三行。编辑器采用 Vim 按键，进入时处于 normal 模式，用法见下文「SQL 编辑器的 Vim 按键」。用鼠标拖选这三条语句，按 `F5` 或单击 SQL 面板右上角的「执行」依次运行。也可以用 `Shift` 加方向键选择文本。

```sql
CREATE TABLE users (name TEXT);
INSERT INTO users VALUES ('Ada');
SELECT name FROM users;
```

最后一条查询会在结果区显示列名 `name` 和一行 `Ada`。执行后，焦点和选区留在编辑器。行号旁的绿色 ✓ 表示语句成功，红色 ✗ 表示失败或被 `Ctrl+C` 终止。依次执行多条语句时遇错即停止，结果区显示错误。无选区时，草稿只有一条语句则直接执行，含有多条语句则在光标旁打开「语句」菜单。默认选中光标所在的语句，光标位于两条之间时选前一条。用 ↑↓ 或 normal 模式下的 `j`、`k` 切换到「全部语句」，编辑器用背景色标出将执行的范围。按 `Enter`、`F5` 或单击选项执行，`Esc` 取消。SQL 出错时可直接修改后重试。在 normal 模式按 `Esc` 回到结构树，再按 `q` 返回配置文件。

`.nsql` 文件为空或尚不存在时，Neovim 会打开连接表单。选择数据库类型后，填写 SQLite 文件路径，或填写 MySQL、PostgreSQL 的连接信息。填好主机、端口、用户和密码后，进入「数据库」字段即可读取候选列表。用 ↑↓ 选择、Enter 填入、Esc 收起。也可以直接输入数据库名。

- **测试连接**会用当前字段在后台连接数据库，随后关闭连接。表单底部会显示成功或失败原因，可以继续修改和重试。测试期间不会写入 `.nsql`。测试 SQLite 时，相对路径以配置文件所在目录为基准，缺失的数据库文件会被创建。
- **保存**会校验字段并写入 `.nsql`，数据库离线也可直接保存。成功后回到已刷新的配置缓冲区，用 `:NsqlOpen` 进入工作台。校验或写入失败时，表单会保留输入并显示原因。
- **退出**或 `Esc` 可放弃填写并返回编辑器。

也可以选择「从 DSN 填写」，粘贴连接串后按 `Enter` 回填字段。回填后可继续编辑、测试或直接保存。在 DSN 输入框按 `Esc` 返回原表单。支持以下写法。

- MySQL URL：`mysql://alice@localhost:3307/app`
- MySQL TCP DSN：`alice@tcp(localhost:3307)/app`
- PostgreSQL：`postgresql://alice@localhost/app?search_path=reporting`，也接受 `postgres://`
- SQLite：`file:data/app.sqlite3` 或 `file:///tmp/app.sqlite3`，相对路径以当前 `.nsql` 文件所在目录为基准

DSN 输入框以明文显示连接串，包括其中的密码。遇到表单无法保存的参数（如 `sslmode`、`tls`）会提示参数名，保留输入供修改。

如果配置无效或连接失败，按 `q` 返回编辑器，修改配置并执行 `:w`，再用 `:NsqlOpen` 重试。这个命令在 `.nsql` 和 `.sqlite3` 的入口缓冲区可用。

## 插件驱动

**打开 `.nsql` 会执行其中 `command` 指定的程序。不要打开不可信的配置。**

`sqlite`、`mysql` 和 `postgres` 始终使用内置驱动。其他符合 `[a-z0-9_-]+` 的名称会启动独立的 agent。直接在 `.nsql` 中填写插件配置，把连接参数放在 `options` 下。`page_size` 仍是顶层字段。

```yaml
driver: sqlite-agent
command: [./agents/nsql-agent-sqlite] # 可省略，后续列表项是程序参数
options:
  path: data/demo.sqlite3
page_size: 100
```

工作台按以下规则查找程序。

1. 填写 `command` 时，首项是程序。带路径分隔符的相对路径以 `.nsql` 所在目录为基准，单独的程序名从 `PATH` 查找。
2. 省略 `command` 时，先查找 `$XDG_CONFIG_HOME/nsql/drivers/<driver>` 中的可执行文件，Windows 上文件名加 `.exe`。`XDG_CONFIG_HOME` 未设置时使用系统的用户配置目录，Linux 上默认为 `~/.config`。
3. 若配置目录里没有可执行文件，再从 `PATH` 查找 `nsql-driver-<driver>`。

agent 的工作目录是 `.nsql` 所在目录。宿主把该目录的绝对路径作为 `ConfigDir` 传入握手，并把 `options` 映射传给驱动。示例 SQLite agent 的 `options.path` 支持相对该目录的文件路径，数据库的父目录需要先创建。

在 Linux 默认配置目录安装示例 agent 后，可省略上例的 `command`。

```sh
go build -o ~/.config/nsql/drivers/sqlite-agent ./cmd/nsql-agent-sqlite
```

用 Go 编写驱动时，实现 `nsqlagent.Conn`，并把打开连接的函数传给 `nsqlagent.Main`。下面的 `openDatabase` 由驱动提供。

```go
package main

import (
    "context"
    "errors"

    "github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

func main() {
    nsqlagent.Main(func(ctx context.Context, p nsqlagent.OpenParams) (nsqlagent.Conn, error) {
        dsn, ok := p.Options["dsn"].(string)
        if !ok || dsn == "" {
            return nil, errors.New("需要字符串选项 dsn")
        }
        return openDatabase(ctx, dsn)
    })
}
```

SDK 根据连接实现的接口声明行编辑、结构编辑和 DDL 读取能力。其他语言可直接实现 stdin/stdout 上的 JSON-RPC 协议。[SQLite agent 完整示例](cmd/nsql-agent-sqlite/main.go) · [Agent 协议](docs/agent-protocol.md)

## SQL 自动补全

在 SQL 编辑器按 `i` 进入插入模式，输入 `SELECT * FROM `，空格后会列出当前连接的表和视图。继续输入 `us` 可筛选出 `users`。用 `↑`、`↓` 选择，按 `Tab` 或 `Enter` 插入候选。`Esc` 收起列表并回到 normal 模式，`Ctrl+Space` 在光标处重新打开。列表关闭后，`Enter` 换行，`Tab` 切换面板。随时可按 `F5` 执行选区或草稿。

例如，先写好 `SELECT  FROM users AS u`，再在两个空格之间输入 `u.`，即可看到 `users` 的列及其声明类型。补全读取光标所在的整条语句，支持关联子查询、派生表和链式、递归 CTE。同名列会带上限定符，`ORDER BY` 也会提示投影别名。`INSERT INTO users (` 和 `UPDATE users SET ` 提示可写列。`SELECT * FROM users u JOIN orders o ON ` 会根据外键提示 `o.user_id = u.id`。只增删外键时，在结构树按 `r` 刷新后才会反映到候选中。

接受候选会替换光标所在的整个词，保留前面的限定符和后面的 SQL。带空格或引号的名称会自动转义，在 normal 模式按 `u` 可撤销这次替换。在字符串、注释或文本选区中，候选框会收起。改表、回滚或在结构树按 `r` 刷新后，候选会随结构更新。

## SQL 编辑器的 Vim 按键

每次进入编辑器都处于 normal 模式，SQL 面板标题显示当前模式（`NORMAL`、`INSERT`、`VISUAL`、`V-LINE`），插入模式下光标变为竖线。支持的按键：

| 模式 | 按键 | 操作 |
| --- | --- | --- |
| normal | `i` `a` `I` `A` `o` `O` | 进入插入模式 |
| normal | `h` `j` `k` `l`、`w` `b` `e`、`0` `^` `$`、`gg` `G` | 移动光标，方向键、Home、End 同样可用；`5gg`、`5G` 跳到第 5 行 |
| normal | `x` `X` `s`、`D` `C` | 删除或修改字符、到行尾 |
| normal | `d` `c` `y` 加移动键，`dd` `cc` `yy` | 删除、修改、复制，例如 `dw`、`cw`、`d$`、`dj` |
| normal | `p` `P`，`u`，`Ctrl+R` | 粘贴到光标后 / 前，撤销，重做 |
| normal | 数字前缀 | 重复命令，如 `3j`、`d2w`、`2dd`、`3p`、`3ix<Esc>`、`2o` |
| normal | `.` | 重复上一次修改，包括插入的文字；前面加数字可换次数 |
| normal、visual | `iw` `aw`、`i"` `a"`、`i'` `a'`、`` i` `` `` a` ``、`i(` `a(`、`i[` `a[`、`i{` `a{` | 文本对象，配合 `d` `c` `y` 或在 visual 模式扩展选区，如 `ci'`、`da(`、`yiw`；`b`、`B` 等同 `(`、`{`；`2i(` 选外层括号 |
| normal | `v` `V` | 进入字符 / 整行选择 |
| visual | 移动键，`o`，`y` `d` `x` `c` | 扩展选区，换到另一端，复制、删除、修改选区 |
| insert | `Esc` | 回到 normal 模式 |

`F5` 在任一模式执行选区或整份草稿，visual 模式下的选区同样可以执行。在 normal 模式按 `Esc` 返回结构树。`y` 复制的内容和结果区一样，在 Neovim 中写入寄存器 `0` 和 `+`（系统剪贴板），独立运行时通过终端剪贴板请求发送；`d`、`c` 删除的内容只供 `p` 粘贴，不覆盖系统剪贴板。引号文本对象把 SQL 里连续两个引号当作转义，只在光标所在行内查找。暂不支持 `:` 命令、宏、命名寄存器和查找。

## 浏览、翻页和设置

用 `Tab` 或 `Shift-Tab` 在结构树、SQL 输入、结果和执行历史之间切换。单击面板也能切换焦点，黄色双线边框和高亮标题标出当前面板，底栏列出可用快捷键。单击树中的展开标记可查看列，双击表名或按回车可在结果区预览，SQL 草稿和选区会保留。鼠标滚轮在指针所在的面板内滚动。拖动左栏的右边框、结构树的下边框或 SQL 编辑器的下边框可以调整面板大小，尺寸只在本次会话内有效。

| 焦点 | 按键 | 操作 |
| --- | --- | --- |
| 结构树 | ↑ / ↓，→ / ← | 选择对象，展开或收起列名和类型 |
| 结构树 | Enter，r | 预览选中的表或视图，手动刷新结构 |
| 结构树 | n，e | 新建表，修改选中的普通表或列 |
| 结构树 | D | 查看选中表、视图或所属表的 DDL，弹窗内按 y 复制、Esc 返回 |
| 补全候选框 | ↑ / ↓，Tab / Enter，Esc | 选择候选，接受候选，收起列表 |
| SQL 编辑器 | F5 | 依次执行选区内的 SQL，遇错停止。无选区时直接执行单条语句，草稿含多条语句时打开「语句」菜单，可执行光标所在语句或全部语句 |
| SQL 编辑器（normal） | Vim 按键，Esc | 见上文，返回结构树 |
| SQL 编辑器（insert） | Ctrl+Space，Enter，Esc | 唤出补全，换行，回到 normal 模式（`q` 是普通文本） |
| 结果 | `h/j/k/l` 或方向键，PgDn / PgUp | 移动一个单元格，上下越过页边界时保持当前列。PgDn / PgUp 整页翻动 |
| 结果 | `gg` / `G`，`0` / `$` | 跳到当前页首行 / 末行，当前行首列 / 末列 |
| 结果 | `vy`，`yy` | 复制当前单元格原文，复制当前整行 |
| 结果 | `v` / `V` | 选择矩形 / 连续整行，再移动光标。按 `y` 复制，`Esc` 取消 |
| 结果 | `e` | 导出整个结果为 CSV、JSON、INSERT 语句或 XLSX |
| 可编辑结果 | Enter，n | 修改选中字段，打开新增行表格 |
| 可编辑结果 | Del，u，p | 切换删除标记，撤销当前行，预览整批 SQL |
| 执行历史 | ↑ / ↓，Enter | 选择记录，把完整语句填入 SQL 编辑器（不执行，可按 `u` 撤销） |
| 执行历史 | h / l，← / → | 手动左右滚动选中记录中显示不全的语句 |
| 任意面板 | F2 | 编辑每页行数，用 Ctrl-U 清空旧值，Enter 保存，Esc 取消 |
| 结构树、结果或历史 | q | 返回打开工作台的缓冲区 |

要体验翻页，可以执行 `WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<205) SELECT n FROM seq`，切到结果区后按两次 PgDn，即可看到第 201–205 行。按 F2 将每页行数改为 25 并保存，会回到第一页；通过 `.nsql` 打开时，再次打开该配置也会使用 25。

执行 SQL、预览或翻页、调整每页行数、应用修改和导出时，状态栏会立即显示操作名和用时，每秒更新。按 `Ctrl+C` 可终止当前操作；看到「正在终止」后，等待最终结果，再继续使用同一工作台。取消翻页会保留当前页和草稿。批量修改回滚后，草稿仍可继续编辑；已成功提交的修改会显示「已应用」。

结果左侧的行号和标题里的行数范围、总行数用红色显示。结果面板获得焦点时，标题在黄底上改用深红色。

结构树下方的「历史」面板按时间倒序列出本次会话执行过的 SQL，包括 SQL 区执行、结构树预览、行草稿应用和建表改表。每条显示执行时间、耗时（含读取首页）和压成一行的语句，失败的记录标红。选中记录的语句超出面板宽度时会自动左右滚动，到末尾停顿后回到开头；按 `h`、`l` 或 ←→ 改为手动滚动，换行或离开面板后复位。历史只保存在内存中，退出工作台后清空。

`page_size` 必须是正整数。使用连接配置时，工作台把设置保存到当前 `.nsql` 文件。SQLite、MySQL 和 PostgreSQL 的结构树预览都按页查询。默认首页使用 `LIMIT 100 OFFSET 0`，下一页使用 `LIMIT 100 OFFSET 100`。PgUp、PgDn 和上下跨页移动都会重新查询目标页，F2 保存后用新页大小重查首页。执行历史可查看每次翻页的实际 SQL。当前页不足一页时已到末页，恰好满页时再向后翻才会查询。目标页为空或查询失败时停在原页。

表预览按完整主键排序，其次使用能确定顺序的唯一键。没有可用键的表和视图沿用数据库返回顺序，跨页顺序没有保证。其他连接插入或删除行时，即使有排序键，行在各页的位置也可能移动。未提交的行草稿按原唯一键跟随记录，提交时用首次编辑的原值检查冲突。跨页复制使用选择时看到的值。

编辑器中的 SQL 按原文执行，结果通过同一个游标按需读取，回翻使用已读取的数据。

## 复制查询结果

结构树预览和 SQL 查询结果使用相同的快捷键。例如，每页两行时，在第一页按 `G` 到第 2 行，再按 `Vjy`，即可复制第 2、3 行。要复制一个两行两列的矩形，从左上角按 `vjly`。也可以反向选择，复制时始终按表格顺序排列。底栏显示选中的行列数，PgUp / PgDn 翻页会保留选区起点。切换面板、打开编辑或设置弹窗、更换结果都会清除选区。

`vy` 保留单元格里的换行、Tab 和引号。整行和多格选区使用无表头 TSV，字段内含 Tab、换行或双引号时用双引号包裹，内部双引号写成两个。复制使用草稿中的最新值，待删行仍可复制，新增行未填写或尚未生成的字段留空。`NULL` 和 BLOB 分别显示为 `NULL` 和 `X'…'`。

回到 Neovim 后按 `p` 粘贴。`yy` 和 `V` 选区按行粘贴，`v` 选区在光标后插入。底栏显示写入的寄存器，内容可从 `0` 取回，有系统剪贴板时也会同步到 `+`。在独立终端中运行时，工作台向终端发送剪贴板请求，是否写入由终端决定。

## 导出查询结果

四种格式均可在取数和写文件时按 `Ctrl+C` 终止，工作台会删除本次创建的半成品。手写 SQL 的游标若在取数时中断，请重新执行查询后再导出。

在结果区按 `e` 打开导出弹窗：

- **格式**：CSV、JSON、INSERT 语句、XLSX。切换格式时，路径的扩展名会跟着变。
- **路径**：默认 `result.csv`。相对路径以 `.nsql` 所在目录为准，直接打开 `.sqlite3` 时为当前目录。已有文件不会被覆盖，请换一个路径。
- **表名**：仅 INSERT 语句使用。可编辑结果默认是来源表，其他结果默认 `exported`。

焦点默认在路径上，按 `Enter` 导出。从任意结构树预览页导出时，工作台单独执行完整查询，导出整张表或视图。手写 SQL 的导出读取原查询的全部结果。尚未应用的行草稿不包含在内。

| 格式 | 内容 |
| --- | --- |
| CSV | 首行为列名，`NULL` 为空，BLOB 为 `X'…'` |
| JSON | 对象数组，键按列顺序，数字保持数字，`NULL` 为 `null` |
| INSERT 语句 | 每行一条 `INSERT INTO 表 (列…) VALUES (…);`，可直接在同类数据库执行 |
| XLSX | 第一张工作表「数据」：加粗表头，数字为数值，`NULL` 为空单元格。第二张「导出语句」：A1 是产生这份结果的 SELECT 语句 |

XLSX 受 Excel 限制：最多 1,048,575 行，单元格最多 32,767 个字符，超过时会报错，请改用 CSV 或 JSON。绝对值不小于 1e15 的整数写成文本，避免 Excel 丢失精度。

## 在结果中批量编辑行

在结构树预览一张普通表，或在 SQL 编辑器执行简单的单表查询后按 `Tab` 进入结果区。例如，对含有主键 `id` 的 `users` 表执行下面的查询。

```sql
SELECT id AS 编号, name, upper(name) AS label
FROM users
ORDER BY name;
```

- 用方向键选中 `name`，按 `Enter` 修改。可选择文本、整数、实数、十六进制 BLOB 或 `NULL`。文本框留空并保存即可写入空字符串。按 `Esc` 取消本次输入。`label` 是计算结果，和数据库生成列一样只读。
- 按 `n` 打开新增行表格，里面列出基表的全部可写字段。用 `↑↓` 选字段，`Enter` 填值，`Del` 恢复为使用数据库默认值，`F5` 将整行存入草稿。查询仅返回部分字段或零行时也可以新增。新增行显示在创建它的页内，选中后按 `Enter` 可重新填写。
- 在结果中按 `Del` 标记删除已有行，再按一次可取消。对新增行按 `Del` 会直接移除。用 `u` 撤销当前行的全部草稿操作。翻页和切换面板会保留草稿。
- 按 `p` 查看整批 SQL，顺序为删除、更新、新增。多次修改一行会合并成一条更新，修改唯一键时用原键值定位。按 `Esc` 可继续编辑，选择「应用」后才执行。重新查询、切表、应用结构修改或退出前，可选择「返回编辑」「预览并应用」或「放弃后继续」。

更新和删除需要结果包含完整主键，或一组覆盖全表的普通列唯一键，该行的键值须全部非 `NULL`。例如仅查询 `name` 时，如果唯一键是 `id`，可以新增行，改删已有行需把 `id` 加入查询。表别名、字段别名、筛选、排序和分页子句均可使用。联表、子查询、CTE、聚合、窗口、去重、集合运算及来源无法确认的查询以只读方式浏览。数据编辑适用于当前连接的 `main` 普通表。

应用时会检查每个改删目标的整行原值，包括查询未显示的字段。任一行发生冲突或违反约束，整批会回滚，弹窗显示原因，按 `Esc` 可回到已缓存的页修正草稿。成功后工作台重新执行原查询，计算列、筛选和排序随之刷新。若此前已执行 `BEGIN`，仍可在 SQL 编辑器执行 `COMMIT` 或 `ROLLBACK`。如果本次写入涉及可回滚整笔事务的触发器，工作台会提示先结束外层事务。

## 从结构树建表和改表

在空数据库的结构树按 `n`，输入表名 `users`。在表名输入框中按 `↑` 或 `↓` 直接进入「草稿列」列表，再按 `n` 填写第一列。用 `↑`、`↓` 在字段和按钮间前后移动，也可用 `Shift-Tab`、`Tab`。焦点在按钮上时，用 `←`、`→` 在同一排按钮间切换，回车执行。在下拉框按回车展开，用方向键选中选项，再按回车确认。用空格勾选约束。依次填写并保存以下三列，每保存一列都可在列表中按 `n` 添加下一列。

| 列名 | 类型 | 约束或默认值 |
| --- | --- | --- |
| `id` | INTEGER | PRIMARY KEY |
| `name` | TEXT | NOT NULL、UNIQUE |
| `created_at` | TEXT | 默认值选 CURRENT_TIMESTAMP |

新列保存后追加到「草稿列」末尾并被选中。在添加列的表单中按 `Esc` 可取消并返回原位置。

有两列或更多列时，选中要调整的列，按 `m`，再用 `↑`、`↓` 每次移动一位。行号随之更新，高亮跟随该列，到达首尾时停止。`Enter` 确认顺序，`Esc` 恢复本次移动前的顺序和选中位置。预览和建表都使用列表中的顺序。

列表为空或已选中第一列时，按 `↑` 回到表名输入框。用 `↑`、`↓` 选中一列，按回车打开列操作。用 `←`、`→` 选择「修改」或「删除」，再按回车执行。按 `Esc` 回到原先选中的列。在列表中也可按 `Del` 直接删除选中的草稿列。列较多时列表会随选中行滚动。

「预览 SQL」显示完整语句，用 ↑↓ 或 PgUp / PgDn 滚动。按 `Esc` 返回修改，或选「应用」并回车执行。成功后结构树选中 `users`。在 SQL 输入区执行 `INSERT INTO users (name) VALUES ('Ada')`，然后在结构树选中表并回车，即可查看自动生成的编号和时间。

选中普通表 `users` 按 `e` 打开「修改表」。表名已填好，按 `↓` 可进入按数据库顺序排列的列列表。在树中选中某一列按 `e`，会直接定位到草稿中的那一列。

- 修改表名可直接编辑顶部输入框，下方的「表注释」可填写表的说明。
- 选中已有列按 `Enter` 打开列定义，可修改列名、类型、约束、默认值和注释。列顺序保持不变。按 `Del` 把已有列标记为删除，列表中显示 `[删除]`，再按一次取消，应用时生成 `DROP COLUMN`。列定义含 CHECK、外键、生成列等表单不支持的子句时，只能改列名和注释。
- 修改列名以外的属性或任何注释时，工作台会重建表：复制数据、删除原表、改回原名并恢复索引和触发器，预览中可看到全部语句。已开启 `PRAGMA foreign_keys` 并处于事务中时无法重建，请先提交或回滚。
- 要给已有行添加备注，在列表中按 `n`，输入列名 `note`，保留 TEXT 类型，表单最后的「注释」可填写列说明。默认值可以选「文本」并输入 `O'Brien`。选「保存列」后可继续修改草稿。新增 NOT NULL 列须设置文本或数字默认值。
- 对本次新增的列，按 `Enter` 可编辑，`Del` 可删除。有两列或更多新增列时，按 `m` 可在新增列之间调序。
- 列表中按 `Shift-Tab` 再按 `Enter` 可预览整组 SQL。可以在一次草稿中互换两个列名，预览会列出腾出名称的中间步骤。按 `Esc` 返回草稿，再次按 `Esc` 可放弃整份草稿。

选择「应用」后，工作台在当前连接的一个保存点中修改 `main` 库。任一步执行失败都会撤销本次改表，草稿会保留以便修正。成功后结构树定位到刚编辑的列或改名后的表。

设置、结构表单和 DDL 预览在居中弹窗中打开。黄底黑字标出当前输入框、下拉选项、复选框或按钮。草稿列列表获得焦点时显示黄色双线边框，选中的列整行高亮。`Esc` 逐层返回，关闭最后一层后恢复原焦点和原结果页。应用会关闭当前分页结果，SQL 输入区的草稿始终保留。在 SQL 输入区已执行 `BEGIN` 时，表单的改动也属于该事务，可继续执行 `COMMIT` 或 `ROLLBACK`。

## 开发

```sh
make build              # 构建 bin/nsql
go test ./...           # 运行全部测试
./bin/nsql demo.nsql    # 不经过 Neovim，直接在终端运行工作台（也接受 .sqlite3 路径）
./bin/nsql --version    # 输出注入的版本、go install 使用的模块版本或 dev
```

推送 `v*` 标签（如 `git tag v0.1.0 && git push origin v0.1.0`）后，`.github/workflows/release.yml` 会运行测试，编译 Linux、macOS、Windows 的 amd64 和 arm64 程序，并连同 `checksums.txt` 发布到 GitHub Releases。

MySQL 集成测试需要一个可用的服务，未设置 `NSQL_TEST_MYSQL` 时会跳过：

```sh
podman run -d --name nsql-mysql -e MYSQL_ROOT_PASSWORD=nsqltest -p 127.0.0.1:13306:3306 docker.io/library/mysql:8.4
NSQL_TEST_MYSQL='root:nsqltest@127.0.0.1:13306' go test ./internal/db/mysql
```

PostgreSQL 集成测试同样需要可用的服务，未设置 `NSQL_TEST_POSTGRES` 时会跳过：

```sh
podman run -d --name nsql-pg -e POSTGRES_PASSWORD=nsqltest -p 127.0.0.1:15432:5432 docker.io/library/postgres:17
NSQL_TEST_POSTGRES='postgres:nsqltest@127.0.0.1:15432' go test ./internal/db/postgres ./cmd/nsql
```

架构说明见 [PROJECT.md](./PROJECT.md)。

## 许可证

[MIT](./LICENSE)
