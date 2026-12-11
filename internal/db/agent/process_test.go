package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

func TestAgentSubprocess(t *testing.T) {
	for _, mode := range []string{"normal", "startup-crash", "running-crash", "hang-close"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "agent-marker"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, err := Open(ctx, Options{
				Command: []string{binary, "-test.run=^TestAgentProcessHelper$", "--", mode, "参数有空格; $变量"},
				Dir:     dir,
			})
			if mode == "startup-crash" {
				checkCrash(t, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if mode == "running-crash" {
				_, err = conn.Query(ctx, "SELECT 1")
				checkCrash(t, err)
				if _, later := conn.Relations(); later != err {
					t.Fatalf("后续调用得到 %v，预期 %v", later, err)
				}
				return
			}
			if mode == "hang-close" {
				if err := conn.Close(); err == nil || !strings.Contains(err.Error(), "等待 agent 退出超时") {
					t.Fatalf("Close 返回 %v", err)
				}
				return
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func checkCrash(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("进程退出后没有错误")
	}
	text := err.Error()
	if !strings.Contains(text, "尾部错误信息") || strings.Contains(text, "过早的日志") || len(text) > stderrSize+512 {
		t.Fatalf("子进程错误没有保留正确的 stderr 尾部，长度 %d", len(text))
	}
}

type subprocessConn struct{ mode string }

func (subprocessConn) Name() string                                { return "测试 agent" }
func (subprocessConn) Dialect() db.Dialect                         { return db.DialectSQLite }
func (subprocessConn) Schema() string                              { return "main" }
func (subprocessConn) Relations() ([]db.Relation, error)           { return nil, nil }
func (subprocessConn) Columns(string) ([]db.Column, error)         { return nil, nil }
func (subprocessConn) ForeignKeys(string) ([]db.ForeignKey, error) { return nil, nil }
func (subprocessConn) SchemaVersion() (int64, error)               { return 0, nil }
func (subprocessConn) QuoteIdent(name string) string               { return name }
func (subprocessConn) IdentKey(name string) string                 { return name }
func (subprocessConn) PreviewQuery(context.Context, db.Relation) (string, error) {
	return "", errors.New("测试进程不提供预览")
}

func (c subprocessConn) Query(context.Context, string) (db.Cursor, error) {
	if c.mode == "running-crash" {
		crashProcess()
	}
	return nil, errors.New("测试进程不提供查询")
}

func (c subprocessConn) Close() error {
	if c.mode == "hang-close" {
		time.Sleep(time.Minute)
	}
	return nil
}

func crashProcess() {
	fmt.Fprintln(os.Stderr, "过早的日志")
	fmt.Fprint(os.Stderr, strings.Repeat("x", stderrSize*2))
	fmt.Fprintln(os.Stderr, "尾部错误信息")
	os.Exit(7)
}

func TestAgentProcessHelper(t *testing.T) {
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		return
	}
	mode, argument := os.Args[separator+1], os.Args[separator+2]
	if mode == "startup-crash" {
		crashProcess()
	}
	nsqlagent.Main(func(context.Context, nsqlagent.OpenParams) (nsqlagent.Conn, error) {
		fmt.Println("测试 agent 日志")
		if argument != "参数有空格; $变量" {
			return nil, fmt.Errorf("子进程参数不正确: %q", argument)
		}
		if _, err := os.Stat("agent-marker"); err != nil {
			return nil, err
		}
		return subprocessConn{mode: mode}, nil
	})
	os.Exit(0)
}
