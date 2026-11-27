package main

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neovim/go-client/nvim"
)

func TestNeovimYankAndPaste(t *testing.T) {
	if _, err := exec.LookPath("nvim"); err != nil {
		t.Skip("nvim is required to exercise real registers")
	}
	for _, provider := range []bool{false, true} {
		name := "without-provider"
		if provider {
			name = "with-provider"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("NVIM_LOG_FILE", filepath.Join(dir, "nvim.log"))
			addr := filepath.Join(dir, "nvim.sock")
			v, err := nvim.NewChildProcess(nvim.ChildProcessArgs("--embed", "--headless", "-u", "NONE", "-i", "NONE", "--listen", addr))
			if err != nil {
				t.Fatal(err)
			}
			defer v.Close()
			t.Setenv("NVIM", addr)
			const setup = `
if ... then
  local saved
  local function copy(lines, kind) saved = {vim.deepcopy(lines), kind} end
  local function paste() return saved end
  vim.g.clipboard = { name = 'test', copy = {['+']=copy, ['*']=copy}, paste = {['+']=paste, ['*']=paste} }
else
  vim.g.loaded_clipboard_provider = 0
end
`
			if err := v.ExecLua(setup, nil, provider); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				text string
				line bool
				want []string
			}{
				{"中\t\"a\"\n", false, []string{"x中\t\"a\"", ""}},
				{"\t首行\n末行\t", true, []string{"x", "\t首行", "末行\t"}},
				{"", false, []string{"x"}},
				{"", true, []string{"x", ""}},
			} {
				if err := v.Command(`enew! | call setline(1,'x') | call setreg('a','old','vu')`); err != nil {
					t.Fatal(err)
				}
				status, err := copyResult(nil, tc.text, tc.line)
				wantStatus := "已复制到 Neovim 寄存器 0"
				if provider {
					wantStatus += " 和 +"
				}
				if err != nil || status != wantStatus {
					t.Fatal(status, err)
				}
				kind := "v"
				if tc.line {
					kind = "V"
				}
				const check = `
local kind, lines, provider = ...
assert(vim.fn.getreginfo('"').points_to == '0')
for _, reg in ipairs(provider and {'0', '+'} or {'0'}) do
  assert(vim.fn.getregtype(reg) == kind)
  assert(vim.deep_equal(vim.fn.getreg(reg, 1, 1), lines))
end
vim.cmd('normal! p')
return vim.api.nvim_buf_get_lines(0, 0, -1, false)
`
				var got []string
				if err := v.ExecLua(check, &got, kind, strings.Split(tc.text, "\n"), provider); err != nil || !slices.Equal(got, tc.want) {
					t.Fatalf("paste %q (%s): got %q, want %q: %v", tc.text, kind, got, tc.want, err)
				}
			}
		})
	}
}
