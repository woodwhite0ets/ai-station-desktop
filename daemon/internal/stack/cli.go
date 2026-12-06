package stack

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"ai-station-desktop/daemon/internal/agents"
)

// RunCLI 处理 `ai-stationd stack <子命令>`。
//
// 这里只有**只读**子命令：list / plan / status / uninstall。执行面是 `stack apply`，
// 由 main 直接分发到 package apply（apply 依赖本包，本包不能反向 import 它）。
func RunCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "list":
		return runList(args[1:], stdout, stderr)
	case "plan":
		return runPlan(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "uninstall":
		return runUninstall(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "未知子命令：%s\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, strings.TrimSpace(`
用法：ai-stationd stack <子命令> [选项]

子命令（本文件里都是只读的，不改系统）：
  list      列出可用档位与组件数
  plan      打印某个档位的装配计划（步骤、体积、端口、权限、运行方式、验收、agent 配置）
  status    探测这个档位里每个组件现在装没装
  uninstall 预览卸载会动什么、会保留什么（本版只预览，不删任何东西）

真装配在另一条命令上（会改动系统，先看 help）：
  ai-stationd stack apply --help

公共选项：
  --stack <id>       档位 id（默认 orca）
  --recipes <dir>    追加一个配方目录（可重复，同 id 覆盖内置；用来搭配第三方项目）
  --agents <dir>     追加一个 agent 配置目录（可重复；plan 尾部的「配置」区块读它）
  --json             输出 JSON

示例：
  ai-stationd stack plan
  ai-stationd stack plan --stack minimal
  ai-stationd stack status --json | jq '.components[] | select(.installed==false)'
`)+"\n")
}

// runUninstall 只做预览：把「会停什么、会删什么、会保留什么」摊开，绝不执行。
//
// 单独给这条命令的理由是最容易出事的地方不是安装而是卸载——知识库目录里放的是
// 用户自己的笔记，任何人都不该在没看见这句话的情况下点「卸载」。
func runUninstall(args []string, stdout, stderr io.Writer) int {
	cf, ok := parseCommon("uninstall", args, stderr)
	if !ok {
		return 2
	}
	set := loadSet(cf, stderr)
	if set == nil {
		return 1
	}
	plan, err := set.BuildUninstallPlan(cf.stack)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if cf.asJSON {
		return writeJSON(stdout, stderr, plan)
	}
	printUninstall(stdout, plan)
	return 0
}

func printUninstall(w io.Writer, plan *UninstallPlan) {
	fmt.Fprintf(w, "档位 %s 的卸载预览：%s\n", plan.Stack, plan.Title)
	fmt.Fprintln(w, "这是预览，不是执行：本版不会删除或停用任何东西（卸载执行面还没做）。")
	fmt.Fprintln(w)
	for _, it := range plan.Items {
		fmt.Fprintf(w, "%d. %s —— %s  [%s]\n", it.Order, it.ID, it.Title, it.Kind)
		if len(it.Actions) > 0 {
			fmt.Fprintf(w, "   会做 : %s\n", strings.Join(it.Actions, " · "))
		}
		for _, keep := range it.Keeps {
			fmt.Fprintf(w, "   保留 : %s\n", keep)
		}
		fmt.Fprintln(w)
	}
}

type commonFlags struct {
	stack   string
	recipes multiFlag
	agents  multiFlag
	asJSON  bool
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func parseCommon(name string, args []string, stderr io.Writer) (*commonFlags, bool) {
	cf := &commonFlags{stack: DefaultStackID}
	fs := flag.NewFlagSet("stack "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cf.stack, "stack", DefaultStackID, "档位 id")
	fs.Var(&cf.recipes, "recipes", "追加的配方目录（可重复）")
	fs.Var(&cf.agents, "agents", "追加的 agent 配置目录（可重复）")
	fs.BoolVar(&cf.asJSON, "json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return nil, false
	}
	// 环境变量也能指配方目录：装在系统里的 daemon 不方便每次带 --recipes
	if env := strings.TrimSpace(os.Getenv("AI_STATION_RECIPES")); env != "" {
		cf.recipes = append(cf.recipes, env)
	}
	if env := strings.TrimSpace(os.Getenv("AI_STATION_AGENTS")); env != "" {
		cf.agents = append(cf.agents, env)
	}
	return cf, true
}

// loadSet 统一加载与报错口径：校验错误逐条打出来，别只说「失败了」。
func loadSet(cf *commonFlags, stderr io.Writer) *Set {
	set, err := Load(cf.recipes...)
	if err != nil {
		fmt.Fprintf(stderr, "配方有问题：%v\n", err)
		if ve, ok := err.(*ValidationError); ok {
			fmt.Fprintf(stderr, "  文件 %s 字段 %s：%s\n", ve.File, ve.Field, ve.Msg)
		}
		return nil
	}
	for _, d := range cf.recipes {
		if abs, err := filepath.Abs(d); err == nil {
			set.Sources = append(set.Sources, abs)
		}
	}
	return set
}

func runList(args []string, stdout, stderr io.Writer) int {
	cf, ok := parseCommon("list", args, stderr)
	if !ok {
		return 2
	}
	set := loadSet(cf, stderr)
	if set == nil {
		return 1
	}
	if cf.asJSON {
		// 与 HTTP 面（契约 §13 GET /api/stack 的 availableStacks）用的是同一份 StackList，字段名也一致。
		return writeJSON(stdout, stderr, set.StackList())
	}
	fmt.Fprintf(stdout, "可用档位（共 %d 个，配方 %d 份）\n", len(set.Stacks), len(set.Recipes))
	for _, id := range set.StackIDs() {
		st := set.Stacks[id]
		mark := " "
		if st.ID == DefaultStackID {
			mark = "*"
		}
		fmt.Fprintf(stdout, " %s %-10s %s（%d 个组件）\n", mark, st.ID, st.Title, len(st.Components))
	}
	fmt.Fprintf(stdout, "\n* = 默认档；组件明细看 `ai-stationd stack plan --stack <id>`\n")
	return 0
}

func runPlan(args []string, stdout, stderr io.Writer) int {
	cf, ok := parseCommon("plan", args, stderr)
	if !ok {
		return 2
	}
	set := loadSet(cf, stderr)
	if set == nil {
		return 1
	}
	plan, err := set.BuildPlan(cf.stack)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	// agent 接线是「配置」而不是「安装」：本版只把形状列进计划，不写任何文件。
	agentSet, err := agents.Load(cf.agents...)
	if err != nil {
		fmt.Fprintf(stderr, "agent 配置有问题：%v\n", err)
		return 1
	}
	plan.Agents = agentSet.PlanSteps()
	if cf.asJSON {
		return writeJSON(stdout, stderr, plan)
	}
	printPlan(stdout, plan)
	return 0
}

func printPlan(w io.Writer, plan *Plan) {
	fmt.Fprintf(w, "档位 %s：%s\n", plan.Stack, plan.Title)
	if plan.Desc != "" {
		fmt.Fprintf(w, "%s\n", plan.Desc)
	}
	manual := 0
	fmt.Fprintf(w, "\n%d 个组件，二进制合计约 %s（不含模型权重与数据）\n", len(plan.Steps), humanMB(plan.SizeMB))
	for _, s := range plan.Steps {
		if s.Manual {
			manual++
		}
	}
	if manual > 0 {
		fmt.Fprintf(w, "其中 %d 个没有无人值守安装方式，计划里标成「人工」\n", manual)
	}
	fmt.Fprintln(w)
	for _, s := range plan.Steps {
		tags := []string{roleLabel(s.Role), s.Kind}
		if s.RequiresRoot {
			tags = append(tags, "需要 root")
		}
		if s.SizeMB > 0 {
			tags = append(tags, "约 "+humanMB(s.SizeMB))
		}
		fmt.Fprintf(w, "%d. %s —— %s  [%s]\n", s.Order, s.ID, s.Title, strings.Join(tags, " · "))
		fmt.Fprintf(w, "   安装 : %s\n", s.Installer)
		if len(s.Ports) > 0 {
			fmt.Fprintf(w, "   端口 : %s\n", joinPorts(s.Ports))
		}
		if len(s.DependsOn) > 0 {
			fmt.Fprintf(w, "   依赖 : %s\n", strings.Join(s.DependsOn, "、"))
		}
		if s.Service != nil {
			fmt.Fprintf(w, "   运行 : %s\n", describeService(s.Service))
		}
		fmt.Fprintf(w, "   验收 : %s\n", strings.Join(s.Verify, " · "))
		if s.Notes != "" {
			fmt.Fprintf(w, "   备注 : %s\n", s.Notes)
		}
		fmt.Fprintln(w)
	}
	if len(plan.Agents) > 0 {
		fmt.Fprintf(w, "配置（把本机已装的 agent 接到网关，共 %d 份）\n", len(plan.Agents))
		fmt.Fprintln(w, "  这些不是安装步：agent 由你自己的渠道装，装配只负责接线；写入在 M6，key 一律打码。")
		for _, a := range plan.Agents {
			fmt.Fprintf(w, "  %d. %s —— %s  [%s · %s]\n", a.Order, a.ID, a.Title, a.Format, a.Path)
			keys := make([]string, 0, len(a.Keys))
			for _, kv := range a.Keys {
				keys = append(keys, kv.Key+" = "+kv.Value)
			}
			fmt.Fprintf(w, "     键 : %s\n", strings.Join(keys, " · "))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "这是计划，不是执行：本版没有任何改动系统的动作（安装与接线都在 M6）。")
}

// describeService 把 service 块压成一行人话。
//
// env 只报键名（值一律打码）：真机上 magpie 的 unit 就带 MAGPIE_WEB_KEY，
// 终端回滚缓冲里不该出现它。enable=false 的语义也在这里说清，M6 不用猜。
func describeService(svc *ServiceView) string {
	if svc.Manager == ServiceNone {
		return "不需要服务管理器（容器自带 restart 策略，或这本身不是服务）"
	}
	line := svc.Manager + " " + svc.Unit
	if svc.Exec != "" {
		line += " ← " + svc.Exec
		if len(svc.Args) > 0 {
			line += " " + strings.Join(svc.Args, " ")
		}
	}
	if len(svc.EnvKeys) > 0 {
		line += "（env: " + strings.Join(svc.EnvKeys, "、") + "，值打码）"
	}
	if svc.Enable {
		line += " · enable --now"
	} else {
		line += " · 只写 unit 不 enable（enable=false）"
	}
	return line
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	cf, ok := parseCommon("status", args, stderr)
	if !ok {
		return 2
	}
	set := loadSet(cf, stderr)
	if set == nil {
		return 1
	}
	list, err := set.Detect(context.Background(), cf.stack, NewDetector())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	installed, requiredMissing := countStatus(list)
	if cf.asJSON {
		payload := map[string]any{
			"stack":      cf.stack,
			"installed":  installed,
			"total":      len(list),
			"components": list,
		}
		if code := writeJSON(stdout, stderr, payload); code != 0 {
			return code
		}
	} else {
		fmt.Fprintf(stdout, "档位 %s 现状（%d/%d 在位）\n", cf.stack, installed, len(list))
		for _, s := range list {
			mark := "✗"
			if s.Installed {
				mark = "✓"
			}
			line := fmt.Sprintf(" %s %-14s %s  · %s", mark, s.ID, s.Title, strings.Join(s.Evidence, " · "))
			if s.Version != "" {
				line += "（" + s.Version + "）"
			}
			fmt.Fprintln(stdout, line)
		}
		if requiredMissing > 0 {
			fmt.Fprintf(stdout, "\n必需组件还差 %d 个（本版只报告，不安装）。\n", requiredMissing)
		} else if installed == len(list) {
			fmt.Fprintln(stdout, "\n这个档位的组件都已在位。")
		}
	}
	if requiredMissing > 0 {
		return 1
	}
	return 0
}

func countStatus(list []Status) (installed, requiredMissing int) {
	for _, s := range list {
		if s.Installed {
			installed++
			continue
		}
		if s.Role == "required" {
			requiredMissing++
		}
	}
	return installed, requiredMissing
}

func roleLabel(role string) string {
	switch role {
	case "required":
		return "必需"
	case "recommended":
		return "建议"
	case "optional":
		return "可选"
	case "dependency":
		return "被依赖"
	default:
		return role
	}
}

func joinPorts(ports []int) string {
	parts := make([]string, 0, len(ports))
	for _, p := range ports {
		parts = append(parts, fmt.Sprintf("%d", p))
	}
	return strings.Join(parts, "、")
}

func humanMB(mb int) string {
	switch {
	case mb >= 1024:
		return fmt.Sprintf("%.1f GB", float64(mb)/1024)
	case mb > 0:
		return fmt.Sprintf("%d MB", mb)
	default:
		return "未标注"
	}
}

func writeJSON(stdout, stderr io.Writer, v any) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(stderr, "输出 JSON 失败：%v\n", err)
		return 1
	}
	return 0
}
