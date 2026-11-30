package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const defaultPageSize = 100

type config struct {
	Driver   string `yaml:"driver"`
	Path     string `yaml:"path"`
	PageSize int    `yaml:"page_size"`
	// 以下字段用于网络数据库。
	Host        string `yaml:"host"`
	Port        int    `yaml:"port"`
	User        string `yaml:"user"`
	Password    string `yaml:"password"`
	PasswordEnv string `yaml:"password_env"`
	Database    string `yaml:"database"`
	Schema      string `yaml:"schema"` // 仅 postgres
}

// target 是顶栏显示的连接目标，不含密码。
func (c config) target() string {
	if networkDrivers[c.Driver] != 0 {
		s := fmt.Sprintf("%s@%s/%s", c.User, net.JoinHostPort(c.Host, strconv.Itoa(c.Port)), c.Database)
		if c.Driver == "postgres" && c.Schema != defaultPGSchema {
			s += "/" + c.Schema
		}
		return s
	}
	return c.Path
}

const defaultPGSchema = "public"

// networkDrivers 是通过网络连接的数据库及其默认端口。
var networkDrivers = map[string]int{"mysql": 3306, "postgres": 5432}

func checkNetworkConfig(cfg *config) error {
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port == 0 {
		cfg.Port = networkDrivers[cfg.Driver]
	}
	switch {
	case cfg.Port < 0 || cfg.Port > 65535:
		return errors.New("port 必须在 1 到 65535 之间")
	case strings.TrimSpace(cfg.User) == "" || strings.TrimSpace(cfg.Database) == "":
		return fmt.Errorf("%s 配置需要 user 和 database", cfg.Driver)
	case cfg.Path != "":
		return fmt.Errorf("%s 配置不使用 path，请改用 host、port 和 database", cfg.Driver)
	case cfg.Schema != "" && cfg.Driver != "postgres":
		return errors.New("schema 只用于 postgres")
	case cfg.Password != "" && cfg.PasswordEnv != "":
		return errors.New("password 和 password_env 只能填写一个")
	}
	return nil
}

// errEmptyConfig 表示配置文件不存在或没有内容，此时由 TUI 引导填写连接。
var errEmptyConfig = errors.New("配置文件为空")

// checkConfig 补全默认值并检查 driver 之后的语义；dir 是相对 path 的基准目录。
func checkConfig(cfg *config, dir string) error {
	if _, ok := drivers[cfg.Driver]; !ok {
		names := slices.Sorted(maps.Keys(drivers))
		return fmt.Errorf("配置需要 driver（可选 %s）", strings.Join(names, "、"))
	}
	if networkDrivers[cfg.Driver] != 0 {
		if err := checkNetworkConfig(cfg); err != nil {
			return err
		}
		if cfg.Driver == "postgres" && cfg.Schema == "" {
			cfg.Schema = defaultPGSchema
		}
	} else {
		if strings.TrimSpace(cfg.Path) == "" {
			return errors.New("sqlite 配置需要数据库 path")
		}
		if !filepath.IsAbs(cfg.Path) {
			cfg.Path = filepath.Join(dir, cfg.Path)
		}
		var err error
		if cfg.Path, err = filepath.Abs(cfg.Path); err != nil {
			return err
		}
	}
	if cfg.PageSize <= 0 {
		return errors.New("page_size 必须为正整数")
	}
	return nil
}

func readConfig(file string) (config, *yaml.Node, error) {
	var doc yaml.Node
	cfg := config{PageSize: defaultPageSize}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil, errEmptyConfig
	}
	if err != nil {
		return cfg, nil, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&doc); err == io.EOF {
		return cfg, nil, errEmptyConfig
	} else if err != nil {
		return cfg, nil, err
	}
	if err := decoder.Decode(new(yaml.Node)); err != io.EOF {
		return cfg, nil, errors.New("每个 .nsql 文件只能包含一份有效配置")
	}
	if err := doc.Decode(&cfg); err != nil {
		return cfg, nil, err
	}
	for i := 0; i < len(doc.Content[0].Content); i += 2 {
		k, v := doc.Content[0].Content[i], doc.Content[0].Content[i+1]
		if (k.Value == "page_size" || k.Value == "port") && v.ShortTag() != "!!int" {
			return cfg, nil, fmt.Errorf("%s 必须为正整数", k.Value)
		}
	}
	if err := checkConfig(&cfg, filepath.Dir(file)); err != nil {
		return cfg, nil, err
	}
	return cfg, &doc, nil
}

func savePageSize(file string, previous config, size int) error {
	if size <= 0 {
		return errors.New("每页行数必须为正整数")
	}
	target, err := filepath.EvalSymlinks(file)
	if err != nil {
		return err
	}
	// Serialize read-modify-write across workbenches using this file.
	lock, err := os.OpenFile(target+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("获取配置写锁: %w", err)
	}
	lock.Close()
	defer os.Remove(lock.Name())
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0222 == 0 {
		return errors.New("配置文件只读")
	}
	current, doc, err := readConfig(file)
	if err != nil {
		return err
	}
	if current != previous {
		return errors.New("连接或页大小已被修改，请重新打开工作台")
	}
	mapping := doc.Content[0]
	var value *yaml.Node
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "page_size" {
			value = mapping.Content[i+1]
			break
		}
	}
	if value == nil {
		value = &yaml.Node{}
		mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "page_size"}, value)
	}
	value.Kind, value.Tag, value.Value = yaml.ScalarNode, "!!int", strconv.Itoa(size)
	data, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".nsql-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(info.Mode().Perm()); err == nil {
		_, err = tmp.Write(data)
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	latest, err := os.Stat(file)
	if err != nil {
		return err
	}
	if !os.SameFile(info, latest) || info.Size() != latest.Size() || !info.ModTime().Equal(latest.ModTime()) {
		return errors.New("保存期间配置已被修改，请重试")
	}
	return os.Rename(tmp.Name(), target)
}

// writeNewConfig 把连接写入尚为空的配置文件，只输出非空字段。
func writeNewConfig(file string, cfg config) error {
	out := struct {
		Driver      string `yaml:"driver"`
		Path        string `yaml:"path,omitempty"`
		Host        string `yaml:"host,omitempty"`
		Port        int    `yaml:"port,omitempty"`
		User        string `yaml:"user,omitempty"`
		Password    string `yaml:"password,omitempty"`
		PasswordEnv string `yaml:"password_env,omitempty"`
		Database    string `yaml:"database,omitempty"`
		Schema      string `yaml:"schema,omitempty"`
	}{cfg.Driver, cfg.Path, cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.PasswordEnv, cfg.Database, cfg.Schema}
	data, err := yaml.Marshal(out)
	if err != nil {
		return err
	}
	target := file
	if resolved, err := filepath.EvalSymlinks(file); err == nil {
		target = resolved
	}
	lock, err := os.OpenFile(target+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("获取配置写锁: %w", err)
	}
	lock.Close()
	defer os.Remove(lock.Name())
	if _, _, err := readConfig(target); !errors.Is(err, errEmptyConfig) {
		return errors.New("配置文件已被修改，请重新打开")
	}
	perm := os.FileMode(0600)
	if info, err := os.Stat(target); err == nil {
		if info.Mode().Perm()&0222 == 0 {
			return errors.New("配置文件只读")
		}
		perm = info.Mode().Perm()
	}
	if cfg.Password != "" {
		perm = 0600
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".nsql-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(perm); err == nil {
		_, err = tmp.Write(data)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

func dirOf(file string) string { return filepath.Dir(file) }
