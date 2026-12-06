package apply

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"ai-station-desktop/daemon/internal/execute"
	"ai-station-desktop/daemon/internal/fsutil"
)

// State 是 ~/.local/state/ai-station/apply.state.json 的形状（0600）。
//
// 它只记**已经验收通过**的东西：失败的那个组件不出现，所以「状态文件里有什么」
// 就是「这台机器上真正装好了什么」的凭据（任务书 §5）。重跑时它也用来告诉用户
// 「上次跑到哪」，但**跳过安装的判据始终是 detect**，不是这个文件。
type State struct {
	SchemaVersion int         `json:"schemaVersion"`
	Stack         string      `json:"stack"`
	StartedAt     string      `json:"startedAt"`
	UpdatedAt     string      `json:"updatedAt"`
	Components    []StateItem `json:"components"`
	Agents        []StateItem `json:"agents"`
	Degraded      []string    `json:"degraded,omitempty"`
}

// StateItem 是一个已完成项。
type StateItem struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	At     string `json:"at"`
}

func (s *State) doneComponent(id string) (StateItem, bool) {
	for _, it := range s.Components {
		if it.ID == id {
			return it, true
		}
	}
	return StateItem{}, false
}

func (s *State) doneAgent(id string) (StateItem, bool) {
	for _, it := range s.Agents {
		if it.ID == id {
			return it, true
		}
	}
	return StateItem{}, false
}

// loadState 读上次的状态。读不出来只提示、不覆盖——状态文件坏了不该让装配装不下去。
func (r *runner) loadState() {
	b, err := os.ReadFile(r.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		r.warnf("状态文件读不到（%s）：当成第一次装配", r.statePath)
		return
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		r.warnf("状态文件不是合法 JSON（%s）：当成第一次装配（不会被覆盖，直到这次装配成功写入）", r.statePath)
		return
	}
	st.SchemaVersion = 1
	if st.Stack == "" {
		st.Stack = r.opt.Stack
	}
	r.state = &st
	if len(st.Components) > 0 || len(st.Agents) > 0 {
		var ids []string
		for _, it := range st.Components {
			ids = append(ids, it.ID)
		}
		r.printf("断点续跑：上次这个状态文件里已完成的组件是 %s（本次仍逐项 detect 复核）\n", joinOr(ids, "（无）"))
	}
}

// recordComponent 记下一个已经验收通过的组件。
func (r *runner) recordComponent(id, status string) {
	now := r.now().UTC().Format(time.RFC3339)
	if r.state.StartedAt == "" {
		r.state.StartedAt = now
	}
	item := StateItem{ID: id, Status: status, At: now}
	replaced := false
	for i := range r.state.Components {
		if r.state.Components[i].ID == id {
			r.state.Components[i] = item
			replaced = true
			break
		}
	}
	if !replaced {
		r.state.Components = append(r.state.Components, item)
	}
	r.saveState()
}

func (r *runner) recordAgent(id, status string) {
	now := r.now().UTC().Format(time.RFC3339)
	item := StateItem{ID: id, Status: status, At: now}
	for i := range r.state.Agents {
		if r.state.Agents[i].ID == id {
			r.state.Agents[i] = item
			return
		}
	}
	r.state.Agents = append(r.state.Agents, item)
}

// saveState 原子写状态文件（0600）：里面有本机路径与完成情况，不算公开信息。
func (r *runner) saveState() {
	if r.opt.DryRun {
		return
	}
	r.state.SchemaVersion = 1
	r.state.Stack = r.opt.Stack
	r.state.UpdatedAt = r.now().UTC().Format(time.RFC3339)
	r.state.Degraded = r.res.Degraded
	if r.state.Components == nil {
		r.state.Components = []StateItem{}
	}
	if r.state.Agents == nil {
		r.state.Agents = []StateItem{}
	}
	if err := os.MkdirAll(filepath.Dir(r.statePath), 0o700); err != nil {
		r.warnf("状态目录建不出来（%s）：%v", filepath.Dir(r.statePath), err)
		return
	}
	body, err := json.MarshalIndent(r.state, "", "  ")
	if err != nil {
		r.warnf("状态文件序列化失败：%v", err)
		return
	}
	if err := fsutil.WriteAtomically(r.statePath, append(body, '\n'), 0o600); err != nil {
		r.warnf("状态文件写不进去（%s）：%v", r.statePath, err)
	}
}

// openLog 打开本次装配的审计日志（一次运行一个文件，0600）。
//
// 只记 时间 / 步骤 / argv / 退出码 / 耗时：**绝不记输出**（输出里可能有 token）。
func (r *runner) openLog() error {
	if err := os.MkdirAll(filepath.Dir(r.statePath), 0o700); err != nil {
		return fmt.Errorf("状态目录建不出来（%s）：%w", filepath.Dir(r.statePath), err)
	}
	name := "apply-" + r.now().UTC().Format("20060102T150405Z") + ".log"
	r.logPath = filepath.Join(filepath.Dir(r.statePath), name)
	if err := execute.AppendAudit(r.logPath, r.now(), "apply", r.opt.Stack, "--", "-", "-"); err != nil {
		return fmt.Errorf("日志文件写不进去（%s）：%w", r.logPath, err)
	}
	return nil
}

// audit 追加一行审计（字段顺序：时间 / 步骤 / argv / 退出码 / 耗时）。
func (r *runner) audit(scope, title string, argv []string, code int, d time.Duration) {
	if r.logPath == "" {
		return
	}
	step := scope
	if title != "" {
		step = scope + " · " + title
	}
	argvText := "[]"
	if len(argv) > 0 {
		argvText = joinArgv(argv)
	}
	_ = execute.AppendAudit(r.logPath, r.now(), step, argvText, fmt.Sprintf("%d", code), d.Round(time.Millisecond).String())
}

// joinArgv 用单空格拼 argv（审计只求可读、可复现，不要求能直接粘贴执行）。
func joinArgv(argv []string) string {
	out := ""
	for i, a := range argv {
		if i > 0 {
			out += " "
		}
		out += a
	}
	return out
}

func joinOr(list []string, fallback string) string {
	if len(list) == 0 {
		return fallback
	}
	out := list[0]
	for _, s := range list[1:] {
		out += "、" + s
	}
	return out
}
