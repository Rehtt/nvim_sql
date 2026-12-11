package nsqlagent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestExternalModule(t *testing.T) {
	dir := t.TempDir()
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mod := fmt.Sprintf("module externalagent\n\ngo 1.27\n\nrequire github.com/Rehtt/nvim_sql v0.0.0\nreplace github.com/Rehtt/nvim_sql => %q\n", filepath.ToSlash(repo))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o600); err != nil {
		t.Fatal(err)
	}
	main, err := os.ReadFile("testdata/external/main.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), main, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "external-agent")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", binary, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		if strings.Contains(string(output), "module lookup disabled by GOPROXY=off") {
			t.Skipf("本地模块缓存不足以离线构建: %s", output)
		}
		t.Fatalf("外部模块构建失败: %v\n%s", err, output)
	}

	cmd := exec.CommandContext(t.Context(), binary)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	initialization := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_version":1,"options":{},"config_dir":""}}` + "\n"
	if _, err := input.Write([]byte(initialization)); err != nil {
		t.Fatal(err)
	}
	line, err := ReadFrame(bufio.NewReader(output))
	if err != nil {
		t.Fatal(err)
	}
	var response Response
	if err := json.Unmarshal(line, &response); err != nil || response.Error != nil || string(response.ID) != "1" {
		t.Fatalf("无效的握手响应 %q，错误 %v", line, err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "外部驱动日志") {
		t.Fatalf("stderr 缺少驱动日志: %q", stderr.String())
	}
}
