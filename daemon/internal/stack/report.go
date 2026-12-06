package stack

import (
	"context"

	"ai-station-desktop/daemon/internal/agents"
)

// 本文件是 HTTP 面（契约 §13）要的两种视图：plan 与 status。
//
// 硬规矩：**步骤顺序、依赖闭包、角色、探针判定一律来自 BuildPlan / recipeStatus /
// Verify 的既有结果**，这里只换字段名与形状（例如 id → componentId），不重写一遍
// 排序或展开逻辑——那会造出第二个真源，CLI 与界面迟早对不上。

// PlanView 是 GET /api/stack 的 `stack` + `steps` + `agents`（generator 由调用方补）。
//
// steps 与 agents 是同一份计划的两块：steps 是「装什么、怎么跑」，agents 是「怎么把
// 已装的 agent 接到网关上」（配置，不是安装步）。CLI `stack plan` 读的是同一份形状。
type PlanView struct {
	Stack  StackView         `json:"stack"`
	Steps  []PlanStepView    `json:"steps"`
	Agents []agents.PlanStep `json:"agents"`
}

// StackView 是档位本身：标题、说明，以及它**写明**的组件清单（顺序即人的意图）。
// 依赖补进来的组件只出现在 steps 里（role=dependency），不会混进这里。
type StackView struct {
	ID         string           `json:"id"`
	Title      string           `json:"title"`
	Desc       string           `json:"desc"`
	Components []StackComponent `json:"components"`
}

// StackComponent 是档位里的一行。
type StackComponent struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Role  string `json:"role"`
}

// PlanStepView 是计划里的一步。字段与 BuildPlan 的 PlanStep 一一对应，
// 只把 `id` 改名成 `componentId`（避免和「步骤序号」混淆）。
type PlanStepView struct {
	Order        int          `json:"order"`
	ComponentID  string       `json:"componentId"`
	Title        string       `json:"title"`
	Role         string       `json:"role"`
	Kind         string       `json:"kind"`
	Installer    string       `json:"installer"`
	DependsOn    []string     `json:"dependsOn"`
	Ports        []int        `json:"ports"`
	SizeMB       int          `json:"sizeMB"`
	RequiresRoot bool         `json:"requiresRoot"`
	Service      *ServiceView `json:"service,omitempty"`
	Verify       []string     `json:"verify"`
	Notes        string       `json:"notes"`
}

// StackInfo 是「有哪些档位可选」的一行（契约 §13 的 availableStacks[]）。
//
// 这是档位清单的唯一实现：CLI `stack list --json` 与 `GET /api/stack` 的
// availableStacks 都用它，免得两边对「哪个是默认档」各算一遍。
// 组件数不在这里：它随档位文件变，而这一行回答的是「有哪些档位、哪个是默认」；
// 真实规模看同一个响应的 steps，CLI 文本输出自己数 len(Components)。
type StackInfo struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Desc      string `json:"desc"`
	IsDefault bool   `json:"isDefault"`
}

// StackList 列出全部档位，按 id 排序（与 CLI 一贯的列举顺序一致）。
func (s *Set) StackList() []StackInfo {
	ids := s.StackIDs()
	out := make([]StackInfo, 0, len(ids))
	for _, id := range ids {
		st := s.Stacks[id]
		out = append(out, StackInfo{
			ID:        st.ID,
			Title:     st.Title,
			Desc:      st.Desc,
			IsDefault: st.ID == DefaultStackID,
		})
	}
	return out
}

// HasStacks 表示这次加载到底有没有档位。一个都没有是合法状态（不是配方错误）：
// HTTP 面据此回 200 + availableStacks: []（契约 §13），界面显示「没有找到任何档位」。
func (s *Set) HasStacks() bool { return len(s.Stacks) > 0 }

// EmptyPlanView 是「一个档位都没有」时的计划视图：空壳，不是错误。
// 空集合一律给 []，与其它形状同一套空值口径（前端不用为两种空值写分支）。
func EmptyPlanView() *PlanView {
	return &PlanView{
		Stack:  StackView{Components: make([]StackComponent, 0)},
		Steps:  make([]PlanStepView, 0),
		Agents: make([]agents.PlanStep, 0),
	}
}

// EmptyStatusReport 是「一个档位都没有」时的现状视图：没有组件要探，计数全 0。
func EmptyStatusReport() *StatusReport {
	return &StatusReport{
		Components: make([]ComponentStatus, 0),
		Summary:    StatusSummary{},
	}
}

// PlanView 出计划的对外形状。步骤直接来自 BuildPlan 的拓扑序结果，
// agent 配置直接来自同一份 agents.Set 的 PlanSteps（不另算一遍）。
func (s *Set) PlanView(stackID string, ag *agents.Set) (*PlanView, error) {
	plan, err := s.BuildPlan(stackID)
	if err != nil {
		return nil, err
	}
	st := s.Stacks[plan.Stack]
	view := &PlanView{
		Stack: StackView{
			ID:         st.ID,
			Title:      st.Title,
			Desc:       st.Desc,
			Components: make([]StackComponent, 0, len(st.Components)),
		},
		Steps:  make([]PlanStepView, 0, len(plan.Steps)),
		Agents: make([]agents.PlanStep, 0),
	}
	if ag != nil {
		view.Agents = ag.PlanSteps()
	}
	for _, c := range st.Components {
		title := ""
		if r, ok := s.Recipes[c.ID]; ok {
			title = r.Title
		}
		view.Stack.Components = append(view.Stack.Components, StackComponent{ID: c.ID, Title: title, Role: c.Role})
	}
	for _, p := range plan.Steps {
		view.Steps = append(view.Steps, PlanStepView{
			Order:        p.Order,
			ComponentID:  p.ID,
			Title:        p.Title,
			Role:         p.Role,
			Kind:         p.Kind,
			Installer:    p.Installer,
			DependsOn:    emptyIfNil(p.DependsOn),
			Ports:        emptyIfNilInt(p.Ports),
			SizeMB:       p.SizeMB,
			RequiresRoot: p.RequiresRoot,
			Service:      p.Service,
			Verify:       emptyIfNil(p.Verify),
			Notes:        p.Notes,
		})
	}
	return view, nil
}

// StatusReport 是 GET /api/stack/status 的 `stack` + `components` + `summary`
// 三部分（generator 由调用方补）。
type StatusReport struct {
	Stack      StackRef          `json:"stack"`
	Components []ComponentStatus `json:"components"`
	Summary    StatusSummary     `json:"summary"`
}

// StackRef 是状态里的档位引用：只要 id 与标题。
type StackRef struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// ComponentStatus 是一个组件的现状。present 只认「装过」的证据（与 Status.Installed
// 同一口径）；verify 是验收判据的实际结论，两者分开：在位不等于验收过。
type ComponentStatus struct {
	ID       string         `json:"id"`
	Title    string         `json:"title"`
	Role     string         `json:"role"`
	Kind     string         `json:"kind"`
	Present  bool           `json:"present"`
	Version  string         `json:"version,omitempty"`
	Evidence []string       `json:"evidence"`
	Verify   []VerifyResult `json:"verify"`
}

// StatusSummary 是三个计数。requiredMissing 只看 role=required 的组件缺了几个——
// 这就是 CLI `stack status` 退出码 1 的判据，HTTP 面不要另立一套。
type StatusSummary struct {
	Present         int `json:"present"`
	Missing         int `json:"missing"`
	RequiredMissing int `json:"requiredMissing"`
}

// StatusReport 探测一个档位的现状：先 BuildPlan 拿到有序组件与角色（复用同一份
// 展开逻辑），再逐组件 recipeStatus + Verify。
func (s *Set) StatusReport(ctx context.Context, stackID string, d *Detector) (*StatusReport, error) {
	plan, err := s.BuildPlan(stackID)
	if err != nil {
		return nil, err
	}
	if d == nil {
		d = NewDetector()
	}
	rep := &StatusReport{
		Stack:      StackRef{ID: plan.Stack, Title: plan.Title},
		Components: make([]ComponentStatus, 0, len(plan.Steps)),
	}
	for _, step := range plan.Steps {
		r := s.Recipes[step.ID]
		st := d.recipeStatus(ctx, r, step.Role)
		cs := ComponentStatus{
			ID:       st.ID,
			Title:    st.Title,
			Role:     st.Role,
			Kind:     r.Kind,
			Present:  st.Installed,
			Version:  st.Version,
			Evidence: emptyIfNil(st.Evidence),
			Verify:   d.Verify(ctx, r.Verify, r.Builtin),
		}
		rep.Components = append(rep.Components, cs)
		if st.Installed {
			rep.Summary.Present++
			continue
		}
		rep.Summary.Missing++
		if step.Role == "required" {
			rep.Summary.RequiredMissing++
		}
	}
	return rep, nil
}

// emptyIfNil / emptyIfNilInt 保证 JSON 里是 [] 而不是 null：前端不用为两种空值写分支。
func emptyIfNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func emptyIfNilInt(v []int) []int {
	if v == nil {
		return []int{}
	}
	return v
}
