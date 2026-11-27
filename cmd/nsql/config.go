package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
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
}

func readConfig(file string) (config, *yaml.Node, error) {
	var doc yaml.Node
	cfg := config{PageSize: defaultPageSize}
	data, err := os.ReadFile(file)
	if err != nil {
		return cfg, nil, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&doc); err != nil && err != io.EOF {
		return cfg, nil, err
	}
	if err := decoder.Decode(new(yaml.Node)); err != io.EOF {
		return cfg, nil, errors.New("每个 .nsql 文件只能包含一份有效配置")
	}
	if err := doc.Decode(&cfg); err != nil {
		return cfg, nil, err
	}
	if _, ok := drivers[cfg.Driver]; !ok || strings.TrimSpace(cfg.Path) == "" {
		names := slices.Sorted(maps.Keys(drivers))
		return cfg, nil, fmt.Errorf("配置需要 driver（可选 %s）和数据库 path", strings.Join(names, "、"))
	}
	if !filepath.IsAbs(cfg.Path) {
		cfg.Path = filepath.Join(filepath.Dir(file), cfg.Path)
	}
	cfg.Path, err = filepath.Abs(cfg.Path)
	if err != nil {
		return cfg, nil, err
	}
	for i := 0; i < len(doc.Content[0].Content); i += 2 {
		k, v := doc.Content[0].Content[i], doc.Content[0].Content[i+1]
		if k.Value == "page_size" && v.ShortTag() != "!!int" {
			return cfg, nil, errors.New("page_size 必须为正整数")
		}
	}
	if cfg.PageSize <= 0 {
		return cfg, nil, errors.New("page_size 必须为正整数")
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
