package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Detector 是探测外部世界的几个口子。做成可注入的结构体，测试里就不用
// 假装本机装了 systemd / docker / 某个二进制，也不真去连端口、发 HTTP、读目录。
type Detector struct {
	LookPath func(string) (string, error)
	Run      func(ctx context.Context, name string, args ...string) (string, error)
	Dial     func(network, addr string, timeout time.Duration) error
	// HTTP 只给 verify 的 http 判据用（detect 不发 HTTP）。nil 时该判据如实
	// 报「跳过」，不发请求——测试里忘注入不会变成一次真网络调用。
	HTTP func(ctx context.Context, url string) (status int, body string, err error)
	// ListDir 只给目录形态的判据用（detect.dir / verify.kind=path）。
	// 返回目录下的条目名；目录不存在或不可读就返回错误。
	ListDir func(path string) ([]string, error)
	// Stat 判「这个路径在不在」。nil 时退回 LookPath（仍需可执行位）；
	// 测试里不注入就不会凭空去看真机的文件系统。
	Stat func(path string) error
	// Home 用来展开配方里的 ~/。空则不展开（如实报「不知道 HOME」）。
	// 用字符串而不是函数：daemon 可能以 root 跑用户装的组件，HOME 优先于 os.UserHomeDir。
	Home    string
	Timeout time.Duration
}

// NewDetector 是默认实现：真去看 PATH、真去跑 systemctl / docker、
// 真去 dial 回环端口。都不走 shell。
func NewDetector() *Detector {
	return &Detector{
		LookPath: exec.LookPath,
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		},
		Dial: func(network, addr string, timeout time.Duration) error {
			conn, err := net.DialTimeout(network, addr, timeout)
			if err != nil {
				return err
			}
			return conn.Close()
		},
		HTTP: func(ctx context.Context, url string) (int, string, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return 0, "", err
			}
			// 直连回环：不吃 http_proxy。与 v0.6.3 探活绕过代理同一个口径，
			// 否则本机设置了代理时 http 判据会被代理劫持成「别人的服务」。
			client := &http.Client{Transport: &http.Transport{Proxy: nil}}
			resp, err := client.Do(req)
			if err != nil {
				return 0, "", err
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			if err != nil {
				return resp.StatusCode, "", err
			}
			return resp.StatusCode, strings.TrimSpace(string(body)), nil
		},
		ListDir: func(path string) ([]string, error) {
			entries, err := os.ReadDir(path)
			if err != nil {
				return nil, err
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			return names, nil
		},
		Stat: func(path string) error {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return fmt.Errorf("%s 是目录，不是可执行文件", path)
			}
			return nil
		},
		Home:    homeDir(),
		Timeout: 2 * time.Second,
	}
}

// homeDir 只用于展开配方里的 ~：HOME 优先，其次 os.UserHomeDir（它看的是当前 uid）。
func homeDir() string {
	if h := strings.TrimSpace(os.Getenv("HOME")); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

// Expand 展开配方里的 ~/ 前缀。只有开头的 ~/ 会被展开，别处的 ~ 原样保留。
//
// 导出是因为装配（`stack apply`，package apply）必须与探测用同一套展开规则：
// 两处各写一份，就会出现「探测说在位、执行写到另一个路径」。
func (d *Detector) Expand(path string) string {
	if !strings.HasPrefix(path, "~/") || d.Home == "" {
		return path
	}
	return filepath.Join(d.Home, path[2:])
}

// candidatePath 把配方里的候选展开成可查的目标：`~/…` 和任何含 / 的都算路径，
// 其余算 PATH 里的名字。返回 expandable=false 表示 ~ 展不开（不知道 HOME）。
func (d *Detector) candidatePath(cand string) (path string, isPath, expandable bool) {
	switch {
	case cand == "~":
		if d.Home == "" {
			return "", true, false
		}
		return d.Home, true, true
	case strings.HasPrefix(cand, "~/"):
		if d.Home == "" {
			return "", true, false
		}
		return filepath.Join(d.Home, cand[2:]), true, true
	case strings.ContainsRune(cand, '/'):
		return cand, true, true
	default:
		return cand, false, true
	}
}

// locate 找出候选到底在哪：正路径走 Stat（存在即算装过，不要求可执行位——Orca 的
// orca-ide 就是 2 KB 启动器），裸名字走 PATH 查找并拿回绝对路径。
func (d *Detector) locate(path string, isPath bool) (string, bool) {
	if isPath && d.Stat != nil {
		if err := d.Stat(path); err != nil {
			return "", false
		}
		return path, true
	}
	resolved, err := d.LookPath(path)
	if err != nil {
		return "", false
	}
	return resolved, true
}

// Status 是一个组件的现状。Installed 只认「装过」的证据：
// 二进制在、unit 活着、容器在跑；端口有人应答只作参考（也可能是别的进程）。
type Status struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Role      string   `json:"role"`
	Installed bool     `json:"installed"`
	Version   string   `json:"version,omitempty"`
	Evidence  []string `json:"evidence"`
}

// Skipped 表示这台机器上这条判据根本不成立（例如没有 systemd），不算「未安装」的证据。
func (s Status) Skipped() bool {
	return !s.Installed && len(s.Evidence) == 1 && strings.HasPrefix(s.Evidence[0], "跳过")
}

// Detect 按档位顺序逐个探测组件状态。探测失败不返回错误——「查不到」本身
// 就是如实的结果，错误只留给参数问题。
func (s *Set) Detect(ctx context.Context, stackID string, d *Detector) ([]Status, error) {
	plan, err := s.BuildPlan(stackID)
	if err != nil {
		return nil, err
	}
	if d == nil {
		d = NewDetector()
	}
	out := make([]Status, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		r := s.Recipes[step.ID]
		out = append(out, d.recipeStatus(ctx, r, step.Role))
	}
	return out, nil
}

func (d *Detector) recipeStatus(ctx context.Context, r *Recipe, role string) Status {
	ctx, cancel := context.WithTimeout(ctx, d.timeout()*4)
	defer cancel()

	st := Status{ID: r.ID, Title: r.Title, Role: role}
	installed := false
	judged := false // 有没有一条能判定「装没装」的判据真的成立

	if cands := r.Detect.Candidates(); len(cands) > 0 {
		judged = true
		for _, cand := range cands {
			path, isPath, expandable := d.candidatePath(cand)
			if !expandable {
				st.Evidence = append(st.Evidence, "路径 "+cand+" 无法展开（不知道 HOME）")
				continue
			}
			resolved, ok := d.locate(path, isPath)
			if !ok {
				if isPath {
					st.Evidence = append(st.Evidence, "路径 "+path+" 不存在")
				} else {
					st.Evidence = append(st.Evidence, "二进制 "+cand+" 不在 PATH")
				}
				continue
			}
			installed = true
			st.Evidence = append(st.Evidence, "二进制 "+resolved)
			if len(r.Detect.VersionArgs) > 0 {
				if out, err := d.Run(ctx, resolved, r.Detect.VersionArgs...); err == nil && out != "" {
					st.Version = firstLine(out)
				}
			}
			break
		}
	}

	if r.Detect.Unit != "" {
		args := []string{"is-active", r.Detect.Unit}
		if r.Detect.UnitScope == "user" {
			args = []string{"--user", "is-active", r.Detect.Unit}
		}
		if _, err := d.LookPath("systemctl"); err != nil {
			st.Evidence = append(st.Evidence, "跳过 unit 判据："+r.Detect.Unit+"（本机没有 systemctl）")
		} else {
			judged = true
			out, _ := d.Run(ctx, "systemctl", args...)
			switch firstLine(out) {
			case "active":
				installed = true
				st.Evidence = append(st.Evidence, "unit "+r.Detect.Unit+" active")
			case "inactive", "failed", "deactivating":
				st.Evidence = append(st.Evidence, "unit "+r.Detect.Unit+" "+firstLine(out))
			default:
				// unknown / 空：unit 不存在，等价于没装
				st.Evidence = append(st.Evidence, "unit "+r.Detect.Unit+" 未注册")
			}
		}
	}

	if r.Detect.Container != "" {
		if _, err := d.LookPath("docker"); err != nil {
			st.Evidence = append(st.Evidence, "跳过容器判据："+r.Detect.Container+"（本机没有 docker）")
		} else {
			judged = true
			out, err := d.Run(ctx, "docker", "inspect", "-f", "{{.State.Running}}", r.Detect.Container)
			switch {
			case err != nil:
				st.Evidence = append(st.Evidence, "容器 "+r.Detect.Container+" 不存在")
			case firstLine(out) == "true":
				installed = true
				st.Evidence = append(st.Evidence, "容器 "+r.Detect.Container+" running")
			default:
				st.Evidence = append(st.Evidence, "容器 "+r.Detect.Container+" 已停止")
			}
		}
	}

	if r.Detect.Dir != "" {
		if d.ListDir == nil {
			st.Evidence = append(st.Evidence, "跳过目录判据："+r.Detect.Dir+"（没有注入目录探针）")
		} else {
			judged = true
			names, err := d.ListDir(d.Expand(r.Detect.Dir))
			min := r.Detect.DirMinFiles
			if min <= 0 {
				min = 1
			}
			switch {
			case err != nil:
				st.Evidence = append(st.Evidence, "目录 "+r.Detect.Dir+" 不存在或不可读")
			default:
				n := 0
				for _, name := range names {
					if strings.HasPrefix(name, ".") {
						continue // 隐藏目录（.obsidian 等）不算内容
					}
					if r.Detect.DirSuffix == "" || strings.HasSuffix(name, r.Detect.DirSuffix) {
						n++
					}
				}
				if n >= min {
					installed = true
					st.Evidence = append(st.Evidence, fmt.Sprintf("目录 %s 里有 %d 个%s文件", r.Detect.Dir, n, r.Detect.DirSuffix))
				} else {
					st.Evidence = append(st.Evidence, fmt.Sprintf("目录 %s 里只有 %d 个%s文件（至少要 %d 个）", r.Detect.Dir, n, r.Detect.DirSuffix, min))
				}
			}
		}
	}

	if r.Detect.Port != 0 {
		addr := fmt.Sprintf("127.0.0.1:%d", r.Detect.Port)
		if err := d.Dial("tcp", addr, d.timeout()); err == nil {
			st.Evidence = append(st.Evidence, "端口 "+addr+" 有应答")
			if !judged {
				// 只有端口一条判据时，有应答就是「在跑」
				installed = true
			}
		} else {
			st.Evidence = append(st.Evidence, "端口 "+addr+" 无应答")
		}
	}

	if !judged && len(st.Evidence) > 0 && !installed {
		// 一条能判定的判据都没有（例如只有端口、且端口没人应答）
		st.Evidence = append(st.Evidence, "跳过：本机没有能判定它的前提")
	}
	st.Installed = installed
	return st
}

func (d *Detector) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	return 2 * time.Second
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// ErrNothingToDo 没有组件需要装时给调用方一个明确的信号（不是错误，是状态）。
var ErrNothingToDo = errors.New("这个档位里的组件都已在位")
