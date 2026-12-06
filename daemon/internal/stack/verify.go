package stack

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// VerifyResult 是一条验收判据的结论（契约 §13 的 verify[]）。
//
// ok=false 的 detail 必须说明差在哪：连不上 / 状态码不对 / 响应体没有关键片段 /
// 退出码不是期望值。判据本身不成立（例如本机没有注入探针）也如实写「跳过」，
// 与 detect 的 skip 口径一致——不把「没判」伪装成「没通过」。
type VerifyResult struct {
	Kind   string `json:"kind"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Verify 跑一个组件配方里的全部验收判据。
//
// 这是本包唯一会跑子进程的地方，但它**不接受外部输入**：argv 来自配方里写死的
// Check.Argv，没有 shell、没有参数拼接、没有调用方能影响的字段。
//
// `allowCommand` 是执行能力的闸门（契约 §4.1）：只有**内置配方**（随二进制分发，
// 等价于代码）可以带 verify.kind=command；用户目录里的配方只能是数据。加载阶段已经
// 会拒掉越界的配方，这里再挡一道——不依赖单一检查点，也让任何绕过加载的路径
// （测试构造、将来的新代码）都不可能跑到用户定义的 argv。
func (d *Detector) Verify(ctx context.Context, checks []Check, allowCommand bool) []VerifyResult {
	out := make([]VerifyResult, 0, len(checks))
	for _, c := range checks {
		out = append(out, d.verifyOne(ctx, c, allowCommand))
	}
	return out
}

// ErrCommandNeedsBuiltin 是用户配方带 command 判据时的唯一说法（加载与执行两处共用同一句）。
const ErrCommandNeedsBuiltin = "用户配方不允许 command 判据（只有内置配方可以；执行能力的边界由配方来源决定）"

func (d *Detector) verifyOne(ctx context.Context, c Check, allowCommand bool) VerifyResult {
	// 单条判据的时间上限与 detect 同一口径：卡住的命令不能把整个 status 拖死。
	ctx, cancel := context.WithTimeout(ctx, d.timeout()*4)
	defer cancel()

	switch c.Kind {
	case "tcp":
		addr := fmt.Sprintf("127.0.0.1:%d", c.Port)
		if d.Dial == nil {
			return VerifyResult{Kind: c.Kind, Detail: "跳过：没有注入 tcp 探针（" + addr + " 未探测）"}
		}
		if err := d.Dial("tcp", addr, d.timeout()); err != nil {
			return VerifyResult{Kind: c.Kind, Detail: "tcp " + addr + " 连不上：" + err.Error()}
		}
		return VerifyResult{Kind: c.Kind, OK: true, Detail: "tcp " + addr + " 可连"}

	case "http":
		if d.HTTP == nil {
			return VerifyResult{Kind: c.Kind, Detail: "跳过：没有注入 http 探针（" + c.URL + " 未请求）"}
		}
		status, body, err := d.HTTP(ctx, c.URL)
		if err != nil {
			return VerifyResult{Kind: c.Kind, Detail: "GET " + c.URL + " 失败：" + err.Error()}
		}
		if status != c.ExpectStatus {
			return VerifyResult{Kind: c.Kind, Detail: fmt.Sprintf("GET %s 返回 %d，期望 %d", c.URL, status, c.ExpectStatus)}
		}
		if c.BodyContains != "" && !strings.Contains(body, c.BodyContains) {
			return VerifyResult{Kind: c.Kind, Detail: fmt.Sprintf("GET %s 返回 %d，但响应体里没有「%s」", c.URL, status, c.BodyContains)}
		}
		detail := fmt.Sprintf("GET %s 返回 %d", c.URL, status)
		if c.BodyContains != "" {
			detail += "，响应体含「" + c.BodyContains + "」"
		}
		return VerifyResult{Kind: c.Kind, OK: true, Detail: detail}

	case "path":
		if d.ListDir == nil {
			return VerifyResult{Kind: c.Kind, Detail: "跳过：没有注入目录探针（" + c.Path + " 未检查）"}
		}
		names, err := d.ListDir(d.Expand(c.Path))
		if err != nil {
			return VerifyResult{Kind: c.Kind, Detail: "目录 " + c.Path + " 不可读：" + err.Error()}
		}
		return VerifyResult{Kind: c.Kind, OK: true, Detail: fmt.Sprintf("目录 %s 可读（%d 项）", c.Path, len(names))}

	case "command":
		if !allowCommand {
			// 不是「跳过」也不是「没过」：这条判据本身就不被允许，如实说清来源规则。
			return VerifyResult{Kind: c.Kind, Detail: ErrCommandNeedsBuiltin}
		}
		if len(c.Argv) == 0 {
			// 校验阶段就会拒掉，这里只是不让零值走到 index panic。
			return VerifyResult{Kind: c.Kind, Detail: "跳过：command 判据没有 argv"}
		}
		cmd := strings.Join(c.Argv, " ")
		code, out, err := d.runArgv(ctx, c.Argv)
		if err != nil {
			return VerifyResult{Kind: c.Kind, Detail: "命令 " + cmd + " 跑不起来：" + err.Error()}
		}
		if code != c.ExpectExit {
			detail := fmt.Sprintf("命令 %s 退出码 %d，期望 %d", cmd, code, c.ExpectExit)
			if snippet := firstLine(out); snippet != "" {
				detail += "（输出：" + truncate(snippet, 120) + "）"
			}
			return VerifyResult{Kind: c.Kind, Detail: detail}
		}
		return VerifyResult{Kind: c.Kind, OK: true, Detail: fmt.Sprintf("命令 %s 退出码 %d", cmd, code)}

	default:
		return VerifyResult{Kind: c.Kind, Detail: "不认识的判据类型：" + c.Kind}
	}
}

// runArgv 按固定 argv 跑一条命令，返回退出码。不走 shell：没有 sh -c，不拼接字符串。
func (d *Detector) runArgv(ctx context.Context, argv []string) (int, string, error) {
	if d.Run == nil {
		return 0, "", errors.New("没有注入命令探针")
	}
	out, err := d.Run(ctx, argv[0], argv[1:]...)
	if err == nil {
		return 0, out, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), out, nil
	}
	// 不是「跑完非零」而是「根本跑不起来」（ENOENT / 不可执行）。
	return 0, out, err
}

// truncate 只用于把输出片段塞进 detail，避免一屏日志进 JSON（按字符边界截，不切坏多字节）。
func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
