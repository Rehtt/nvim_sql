// Package sshtunnel 通过 SSH 转发 TCP 连接。
// ssh config 只支持 HostName、Port、User、IdentityFile、UserKnownHostsFile 和目标主机的一层 ProxyJump。
// 可在目标主机的 ProxyJump 中列出多个跳板，跳板自身的 ProxyJump 会被忽略。
// 配置值中的 %h 等 token 不会展开，配置了 ProxyCommand 会报错。
package sshtunnel

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

const unknownHostKey = "未在 known_hosts 中找到主机密钥，请先用 ssh 登录一次"

// Tunnel 持有跳板和目标主机的 SSH 连接。
type Tunnel struct {
	clients   []*ssh.Client
	transport net.Conn
}

// Dial 建立到目标 SSH 主机的连接，必要时依次经过跳板。
func Dial(ctx context.Context, c Config) (*Tunnel, error) {
	if c.Host == "" {
		return nil, errors.New("缺少 SSH 主机名")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("连接 SSH 主机 %s：%w", c.Host, err)
	}
	if c.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("获取 SSH 家目录：%w", err)
		}
		c.Home = home
	}
	if c.ConfigFile == "" {
		c.ConfigFile = filepath.Join(c.Home, ".ssh", "config")
	}
	settings, err := readConfig(expandHome(c.ConfigFile, c.Home))
	if err != nil {
		return nil, fmt.Errorf("连接 SSH 主机 %s：%w", c.Host, err)
	}
	if option(settings, c.Host, "ProxyCommand") != "" {
		return nil, fmt.Errorf("连接 SSH 主机 %s：不支持 ProxyCommand，请改用 ProxyJump", c.Host)
	}
	jumps, err := proxyJumps(option(settings, c.Host, "ProxyJump"))
	if err != nil {
		return nil, fmt.Errorf("连接 SSH 主机 %s：%w", c.Host, err)
	}
	for _, jump := range jumps {
		if option(settings, jump.alias, "ProxyCommand") != "" {
			return nil, fmt.Errorf("连接 SSH 跳板 %s：不支持 ProxyCommand，请改用 ProxyJump", jump.alias)
		}
	}
	if c.AgentSocket == "" {
		c.AgentSocket = os.Getenv("SSH_AUTH_SOCK")
	}

	target := endpoint{alias: c.Host, port: c.Port, user: c.User, identityFile: c.IdentityFile}
	tunnel := &Tunnel{}
	hostKeyChecks := make(map[string]ssh.HostKeyCallback)
	for i, hop := range append(jumps, target) {
		kind, password := "主机", c.Password
		if i < len(jumps) {
			kind, password = "跳板", ""
		}
		if err := hop.resolve(settings, c.Home); err != nil {
			tunnel.Close()
			return nil, fmt.Errorf("连接 SSH %s %s：%w", kind, hop.alias, err)
		}
		knownHosts := c.KnownHosts
		if knownHosts == "" {
			knownHosts = option(settings, hop.alias, "UserKnownHostsFile")
			if knownHosts == "" {
				knownHosts = "~/.ssh/known_hosts"
			}
		}
		path := expandHome(knownHosts, c.Home)
		checkHostKey, cached := hostKeyChecks[path]
		if !cached {
			checkHostKey, err = readKnownHosts(path)
			if err == nil {
				hostKeyChecks[path] = checkHostKey
			}
		}
		if err == nil {
			err = tunnel.dialHop(ctx, hop, c.Home, c.AgentSocket, password, checkHostKey)
		}
		if err != nil {
			if tunnel.transport != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				tunnel.transport.Close()
			}
			tunnel.Close()
			return nil, fmt.Errorf("连接 SSH %s %s：%w", kind, net.JoinHostPort(hop.alias, strconv.Itoa(hop.port)), err)
		}
	}
	return tunnel, nil
}

func (t *Tunnel) dialHop(ctx context.Context, hop endpoint, home, agentSocket, password string, checkHostKey ssh.HostKeyCallback) error {
	config := &ssh.ClientConfig{
		User:            hop.user,
		HostKeyCallback: hostKeyCallback(checkHostKey),
		Timeout:         10 * time.Second,
	}
	ctx, cancel := context.WithTimeout(ctx, config.Timeout)
	defer cancel()
	dialer := net.Dialer{}
	var signers []ssh.Signer
	if agentSocket != "" {
		if conn, err := dialer.DialContext(ctx, "unix", agentSocket); err == nil {
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			signers, _ = agent.NewClient(conn).Signers()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	auth, err := authMethods(hop, home, password, signers)
	if err != nil {
		return err
	}
	config.Auth = auth

	address := hop.address()
	var conn net.Conn
	if len(t.clients) == 0 {
		conn, err = dialer.DialContext(ctx, "tcp", address)
		t.transport = conn
	} else {
		conn, err = t.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return err
	}
	config.HostKeyAlgorithms = knownHostKeyAlgorithms(checkHostKey, address, conn.RemoteAddr())
	// 跳板通道不支持设置截止时间，取消时关闭底层 TCP 连接以终止握手。
	stop := context.AfterFunc(ctx, func() { t.transport.Close() })
	clientConn, channels, requests, err := ssh.NewClientConn(conn, address, config)
	stop()
	if ctxErr := ctx.Err(); ctxErr != nil {
		t.transport.Close()
		return ctxErr
	}
	if err != nil {
		return fmt.Errorf("SSH 握手失败：%w", err)
	}
	t.clients = append(t.clients, ssh.NewClient(clientConn, channels, requests))
	return nil
}

// DialContext 从目标 SSH 主机拨号到指定 TCP 地址。
func (t *Tunnel) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if len(t.clients) == 0 {
		return nil, errors.New("SSH 隧道未连接")
	}
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, fmt.Errorf("SSH 隧道不支持网络类型 %q", network)
	}
	conn, err := t.clients[len(t.clients)-1].DialContext(ctx, network, addr)
	if err != nil {
		return nil, fmt.Errorf("通过 SSH 转发到 %s：%w", addr, err)
	}
	// SSH 通道返回零地址。保留拨号目标，供 PostgreSQL 等调用方重新连接。
	return &forwardedConn{Conn: conn, addr: forwardedAddr(addr)}, nil
}

type forwardedConn struct {
	net.Conn
	addr forwardedAddr
}

func (c *forwardedConn) RemoteAddr() net.Addr { return c.addr }

type forwardedAddr string

func (a forwardedAddr) Network() string { return "tcp" }
func (a forwardedAddr) String() string  { return string(a) }

// Close 从目标主机到第一跳依次关闭 SSH 连接。
func (t *Tunnel) Close() error {
	var errs []error
	for _, client := range slices.Backward(t.clients) {
		if err := client.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func readKnownHosts(path string) (ssh.HostKeyCallback, error) {
	check, err := knownhosts.New(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New(unknownHostKey)
	}
	if err != nil {
		return nil, fmt.Errorf("读取 known_hosts：%w", err)
	}
	return check, nil
}

func knownHostKeyAlgorithms(check ssh.HostKeyCallback, address string, remote net.Addr) []string {
	// 用临时公钥查询当前地址的记录，握手时仍校验服务端的实际密钥。
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil
	}
	probe, err := ssh.NewPublicKey(public)
	if err != nil {
		return nil
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(check(address, remote, probe), &keyErr) {
		return nil
	}
	var algorithms []string
	for _, known := range keyErr.Want {
		algorithm := known.Key.Type()
		if slices.Contains(algorithms, algorithm) {
			continue
		}
		if algorithm == ssh.KeyAlgoRSA {
			algorithms = append(algorithms, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		}
		algorithms = append(algorithms, algorithm)
	}
	return algorithms
}

func hostKeyCallback(check ssh.HostKeyCallback) ssh.HostKeyCallback {
	return func(address string, remote net.Addr, key ssh.PublicKey) error {
		err := check(address, remote, key)
		if err == nil {
			return nil
		}
		var keyErr *knownhosts.KeyError
		if errors.As(err, &keyErr) {
			if len(keyErr.Want) == 0 {
				return fmt.Errorf("%s：%s", address, unknownHostKey)
			}
			return fmt.Errorf("%s：主机密钥与 known_hosts 不符，可能存在中间人攻击", address)
		}
		return fmt.Errorf("校验 %s 的 SSH 主机密钥：%w", address, err)
	}
}
