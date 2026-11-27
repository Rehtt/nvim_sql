package main

import (
	"os"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/neovim/go-client/nvim"
)

// Pass lines as RPC arguments so quotes, empty fields and trailing newlines
// survive both register types. No result text is evaluated by Neovim.
const setYankRegisters = `
local lines, kind = ...
assert(vim.fn.setreg('0', {regcontents = lines, regtype = kind, isunnamed = true}) == 0)
if vim.fn.has('clipboard') == 0 then return '已复制到 Neovim 寄存器 0' end
local function write(reg)
  local ok, rc = pcall(vim.fn.setreg, reg, lines, kind)
  return ok and rc == 0
end
if not write('+') then return '已复制到 Neovim 寄存器 0，写入 + 失败' end
if vim.tbl_contains(vim.opt.clipboard:get(), 'unnamed') and
   not vim.tbl_contains(vim.opt.clipboard:get(), 'unnamedplus') then
  if not write('*') then return '已复制到 Neovim 寄存器 0 和 +，写入 * 失败' end
  return '已复制到 Neovim 寄存器 0、+ 和 *'
end
return '已复制到 Neovim 寄存器 0 和 +'
`

func copyResult(screen tcell.Screen, text string, linewise bool) (string, error) {
	addr := os.Getenv("NVIM")
	if addr == "" {
		if linewise {
			text += "\n"
		}
		screen.SetClipboard([]byte(text))
		return "已向终端发送剪贴板请求", nil
	}
	client, err := nvim.Dial(addr)
	if err != nil {
		return "", err
	}
	defer client.Close()
	kind := "v"
	if linewise {
		kind = "V"
	}
	var status string
	err = client.ExecLua(setYankRegisters, &status, strings.Split(text, "\n"), kind)
	return status, err
}
