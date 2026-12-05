// Package links 读写「常用网页快捷启动台」配置（结构与 config/links.example.json 完全一致）。
package links

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Item 是单个网页入口。
type Item struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Icon      string `json:"icon,omitempty"`
	Desc      string `json:"desc,omitempty"`
	HealthURL string `json:"healthUrl,omitempty"`
	Shortcut  string `json:"shortcut,omitempty"`
}

// Group 是分组。
type Group struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Items []Item `json:"items"`
}

// File 是持久化结构，也是 GET /api/links 的响应体。
type File struct {
	Groups []Group `json:"groups"`
}

// Store 绑定用户配置路径与内置回退样例。
type Store struct {
	// Path 用户配置：默认 ~/.config/ai-station/links.json（由 ai-stationd --init 生成）。
	Path string
	// Example 内置样例（编译进二进制），用户配置不存在时回退使用。
	Example []byte
}

// Get 读取用户配置；不存在时回退内置样例；都没有则返回空分组（不报错）。
func (s *Store) Get() (File, error) {
	if f, err := readFile(s.Path); err == nil {
		return f, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return File{Groups: []Group{}}, nil
	}
	if len(s.Example) > 0 {
		if f, err := parse(s.Example); err == nil {
			return f, nil
		}
	}
	return File{Groups: []Group{}}, nil
}

func readFile(path string) (File, error) {
	if path == "" {
		return File{}, os.ErrNotExist
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	return parse(b)
}

func parse(b []byte) (File, error) {
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return File{}, fmt.Errorf("配置不是合法 JSON: %w", err)
	}
	if f.Groups == nil {
		f.Groups = []Group{}
	}
	return f, nil
}

// Put 校验后原子写盘（同目录临时文件 + fsync + rename），返回写入内容。
func (s *Store) Put(raw []byte) (File, error) {
	if s.Path == "" {
		return File{}, errors.New("未配置 links 存储路径")
	}
	var f File
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return File{}, fmt.Errorf("请求体不是合法配置: %w", err)
	}
	if err := Validate(f); err != nil {
		return File{}, err
	}
	if f.Groups == nil {
		f.Groups = []Group{}
	}
	pretty, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return File{}, err
	}
	pretty = append(pretty, '\n')
	if err := atomicWrite(s.Path, pretty); err != nil {
		return File{}, err
	}
	return f, nil
}

// Validate 校验必填字段与 URL 协议，防止写入 javascript: 之类危险链接。
func Validate(f File) error {
	if len(f.Groups) == 0 {
		return errors.New("groups 不能为空")
	}
	groupIDs := map[string]bool{}
	for gi, g := range f.Groups {
		if strings.TrimSpace(g.ID) == "" {
			return fmt.Errorf("第 %d 个分组缺少 id", gi+1)
		}
		if strings.TrimSpace(g.Title) == "" {
			return fmt.Errorf("分组 %q 缺少 title", g.ID)
		}
		if groupIDs[g.ID] {
			return fmt.Errorf("分组 id 重复: %q", g.ID)
		}
		groupIDs[g.ID] = true
		itemIDs := map[string]bool{}
		for ii, it := range g.Items {
			if strings.TrimSpace(it.ID) == "" {
				return fmt.Errorf("分组 %q 第 %d 个链接缺少 id", g.ID, ii+1)
			}
			if strings.TrimSpace(it.Name) == "" {
				return fmt.Errorf("链接 %q 缺少 name", it.ID)
			}
			if itemIDs[it.ID] {
				return fmt.Errorf("分组 %q 内链接 id 重复: %q", g.ID, it.ID)
			}
			itemIDs[it.ID] = true
			if err := validateURL(it.URL); err != nil {
				return fmt.Errorf("链接 %q 的 url 非法: %w", it.ID, err)
			}
			if it.HealthURL != "" {
				if err := validateURL(it.HealthURL); err != nil {
					return fmt.Errorf("链接 %q 的 healthUrl 非法: %w", it.ID, err)
				}
			}
		}
	}
	return nil
}

func validateURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("无法解析")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("只允许 http/https")
	}
	if u.Host == "" {
		return errors.New("缺少主机名")
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".links-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
