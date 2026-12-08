package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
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
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func TestSSHMySQL(t *testing.T) {
	testSSHDatabase(t, "mysql", "NSQL_TEST_MYSQL")
}

func TestSSHPostgres(t *testing.T) {
	testSSHDatabase(t, "postgres", "NSQL_TEST_POSTGRES")
}

func TestSSHHostKeyMismatch(t *testing.T) {
	_, sshCfg := startSSHE2EServer(t, true)
	sshCfg.Password = "test-ssh-password"
	cfg := config{Driver: "mysql", User: "unused", Database: "unused", PageSize: defaultPageSize, SSH: sshCfg}
	if err := checkConfig(&cfg, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	conn, err := openConn(cfg)
	if err == nil {
		conn.Close()
		t.Fatal("主机密钥不符时仍打开了数据库连接")
	}
	if strings.Contains(err.Error(), sshCfg.Password) {
		t.Fatal("连接错误泄露了 SSH 密码")
	}
	if !strings.Contains(err.Error(), "不符") {
		t.Fatalf("期望主机密钥不符，得到 %v", err)
	}
}

func testSSHDatabase(t *testing.T, driver, env string) {
	t.Helper()
	target := os.Getenv(env)
	if target == "" {
		t.Skipf("未设置 %s", env)
	}
	cred, addr, hasAddr := strings.Cut(target, "@")
	user, password, hasPassword := strings.Cut(cred, ":")
	if !hasAddr || !hasPassword {
		t.Fatalf("%s 格式应为 user:pass@host:port", env)
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		t.Fatalf("%s 的端口无效", env)
	}
	server, sshCfg := startSSHE2EServer(t, false)
	cfg := config{
		Driver: driver, Host: host, Port: port, User: user, Password: password,
		Database: driver, PageSize: defaultPageSize, SSH: sshCfg,
	}
	if err := checkConfig(&cfg, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	list, err := databaseListers[driver](cfg)
	if err != nil {
		t.Fatalf("列出数据库：%v", err)
	}
	if !slices.Contains(list, cfg.Database) {
		t.Fatalf("数据库列表 %v 缺少 %q", list, cfg.Database)
	}
	listForwards := server.forwards.Load()
	if listForwards == 0 {
		t.Fatal("列出数据库时没有 SSH 转发")
	}
	server.waitClosed(t)

	conn, err := openConn(cfg)
	if err != nil {
		t.Fatalf("打开数据库连接：%v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if got := sshE2EScalar(t, conn, "SELECT 1"); got != int64(1) {
		t.Fatalf("SELECT 1 返回 %#v，期望 1", got)
	}
	checkSSHE2EMetadata(t, conn)
	sessionForwards := server.forwards.Load() - listForwards
	if sessionForwards < 2 {
		t.Fatalf("数据库会话和元数据连接池共转发 %d 次，期望至少 2 次", sessionForwards)
	}
	if driver == "postgres" {
		checkSSHE2ECancel(t, conn, server)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("关闭数据库连接：%v", err)
	}
	server.waitClosed(t)
	t.Logf("库列表转发 %d 次，数据库会话和元数据转发 %d 次，SSH 会话和通道均已关闭", listForwards, sessionForwards)
}

func sshE2EScalar(t *testing.T, conn db.Conn, query string) any {
	t.Helper()
	cursor, err := conn.Query(t.Context(), query)
	if err != nil {
		t.Fatal(query, err)
	}
	defer cursor.Close()
	row, err := db.Next(t.Context(), cursor)
	if err != nil || len(row) != 1 {
		t.Fatalf("%s 返回 %v，错误 %v，期望一列", query, row, err)
	}
	return row[0]
}

func execSSHE2ESQL(ctx context.Context, conn db.Conn, query string) error {
	cursor, err := conn.Query(ctx, query)
	if err != nil {
		return err
	}
	return cursor.Close()
}

func checkSSHE2EMetadata(t *testing.T, conn db.Conn) {
	t.Helper()
	// 元数据使用独立连接，因此建一张测试结束时删除的普通表。
	table := fmt.Sprintf("nsql_ssh_test_%d", time.Now().UnixNano())
	quoted := conn.QuoteIdent(table)
	if err := execSSHE2ESQL(t.Context(), conn, "CREATE TABLE "+quoted+" (id INTEGER)"); err != nil {
		t.Fatalf("创建测试表：%v", err)
	}
	defer func() {
		if err := execSSHE2ESQL(t.Context(), conn, "DROP TABLE "+quoted); err != nil {
			t.Errorf("删除测试表：%v", err)
		}
	}()
	relations, err := conn.Relations()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(relations, db.Relation{Name: table, Kind: "table"}) {
		t.Fatalf("关系元数据缺少表 %q", table)
	}
	columns, err := conn.Columns(table)
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) != 1 || columns[0].Name != "id" || columns[0].Decl == "" {
		t.Fatalf("表 %q 的列元数据为 %+v，期望 id 及其类型", table, columns)
	}
}

func checkSSHE2ECancel(t *testing.T, conn db.Conn, server *sshE2EServer) {
	t.Helper()
	// 服务器超时只为失败用例兜底。客户端取消必须先返回。
	if err := execSSHE2ESQL(t.Context(), conn, "SET statement_timeout = '5s'"); err != nil {
		t.Fatal(err)
	}
	pid := sshE2EScalar(t, conn, "SELECT pg_backend_pid()")
	before := server.forwards.Load()
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	cursor, err := conn.Query(ctx, "SELECT pg_sleep(30)")
	if err == nil {
		err = cursor.Fetch(ctx, func([]any) bool { return true })
		cursor.Close()
	}
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || elapsed >= 4*time.Second {
		t.Fatalf("pg_sleep(30) 在 %s 后返回 %v，期望在 4 秒内因取消而返回", elapsed, err)
	}
	forwards := server.forwards.Load() - before
	if forwards < 1 {
		t.Fatal("PostgreSQL CancelRequest 没有新建 SSH 转发通道")
	}
	if after := sshE2EScalar(t, conn, "SELECT pg_backend_pid()"); after != pid {
		t.Fatalf("取消查询后 PostgreSQL 会话从 %v 变为 %v", pid, after)
	}
	t.Logf("pg_sleep(30) 在 %s 后取消，CancelRequest 新增 %d 次 SSH 转发", elapsed.Round(time.Millisecond), forwards)
}

type sshE2EServer struct {
	forwards       atomic.Int32
	activeForwards atomic.Int32
	connections    atomic.Int32
}

func (s *sshE2EServer) waitClosed(t *testing.T) {
	t.Helper()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for s.connections.Load() != 0 || s.activeForwards.Load() != 0 {
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("服务端仍有 %d 条 SSH 连接和 %d 条转发通道", s.connections.Load(), s.activeForwards.Load())
		}
	}
}

func startSSHE2EServer(t *testing.T, wrongHostKey bool) (*sshE2EServer, sshConfig) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	sshDir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(sshDir, 0700); err != nil {
		t.Fatal(err)
	}
	clientKey, clientSigner := newSSHE2EKey(t)
	_, hostSigner := newSSHE2EKey(t)
	privateKey, err := ssh.MarshalPrivateKey(clientKey, "nsql ssh e2e")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(sshDir, "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(privateKey), 0600); err != nil {
		t.Fatal(err)
	}
	const user = "u"
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() != user || !bytes.Equal(key.Marshal(), clientSigner.PublicKey().Marshal()) {
				return nil, errors.New("公钥认证失败")
			}
			return nil, nil
		},
	}
	cfg.AddHostKey(hostSigner)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	server := &sshE2EServer{}
	done := make(chan struct{})
	ctx := t.Context()
	go func() {
		defer close(done)
		var connections sync.WaitGroup
		defer connections.Wait()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Go(func() { server.serveConn(ctx, conn, cfg) })
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	knownKey := hostSigner.PublicKey()
	if wrongHostKey {
		knownKey = clientSigner.PublicKey()
	}
	line := knownhosts.Line([]string{addr.String()}, knownKey)
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return server, sshConfig{Host: addr.IP.String(), Port: addr.Port, User: user, IdentityFile: keyPath}
}

func newSSHE2EKey(t *testing.T) (ed25519.PrivateKey, ssh.Signer) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, signer
}

func (s *sshE2EServer) serveConn(ctx context.Context, conn net.Conn, cfg *ssh.ServerConfig) {
	s.connections.Add(1)
	defer s.connections.Add(-1)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	sshd, channels, requests, err := ssh.NewServerConn(conn, cfg)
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
		forwards.Go(func() { s.forward(ctx, ch) })
	}
}

func (s *sshE2EServer) forward(ctx context.Context, ch ssh.NewChannel) {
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
	addr := net.JoinHostPort(target.Host, strconv.FormatUint(uint64(target.Port), 10))
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		ch.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	s.activeForwards.Add(1)
	defer s.activeForwards.Add(-1)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	s.forwards.Add(1)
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
