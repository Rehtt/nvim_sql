local M = {}
local api = vim.api
local root = vim.fn.fnamemodify(debug.getinfo(1, "S").source:sub(2), ":p:h:h:h")
local bundled_executable = root .. "/bin/nsql" .. (vim.fn.has("win32") == 1 and ".exe" or "")

function M.open()
  local source = api.nvim_get_current_buf()
  local parent = api.nvim_get_current_win()
  local path = api.nvim_buf_get_name(source)
  local database = vim.endswith(path, ".sqlite3")
  if vim.bo[source].buftype ~= (database and "nofile" or "") or vim.b[source].nsql_opening then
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
    local executable = bundled_executable
    if vim.fn.executable(executable) ~= 1 then
      executable = vim.fn.exepath("nsql")
    end
    if executable == "" then
      vim.notify(
        "请在插件目录运行 ./install.sh，或 go install github.com/Rehtt/nvim_sql/cmd/nsql@latest：" .. root,
        vim.log.levels.ERROR
      )
      return
    end

    local function disk_lines()
      local ok, lines = pcall(vim.fn.readfile, path, "b")
      return ok and lines or nil
    end
    local original
    if not database then
      original = disk_lines()
    end
    local view = vim.fn.winsaveview()
    vim.b[source].nsql_opening = true
    vim.cmd("tabnew")
    local win = api.nvim_get_current_win()
    local buf = api.nvim_get_current_buf()
    vim.bo[buf].bufhidden = "wipe"

    local function close()
      local focused = api.nvim_get_current_win() == win
      if api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == buf then
        if #api.nvim_list_wins() > 1 then
          api.nvim_win_close(win, true)
        end
      end
      if api.nvim_buf_is_valid(buf) then
        api.nvim_buf_delete(buf, { force = true })
      end
      if focused and api.nvim_win_is_valid(parent) then
        api.nvim_set_current_win(parent)
      end
      if api.nvim_buf_is_valid(source) then
        if not database and api.nvim_buf_get_name(source) == path and not vim.deep_equal(original, disk_lines()) then
          if vim.bo[source].modified then
            vim.notify("磁盘配置已更改，缓冲区有未保存的修改", vim.log.levels.WARN)
          elseif vim.fn.filereadable(path) == 1 then
            api.nvim_buf_call(source, function()
              vim.cmd("silent noautocmd keepalt keepjumps edit")
            end)
            if api.nvim_win_is_valid(parent) and api.nvim_win_get_buf(parent) == source then
              api.nvim_win_call(parent, function() vim.fn.winrestview(view) end)
            end
          end
        end
        vim.b[source].nsql_opening = nil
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
