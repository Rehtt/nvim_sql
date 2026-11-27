vim.filetype.add({ extension = { nsql = "nsql" } })

-- Let SQLite read the database. The editor only needs a buffer to return to.
vim.api.nvim_create_autocmd("BufReadCmd", {
  group = vim.api.nvim_create_augroup("nsql_database", { clear = true }),
  pattern = "*.sqlite3",
  nested = true,
  callback = function(ev)
    local buf = vim.bo[ev.buf]
    buf.buftype = "nofile"
    buf.swapfile = false
    buf.modifiable = true
    vim.api.nvim_buf_set_lines(ev.buf, 0, -1, false, { "SQLite 数据库，输入 :NsqlOpen 重新打开工作台。" })
    buf.modifiable = false
    buf.modified = false
    buf.filetype = "nsql"
  end,
})
