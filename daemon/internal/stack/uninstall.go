package stack

// 本文件是「卸载会做什么」的纯数据预览。
//
// 它**不执行任何动作**：真正的删除在 M6，这里只把「会动什么、会保留什么」摆出来，
// 让用户和评审能在装之前就看见风险。之所以值得单独一块，是因为最容易出事的不是安装，
// 而是卸载——尤其是 kind=paths 的知识库：那个目录里放的是用户自己的笔记。

// UninstallPlan 是一个档位的卸载预览（按依赖倒序：先卸依赖者，再卸被依赖的）。
type UninstallPlan struct {
	Stack string          `json:"stack"`
	Title string          `json:"title"`
	Items []UninstallItem `json:"items"`
}

// UninstallItem 是一个组件卸载时的动作与保留项。
type UninstallItem struct {
	Order   int      `json:"order"`
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Kind    string   `json:"kind"`
	Actions []string `json:"actions"` // 会做什么
	Keeps   []string `json:"keeps"`   // 明确不动的东西（用户数据）
}

// BuildUninstallPlan 按档位算卸载预览。
//
// 顺序：BuildPlan 的拓扑序反过来 —— 先删依赖者，再删被依赖的，这样不会出现
// 「先停掉网关、再让依赖它的组件继续跑」的半截状态。
func (s *Set) BuildUninstallPlan(stackID string) (*UninstallPlan, error) {
	plan, err := s.BuildPlan(stackID)
	if err != nil {
		return nil, err
	}
	out := &UninstallPlan{Stack: plan.Stack, Title: plan.Title, Items: make([]UninstallItem, 0, len(plan.Steps))}
	for i := len(plan.Steps) - 1; i >= 0; i-- {
		step := plan.Steps[i]
		r := s.Recipes[step.ID]
		item := UninstallItem{
			Order:   len(out.Items) + 1,
			ID:      r.ID,
			Title:   r.Title,
			Kind:    r.Kind,
			Actions: make([]string, 0, 4),
			Keeps:   make([]string, 0, 2),
		}
		if svc := r.Service; svc != nil && svc.Manager != ServiceNone {
			item.Actions = append(item.Actions, "停用并删除 unit "+svc.UnitName())
		}
		if r.Kind == KindPaths {
			actions, keeps := uninstallPaths(r.Uninstall)
			item.Actions = append(item.Actions, actions...)
			item.Keeps = append(item.Keeps, keeps...)
		} else if r.Uninstall != nil && len(r.Uninstall.Paths) > 0 {
			for _, p := range r.Uninstall.Paths {
				item.Actions = append(item.Actions, "删除 "+p)
			}
		} else if len(item.Actions) == 0 {
			item.Actions = append(item.Actions, "没有写卸载步骤：不动任何东西")
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// uninstallPaths 是 kind=paths 的卸载语义（契约 §2.7）：
//
//   - 我们放进去的模板文件：只有内容与内置模板逐字节一致才删（用户改过就是用户的）；
//   - 目录本身：只有删完模板后**仍然是空目录**才删；
//   - 剩下的（也就是用户的笔记）一律保留，并且必须说清保留了哪个路径。
func uninstallPaths(step *Step) (actions, keeps []string) {
	if step == nil {
		return []string{"没有写卸载步骤：目录与里面的文件都不动"}, nil
	}
	if len(step.Files) == 0 {
		return []string{"没有列出我们放进去的文件：不动任何文件"}, nil
	}
	files := make([]string, 0, len(step.Files))
	for _, f := range step.Files {
		files = append(files, f+"（仅当内容仍是装配时放的模板）")
	}
	actions = append(actions, "删除 "+joinList(files))
	// 目录本身：只有「删完模板后仍然为空」才删。这句话必须原样进 M6 的实现。
	actions = append(actions, "空目录仅在删完模板后仍为空时才删")
	for _, p := range step.Paths {
		keeps = append(keeps, "知识库目录保留了你的笔记："+p)
	}
	return actions, keeps
}

func joinList(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += "、"
		}
		out += s
	}
	return out
}
