package sshtunnel

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kevinburke/ssh_config"
)

// Config 是 SSH 隧道的连接参数。
type Config struct {
	Host         string // 主机名或 ssh config 中的别名，必填。
	Port         int    // 默认取 ssh config，再缺省 22。
	User         string // 默认取 ssh config，再缺省当前系统用户。
	IdentityFile string // 绝对路径，默认取 ssh config。
	Password     string // SSH 密码，也用于解密目标主机的私钥。
	ConfigFile   string // 默认 ~/.ssh/config。
	KnownHosts   string // 覆盖所有跳的 known_hosts，留空时逐跳读取 ssh config，缺省 ~/.ssh/known_hosts。
	Home         string // 默认取系统家目录。
	AgentSocket  string // 默认取 SSH_AUTH_SOCK。
}

type endpoint struct {
	alias        string
	host         string
	port         int
	user         string
	identityFile string
	identities   []string
}

func (h endpoint) address() string {
	return net.JoinHostPort(h.host, strconv.Itoa(h.port))
}

func expandHome(path, home string) string {
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}

func readConfig(path string) (*ssh_config.Config, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return &ssh_config.Config{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("打开 ssh config：%w", err)
	}
	defer f.Close()
	settings, err := ssh_config.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("解析 ssh config %s：%w", path, err)
	}
	return settings, nil
}

func option(settings *ssh_config.Config, alias, key string) string {
	// Decode 生成的节点都受 Get 支持。
	value, _ := settings.Get(alias, key)
	return value
}

func (h *endpoint) resolve(settings *ssh_config.Config, home string) error {
	h.host = option(settings, h.alias, "HostName")
	if h.host == "" {
		h.host = h.alias
	}
	if h.port == 0 {
		h.port = 22
		if value := option(settings, h.alias, "Port"); value != "" {
			port, err := parsePort(value)
			if err != nil {
				return err
			}
			h.port = port
		}
	}
	if h.port < 1 || h.port > 65535 {
		return fmt.Errorf("SSH 端口无效：%d", h.port)
	}
	if h.user == "" {
		h.user = option(settings, h.alias, "User")
	}
	if h.user == "" {
		current, err := user.Current()
		if err != nil {
			return fmt.Errorf("获取当前系统用户：%w", err)
		}
		h.user = current.Username
	}
	if h.identityFile != "" {
		h.identities = []string{h.identityFile}
		return nil
	}
	identities, err := settings.GetAll(h.alias, "IdentityFile")
	if err != nil {
		return fmt.Errorf("读取 IdentityFile 配置：%w", err)
	}
	h.identities = slices.DeleteFunc(identities, func(path string) bool {
		if path != ssh_config.Default("IdentityFile") {
			return false
		}
		_, err := os.Stat(expandHome(path, home))
		return errors.Is(err, os.ErrNotExist)
	})
	return nil
}

func parsePort(value string) (int, error) {
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("SSH 端口无效：%q", value)
	}
	return int(port), nil
}

func proxyJumps(value string) ([]endpoint, error) {
	if value == "" || strings.EqualFold(value, "none") {
		return nil, nil
	}
	var jumps []endpoint
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		name, address, hasUser := strings.Cut(entry, "@")
		if !hasUser {
			address, name = name, ""
		}
		if (hasUser && name == "") || strings.ContainsAny(address, "@ \t") {
			return nil, fmt.Errorf("SSH 跳板地址无效：%q", entry)
		}
		host, portText, err := net.SplitHostPort(address)
		var port int
		if err == nil {
			port, err = parsePort(portText)
			if err != nil {
				return nil, fmt.Errorf("SSH 跳板 %q：%w", entry, err)
			}
		} else {
			host = address
			if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
				host = address[1 : len(address)-1]
			}
			if strings.ContainsAny(address, ":[]") {
				if ip, err := netip.ParseAddr(host); err != nil || !ip.Is6() {
					return nil, fmt.Errorf("SSH 跳板地址无效：%q", entry)
				}
			}
		}
		if host == "" {
			return nil, fmt.Errorf("SSH 跳板地址无效：%q", entry)
		}
		jumps = append(jumps, endpoint{alias: host, port: port, user: name})
	}
	return jumps, nil
}
