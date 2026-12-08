package sshtunnel

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

const testUser = "tester"

func TestPassword(t *testing.T) {
	server := testPasswordServer(t, "test-password")
	c := testConfig(t, server)
	c.Password = "test-password"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tunnel, err := Dial(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tunnel.Close() })
	cancel()
	testEcho(t, tunnel)
	if err := tunnel.Close(); err != nil {
		t.Fatal(err)
	}
	if conn, err := tunnel.DialContext(t.Context(), "tcp", server.addr); err == nil {
		conn.Close()
		t.Fatal("关闭 SSH 隧道后仍能拨号")
	}
}

func TestKeyboardInteractive(t *testing.T) {
	server := startSSH(t, &ssh.ServerConfig{
		KeyboardInteractiveCallback: func(conn ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			answers, err := challenge("", "", []string{"Password: ", "Repeat: "}, []bool{false, false})
			if err != nil {
				return nil, err
			}
			if conn.User() != testUser || len(answers) != 2 || answers[0] != "test-password" || answers[1] != "test-password" {
				return nil, errors.New("交互认证失败")
			}
			return nil, nil
		},
	})
	c := testConfig(t, server)
	c.Password = "test-password"
	testEcho(t, testDial(t, c))
}

func TestIdentityFile(t *testing.T) {
	for _, password := range []string{"", "test-passphrase"} {
		name := "plain"
		if password != "" {
			name = "encrypted"
		}
		t.Run(name, func(t *testing.T) {
			key := testKey(t)
			server := testKeyServer(t, key)
			c := testConfig(t, server)
			c.IdentityFile = filepath.Join(c.Home, "id_test")
			c.Password = password
			writeKey(t, c.IdentityFile, key, password)
			testEcho(t, testDial(t, c))
		})
	}
}

func TestDefaultIdentityFile(t *testing.T) {
	key := testKey(t)
	server := testKeyServer(t, key)
	c := testConfig(t, server)
	sshDir := filepath.Dir(c.KnownHosts)
	writeKey(t, filepath.Join(sshDir, "id_ed25519"), testKey(t), "unused-passphrase")
	writeKey(t, filepath.Join(sshDir, "id_rsa"), key, "")
	c.KnownHosts = ""
	testEcho(t, testDial(t, c))

	c.IdentityFile = filepath.Join(sshDir, "missing")
	assertDialError(t, c, "读取 SSH 私钥")
}

func TestAgent(t *testing.T) {
	key := testKey(t)
	server := testKeyServer(t, key)
	c := testConfig(t, server)
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
		t.Fatal(err)
	}
	c.AgentSocket = filepath.Join(c.Home, "agent.sock")
	serve(t, "unix", c.AgentSocket, func(conn net.Conn) {
		agent.ServeAgent(keyring, conn)
	})
	testEcho(t, testDial(t, c))
}

func TestKnownHosts(t *testing.T) {
	server := testPasswordServer(t, "test-password")
	for _, tc := range []struct {
		name string
		want string
	}{
		{"missing", "未在 known_hosts 中找到主机密钥，请先用 ssh 登录一次"},
		{"unknown", "未在 known_hosts 中找到主机密钥，请先用 ssh 登录一次"},
		{"mismatch", "主机密钥与 known_hosts 不符，可能存在中间人攻击"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConfig(t, server)
			c.Password = "test-password"
			switch tc.name {
			case "missing":
				c.KnownHosts = filepath.Join(c.Home, "missing")
			case "unknown":
				writeTestFile(t, c.KnownHosts, nil)
			case "mismatch":
				wrong := testSigner(t, testKey(t)).PublicKey()
				writeTestFile(t, c.KnownHosts, []byte(knownhosts.Line([]string{server.addr}, wrong)+"\n"))
			}
			assertDialError(t, c, server.addr, tc.want)
		})
	}
}

func TestKnownHostKeyAlgorithms(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	server := startSSH(t, config) // startSSH 还会添加 Ed25519 主机密钥。
	for _, recorded := range []ssh.PublicKey{server.key, signer.PublicKey()} {
		t.Run(recorded.Type(), func(t *testing.T) {
			c := testConfig(t, server)
			entry := knownhosts.Line([]string{server.addr}, recorded)
			writeTestFile(t, c.KnownHosts, []byte(entry+"\n"))
			testEcho(t, testDial(t, c))
		})
	}
}

func TestRSAHostKeyAlgorithms(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := ssh.NewPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}
	path := filepath.Join(t.TempDir(), "known_hosts")
	entry := knownhosts.Line([]string{remote.String()}, public)
	writeTestFile(t, path, []byte(entry+"\n"))
	check, err := knownhosts.New(path)
	if err != nil {
		t.Fatal(err)
	}
	got := knownHostKeyAlgorithms(check, remote.String(), remote)
	want := []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	if !slices.Equal(got, want) {
		t.Fatalf("RSA 主机密钥算法为 %v，期望 %v", got, want)
	}
}

func TestConfigAlias(t *testing.T) {
	key := testKey(t)
	server := testKeyServer(t, key)
	c := testConfig(t, server)
	writeKey(t, filepath.Join(c.Home, "wrong_key"), testKey(t), "")
	writeKey(t, filepath.Join(c.Home, "test key"), key, "")
	knownHosts := filepath.Join(c.Home, "hosts file")
	if err := os.Rename(c.KnownHosts, knownHosts); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`Host bastion
    HostName 127.0.0.1
    Port %d
    User %s
    IdentityFile ~/.ssh/identity
    IdentityFile ~/wrong_key
    IdentityFile "~/test key"
    UserKnownHostsFile "~/hosts file"
    ProxyJump none
`, c.Port, testUser)
	path := filepath.Join(c.Home, "ssh config")
	writeTestFile(t, path, []byte(config))
	testEcho(t, testDial(t, Config{Host: "bastion", Home: c.Home, ConfigFile: path}))
}

func TestProxyJump(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			key := testKey(t)
			target := testPasswordServer(t, "target-password")
			c := testConfig(t, target)
			c.Host, c.Password = "target", "target-password"
			c.ConfigFile = filepath.Join(c.Home, "config")
			writeKey(t, filepath.Join(c.Home, "jump_key"), key, "")
			var jumps []*testSSHServer
			var jumpNames []string
			var sshConfig strings.Builder
			for i := 1; i <= count; i++ {
				jump := testKeyServer(t, key)
				jumps = append(jumps, jump)
				alias := fmt.Sprintf("jump%d", i)
				user, port := testUser, jump.port()
				if i == 2 {
					jumpNames = append(jumpNames, fmt.Sprintf("%s@%s:%d", user, alias, port))
					user, port = "wrong-user", 1
				} else {
					jumpNames = append(jumpNames, alias)
				}
				fmt.Fprintf(&sshConfig, `Host %s
    HostName 127.0.0.1
    Port %d
    User %s
    IdentityFile ~/jump_key
    UserKnownHostsFile ~/%s_hosts
    ProxyJump %s
`, alias, port, user, alias, alias)
			}
			fmt.Fprintf(&sshConfig, `Host target
    HostName 127.0.0.1
    Port 1
    User wrong-user
    UserKnownHostsFile ~/target_hosts
    ProxyJump %s
`, strings.Join(jumpNames, ","))
			writeTestFile(t, c.ConfigFile, []byte(sshConfig.String()))
			writeKnownHosts(t, c.KnownHosts, append(jumps, target)...)
			t.Run("显式覆盖", func(t *testing.T) {
				testEcho(t, testDial(t, c))
			})
			t.Run("逐跳读取", func(t *testing.T) {
				for i, jump := range jumps {
					writeKnownHosts(t, filepath.Join(c.Home, fmt.Sprintf("jump%d_hosts", i+1)), jump)
				}
				writeKnownHosts(t, filepath.Join(c.Home, "target_hosts"), target)
				c.KnownHosts = ""
				testEcho(t, testDial(t, c))
			})
			for i, jump := range jumps {
				if jump.forwards.Load() != 2 {
					t.Fatalf("第 %d 跳收到 %d 次转发请求", i+1, jump.forwards.Load())
				}
			}
		})
	}
}

func TestProxyCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	path := filepath.Join(home, "config")
	writeTestFile(t, path, []byte(`Host bastion
    ProxyCommand helper %h %p
Host target
    ProxyJump first,bastion
`))
	for _, tc := range []struct{ host, want string }{
		{"bastion", "SSH 主机 bastion"},
		{"target", "SSH 跳板 bastion"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			assertDialError(t, Config{Host: tc.host, ConfigFile: path}, tc.want, "不支持 ProxyCommand，请改用 ProxyJump")
		})
	}
}

func TestCancelHandshake(t *testing.T) {
	key := testKey(t)
	jump := testKeyServer(t, key)
	c := testConfig(t, jump)
	writeKey(t, filepath.Join(c.Home, "jump_key"), key, "")
	started := make(chan struct{})
	finished := make(chan struct{})
	stalled := serve(t, "tcp", "127.0.0.1:0", func(conn net.Conn) {
		defer close(finished)
		var firstByte [1]byte
		if _, err := io.ReadFull(conn, firstByte[:]); err == nil {
			close(started)
			io.Copy(io.Discard, conn)
		}
	})
	_, port, _ := net.SplitHostPort(stalled.Addr().String())
	config := fmt.Sprintf(`Host jump
    HostName 127.0.0.1
    Port %d
    User %s
    IdentityFile ~/jump_key
Host stalled
    HostName 127.0.0.1
    Port %s
    ProxyJump jump
`, jump.port(), testUser, port)
	c.Host, c.Port = "stalled", 0
	c.ConfigFile = filepath.Join(c.Home, "config")
	writeTestFile(t, c.ConfigFile, []byte(config))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		tunnel, err := Dial(ctx, c)
		if tunnel != nil {
			tunnel.Close()
		}
		result <- err
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("SSH 握手提前退出：%v", err)
	case <-ctx.Done():
		t.Fatal("未开始 SSH 握手")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stalled:"+port) {
			t.Fatalf("取消 SSH 握手后得到 %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("取消后 SSH 握手未退出")
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("取消后跳板的转发连接未关闭")
	}
}

func testConfig(t *testing.T, server *testSSHServer) Config {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	sshDir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(sshDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sshDir, "known_hosts")
	writeKnownHosts(t, path, server)
	return Config{Host: "127.0.0.1", Port: server.port(), User: testUser, Home: home, KnownHosts: path}
}

func testDial(t *testing.T, c Config) *Tunnel {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tunnel, err := Dial(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tunnel.Close() })
	return tunnel
}

func assertDialError(t *testing.T, c Config, wants ...string) {
	t.Helper()
	tunnel, err := Dial(t.Context(), c)
	if err == nil {
		tunnel.Close()
		t.Fatal("预期 SSH 拨号失败")
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误 %q 不含 %q", err, want)
		}
	}
}

func testEcho(t *testing.T, tunnel *Tunnel) {
	t.Helper()
	echo := serve(t, "tcp", "127.0.0.1:0", func(conn net.Conn) { io.Copy(conn, conn) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := tunnel.DialContext(ctx, "tcp", echo.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if remote := conn.RemoteAddr(); remote.Network() != "tcp" || remote.String() != echo.Addr().String() {
		t.Fatalf("转发地址 = %v，期望 %s", remote, echo.Addr())
	}
	const payload = "echo through SSH"
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("收到 %q，期望 %q", got, payload)
	}
}

type testSSHServer struct {
	addr     string
	key      ssh.PublicKey
	forwards atomic.Int32
}

func (s *testSSHServer) port() int {
	_, value, _ := net.SplitHostPort(s.addr)
	port, _ := strconv.Atoi(value)
	return port
}

func testPasswordServer(t *testing.T, password string) *testSSHServer {
	t.Helper()
	return startSSH(t, &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, supplied []byte) (*ssh.Permissions, error) {
			if conn.User() != testUser || string(supplied) != password {
				return nil, errors.New("密码认证失败")
			}
			return nil, nil
		},
	})
}

func testKeyServer(t *testing.T, key ed25519.PrivateKey) *testSSHServer {
	t.Helper()
	public := testSigner(t, key).PublicKey().Marshal()
	return startSSH(t, &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, supplied ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() != testUser || !bytes.Equal(supplied.Marshal(), public) {
				return nil, errors.New("公钥认证失败")
			}
			return nil, nil
		},
	})
}

func startSSH(t *testing.T, config *ssh.ServerConfig) *testSSHServer {
	t.Helper()
	key := testSigner(t, testKey(t))
	config.AddHostKey(key)
	server := &testSSHServer{key: key.PublicKey()}
	listener := serve(t, "tcp", "127.0.0.1:0", func(conn net.Conn) {
		sshd, channels, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			return
		}
		defer sshd.Close()
		go ssh.DiscardRequests(requests)
		var forwards sync.WaitGroup
		defer forwards.Wait()
		for ch := range channels {
			if ch.ChannelType() != "direct-tcpip" {
				ch.Reject(ssh.UnknownChannelType, "不支持的通道")
				continue
			}
			server.forwards.Add(1)
			forwards.Go(func() { forward(ch) })
		}
	})
	server.addr = listener.Addr().String()
	return server
}

func forward(ch ssh.NewChannel) {
	var target struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if err := ssh.Unmarshal(ch.ExtraData(), &target); err != nil {
		ch.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(target.Host, strconv.FormatUint(uint64(target.Port), 10)), 5*time.Second)
	if err != nil {
		ch.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer conn.Close()
	channel, requests, err := ch.Accept()
	if err != nil {
		return
	}
	defer channel.Close()
	go ssh.DiscardRequests(requests)
	done := make(chan struct{})
	go func() {
		defer close(done)
		io.Copy(conn, channel)
		conn.(*net.TCPConn).CloseWrite()
	}()
	io.Copy(channel, conn)
	channel.CloseWrite()
	<-done
}

func serve(t *testing.T, network, address string, handle func(net.Conn)) net.Listener {
	t.Helper()
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	var handlers sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			handlers.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(10 * time.Second))
				handle(conn)
			})
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
		handlers.Wait()
	})
	return listener
}

func testKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func testSigner(t *testing.T, key ed25519.PrivateKey) ssh.Signer {
	t.Helper()
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func writeKey(t *testing.T, path string, key ed25519.PrivateKey, password string) {
	t.Helper()
	var block *pem.Block
	var err error
	if password == "" {
		block, err = ssh.MarshalPrivateKey(key, "test")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "test", []byte(password))
	}
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, pem.EncodeToMemory(block))
}

func writeKnownHosts(t *testing.T, path string, servers ...*testSSHServer) {
	t.Helper()
	var entries strings.Builder
	for _, server := range servers {
		entries.WriteString(knownhosts.Line([]string{server.addr}, server.key))
		entries.WriteByte('\n')
	}
	writeTestFile(t, path, []byte(entries.String()))
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
