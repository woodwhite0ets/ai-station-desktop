package apply

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

// RunCLI 处理 `ai-stationd stack apply [--stack orca] [--recipes DIR] [--only id,...] [--dry-run] [--yes]`。
//
// 退出码与 `stack status` 保持一致（契约 §3）：
//
//	0 = 全部成功；1 = 有失败或必需缺失（含用户取消）；2 = 用法或配方错误。
func RunCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("stack apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		stackID  = fs.String("stack", "orca", "档位 id")
		only     = fs.String("only", "", "只做指定组件（逗号分隔；会自动补上它的依赖）")
		dryRun   = fs.Bool("dry-run", false, "只打印每一步的 argv / 将写入的文件与 unit，不执行任何一条")
		yes      = fs.Bool("yes", false, "非交互环境必须显式确认")
		recipes  multiFlag
		agntDirs multiFlag
	)
	fs.Var(&recipes, "recipes", "追加的配方目录（可重复）")
	fs.Var(&agntDirs, "agents", "追加的 agent 配置目录（可重复）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "多余的参数：%s\n", strings.Join(fs.Args(), " "))
		usage(stderr)
		return 2
	}
	if env := strings.TrimSpace(os.Getenv("AI_STATION_RECIPES")); env != "" {
		recipes = append(recipes, env)
	}
	if env := strings.TrimSpace(os.Getenv("AI_STATION_AGENTS")); env != "" {
		agntDirs = append(agntDirs, env)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opt := Options{
		Stack:   *stackID,
		Recipes: recipes,
		Agents:  agntDirs,
		DryRun:  *dryRun,
		Yes:     *yes,
		IsTTY:   isTTY(os.Stdout),
		Out:     stdout,
		Err:     stderr,
	}
	if strings.TrimSpace(*only) != "" {
		opt.Only = []string{*only}
	}

	res, err := Run(ctx, opt)
	if err != nil {
		var ue *UsageError
		switch {
		case errors.As(err, &ue):
			fmt.Fprintf(stderr, "✗ %s\n", ue.Msg)
			return 2
		case errors.Is(err, ErrCancelled):
			return 1
		case ctx.Err() != nil:
			fmt.Fprintln(stderr, "已中断：装配停在这里，状态文件只记已经验收通过的组件。")
			return 1
		default:
			fmt.Fprintf(stderr, "✗ %s\n", err.Error())
			return 1
		}
	}
	if res.Failed != "" {
		return 1
	}
	return 0
}

// isTTY 判断是不是人在终端前面（只用标准库：ModeCharDevice）。
func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// multiFlag 是可重复的字符串参数。
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func usage(w io.Writer) {
	fmt.Fprint(w, strings.TrimSpace(`
用法：ai-stationd stack apply [选项]

真装配：按配方逐组件执行 detect → install → service → verify，最后把本机 agent 接到网关。
幂等：已经在位的跳过；失败即停；状态与日志落在 ~/.local/state/ai-station/。

选项：
  --stack <id>        档位 id（默认 orca）
  --recipes <dir>     追加配方目录（可重复；同 id 覆盖内置）
  --agents <dir>      追加 agent 配置目录（可重复）
  --only <id,...>     只做指定组件（自动补上 dependsOn 必需闭包）
  --dry-run           打印每一步的 argv / 将写入的文件与 unit 内容，不执行任何一条
                      （unit 预览里 Environment= 的值打码成 ***，只留键名）
  --yes               非交互环境必须加（tty 下会先打印计划再确认）

注意：用你自己的账号跑，别用 sudo（sudo 会把 HOME 变成 /root，全部装给 root 账号）。

退出码：0 全成功 / 1 有失败或必需缺失 / 2 用法或配方错误

示例：
  ai-stationd stack apply --stack orca --dry-run
  ai-stationd stack apply --stack orca --yes
  ai-stationd stack apply --stack orca --only magpie --yes
`)+"\n")
}
