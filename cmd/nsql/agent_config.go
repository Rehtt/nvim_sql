package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

func decodeAgentFields(cfg *config, fields map[string]yaml.Node) error {
	command, hasCommand := fields["command"]
	options, hasOptions := fields["options"]
	if _, builtin := drivers[cfg.Driver]; builtin {
		if hasCommand || hasOptions {
			return errors.New("command 和 options 只用于插件驱动")
		}
		return nil
	}
	for _, name := range []string{"path", "host", "port", "user", "password", "password_env", "database", "schema", "ssh"} {
		if _, ok := fields[name]; ok {
			return fmt.Errorf("%s 不是内置驱动（内置：%s）。插件驱动请把连接参数写在 options 中，顶层不使用 %s", cfg.Driver, strings.Join(builtinDriverNames(), "、"), name)
		}
	}
	if hasCommand {
		if command.Kind == yaml.AliasNode {
			command = *command.Alias
		}
		if command.Kind != yaml.SequenceNode || len(command.Content) == 0 {
			return errors.New("command 必须是非空的 YAML 字符串列表")
		}
		for _, arg := range command.Content {
			if arg.Kind == yaml.AliasNode {
				arg = arg.Alias
			}
			if arg.Kind != yaml.ScalarNode || arg.ShortTag() != "!!str" {
				return errors.New("command 必须是 YAML 字符串列表")
			}
			cfg.Command = append(cfg.Command, arg.Value)
		}
		if cfg.Command[0] == "" {
			return errors.New("command 首项必须是程序路径或名称")
		}
	}
	if hasOptions {
		if options.Kind == yaml.AliasNode {
			options = *options.Alias
		}
		if options.Kind != yaml.MappingNode {
			return errors.New("options 必须是 YAML 映射")
		}
		var raw any
		if err := options.Decode(&raw); err != nil {
			return fmt.Errorf("读取 options：%w", err)
		}
		value, err := jsonOption(raw)
		if err != nil {
			return fmt.Errorf("读取 options：%w", err)
		}
		cfg.Options = value.(map[string]any)
	}
	return nil
}

// jsonOption 将 YAML 的混合键映射和时间戳转换为 JSON 能表示的值。
func jsonOption(value any) (any, error) {
	switch value := value.(type) {
	case map[any]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			name := fmt.Sprint(key)
			if key == nil {
				name = "null"
			}
			if _, exists := out[name]; exists {
				return nil, errors.New("映射的键转换为字符串后有重复")
			}
			out[name] = item
		}
		return jsonOption(out)
	case map[string]any:
		for key, item := range value {
			converted, err := jsonOption(item)
			if err != nil {
				return nil, err
			}
			value[key] = converted
		}
	case []any:
		for i, item := range value {
			converted, err := jsonOption(item)
			if err != nil {
				return nil, err
			}
			value[i] = converted
		}
	case time.Time:
		return value.Format(time.RFC3339Nano), nil
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, errors.New("数字必须是有限值")
		}
	}
	return value, nil
}

func (c config) agentCommand() ([]string, error) {
	if len(c.Command) == 0 {
		program, err := findAgent(c.Driver)
		if err != nil {
			return nil, err
		}
		return []string{program}, nil
	}
	program := c.Command[0]
	hasSeparator := strings.ContainsRune(program, filepath.Separator) ||
		runtime.GOOS == "windows" && strings.ContainsRune(program, '/')
	if hasSeparator && !filepath.IsAbs(program) {
		program = filepath.Join(c.configDir, program)
	}
	path, err := exec.LookPath(program)
	if err != nil {
		return nil, fmt.Errorf("查找 command 程序 %q：%w", program, err)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return append([]string{path}, c.Command[1:]...), nil
}

func findAgent(driver string) (string, error) {
	var dirErr error
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir, dirErr = os.UserConfigDir()
	}
	name := driver
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	location := filepath.Join(dir, "nsql", "drivers", name)
	if dirErr == nil {
		if path, err := exec.LookPath(location); err == nil {
			return filepath.Abs(path)
		}
	} else {
		location = fmt.Sprintf("用户配置目录下的 %s（%s）", location, dirErr)
	}
	name = "nsql-driver-" + driver
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("找不到插件驱动 %q，已查找 %s 和 PATH 中的 %s：%w", driver, location, name, err)
	}
	return filepath.Abs(path)
}
