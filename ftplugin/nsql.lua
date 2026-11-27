local open = require("nvim_sql").open
vim.api.nvim_buf_create_user_command(0, "NsqlOpen", open, { desc = "打开当前数据库工作台", force = true })
vim.b.undo_ftplugin = (vim.b.undo_ftplugin and vim.b.undo_ftplugin .. " | " or "") .. "silent! delcommand -buffer NsqlOpen"
open()
