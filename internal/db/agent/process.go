package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	exitTimeout = 3 * time.Second
	// 给进程退出后的管道留一点时间，让最后一段 stderr 可用于报错。
	diagnosticTimeout = 200 * time.Millisecond
	stderrSize        = 8 * 1024
)

type process struct {
	cmd    *exec.Cmd
	stderr *stderrTail
	done   chan struct{}
	err    error
}

func start(opts Options) (*process, *client, error) {
	cmd := exec.Command(opts.Command[0], opts.Command[1:]...)
	cmd.Dir = opts.Dir
	cmd.WaitDelay = diagnosticTimeout
	tail := &stderrTail{}
	cmd.Stderr = tail

	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	output, childOutput, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		return nil, nil, err
	}
	// 由客户端读到 EOF 后关闭读端，Wait 不会截断已写出的响应。
	cmd.Stdout = childOutput
	err = cmd.Start()
	_ = childOutput.Close()
	if err != nil {
		_ = input.Close()
		_ = output.Close()
		return nil, nil, fmt.Errorf("启动 agent: %w", err)
	}
	p := &process{cmd: cmd, stderr: tail, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
		// 若 agent 启动的其他进程仍持有 stdout，也要结束客户端读循环。
		_ = output.SetReadDeadline(time.Now().Add(diagnosticTimeout))
	}()
	return p, newClient(output, input, p.communicationError), nil
}

func (p *process) communicationError(cause error) error {
	timer := time.NewTimer(diagnosticTimeout)
	defer timer.Stop()
	status := cause
	select {
	case <-p.done:
		if p.err != nil {
			status = p.err
		}
	case <-timer.C:
	}
	return p.withStderr(fmt.Errorf("agent 通信中断: %w", status))
}

func (p *process) withStderr(err error) error {
	if stderr := strings.TrimSpace(p.stderr.String()); stderr != "" && !strings.HasSuffix(err.Error(), "\n"+stderr) {
		return fmt.Errorf("%w\n%s", err, stderr)
	}
	return err
}

func (p *process) wait() error {
	timer := time.NewTimer(exitTimeout)
	defer timer.Stop()
	select {
	case <-p.done:
		if p.err == nil {
			return nil
		}
		return p.withStderr(p.err)
	case <-timer.C:
		if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return p.withStderr(fmt.Errorf("等待 agent 退出超时，终止进程失败: %w", err))
		}
		<-p.done
		if p.err == nil {
			return nil
		}
		return p.withStderr(errors.New("等待 agent 退出超时"))
	}
}

type stderrTail struct {
	mu    sync.Mutex
	bytes []byte
}

func (s *stderrTail) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(p) >= stderrSize {
		s.bytes = append(s.bytes[:0], p[len(p)-stderrSize:]...)
	} else {
		if excess := len(s.bytes) + len(p) - stderrSize; excess > 0 {
			copy(s.bytes, s.bytes[excess:])
			s.bytes = s.bytes[:len(s.bytes)-excess]
		}
		s.bytes = append(s.bytes, p...)
	}
	return len(p), nil
}

func (s *stderrTail) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.bytes)
}
