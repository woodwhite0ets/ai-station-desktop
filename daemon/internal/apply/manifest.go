package apply

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"ai-station-desktop/daemon/internal/manifest"
	"ai-station-desktop/daemon/internal/settings"
	"ai-station-desktop/daemon/internal/stack"
)

// 本文件是契约 §5「装配完成后把组件写进服务清单」的执行面：
// 于是总览页 / 服务矩阵 / 日志 / 白名单重启立刻可用——装配不是另起一套，是给观测层喂数据。
//
// 两条纪律：
//   - **不覆盖用户已有条目**：同 id 合并（我们这条胜出），其它条目原样保留、顺序不变；
//   - 清单写入复用 internal/manifest 的 Store（校验 + 原子写 + .bak），不另写一份文件格式。

// registerManifest 把这次装好（且有 service 块）的组件登记进服务清单。
func (r *runner) registerManifest() {
	path := r.manifestPath()
	if path == "" {
		r.warnf("没有可写的服务清单路径（config.json 里 servicesPath 为空且拿不到默认目录）：跳过登记")
		return
	}
	r.res.Manifest = path

	entries, err := r.manifestEntries()
	if err != nil {
		r.warnf("服务清单条目构造失败：%v", err)
		return
	}
	if len(entries) == 0 {
		return
	}

	existing, err := r.readManifest(path)
	if err != nil {
		// 读不出来就不写：用户的清单可能是手写的，宁可少登记一次也不覆盖看不懂的文件。
		r.warnf("服务清单读不出来（%s）：这次不登记，免得覆盖手写内容（%v）", path, err)
		return
	}

	merged := mergeServices(existing, entries)
	if r.opt.DryRun {
		r.printf("服务清单：将登记 %s → %s（现有 %d 条，结果 %d 条）\n", entryIDs(entries), path, len(existing), len(merged))
		return
	}
	body, err := json.Marshal(map[string]any{"services": merged})
	if err != nil {
		r.warnf("服务清单序列化失败：%v", err)
		return
	}
	store := manifest.Store{Path: path}
	res, err := store.Write(body)
	if err != nil {
		r.warnf("服务清单写入失败（%s）：%v", path, err)
		return
	}
	r.printf("服务清单已更新：%s（%d 条，其中本次登记 %d 条；其它条目原样保留）\n", res.Path, res.Count, len(entries))
}

// manifestPath 是生效的服务清单路径：先看命令行/注入，再按 settings 的默认口径算。
func (r *runner) manifestPath() string {
	if p := strings.TrimSpace(r.opt.ManifestPath); p != "" {
		return p
	}
	cfg, err := settings.Load("")
	if err != nil {
		return ""
	}
	if p := strings.TrimSpace(cfg.ServicesPath); p != "" {
		return p
	}
	// settings 的默认路径按 $HOME 算；装配可能用注入的 HOME（测试/容器），这里跟着走。
	if r.home != "" {
		return homeManifestPath(r.home)
	}
	return cfg.ManifestPath()
}

func homeManifestPath(home string) string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return xdg + "/ai-station/services.json"
	}
	return home + "/.config/ai-station/services.json"
}

// readManifest 读已有清单；文件不存在就是空的。
func (r *runner) readManifest(path string) ([]manifest.Service, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return manifest.Parse(b)
}

// manifestEntries 把「这次验收通过的组件」翻成清单条目。
//
// 只登记有 service 块的组件：知识库（kind=paths，零服务）不是服务，硬塞进清单会让
// 总览页多一条永远「端口无应答」的噪声。这一点在 PR 报告里单列。
func (r *runner) manifestEntries() ([]manifest.Service, error) {
	done := map[string]bool{}
	for _, it := range r.res.Components {
		if it.Status == "已安装" || it.Status == "已在位" {
			done[it.ID] = true
		}
	}
	var out []manifest.Service
	for _, step := range r.plan.Steps {
		if !done[step.ID] {
			continue
		}
		recipe := r.set.Recipes[step.ID]
		if recipe.Service == nil || recipe.Service.Manager == stack.ServiceNone {
			continue
		}
		kind := "user"
		if recipe.Service.Manager == stack.ServiceSystemdSystem {
			kind = "system"
		}
		svc := manifest.Service{
			ID:    recipe.ID,
			Kind:  kind,
			Unit:  recipe.Service.UnitName(),
			Ports: manifest.PortsFromInts(limitInts(recipe.Ports, manifest.MaxPorts)),
			Desc:  truncateRunes(recipe.Title, manifest.MaxDescLen),
			Probe: probeOf(recipe.Verify),
		}
		out = append(out, svc)
	}
	return out, nil
}

// probeOf 从验收判据里挑一条能当探针的（http 优先，其次 tcp）。
//
// 这样面板上的「探活」与装配时的验收是同一个判据，不会出现「装的时候绿、面板上红」。
func probeOf(checks []stack.Check) *manifest.Probe {
	for _, c := range checks {
		if c.Kind == "http" {
			p := &manifest.Probe{Type: "http", URL: c.URL}
			if c.ExpectStatus > 0 || c.BodyContains != "" {
				p.Expect = &manifest.Expect{
					Status:       c.ExpectStatus,
					BodyContains: truncateRunes(c.BodyContains, manifest.MaxBodyContains),
				}
			}
			return p
		}
	}
	for _, c := range checks {
		if c.Kind == "tcp" {
			return &manifest.Probe{Type: "tcp", HostPort: fmt.Sprintf("127.0.0.1:%d", c.Port)}
		}
	}
	return nil
}

// mergeServices 同 id 合并（新的胜出），其它条目原样保留、顺序不变，新条目追加在后面。
func mergeServices(existing, add []manifest.Service) []manifest.Service {
	out := make([]manifest.Service, 0, len(existing)+len(add))
	byID := map[string]manifest.Service{}
	for _, s := range add {
		byID[s.ID] = s
	}
	used := map[string]bool{}
	for _, s := range existing {
		if repl, ok := byID[s.ID]; ok {
			out = append(out, repl)
			used[s.ID] = true
			continue
		}
		out = append(out, s)
	}
	for _, s := range add {
		if used[s.ID] {
			continue
		}
		out = append(out, s)
		used[s.ID] = true
	}
	return out
}

func entryIDs(list []manifest.Service) string {
	ids := make([]string, 0, len(list))
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, "、")
}

func limitInts(list []int, max int) []int {
	if len(list) <= max {
		return list
	}
	return list[:max]
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
