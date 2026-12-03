package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	gomysql "github.com/go-sql-driver/mysql"
)

var simpleSchema = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9$]*$`)

// DSN 只用于填表。解析错误可能包含连接串，所以不向界面传递底层错误原文。
func parseSetupDSN(raw string) (setupValues, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return setupValues{}, errors.New("请输入 DSN")
	}
	scheme, rest, hasScheme := strings.Cut(raw, ":")
	driver := strings.ToLower(scheme)
	if driver == "postgresql" {
		driver = "postgres"
	}
	if !hasScheme || (driver != "file" && !strings.HasPrefix(rest, "//")) {
		return parseMySQLDSN(raw)
	}
	if driver != "mysql" && driver != "postgres" && driver != "file" {
		return setupValues{}, errors.New("不支持的 DSN 类型")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return setupValues{}, errors.New("DSN 地址、端口或 URL 转义无效")
	}
	if strings.Contains(raw, "#") {
		return setupValues{}, errors.New("DSN 不支持 URL 片段")
	}
	schema, err := dsnSchema(driver, u.RawQuery)
	if err != nil {
		return setupValues{}, err
	}
	if driver == "file" {
		path := u.Path
		if u.Opaque != "" {
			path, err = url.PathUnescape(u.Opaque)
		}
		if err != nil || path == "" || path == ":memory:" || u.User != nil || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) {
			return setupValues{}, errors.New("file: 需要本地数据库文件路径")
		}
		return setupValues{driver: "sqlite", path: path}, nil
	}
	password, _ := u.User.Password()
	v := setupValues{driver: driver, host: u.Hostname(), port: u.Port(), user: u.User.Username(),
		password: password, database: strings.TrimPrefix(u.Path, "/"), schema: schema}
	if strings.HasSuffix(u.Host, ":") || strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return setupValues{}, errors.New("主机或端口格式无效，IPv6 地址需加方括号")
	}
	return networkDSNValues(v)
}

func parseMySQLDSN(raw string) (setupValues, error) {
	// 凭据可含 /、? 和 @。驱动以最后一个 / 为库名起点。
	slash := strings.LastIndexByte(raw, '/')
	if slash < 0 {
		return setupValues{}, errors.New("需要连接 URL 或 MySQL TCP DSN")
	}
	if q := strings.IndexByte(raw[slash+1:], '?'); q >= 0 {
		if _, err := dsnSchema("mysql", raw[slash+1+q+1:]); err != nil {
			return setupValues{}, err
		}
	}
	cfg, err := gomysql.ParseDSN(raw)
	if err != nil || cfg.Net != "tcp" {
		return setupValues{}, errors.New("MySQL DSN 需要有效的 TCP 连接地址")
	}
	host, port, err := net.SplitHostPort(cfg.Addr)
	if err != nil || port == "" {
		return setupValues{}, errors.New("MySQL 主机或端口格式无效")
	}
	return networkDSNValues(setupValues{driver: "mysql", host: host, port: port,
		user: cfg.User, password: cfg.Passwd, database: cfg.DBName})
}

func networkDSNValues(v setupValues) (setupValues, error) {
	if v.host == "" {
		v.host = "127.0.0.1"
	}
	if strings.Contains(v.host, ":") {
		if _, err := netip.ParseAddr(v.host); err != nil {
			return setupValues{}, errors.New("IPv6 主机地址无效")
		}
	}
	if v.port == "" {
		v.port = strconv.Itoa(networkDrivers[v.driver])
	}
	if n, err := strconv.ParseUint(v.port, 10, 16); err != nil || n == 0 {
		return setupValues{}, errors.New("端口必须在 1 到 65535 之间")
	}
	return v, nil
}

func dsnSchema(driver, query string) (string, error) {
	params, err := url.ParseQuery(query)
	if err != nil {
		return "", errors.New("DSN 参数格式无效")
	}
	schema := ""
	if driver == "postgres" {
		schema = defaultPGSchema
	}
	for key, values := range params {
		if driver != "postgres" || key != "search_path" {
			return "", fmt.Errorf("表单不支持 DSN 参数 %s", key)
		}
		if len(values) != 1 || !simpleSchema.MatchString(values[0]) {
			return "", errors.New("search_path 仅支持单个未加引号的 schema 名称")
		}
		schema = strings.ToLower(values[0])
	}
	return schema, nil
}
