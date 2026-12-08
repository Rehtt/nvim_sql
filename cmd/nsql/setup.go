package main

import (
	"errors"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// setupValues 是连接表单当前填写的内容，切换 driver 重建表单时保留。
type setupValues struct {
	driver, path, host, port, user, password, passwordEnv, database, schema string
	sshHost, sshPort, sshUser, sshIdentity, sshPassword, sshPasswordEnv     string
}

// setup 是 .nsql 为空时的连接配置表单。
type setup struct {
	app      *tview.Application
	file     string
	v        setupValues
	form     *tview.Form
	status   *tview.TextView
	frame    *tview.Flex
	testing  bool
	advanced bool
	dsnInput *tview.InputField
	sshForm  *tview.Form
	// 数据库名候选：dbKey 标识读取候选所用的连接参数，dbOpen 表示候选框正在显示。
	dbField *tview.InputField
	dbs     []string
	dbKey   string
	dbOpen  bool
}

const setupHint = "↑↓ / Tab 切换  ←→ 选按钮  Enter 确认  Esc 退出"
const setupTitle = " [::b]配置数据库连接 "
const advancedLabel = "高级选项"

func newSetup(file string) *setup {
	s := &setup{app: tview.NewApplication(), file: file, v: setupValues{driver: "sqlite"}}
	s.status = hintView().SetDynamicColors(true).SetText(setupHint)
	s.frame = tview.NewFlex().SetDirection(tview.FlexRow)
	s.frame.SetBorder(true).SetBorderPadding(0, 0, 1, 1).SetBorderColor(tcell.ColorRed).
		SetTitleColor(tcell.ColorRed).SetTitle(setupTitle)
	root := tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(nil, 0, 1, false).AddItem(s.frame, 18, 0, true).AddItem(nil, 0, 1, false), 66, 0, true).
		AddItem(nil, 0, 1, false)
	s.build("")
	s.app.SetRoot(root, true).EnableMouse(true).EnablePaste(true).SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if s.dsnInput != nil || s.sshForm != nil {
			return e
		}
		if s.dbField != nil && s.dbField.HasFocus() && s.dbOpen {
			switch e.Key() {
			case tcell.KeyEscape, tcell.KeyEnter, tcell.KeyTab:
				s.dbOpen = false // 候选框消耗这个按键，由输入框处理。
				return e
			}
		}
		if e.Key() == tcell.KeyEscape && !s.menuOpen() {
			s.app.Stop()
			return nil
		}
		return e
	})
	return s
}

func (s *setup) menuOpen() bool {
	for i := 0; i < s.form.GetFormItemCount(); i++ {
		if menu, ok := s.form.GetFormItem(i).(*tview.DropDown); ok && menu.IsOpen() {
			return true
		}
	}
	return false
}

// build 按当前 driver 重建表单，focus 是要聚焦的字段标签，空表示第一个。
func (s *setup) build(focus string) {
	s.dbField = nil
	v := &s.v
	f := tview.NewForm()
	var advanced *tview.Checkbox
	names := slices.Sorted(maps.Keys(drivers))
	f.AddDropDown("类型", names, slices.Index(names, v.driver), func(name string, _ int) {
		if name == v.driver {
			return
		}
		if networkDrivers[name] != 0 {
			if v.host == "" {
				v.host = "127.0.0.1"
			}
			if v.port == "" || v.port == strconv.Itoa(networkDrivers[v.driver]) {
				v.port = strconv.Itoa(networkDrivers[name])
			}
			if name == "postgres" && v.schema == "" {
				v.schema = defaultPGSchema
			}
		}
		v.driver = name
		s.build("类型")
	})
	field := func(label string, value *string) {
		f.AddInputField(label, *value, 0, nil, func(t string) { *value = t })
	}
	if networkDrivers[v.driver] == 0 {
		field("数据库路径", &v.path)
	} else {
		field("主机", &v.host)
		field("端口", &v.port)
		field("用户", &v.user)
		f.AddPasswordField("密码", v.password, 0, '*', func(t string) { v.password = t })
		field("密码环境变量", &v.passwordEnv)
		field("数据库", &v.database)
		s.dbField = f.GetFormItem(f.GetFormItemCount() - 1).(*tview.InputField)
		// 候选框与表单底色区分开，选中项沿用弹窗里的黄底黑字。
		s.dbField.SetAutocompleteStyles(tcell.ColorNavy, tcell.StyleDefault.Foreground(tcell.ColorWhite).Background(tcell.ColorNavy), focusedControl)
		s.dbField.SetAutocompleteFunc(s.matchDatabases).SetFocusFunc(func() {
			s.dbOpen = false
			s.loadDatabases()
		})
		if v.driver == "postgres" {
			field("Schema", &v.schema)
		}
		label := advancedLabel
		if !s.advanced && strings.TrimSpace(v.sshHost) != "" {
			label += "（SSH 已启用）"
		}
		advanced = tview.NewCheckbox().SetLabel(label).SetChecked(s.advanced).SetChangedFunc(func(checked bool) {
			s.advanced = checked
			s.build(advancedLabel)
		})
		f.AddFormItem(advanced)
		if focus == advancedLabel {
			focus = label
		}
		if s.advanced {
			s.addSSHEntry(f)
		}
	}
	f.AddButton("测试连接", s.testConnection).AddButton("保存", s.save).AddButton("从 DSN 填写", s.openDSN).AddButton("退出", s.app.Stop)
	configureForm(s.app, f)
	if advanced != nil {
		advanced.SetUncheckedString(" ▸ ").SetCheckedString(" ▾ ")
	}
	// 候选框打开时，上下键用来选候选而不是切换字段。
	capture := f.GetInputCapture()
	f.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if s.dbField != nil && s.dbField.HasFocus() && s.dbOpen && (e.Key() == tcell.KeyUp || e.Key() == tcell.KeyDown) {
			return e
		}
		return capture(e)
	})
	s.form = f
	s.frame.Clear().AddItem(f, 0, 1, true).AddItem(s.status, 2, 0, false)
	s.app.SetFocus(f)
	if focus != "" {
		if i := f.GetFormItemIndex(focus); i >= 0 {
			s.app.SetFocus(f.SetFocus(i))
		}
	}
}

func (s *setup) addSSHEntry(f *tview.Form) {
	text := "未启用"
	if host := strings.TrimSpace(s.v.sshHost); host != "" {
		text = host
		if port := strings.TrimSpace(s.v.sshPort); port != "" {
			text = net.JoinHostPort(host, port)
		}
		if user := strings.TrimSpace(s.v.sshUser); user != "" {
			text = user + "@" + text
		}
	}
	// TextView 在表单中需要开启滚动才能通过 Tab 聚焦。
	f.AddTextView("SSH 隧道", displayText(text), 0, 1, false, true)
	entry := f.GetFormItem(f.GetFormItemCount() - 1).(*tview.TextView)
	entry.SetWrap(false)
	entry.SetDrawFunc(func(_ tcell.Screen, x, y, width, height int) (int, int, int, int) {
		if entry.HasFocus() {
			entry.SetTextStyle(focusedControl)
		}
		return x, y, width, height
	})
	entry.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() == tcell.KeyEnter {
			s.openSSH()
			return nil
		}
		return e
	})
	entry.SetMouseCapture(func(action tview.MouseAction, e *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if action == tview.MouseLeftClick && entry.InRect(e.Position()) {
			s.openSSH()
			return tview.MouseConsumed, nil
		}
		return action, e
	})
}

func (s *setup) openSSH() {
	const sshHint = "主机可填 ~/.ssh/config 中的别名，留空项从中读取\n未填私钥时依次尝试 ssh-agent 和默认密钥，密码也用作私钥口令"
	hint := hintView().SetDynamicColors(true).SetText(sshHint)
	values := s.v
	f := tview.NewForm()
	field := func(label string, value *string) {
		f.AddInputField(label, *value, 0, nil, func(t string) { *value = t })
	}
	field("主机", &values.sshHost)
	field("端口", &values.sshPort)
	field("用户", &values.sshUser)
	field("私钥文件", &values.sshIdentity)
	f.AddPasswordField("密码", values.sshPassword, 0, '*', func(t string) { values.sshPassword = t })
	field("密码环境变量", &values.sshPasswordEnv)
	back := func() {
		s.sshForm = nil
		s.frame.SetTitle(setupTitle)
		s.advanced = true
		s.build(advancedLabel)
	}
	apply := func() {
		if s.v != values {
			s.v = values
			s.dbKey, s.dbs, s.dbOpen = "", nil, false
			s.status.SetText(setupHint)
		}
		back()
	}
	f.AddButton("完成", func() {
		if strings.TrimSpace(values.sshHost) == "" &&
			(strings.TrimSpace(values.sshPort) != "" || strings.TrimSpace(values.sshUser) != "" ||
				strings.TrimSpace(values.sshIdentity) != "" || values.sshPassword != "" || strings.TrimSpace(values.sshPasswordEnv) != "") {
			hint.SetText(sshHint + "\n[red]请填写 SSH 主机")
			return
		}
		apply()
	}).AddButton("停用", func() {
		values.sshHost, values.sshPort, values.sshUser = "", "", ""
		values.sshIdentity, values.sshPassword, values.sshPasswordEnv = "", "", ""
		apply()
	}).AddButton("返回", back).SetCancelFunc(back)
	configureForm(s.app, f)
	s.sshForm = f
	s.frame.SetTitle(" [::b]SSH 隧道 ")
	s.frame.Clear().AddItem(f, 0, 1, true).AddItem(hint, 3, 0, false)
	s.app.SetFocus(f)
}

func (s *setup) openDSN() {
	input := tview.NewInputField().SetLabel("DSN  ")
	styleInputFocus(input)
	s.dsnInput = input
	hint := hintView().SetText("粘贴连接串，Enter 填写  Esc 返回")
	previous := s.app.GetFocus()
	input.SetDoneFunc(func(key tcell.Key) {
		switch key {
		case tcell.KeyEscape:
			s.dsnInput = nil
			s.frame.Clear().AddItem(s.form, 0, 1, true).AddItem(s.status, 2, 0, false)
			s.app.SetFocus(previous)
		case tcell.KeyEnter:
			values, err := parseSetupDSN(input.GetText())
			if err != nil {
				hint.SetText(tview.Escape(displayText(err.Error())))
				return
			}
			s.dsnInput = nil
			values.sshHost, values.sshPort, values.sshUser = s.v.sshHost, s.v.sshPort, s.v.sshUser
			values.sshIdentity, values.sshPassword, values.sshPasswordEnv = s.v.sshIdentity, s.v.sshPassword, s.v.sshPasswordEnv
			s.v = values
			s.dbKey, s.dbs, s.dbOpen = "", nil, false
			s.status.SetText(setupHint)
			s.build("类型")
		}
	})
	s.frame.Clear().AddItem(input, 1, 0, true).AddItem(hint, 2, 0, false)
	s.app.SetFocus(input)
}

func (s *setup) matchDatabases(text string) []string {
	var out []string
	text = strings.ToLower(strings.TrimSpace(text))
	for _, name := range s.dbs {
		if strings.Contains(strings.ToLower(name), text) {
			out = append(out, name)
		}
	}
	s.dbOpen = len(out) > 0
	return out
}

// loadDatabases 用已填的连接参数在后台读取数据库名。参数不全或读取失败时不阻止手填。
func (s *setup) loadDatabases() {
	v := s.v
	lister := databaseListers[v.driver]
	if lister == nil || strings.TrimSpace(v.user) == "" {
		return
	}
	cfg := config{Driver: v.driver, Host: strings.TrimSpace(v.host), User: v.user, Password: v.password, PasswordEnv: strings.TrimSpace(v.passwordEnv)}
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	cfg.Port = networkDrivers[v.driver]
	if p := strings.TrimSpace(v.port); p != "" {
		port, err := strconv.Atoi(p)
		if err != nil || port <= 0 || port > 65535 {
			return
		}
		cfg.Port = port
	}
	ssh, err := v.checkedSSHConfig(s.file)
	if err != nil {
		return
	}
	cfg.SSH = ssh
	key := strings.Join([]string{
		v.driver, cfg.Host, strconv.Itoa(cfg.Port), cfg.User, cfg.Password, cfg.PasswordEnv,
		v.sshHost, v.sshPort, v.sshUser, v.sshIdentity, v.sshPassword, v.sshPasswordEnv,
	}, "\x00")
	if key == s.dbKey {
		s.dbField.Autocomplete()
		return
	}
	s.dbKey, s.dbs = key, nil
	const loading = "读取数据库列表…"
	if !s.testing {
		s.status.SetText(loading)
	}
	go func() {
		names, err := lister(cfg)
		s.app.QueueUpdateDraw(func() {
			if s.dbKey != key {
				return
			}
			if err != nil {
				s.dbKey = "" // 下次进入该字段时重试
				if s.status.GetText(false) == loading {
					s.fail("读取数据库列表失败：" + err.Error() + "，可直接输入")
				}
				return
			}
			s.dbs = names
			if s.status.GetText(false) == loading {
				s.status.SetText(setupHint)
			}
			if s.dbField != nil && s.dbField.HasFocus() {
				s.dbField.Autocomplete()
			}
		})
	}()
}

func (s *setup) fail(msg string) {
	s.status.SetText("[red]" + tview.Escape(displayText(msg)))
}

func (v setupValues) checkedConfig(file string) (config, error) {
	cfg := config{Driver: v.driver, PageSize: defaultPageSize}
	if networkDrivers[v.driver] == 0 {
		cfg.Path = strings.TrimSpace(v.path)
	} else {
		if v.port = strings.TrimSpace(v.port); v.port != "" {
			port, err := strconv.Atoi(v.port)
			if err != nil {
				return config{}, errors.New("端口必须是数字")
			}
			cfg.Port = port
		}
		cfg.Host, cfg.User, cfg.Password = strings.TrimSpace(v.host), v.user, v.password
		cfg.PasswordEnv, cfg.Database = strings.TrimSpace(v.passwordEnv), v.database
		if v.driver == "postgres" {
			cfg.Schema = strings.TrimSpace(v.schema)
		}
	}
	err := checkConfig(&cfg, dirOf(file))
	if err == nil && networkDrivers[v.driver] != 0 {
		cfg.SSH, err = v.checkedSSHConfig(file)
	}
	return cfg, err
}

func (v setupValues) checkedSSHConfig(file string) (sshConfig, error) {
	cfg := sshConfig{
		Host:         strings.TrimSpace(v.sshHost),
		User:         strings.TrimSpace(v.sshUser),
		IdentityFile: strings.TrimSpace(v.sshIdentity),
		Password:     v.sshPassword,
		PasswordEnv:  strings.TrimSpace(v.sshPasswordEnv),
	}
	port := strings.TrimSpace(v.sshPort)
	if cfg == (sshConfig{}) && port == "" {
		return cfg, nil
	}
	if port != "" {
		var err error
		cfg.Port, err = strconv.Atoi(port)
		if err != nil {
			return sshConfig{}, errors.New("SSH 端口必须是数字")
		}
	}
	err := checkSSHConfig(&cfg, dirOf(file))
	return cfg, err
}

func (s *setup) testConnection() {
	if s.testing {
		return
	}
	values := s.v
	cfg, err := values.checkedConfig(s.file)
	if err != nil {
		s.fail(err.Error())
		return
	}
	const testing = "正在测试连接…"
	s.testing = true
	s.status.SetText(testing)
	go func() {
		conn, err := openConn(cfg)
		if err == nil {
			err = conn.Close()
		}
		s.app.QueueUpdateDraw(func() {
			s.testing = false
			if s.status.GetText(false) != testing {
				return
			}
			if s.v != values {
				s.status.SetText("连接参数已修改，可重新测试")
			} else if err != nil {
				s.fail("测试连接失败：" + err.Error())
			} else {
				s.status.SetText("测试连接成功")
			}
		})
	}()
}

func (s *setup) save() {
	cfg, err := s.v.checkedConfig(s.file)
	if err != nil {
		s.fail(err.Error())
		return
	}
	if cfg.Driver == "sqlite" {
		cfg.Path = strings.TrimSpace(s.v.path)
	} else {
		cfg.SSH.IdentityFile = strings.TrimSpace(s.v.sshIdentity)
	}
	if err := writeNewConfig(s.file, cfg); err != nil {
		s.fail(err.Error())
		return
	}
	s.app.Stop()
}
