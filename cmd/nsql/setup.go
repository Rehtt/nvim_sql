package main

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"nvim_sql/internal/db"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// setupValues 是连接表单当前填写的内容，切换 driver 重建表单时保留。
type setupValues struct {
	driver, path, host, port, user, password, passwordEnv, database, schema string
}

// setup 是 .nsql 为空时的连接配置表单。连接成功后写入文件，并把配置和连接交给调用方。
type setup struct {
	app    *tview.Application
	file   string
	v      setupValues
	form   *tview.Form
	status *tview.TextView
	frame  *tview.Flex
	busy   bool
	// 数据库名候选：dbKey 标识读取候选所用的连接参数，dbOpen 表示候选框正在显示。
	dbField *tview.InputField
	dbs     []string
	dbKey   string
	dbOpen  bool
	cfg     config
	conn    db.Conn
	err     error
}

const setupHint = "↑↓ / Tab 切换  ←→ 选按钮  Enter 确认  Esc 退出"

func newSetup(file string) *setup {
	s := &setup{app: tview.NewApplication(), file: file, v: setupValues{driver: "sqlite"}}
	s.status = hintView().SetText(setupHint)
	s.frame = tview.NewFlex().SetDirection(tview.FlexRow)
	s.frame.SetBorder(true).SetBorderPadding(0, 0, 1, 1).SetBorderColor(tcell.ColorAqua).
		SetTitleColor(tcell.ColorAqua).SetTitle(" [::b]配置数据库连接 ")
	root := tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(nil, 0, 1, false).AddItem(s.frame, 17, 0, true).AddItem(nil, 0, 1, false), 66, 0, true).
		AddItem(nil, 0, 1, false)
	s.build("")
	s.app.SetRoot(root, true).EnableMouse(true).SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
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
	v := &s.v
	f := tview.NewForm()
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
	}
	f.AddButton("连接并保存", s.submit).AddButton("退出", s.app.Stop)
	configureForm(s.app, f)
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
	key := strings.Join([]string{v.driver, cfg.Host, strconv.Itoa(cfg.Port), cfg.User, cfg.Password, cfg.PasswordEnv}, "\x00")
	if key == s.dbKey {
		s.dbField.Autocomplete()
		return
	}
	s.dbKey, s.dbs = key, nil
	s.status.SetText("读取数据库列表…")
	go func() {
		names, err := lister(cfg)
		s.app.QueueUpdateDraw(func() {
			if s.dbKey != key {
				return
			}
			if err != nil {
				s.dbKey = "" // 下次进入该字段时重试
				s.fail("读取数据库列表失败：" + err.Error() + "，可直接输入")
				return
			}
			s.dbs = names
			s.status.SetText(setupHint)
			if s.dbField != nil && s.dbField.HasFocus() {
				s.dbField.Autocomplete()
			}
		})
	}()
}

func (s *setup) fail(msg string) {
	s.status.SetText("[red]" + tview.Escape(displayText(msg)))
}

func (s *setup) submit() {
	if s.busy {
		return
	}
	v := s.v
	cfg := config{Driver: v.driver, PageSize: defaultPageSize}
	if networkDrivers[v.driver] == 0 {
		cfg.Path = strings.TrimSpace(v.path)
	} else {
		if v.port = strings.TrimSpace(v.port); v.port != "" {
			port, err := strconv.Atoi(v.port)
			if err != nil {
				s.fail("端口必须是数字")
				return
			}
			cfg.Port = port
		}
		cfg.Host, cfg.User, cfg.Password = strings.TrimSpace(v.host), v.user, v.password
		cfg.PasswordEnv, cfg.Database = strings.TrimSpace(v.passwordEnv), v.database
		if v.driver == "postgres" {
			cfg.Schema = strings.TrimSpace(v.schema)
		}
	}
	raw := cfg.Path
	checked := cfg
	if err := checkConfig(&checked, dirOf(s.file)); err != nil {
		s.fail(err.Error())
		return
	}
	s.busy = true
	s.status.SetText("连接中…")
	go func() {
		conn, err := openConn(checked)
		if err == nil {
			save := checked
			if networkDrivers[save.Driver] == 0 {
				save.Path = raw
			}
			save.PageSize = 0
			if err = writeNewConfig(s.file, save); err != nil {
				conn.Close()
			}
		}
		s.app.QueueUpdateDraw(func() {
			s.busy = false
			if err != nil {
				s.fail(err.Error())
				return
			}
			s.cfg, s.conn = checked, conn
			s.app.Stop()
		})
	}()
}

// runSetup 显示连接表单。用户退出时返回的连接为 nil。
func runSetup(file string) (config, db.Conn, error) {
	s := newSetup(file)
	err := s.app.Run()
	return s.cfg, s.conn, err
}
