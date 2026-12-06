package stack

import (
	"fmt"
	"sort"
	"strings"

	"ai-station-desktop/daemon/internal/agents"
)

// Plan 是一次装配的计划：有序步骤 + 人可读的代价（体积、端口、权限）。
// 计划是纯数据计算结果——生成它不会碰系统。
type Plan struct {
	Stack string     `json:"stack"`
	Title string     `json:"title"`
	Desc  string     `json:"desc"`
	Steps []PlanStep `json:"steps"`
	// Agents 是尾部独立的「配置」区块：把 agent 接到网关，不是安装步。
	Agents  []agents.PlanStep `json:"agents"`
	SizeMB  int               `json:"sizeMB"`
	Sources []string          `json:"-"`
}

// PlanStep 是计划里的一步。
type PlanStep struct {
	Order        int          `json:"order"`
	ID           string       `json:"id"`
	Title        string       `json:"title"`
	Role         string       `json:"role"`
	Kind         string       `json:"kind"`
	RequiresRoot bool         `json:"requiresRoot"`
	SizeMB       int          `json:"sizeMB"`
	Ports        []int        `json:"ports"`
	DependsOn    []string     `json:"dependsOn"`
	Installer    string       `json:"installer"`
	Manual       bool         `json:"manual"`
	Service      *ServiceView `json:"service,omitempty"`
	Verify       []string     `json:"verify"`
	Notes        string       `json:"notes"`
}

// BuildPlan 把档位展开成有序计划。
//
// 顺序规则：档位里写的顺序优先（人的意图），依赖总排在依赖者之前；
// 档位没写但被 dependsOn 引用的组件补在后面，角色标成 dependency。
func (s *Set) BuildPlan(stackID string) (*Plan, error) {
	if stackID == "" {
		stackID = DefaultStackID
	}
	st, ok := s.Stacks[stackID]
	if !ok {
		return nil, fmt.Errorf("没有这个档位：%s（可用：%s）", stackID, strings.Join(s.StackIDs(), ", "))
	}

	role := map[string]string{}
	order := map[string]int{}
	var listed []string
	for i, c := range st.Components {
		role[c.ID] = c.Role
		order[c.ID] = i
		listed = append(listed, c.ID)
	}

	// 补齐依赖闭包（档位里没写明的依赖也要进计划，否则计划是假的）
	var addDeps func(id string)
	addDeps = func(id string) {
		for _, dep := range s.Recipes[id].DependsOn {
			if _, ok := order[dep]; ok {
				continue
			}
			order[dep] = len(order) + len(s.Recipes)
			role[dep] = "dependency"
			listed = append(listed, dep)
			addDeps(dep)
		}
	}
	for _, id := range listed {
		addDeps(id)
	}

	// 稳定拓扑：每轮从「依赖已就绪」的候选里取 order 最小的一个
	done := map[string]bool{}
	plan := &Plan{Stack: st.ID, Title: st.Title, Desc: st.Desc, Sources: s.Sources}
	for len(done) < len(listed) {
		best := ""
		for _, id := range listed {
			if done[id] {
				continue
			}
			ready := true
			for _, dep := range s.Recipes[id].DependsOn {
				if !done[dep] {
					ready = false
					break
				}
			}
			if ready && (best == "" || order[id] < order[best]) {
				best = id
			}
		}
		if best == "" {
			return nil, fmt.Errorf("档位 %s 的依赖无法排序（应当在校验阶段就被拒绝）", stackID)
		}
		r := s.Recipes[best]
		step := PlanStep{
			Order:        len(plan.Steps) + 1,
			ID:           r.ID,
			Title:        r.Title,
			Role:         role[best],
			Kind:         r.Kind,
			RequiresRoot: r.RequiresRoot,
			SizeMB:       r.SizeMB,
			Ports:        r.Ports,
			DependsOn:    r.DependsOn,
			Installer:    DescribeInstall(r.Install),
			Manual:       allManual(r.Install),
			Service:      newServiceView(r.Service),
			Verify:       DescribeVerify(r.Verify),
			Notes:        r.Notes,
		}
		plan.Steps = append(plan.Steps, step)
		plan.SizeMB += r.SizeMB
		done[best] = true
	}
	sort.SliceStable(plan.Steps, func(i, j int) bool { return plan.Steps[i].Order < plan.Steps[j].Order })
	return plan, nil
}

// ServiceView 是 service 块对外的形状：**env 只给键名，值一律打码**。
//
// 为什么不在对外结构里直接放 map：env 里迟早会有 key/token（本机 magpie 的 unit 就带着
// MAGPIE_WEB_KEY），而 plan 会被打到终端、进日志、进桌面端。「键名 + 打码」足够表达
// 「我们会设哪些环境变量」，真值只在 M6 执行时从配方里取，不经过任何输出。
type ServiceView struct {
	Manager string   `json:"manager"`
	Unit    string   `json:"unit"` // 规范化后的 unit 名（带 .service）
	Exec    string   `json:"exec"`
	Args    []string `json:"args"`
	EnvKeys []string `json:"envKeys"`
	Enable  bool     `json:"enable"`
}

// newServiceView 把配方里的 service 块转成对外形状；nil 原样返回 nil。
func newServiceView(svc *ServiceSpec) *ServiceView {
	if svc == nil {
		return nil
	}
	envKeys := make([]string, 0, len(svc.Env))
	for k := range svc.Env {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	return &ServiceView{
		Manager: svc.Manager,
		Unit:    svc.UnitName(),
		Exec:    svc.Exec,
		Args:    emptyIfNil(svc.Args),
		EnvKeys: envKeys,
		Enable:  svc.Enable,
	}
}

// allManual 表示这个组件没有无人值守安装方式，只能人工。
func allManual(steps []Step) bool {
	if len(steps) == 0 {
		return true
	}
	for _, st := range steps {
		if st.Installer != InstallerManual {
			return false
		}
	}
	return true
}

// DescribeInstall 把安装步骤压成一行人话（CLI 与 JSON 共用，避免两处口径）。
func DescribeInstall(steps []Step) string {
	parts := make([]string, 0, len(steps))
	for _, st := range steps {
		switch st.Installer {
		case InstallerPackage:
			var names []string
			for _, p := range [][2]string{{"apt", st.Apt}, {"dnf", st.Dnf}, {"pacman", st.Pacman}} {
				if p[1] != "" {
					names = append(names, p[0]+":"+p[1])
				}
			}
			parts = append(parts, "发行版包 "+strings.Join(names, " "))
		case InstallerReleaseBinary:
			parts = append(parts, fmt.Sprintf("release 二进制 %s ← %s", st.Repo, st.Asset))
		case InstallerDockerImage:
			parts = append(parts, "容器 "+st.Image+"（名字 "+st.Container+"）")
		case InstallerUVTool:
			parts = append(parts, "uv tool install "+st.Package)
		case InstallerNpmGlobal:
			parts = append(parts, "npm i -g "+st.Package)
		case InstallerPaths:
			parts = append(parts, "建目录 "+strings.Join(st.Paths, " "))
		case InstallerManual:
			// doc（去哪装）与 why（为什么人工 / 装完怎么起）是两个信息，不能互相
			// 覆盖：用户需要的是可操作的下一步，而不是一个链接。
			switch {
			case st.Why != "" && st.Doc != "":
				parts = append(parts, "人工："+st.Why+"（出处 "+st.Doc+"）")
			case st.Why != "":
				parts = append(parts, "人工："+st.Why)
			default:
				parts = append(parts, "人工："+st.Doc)
			}
		default:
			parts = append(parts, st.Installer)
		}
	}
	return strings.Join(parts, "；")
}

// DescribeVerify 把验收判据压成一行人话。
func DescribeVerify(checks []Check) []string {
	out := make([]string, 0, len(checks))
	for _, c := range checks {
		switch c.Kind {
		case "tcp":
			out = append(out, fmt.Sprintf("tcp 127.0.0.1:%d 可连", c.Port))
		case "http":
			s := fmt.Sprintf("http GET %s → %d", c.URL, c.ExpectStatus)
			if c.BodyContains != "" {
				s += " 且含 " + c.BodyContains
			}
			out = append(out, s)
		case "command":
			out = append(out, "命令 "+strings.Join(c.Argv, " ")+" 退出码 0")
		case "path":
			out = append(out, "目录 "+c.Path+" 存在且可读")
		default:
			out = append(out, c.Kind)
		}
	}
	return out
}
