# nvim_sql

在 Neovim 中打开 `.nsql` 文件即可进入对应的终端工作台。当前版本显示配置文件的绝对路径，按 `q` 返回编辑器。体验启动流程时可以使用空文件。

## 构建

准备 Go 1.24 或更高版本、Make 和 Neovim 0.11 或更高版本。在项目根目录运行：

```sh
make build
```

构建产物为 `bin/nsql`。启动器根据插件的安装位置查找它，可以从其他工作目录打开配置文件。

## 在原生 Neovim 中加载

将下面一行添加到 `init.lua`，把路径替换为本项目的绝对路径：

```lua
vim.opt.runtimepath:prepend("/path/to/nvim_sql")
```

## 在 LazyVim 中加载

在 Neovim 配置目录的 `lua/plugins/nsql.lua` 中添加本地插件声明：

```lua
return {
  { dir = "/path/to/nvim_sql", ft = "nsql", build = "make build" },
}
```

## 使用

运行 `nvim demo.nsql`，或在已有窗口执行 `:edit demo.nsql`。工作台会在下方打开并接收键盘输入。按 `q` 关闭工作台后，可以直接编辑原文件。
