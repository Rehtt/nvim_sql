local M = {}
local api = vim.api
local root = vim.fn.fnamemodify(debug.getinfo(1, "S").source:sub(2), ":p:h:h:h")
local executable = root .. "/bin/nsql"

function M.open()
  local source = api.nvim_get_current_buf()
  local parent = api.nvim_get_current_win()
  if vim.bo[source].buftype ~= "" or vim.b[source].nsql_opening then
    return
  end
  vim.b[source].nsql_opening = true

  -- FileType can fire during :edit, before Neovim finishes switching buffers.
  vim.schedule(function()
    if not api.nvim_buf_is_valid(source) then
      return
    end
    vim.b[source].nsql_opening = nil
    if api.nvim_get_current_win() ~= parent or api.nvim_win_get_buf(parent) ~= source then
      return
    end
    if vim.fn.executable(executable) ~= 1 then
      vim.notify("请先在插件目录运行 make build：" .. root, vim.log.levels.ERROR)
      return
    end

    local path = api.nvim_buf_get_name(source)
    vim.cmd("botright new")
    local win = api.nvim_get_current_win()
    local buf = api.nvim_get_current_buf()
    vim.bo[buf].bufhidden = "wipe"

    local function close()
      local focused = api.nvim_get_current_win() == win
      if api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == buf then
        local tab = api.nvim_win_get_tabpage(win)
        if #api.nvim_tabpage_list_wins(tab) > 1 then
          api.nvim_win_close(win, true)
        end
      end
      if api.nvim_buf_is_valid(buf) then
        api.nvim_buf_delete(buf, { force = true })
      end
      if focused and api.nvim_win_is_valid(parent) then
        api.nvim_set_current_win(parent)
      end
    end

    local job = vim.fn.jobstart({ executable, path }, {
      term = true,
      on_exit = vim.schedule_wrap(function(_, code)
        close()
        if code ~= 0 then
          vim.notify("nsql 退出，状态码 " .. code, vim.log.levels.ERROR)
        end
      end),
    })
    if job <= 0 then
      close()
      vim.notify("无法启动 " .. executable, vim.log.levels.ERROR)
      return
    end
    vim.cmd("startinsert")
  end)
end

return M
