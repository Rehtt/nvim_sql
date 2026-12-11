package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/internal/db/agent"
	"github.com/Rehtt/nvim_sql/internal/db/mysql"
	"github.com/Rehtt/nvim_sql/internal/db/postgres"
	"github.com/Rehtt/nvim_sql/internal/db/sqlite"
	"github.com/Rehtt/nvim_sql/internal/sshtunnel"
)

// drivers 注册内置驱动，也为连接表单提供可选类型。
var drivers = map[string]func(cfg config) (db.Conn, error){
	"sqlite": func(cfg config) (db.Conn, error) { return sqlite.Open(cfg.Path) },
	"mysql": func(cfg config) (db.Conn, error) {
		password, err := cfg.password()
		if err != nil {
			return nil, err
		}
		opts := mysql.Options{Host: cfg.Host, Port: cfg.Port, User: cfg.User, Password: password, Database: cfg.Database}
		tunnel, err := cfg.openTunnel()
		if err != nil {
			return nil, err
		}
		if tunnel != nil {
			opts.Dial, opts.OnClose = tunnel.DialContext, tunnel.Close
		}
		return mysql.Open(opts)
	},
	"postgres": func(cfg config) (db.Conn, error) {
		password, err := cfg.password()
		if err != nil {
			return nil, err
		}
		opts := postgres.Options{Host: cfg.Host, Port: cfg.Port, User: cfg.User, Password: password, Database: cfg.Database, Schema: cfg.Schema}
		tunnel, err := cfg.openTunnel()
		if err != nil {
			return nil, err
		}
		if tunnel != nil {
			opts.Dial, opts.OnClose = tunnel.DialContext, tunnel.Close
		}
		return postgres.Open(opts)
	},
}

func builtinDriverNames() []string {
	return slices.Sorted(maps.Keys(drivers))
}

// databaseListers 从服务器读取可选的数据库名，供连接表单提示。
var databaseListers = map[string]func(cfg config) ([]string, error){
	"mysql": func(cfg config) (_ []string, err error) {
		password, err := cfg.password()
		if err != nil {
			return nil, err
		}
		opts := mysql.Options{Host: cfg.Host, Port: cfg.Port, User: cfg.User, Password: password}
		tunnel, err := cfg.openTunnel()
		if err != nil {
			return nil, err
		}
		if tunnel != nil {
			opts.Dial = tunnel.DialContext
			defer func() { err = errors.Join(err, tunnel.Close()) }()
		}
		return mysql.ListDatabases(opts)
	},
	"postgres": func(cfg config) (_ []string, err error) {
		password, err := cfg.password()
		if err != nil {
			return nil, err
		}
		opts := postgres.Options{Host: cfg.Host, Port: cfg.Port, User: cfg.User, Password: password}
		tunnel, err := cfg.openTunnel()
		if err != nil {
			return nil, err
		}
		if tunnel != nil {
			opts.Dial = tunnel.DialContext
			defer func() { err = errors.Join(err, tunnel.Close()) }()
		}
		return postgres.ListDatabases(opts)
	},
}

// password 返回明文密码，或 password_env 指向的环境变量的值。
func (c config) password() (string, error) {
	return resolvePassword(c.Password, c.PasswordEnv)
}

func resolvePassword(password, env string) (string, error) {
	if env == "" {
		return password, nil
	}
	password, ok := os.LookupEnv(env)
	if !ok {
		return "", fmt.Errorf("环境变量 %s 未设置", env)
	}
	return password, nil
}

func (c config) openTunnel() (*sshtunnel.Tunnel, error) {
	if c.SSH == (sshConfig{}) {
		return nil, nil
	}
	password, err := resolvePassword(c.SSH.Password, c.SSH.PasswordEnv)
	if err != nil {
		return nil, err
	}
	tunnel, err := sshtunnel.Dial(context.Background(), sshtunnel.Config{
		Host:         c.SSH.Host,
		Port:         c.SSH.Port,
		User:         c.SSH.User,
		IdentityFile: c.SSH.IdentityFile,
		Password:     password,
	})
	if err != nil {
		return nil, fmt.Errorf("SSH 隧道：%w", err)
	}
	return tunnel, nil
}

var agentHandshakeTimeout = 30 * time.Second

func openConn(cfg config) (db.Conn, error) {
	if open, ok := drivers[cfg.Driver]; ok {
		return open(cfg)
	}
	command, err := cfg.agentCommand()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentHandshakeTimeout)
	defer cancel()
	conn, err := agent.Open(ctx, agent.Options{
		Command: command, Dir: cfg.configDir, ConfigDir: cfg.configDir, Options: cfg.Options,
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("agent 握手超时（%s）：%w", agentHandshakeTimeout, err)
	}
	return conn, err
}
