package main

// 装配（stack）的 HTTP 面：契约 §13。
//
// 两个端点都是 **GET + 只读**：不执行 install / uninstall，也不接受任何形状的
// 命令输入。数据一律来自 internal/stack 的既有实现（BuildPlan / recipeStatus /
// Verify），本文件只做「查参数 → 加载配方 → 出视图」。
//
// 唯一会跑子进程的地方是 verify.kind=command，它跑的是配方里写死的 argv（不走
// shell）——这是 internal/stack 既有的口径，这里不新增任何可执行入口。

import (
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"ai-station-desktop/daemon/internal/agents"
	"ai-station-desktop/daemon/internal/stack"
)

// stackGenerator 说明「谁生成的这份数据、按哪版契约」，前端据此判断能不能读。
type stackGenerator struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	SchemaVersion int    `json:"schemaVersion"`
}

// stackPlanResponse 是 GET /api/stack 的响应体。
//
// 档位清单（availableStacks）就放在这里：`Load` 本来就解析了全部档位，顺带给出
// 零额外成本；装配页要「选哪个档位」和「这个档位的计划」，一次往返就够，
// 也不必为第二个端点再复制一份 ?recipes= 与 400/404 的映射。
type stackPlanResponse struct {
	Generator       stackGenerator       `json:"generator"`
	AvailableStacks []stack.StackInfo    `json:"availableStacks"`
	Stack           stack.StackView      `json:"stack"`
	Steps           []stack.PlanStepView `json:"steps"`
	// Agents 是「配置」区块：把已装的 agent 接到网关，不是安装步（契约 §13）。
	Agents []agents.PlanStep `json:"agents"`
}

// stackStatusResponse 是 GET /api/stack/status 的响应体。
type stackStatusResponse struct {
	Generator  stackGenerator          `json:"generator"`
	Stack      stack.StackRef          `json:"stack"`
	Components []stack.ComponentStatus `json:"components"`
	Summary    stack.StatusSummary     `json:"summary"`
}

func stackGeneratorOf() stackGenerator {
	return stackGenerator{Name: "ai-stationd", Version: buildVersion(), SchemaVersion: stack.SchemaVersion}
}

// stackQuery 是 /api/stack* 的公共查询参数。
type stackQuery struct {
	Stack   string
	Recipes []string
	Agents  []string
}

// parseStackQuery 解析 ?stack=&recipes=。
//
// 与 CLI 同一口径：栈默认 orca；recipes 可重复；AI_STATION_RECIPES 也会追加
// （CLI 就是这么做的，HTTP 不能读出一份不同的配方集合）。
func parseStackQuery(r *http.Request) stackQuery {
	q := stackQuery{Stack: strings.TrimSpace(r.URL.Query().Get("stack"))}
	if q.Stack == "" {
		q.Stack = stack.DefaultStackID
	}
	for _, dir := range r.URL.Query()["recipes"] {
		if dir = strings.TrimSpace(dir); dir != "" {
			q.Recipes = append(q.Recipes, dir)
		}
	}
	if env := strings.TrimSpace(os.Getenv("AI_STATION_RECIPES")); env != "" {
		q.Recipes = append(q.Recipes, env)
	}
	for _, dir := range r.URL.Query()["agents"] {
		if dir = strings.TrimSpace(dir); dir != "" {
			q.Agents = append(q.Agents, dir)
		}
	}
	if env := strings.TrimSpace(os.Getenv("AI_STATION_AGENTS")); env != "" {
		q.Agents = append(q.Agents, env)
	}
	return q
}

// loadAgentSet 读 agent 配置（内置 + 用户目录）。不合规同样整份拒（400）：
// 配置写错了却「跳过那一条」会让 plan 少列一份，用户以为已经接上了。
func (s *server) loadAgentSet(w http.ResponseWriter, q stackQuery) (*agents.Set, bool) {
	set, err := agents.Load(q.Agents...)
	if err == nil {
		return set, true
	}
	var ve *agents.ValidationError
	if errors.As(err, &ve) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":  ve.Error(),
			"detail": "agent 配置不合规：整个请求被拒，不跳过、不降级解析。",
			"file":   ve.File,
			"field":  ve.Field,
		})
		return nil, false
	}
	writeErr(w, http.StatusInternalServerError, err.Error())
	return nil, false
}

// loadStackSet 加载配方并把错误映射成 HTTP 状态码：
// 目录不可用 / 配方不合规 / schemaVersion 不认 → 400（说明原因，不猜不降级）；
// 其余 → 500。
func (s *server) loadStackSet(w http.ResponseWriter, q stackQuery) (*stack.Set, bool) {
	load := s.stackLoader
	if load == nil {
		load = stack.Load
	}
	set, err := load(q.Recipes...)
	if err == nil {
		return set, true
	}
	var dirErr *stack.RecipesDirError
	if errors.As(err, &dirErr) {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":  dirErr.Error(),
			"detail": "recipes 必须是已存在的目录（找不到或不是目录都拒）；用户配方用 ?recipes=<dir> 传。",
		})
		return nil, false
	}
	var ve *stack.ValidationError
	if errors.As(err, &ve) {
		detail := "配方内容不合规：整个请求被拒，不跳过、不降级解析。"
		if ve.Field == "schemaVersion" {
			detail = "不认识的 schemaVersion：只认 " + strconv.Itoa(stack.SchemaVersion) + "，不猜、不降级解析。"
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":  ve.Error(),
			"detail": detail,
			"file":   ve.File,
			"field":  ve.Field,
		})
		return nil, false
	}
	writeErr(w, http.StatusInternalServerError, err.Error())
	return nil, false
}

// writeStackNotFound 是「未知档位」的统一回法：404 + 可用档位，别让人猜。
func writeStackNotFound(w http.ResponseWriter, set *stack.Set, stackID string) {
	writeJSON(w, http.StatusNotFound, map[string]string{
		"error":  "没有这个档位：" + stackID,
		"detail": "可用档位：" + strings.Join(set.StackIDs(), ", "),
	})
}

// handleStackPlan 处理 GET /api/stack：可选档位 + 有序步骤 + 代价 + 验收判据。纯计算，不探测、不缓存。
func (s *server) handleStackPlan(w http.ResponseWriter, r *http.Request) {
	q := parseStackQuery(r)
	set, ok := s.loadStackSet(w, q)
	if !ok {
		return
	}
	// 一个档位都没有是**合法但为空**的状态，不是配方错误：回 200 + availableStacks: []，
	// 界面据此显示「没有找到任何档位」（契约 §13）。这时没有「生效档位」，
	// stack 是空壳（id/title/desc 空串、components 为 []），steps 为 []。
	agSet, ok := s.loadAgentSet(w, q)
	if !ok {
		return
	}
	if !set.HasStacks() {
		empty := stack.EmptyPlanView()
		writeJSON(w, http.StatusOK, stackPlanResponse{
			Generator:       stackGeneratorOf(),
			AvailableStacks: set.StackList(),
			Stack:           empty.Stack,
			Steps:           empty.Steps,
			Agents:          empty.Agents,
		})
		return
	}
	if _, exists := set.Stacks[q.Stack]; !exists {
		writeStackNotFound(w, set, q.Stack)
		return
	}
	view, err := set.PlanView(q.Stack, agSet)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stackPlanResponse{
		Generator:       stackGeneratorOf(),
		AvailableStacks: set.StackList(),
		Stack:           view.Stack,
		Steps:           view.Steps,
		Agents:          view.Agents,
	})
}

// handleStackStatus 处理 GET /api/stack/status：逐组件现状 + 验收判据结论。
// 探测类接口，走 10 秒缓存（换档位 / 换配方目录是不同的缓存键）。
func (s *server) handleStackStatus(w http.ResponseWriter, r *http.Request) {
	q := parseStackQuery(r)
	set, ok := s.loadStackSet(w, q)
	if !ok {
		return
	}
	// 一个档位都没有：没有组件可探，回 200 + 空组件 + 零计数（不探测、不占缓存键）
	if !set.HasStacks() {
		empty := stack.EmptyStatusReport()
		writeJSON(w, http.StatusOK, stackStatusResponse{
			Generator:  stackGeneratorOf(),
			Stack:      empty.Stack,
			Components: empty.Components,
			Summary:    empty.Summary,
		})
		return
	}
	if _, exists := set.Stacks[q.Stack]; !exists {
		writeStackNotFound(w, set, q.Stack)
		return
	}
	key := q.Stack + "\x00" + strings.Join(q.Recipes, "\x00")
	rep, err := s.stack.Status(r.Context(), set, q.Stack, key)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stackStatusResponse{
		Generator:  stackGeneratorOf(),
		Stack:      rep.Stack,
		Components: rep.Components,
		Summary:    rep.Summary,
	})
}
