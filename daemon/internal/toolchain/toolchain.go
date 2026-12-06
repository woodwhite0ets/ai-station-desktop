// Package toolchain 检查「这台机器上有哪些 AI 工具」。
//
// 安全边界：只扫描**固定白名单**里的可执行文件名，版本号用固定参数（`--version`）取，
// 绝不接受调用方传入的命令或参数——新增工具只能改这里的 allowlist。
package toolchain

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Category 用来在界面上分组。
type Category string

const (
	CatAgent      Category = "agent"      // AI 编码 agent CLI
	CatRuntime    Category = "runtime"    // 运行时 / 容器
	CatLocalModel Category = "localmodel" // 本地模型推理
	CatDev        Category = "dev"        // 通用开发工具
)

// Tool 是单条工具的就绪情况。
type Tool struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Category  Category `json:"category"`
	Installed bool     `json:"installed"`
	Version   string   `json:"version,omitempty"`
	Path      string   `json:"path,omitempty"`
	// Note 给「装了但版本取不到」「需要登录」这类补充说明。
	Note string `json:"note,omitempty"`
	// Hint 未安装时的安装提示（一句话，不写死版本）。
	Hint string `json:"hint,omitempty"`
}

// Response 是 GET /api/tools 的响应体。
type Response struct {
	Items     []Tool `json:"items"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

type spec struct {
	id       string
	name     string
	category Category
	cmd      string
	args     []string
	hint     string
}

// allowlist 是唯一允许探测的工具集合。顺序即界面顺序。
var allowlist = []spec{
	// AI 编码 agent
	{"claude", "Claude Code", CatAgent, "claude", []string{"--version"}, "npm i -g @anthropic-ai/claude-code"},
	{"codex", "Codex CLI", CatAgent, "codex", []string{"--version"}, "npm i -g @openai/codex"},
	{"gemini", "Gemini CLI", CatAgent, "gemini", []string{"--version"}, "npm i -g @google/gemini-cli"},
	{"opencode", "opencode", CatAgent, "opencode", []string{"--version"}, "看官方安装说明"},
	{"aider", "aider", CatAgent, "aider", []string{"--version"}, "pipx install aider-chat"},
	{"cursor-agent", "Cursor Agent", CatAgent, "cursor-agent", []string{"--version"}, "见 Cursor 官方文档"},
	{"copilot", "GitHub Copilot CLI", CatAgent, "copilot", []string{"--version"}, "npm i -g @github/copilot"},
	{"qwen", "Qwen Code", CatAgent, "qwen", []string{"--version"}, "npm i -g @qwen-code/qwen-code"},
	{"crush", "Crush", CatAgent, "crush", []string{"--version"}, "见 Charm 官方文档"},

	// 运行时 / 容器
	{"node", "Node.js", CatRuntime, "node", []string{"--version"}, "用发行版包或 nvm 安装"},
	{"python3", "Python 3", CatRuntime, "python3", []string{"--version"}, "apt install python3 / dnf install python3"},
	{"uv", "uv", CatRuntime, "uv", []string{"--version"}, "curl -LsSf https://astral.sh/uv/install.sh | sh"},
	{"docker", "Docker", CatRuntime, "docker", []string{"--version"}, "见 Docker 官方安装文档"},

	// 本地模型
	{"ollama", "Ollama", CatLocalModel, "ollama", []string{"--version"}, "curl -fsSL https://ollama.com/install.sh | sh"},
	{"llama-server", "llama.cpp server", CatLocalModel, "llama-server", []string{"--version"}, "从 llama.cpp 发布页取二进制"},

	// 通用开发
	{"git", "git", CatDev, "git", []string{"--version"}, "apt install git"},
	{"rg", "ripgrep", CatDev, "rg", []string{"--version"}, "apt install ripgrep"},
	{"just", "just", CatDev, "just", []string{"--version"}, "cargo install just / 发行版包"},
	{"tmux", "tmux", CatDev, "tmux", []string{"-V"}, "apt install tmux"},
	{"gh", "GitHub CLI", CatDev, "gh", []string{"--version"}, "见 GitHub CLI 文档"},
}

// Scanner 扫描工具；LookPath/Exec 可注入便于测试。
type Scanner struct {
	LookPath func(string) (string, error)
	Exec     func(ctx context.Context, name string, args ...string) ([]byte, error)
	Timeout  time.Duration
	// CacheTTL 缓存扫描结果，避免每次刷新都跑 20 次子进程。
	CacheTTL time.Duration

	mu      sync.Mutex
	cached  Response
	cacheAt time.Time
}

func (s *Scanner) lookPath(cmd string) (string, error) {
	if s.LookPath != nil {
		return s.LookPath(cmd)
	}
	return exec.LookPath(cmd)
}

func (s *Scanner) exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	if s.Exec != nil {
		return s.Exec(ctx, name, args...)
	}
	to := s.Timeout
	if to <= 0 {
		to = 3 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	return exec.CommandContext(cctx, name, args...).Output()
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 80 {
		s = s[:80]
	}
	return strings.TrimSpace(s)
}

// Cached 只返回最近一次扫描结果，**不触发扫描**（doctor 用：它不能产生子进程）。
// 从未扫描过时 ok=false；调用方应把这种情况展示成「稍后重试」而不是自己跑一遍。
func (s *Scanner) Cached() (Response, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached.Items == nil {
		return Response{}, false
	}
	return s.cached, true
}

// Scan 返回白名单里每个工具的状态。
func (s *Scanner) Scan(ctx context.Context) Response {
	ttl := s.CacheTTL
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	s.mu.Lock()
	if time.Since(s.cacheAt) < ttl && s.cached.Items != nil {
		out := s.cached
		s.mu.Unlock()
		return out
	}
	s.mu.Unlock()

	items := make([]Tool, len(allowlist))
	var wg sync.WaitGroup
	for i, sp := range allowlist {
		wg.Add(1)
		go func(i int, sp spec) {
			defer wg.Done()
			t := Tool{ID: sp.id, Name: sp.name, Category: sp.category, Hint: sp.hint}
			path, err := s.lookPath(sp.cmd)
			if err != nil || path == "" {
				items[i] = t
				return
			}
			t.Installed = true
			t.Path = path
			// 版本取不到不影响「已安装」的结论
			if out, verr := s.exec(ctx, sp.cmd, sp.args...); verr == nil {
				t.Version = firstLine(out)
			} else if len(out) > 0 {
				t.Version = firstLine(out)
			} else {
				t.Note = "已安装，版本读取失败"
			}
			items[i] = t
		}(i, sp)
	}
	wg.Wait()

	resp := Response{Items: items, Available: true}
	s.mu.Lock()
	s.cached, s.cacheAt = resp, time.Now()
	s.mu.Unlock()
	return resp
}

// Counts 汇总已安装数量。
func Counts(resp Response) (installed, total int) {
	for _, it := range resp.Items {
		total++
		if it.Installed {
			installed++
		}
	}
	return installed, total
}
