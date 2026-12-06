package actions

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"ai-station-desktop/daemon/internal/fsutil"
)

// 本文件是「daemon 自己改本机文件」的那三个动作：写 token、改监听地址、装 systemd 单元。
//
// 它们不产生任何子进程，argv 恒为空切片——契约里这就是「这一步不是命令」的标记。
// 写盘一律走 internal/fsutil（同目录临时文件 → fsync → rename），保留其它字段与权限位。

// applyToken 生成 32 字节随机数并以十六进制写进 config.json 的 token 字段。
// 生成物只写文件、只回长度：日志与响应里都不出现 token 本身。
func applyToken(env Env) (string, error) {
	path := env.configPath()
	fields, mode, err := readConfigFields(env, path)
	if err != nil {
		return "", err
	}
	buf := make([]byte, 32)
	if _, err := io.ReadFull(env.Rand, buf); err != nil {
		return "", fmt.Errorf("读取随机源失败: %w", err)
	}
	raw, err := json.Marshal(hex.EncodeToString(buf))
	if err != nil {
		return "", err
	}
	fields["token"] = raw
	data, err := encodeConfig(fields)
	if err != nil {
		return "", err
	}
	if err := fsutil.WriteAtomically(path, data, mode); err != nil {
		return "", fmt.Errorf("写 %s 失败: %w", path, err)
	}
	return "已写入 " + path + "：token 是 32 字节随机数的十六进制（64 位），文件权限 " +
		octal(mode) + "。重启 daemon 后鉴权才生效。", nil
}

// applyListen 把 addr 改回回环地址，保留原来的端口。
func applyListen(env Env) (string, error) {
	path := env.configPath()
	fields, mode, err := readConfigFields(env, path)
	if err != nil {
		return "", err
	}
	next := "127.0.0.1:" + addrPort(env.Cfg.Addr)
	raw, err := json.Marshal(next)
	if err != nil {
		return "", err
	}
	fields["addr"] = raw
	data, err := encodeConfig(fields)
	if err != nil {
		return "", err
	}
	if err := fsutil.WriteAtomically(path, data, mode); err != nil {
		return "", fmt.Errorf("写 %s 失败: %w", path, err)
	}
	return "已写入 " + path + "：addr = " + next + "（权限 " + octal(mode) + "）。" +
		"重启 daemon 后只在本机监听。", nil
}

// readConfigFields 读现有 config.json 的全部字段（保留其它字段用）与权限位。
// 文件不存在是正常情况（第一次写）：返回空字段 + 0600。
func readConfigFields(env Env, path string) (map[string]json.RawMessage, os.FileMode, error) {
	fields := map[string]json.RawMessage{}
	mode := os.FileMode(0o600)
	data, err := env.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &fields); err != nil {
			return nil, 0, fmt.Errorf("%s 不是合法 JSON，一个字节都没改: %w", path, err)
		}
		if fi, statErr := env.Stat(path); statErr == nil {
			mode = fi.Mode().Perm()
		}
	case errors.Is(err, fs.ErrNotExist):
		// 新建文件用 0600
	default:
		return nil, 0, fmt.Errorf("读 %s 失败: %w", path, err)
	}
	return fields, mode, nil
}

func encodeConfig(fields map[string]json.RawMessage) ([]byte, error) {
	b, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化配置失败: %w", err)
	}
	return append(b, '\n'), nil
}

// applyUnit 把内置的 unit 模板按「运行 daemon 的那个用户」填好，写进 /etc/systemd/system。
func applyUnit(env Env) (string, error) {
	name, uid, home, err := env.LookupUser()
	if err != nil {
		return "", fmt.Errorf("查不到当前用户，无法填单元文件: %w", err)
	}
	content := fillUnitTemplate(string(unitTemplate), name, uid, home)
	path := env.UnitPath
	if err := fsutil.WriteAtomically(path, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("写 %s 失败: %w", path, err)
	}
	note := "已写入 " + path + "（User=" + name + "，UID=" + uid + "，HOME=" + home + "）。"
	if name == "root" {
		note += "注意：daemon 现在以 root 运行，单元文件也是 root 身份；想用工作站用户运行，请改 User/Group 后 systemctl daemon-reload。"
	}
	return note, nil
}

// fillUnitTemplate 先换带 /home/ 前缀的路径再换裸占位符，避免留下 /home/root 这类错值。
func fillUnitTemplate(tpl, name, uid, home string) string {
	tpl = strings.ReplaceAll(tpl, "/home/"+unitUserPlaceholder, strings.TrimRight(home, "/"))
	tpl = strings.ReplaceAll(tpl, unitUserPlaceholder, name)
	tpl = strings.ReplaceAll(tpl, unitUIDPlaceholder, uid)
	return tpl
}

func octal(m os.FileMode) string { return "0" + strconv.FormatUint(uint64(m), 8) }
