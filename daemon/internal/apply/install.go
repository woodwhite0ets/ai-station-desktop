package apply

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"ai-station-desktop/daemon/internal/fsutil"
	"ai-station-desktop/daemon/internal/stack"
)

// install 把配方的 install[] 翻成可执行的步骤并执行。
//
// 一条铁律：**这里的 argv 全部是常量拼接**（包名、容器名来自配方文件，配方是数据），
// 没有任何字符串来自命令行或 HTTP；installer 是枚举，不是脚本。
func (r *runner) install(ctx context.Context, recipe *stack.Recipe) error {
	steps, manuals, err := r.installSteps(recipe)
	if err != nil {
		return err
	}
	for _, m := range manuals {
		r.res.Manual = append(r.res.Manual, recipe.ID+"："+m)
	}
	if len(steps) == 0 {
		if len(manuals) > 0 {
			r.printf("  install: 人工（%s）——本次不执行\n", strings.Join(manuals, "；"))
			return nil
		}
		return errors.New("配方里没有任何安装步骤")
	}
	return r.runSteps(ctx, recipe.ID+"/install", steps)
}

// installSteps 只算「要做什么」，不碰系统：dry-run 与真跑共用这一份。
func (r *runner) installSteps(recipe *stack.Recipe) ([]step, []string, error) {
	var steps []step
	var manuals []string
	for i, is := range recipe.Install {
		switch is.Installer {
		case stack.InstallerManual:
			manuals = append(manuals, manualText(is))
		case stack.InstallerPackage:
			st, err := r.packageStep(recipe, is)
			if err != nil {
				return nil, nil, err
			}
			steps = append(steps, st)
		case stack.InstallerReleaseBinary:
			st, err := r.releaseStep(recipe, is)
			if err != nil {
				return nil, nil, err
			}
			steps = append(steps, st)
		case stack.InstallerDockerImage:
			st, err := r.dockerStep(recipe, is)
			if err != nil {
				return nil, nil, err
			}
			steps = append(steps, st)
		case stack.InstallerPaths:
			steps = append(steps, r.pathsStep(recipe, is))
		default:
			// 加载阶段已经拒绝过未知 installer；这里再挡一道，不让新枚举偷偷变成执行能力。
			return nil, nil, fmt.Errorf("install[%d]：不认识的 installer %s", i, is.Installer)
		}
	}
	return steps, manuals, nil
}

func manualText(is stack.Step) string {
	switch {
	case is.Why != "" && is.Doc != "":
		return is.Why + "（出处 " + is.Doc + "）"
	case is.Why != "":
		return is.Why
	default:
		return is.Doc
	}
}

// ---------- package ----------

// packageStep 走发行版包管理器。缺该发行版的包名就报「本发行版无此包」，
// 不猜、不退化成 pip/npm 之类（那会绕开「配方里只有枚举」的边界）。
func (r *runner) packageStep(recipe *stack.Recipe, is stack.Step) (step, error) {
	id, like := osRelease()
	var argv []string
	pkg := ""
	switch {
	case id == "ubuntu" || id == "debian" || like == "debian" || contains(strings.Fields(like), "ubuntu") || contains(strings.Fields(like), "debian"):
		pkg = is.Apt
		argv = []string{"apt-get", "install", "-y", pkg}
	case id == "fedora" || id == "rhel" || id == "centos" || contains(strings.Fields(like), "fedora") || contains(strings.Fields(like), "rhel"):
		pkg = is.Dnf
		argv = []string{"dnf", "install", "-y", pkg}
	case id == "arch" || id == "manjaro" || contains(strings.Fields(like), "arch"):
		pkg = is.Pacman
		argv = []string{"pacman", "-S", "--noconfirm", pkg}
	default:
		return step{}, fmt.Errorf("本发行版无此包：%s 没有为 %q 写包名", recipe.ID, id)
	}
	if strings.TrimSpace(pkg) == "" {
		return step{}, fmt.Errorf("本发行版无此包：%s 的 install 没给本发行版（%s）的包名", recipe.ID, id)
	}
	argv = r.maybePrivileged(recipe, argv)
	return step{
		Title: "装发行版包 " + pkg,
		Argv:  argv,
		Show:  "包管理器只在配方给了本发行版的包名时才跑；缺包名直接报错，不猜 distro 之外的来源。",
	}, nil
}

// maybePrivileged 是「root 只按需拿」的唯一入口：只有 requiresRoot 的组件才加 sudo -n --。
//
// daemon 自己从不提权（契约 §4.3）：已经是 root 就不加前缀；不是 root 就用
// `sudo -n`（拿不到就失败并让用户看到原因，而不是挂在那里等密码）。
func (r *runner) maybePrivileged(recipe *stack.Recipe, argv []string) []string {
	if !recipe.RequiresRoot || os.Geteuid() == 0 {
		return argv
	}
	out := make([]string, 0, len(argv)+3)
	out = append(out, "sudo", "-n", "--")
	return append(out, argv...)
}

func osRelease() (id, like string) {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "ID="):
			id = strings.Trim(strings.TrimPrefix(line, "ID="), `"'`)
		case strings.HasPrefix(line, "ID_LIKE="):
			like = strings.Trim(strings.TrimPrefix(line, "ID_LIKE="), `"'`)
		}
	}
	return id, like
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ---------- release-binary ----------

// releaseStep 从 GitHub Release 取资产：下载（超时/重试/file:// 兜底）→ 可选 sha256
// 校验 → 解包（bin 直接落位，tar.gz 剥顶层目录）→ 建 link 符号链接。
func (r *runner) releaseStep(recipe *stack.Recipe, is stack.Step) (step, error) {
	if is.Format == "tar.zst" || is.Format == "tar.xz" {
		// 零依赖是硬线（go.mod 不许有第三方库），标准库也没有 zstd/xz。
		// 与其调外部 tar（那等于把「能不能装」交给目标机器上有没有 zstd/xz），
		// 不如明确拒绝——配方改用 tar.gz 或 bin 即可。
		return step{}, fmt.Errorf("%s 的 release-binary 用了 %s：本版零依赖只支持 bin / tar.gz（标准库没有 zstd/xz，不调外部 tar）", recipe.ID, is.Format)
	}
	arch := is.ArchMap[runtime.GOARCH]
	if arch == "" {
		return step{}, fmt.Errorf("%s：archMap 没覆盖本机架构 %s", recipe.ID, runtime.GOARCH)
	}
	asset := strings.ReplaceAll(is.Asset, "{arch}", arch)
	base := "https://github.com/" + is.Repo + "/releases/latest/download/"
	url := base + asset

	link := ""
	if strings.TrimSpace(is.Link) != "" {
		link = r.det.Expand(is.Link)
		if !stack.IsAbsOrHomePath(is.Link) {
			return step{}, fmt.Errorf("%s：link 必须是绝对路径或 ~/ 开头：%s", recipe.ID, is.Link)
		}
	}
	extractTo := ""
	if strings.TrimSpace(is.ExtractTo) != "" {
		extractTo = r.det.Expand(is.ExtractTo)
		if !stack.IsAbsOrHomePath(is.ExtractTo) {
			return step{}, fmt.Errorf("%s：extractTo 必须是绝对路径或 ~/ 开头：%s", recipe.ID, is.ExtractTo)
		}
	}

	writes := []string{}
	if link != "" {
		writes = append(writes, link)
	}
	if extractTo != "" {
		writes = append(writes, extractTo+"（解包目录）")
	}
	show := "下载 " + url
	if is.SHA256Asset != "" {
		show += "\n校验 sha256（" + base + is.SHA256Asset + "）"
	}
	switch is.Format {
	case "tar.gz":
		show += "\n解包到 " + extractTo + "（若包内只有一个顶层目录，剥掉它）"
	default:
		show += "\n落盘到 " + link + "（可执行位 0755）"
	}

	return step{
		Title:  "取发行版二进制 " + is.Repo + " ← " + asset,
		Do:     func(ctx context.Context) error { return r.releaseInstall(ctx, recipe, is, asset, url, link, extractTo) },
		Writes: writes,
		Show:   show,
	}, nil
}

func (r *runner) releaseInstall(ctx context.Context, recipe *stack.Recipe, is stack.Step, asset, url, link, extractTo string) error {
	body, err := r.fetch(ctx, url)
	if err != nil {
		return fmt.Errorf("下载失败：%w", err)
	}
	if is.SHA256Asset != "" {
		sumURL := "https://github.com/" + is.Repo + "/releases/latest/download/" + is.SHA256Asset
		sums, err := r.fetch(ctx, sumURL)
		if err != nil {
			return fmt.Errorf("取校验和失败：%w", err)
		}
		want, err := findSHA256(string(sums), asset)
		if err != nil {
			return err
		}
		got := sha256.Sum256(body)
		if hex.EncodeToString(got[:]) != want {
			return fmt.Errorf("%s 的 sha256 对不上：期望 %s，实际 %x", asset, want, got)
		}
	}
	switch is.Format {
	case "bin":
		if link == "" {
			return fmt.Errorf("%s 的 format=bin 必须给 link（装出来的文件就是服务要跑的那个）", recipe.ID)
		}
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		return fsutil.WriteAtomically(link, body, 0o755)
	case "tar.gz":
		if extractTo == "" {
			return fmt.Errorf("%s 的 format=tar.gz 必须给 extractTo", recipe.ID)
		}
		if err := os.MkdirAll(extractTo, 0o755); err != nil {
			return err
		}
		if err := extractTarGz(body, extractTo); err != nil {
			return err
		}
		if link == "" {
			return nil
		}
		target, err := findInstalledBinary(extractTo, filepath.Base(link))
		if err != nil {
			return err
		}
		return linkTo(link, target)
	default:
		return fmt.Errorf("不支持的 format：%s", is.Format)
	}
}

// findSHA256 从 sha256sum 格式的文本里找某个资产的摘要（大小写不敏感的文件名比较）。
func findSHA256(sums, asset string) (string, error) {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[len(fields)-1], "*")
		if name == asset {
			if len(fields[0]) != 64 {
				return "", fmt.Errorf("校验和格式不对：%s", line)
			}
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("校验和文件里没有 %s 这一行", asset)
}

// extractTarGz 解 gzip tar 到 dest。若所有条目同属一个顶层目录，剥掉它
// （orca 的 server tarball 就是 orca-server-<ver>-linux-x64/ 一层包全部）。
func extractTarGz(body []byte, dest string) error {
	names, err := tarNames(body)
	if err != nil {
		return err
	}
	strip := ""
	if len(names) > 0 {
		first := strings.SplitN(names[0], "/", 2)[0]
		strip = first
		for _, n := range names {
			if strings.SplitN(n, "/", 2)[0] != first {
				strip = ""
				break
			}
		}
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("不是合法的 tar.gz：%w", err)
	}
	defer func() { _ = zr.Close() }()
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("解包失败：%w", err)
		}
		name := hdr.Name
		if strip != "" {
			if name == strip || name == strip+"/" {
				continue
			}
			rest, ok := strings.CutPrefix(name, strip+"/")
			if !ok {
				continue
			}
			name = rest
		}
		if name == "" {
			continue
		}
		clean := filepath.Clean(name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return fmt.Errorf("包里有一个会跑到目录外的路径：%s", hdr.Name)
		}
		target := filepath.Join(dest, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o644
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if err := fsutil.WriteAtomically(target, data, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// 只允许包内相对链接：绝对链接会把「装在自己目录里」变成任意路径写入。
			if filepath.IsAbs(hdr.Linkname) || strings.HasPrefix(hdr.Linkname, "..") {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(target), 0o755)
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		default:
			// 设备节点 / FIFO 之类：解包不创建它们（不替上游在用户机器上造特殊文件）。
		}
	}
}

func tarNames(body []byte) ([]string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("不是合法的 tar.gz：%w", err)
	}
	defer func() { _ = zr.Close() }()
	tr := tar.NewReader(zr)
	var names []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return names, nil
		}
		if err != nil {
			return nil, fmt.Errorf("解包失败：%w", err)
		}
		names = append(names, hdr.Name)
	}
}

// findInstalledBinary 在装好的目录里找可执行文件：优先 <dir>/bin/<name>（orca 的布局），
// 找不到再按深度有限地搜同名文件。找不到就报错——绝不「装完了但不知道跑哪个」。
func findInstalledBinary(dir, name string) (string, error) {
	candidate := filepath.Join(dir, "bin", name)
	if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
		return candidate, nil
	}
	var found []string
	var walk func(p string, depth int)
	walk = func(p string, depth int) {
		if depth > 3 {
			return
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return
		}
		for _, e := range entries {
			full := filepath.Join(p, e.Name())
			if e.IsDir() {
				walk(full, depth+1)
				continue
			}
			if e.Name() == name {
				found = append(found, full)
			}
		}
	}
	walk(dir, 0)
	sort.Strings(found)
	if len(found) == 0 {
		return "", fmt.Errorf("解包后找不到可执行文件 %s（在 %s 下）", name, dir)
	}
	return found[0], nil
}

// linkTo 建符号链接（幂等）：已有同名符号链接就替换；已有普通文件就报错（不覆盖用户文件）。
func linkTo(link, target string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	if st, err := os.Lstat(link); err == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("%s 已存在且不是符号链接：不覆盖（先自己确认它是什么）", link)
		}
		if cur, err := os.Readlink(link); err == nil && cur == target {
			return nil
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	}
	return os.Symlink(target, link)
}

// ---------- docker ----------

func (r *runner) dockerStep(recipe *stack.Recipe, is stack.Step) (step, error) {
	if _, err := r.det.LookPath("docker"); err != nil {
		return step{}, fmt.Errorf("本机没有 docker：%s 需要单容器但装配不替用户装 docker（契约 §2.3）", recipe.ID)
	}
	argv := []string{"docker", "run", "-d", "--name", is.Container}
	if is.Restart != "" {
		argv = append(argv, "--restart", is.Restart)
	}
	for _, p := range is.Ports {
		argv = append(argv, "-p", p)
	}
	for _, v := range is.Volumes {
		argv = append(argv, "-v", v)
	}
	argv = append(argv, is.Image)
	argv = r.maybePrivileged(recipe, argv)
	return step{
		Title: "起容器 " + is.Container + "（" + is.Image + "）",
		Argv:  argv,
		Show:  "docker-image 只在 kind=docker 的组件上用；没有 docker 就是前提缺失，装配不会替用户装 docker。",
	}, nil
}

// ---------- paths + templates ----------

// pathsStep 建目录并放模板：知识库（kind=paths）就靠这一步。
func (r *runner) pathsStep(recipe *stack.Recipe, is stack.Step) step {
	dirs := make([]string, 0, len(is.Paths))
	for _, p := range is.Paths {
		dirs = append(dirs, r.det.Expand(p))
	}
	writes := append([]string{}, dirs...)
	for _, t := range recipe.Templates {
		writes = append(writes, filepath.Join(dirs[0], t.To))
	}
	show := "建目录 " + strings.Join(is.Paths, "、")
	for _, t := range recipe.Templates {
		show += "\n从二进制内置模板 " + t.From + " 写入 " + filepath.Join(dirs[0], t.To) + "（已存在则不动）"
	}
	return step{
		Title:  "建目录 " + strings.Join(is.Paths, "、"),
		Do:     func(ctx context.Context) error { return r.materialize(dirs, recipe.Templates) },
		Writes: writes,
		Show:   show,
	}
}

func (r *runner) materialize(dirs []string, templates []stack.Template) error {
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if len(templates) == 0 {
		return nil
	}
	if len(dirs) == 0 {
		return errors.New("templates 需要至少一个 paths 目标目录")
	}
	for _, t := range templates {
		body, err := stack.ReadTemplate(t.From)
		if err != nil {
			return fmt.Errorf("读内置模板 %s 失败：%w", t.From, err)
		}
		target := filepath.Join(dirs[0], t.To)
		if cur, err := os.ReadFile(target); err == nil {
			if bytes.Equal(cur, body) {
				continue // 内容就是模板原样：不用动
			}
			r.warnf("保留已有文件（内容是用户自己的，不覆盖）：%s", target)
			continue
		}
		if err := fsutil.WriteAtomically(target, body, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ---------- 下载 ----------

// fetch 是下载的唯一入口：超时 + 重试 + file:// 兜底（契约 §2.3 的 v0.6.3 口径）。
//
// 为什么不用 curl/wget：干净的 ubuntu:24.04 里未必装了它们；而 Go 的 net/http
// 零依赖、能设超时与重试，也不会把「装不装得成」押在目标机器的工具上。
func (r *runner) fetch(ctx context.Context, url string) ([]byte, error) {
	if r.opt.Fetch != nil {
		return r.opt.Fetch(ctx, url)
	}
	return defaultFetch(ctx, url)
}

var fetchClient = &http.Client{Timeout: 300 * time.Second}

func defaultFetch(ctx context.Context, url string) ([]byte, error) {
	// file:// 兜底：离线环境或镜像里预放的资产可以用 file:// 指过去（契约 §2.3）。
	if path, ok := strings.CutPrefix(url, "file://"); ok {
		return os.ReadFile(path)
	}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := fetchClient.Do(req)
		if err == nil {
			if resp.StatusCode != http.StatusOK {
				_ = resp.Body.Close()
				lastErr = fmt.Errorf("GET %s 返回 %d", url, resp.StatusCode)
			} else {
				body, readErr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if readErr == nil {
					return body, nil
				}
				lastErr = readErr
			}
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(attempt) * 2 * time.Second):
		}
	}
	return nil, fmt.Errorf("重试 3 次仍失败：%w", lastErr)
}

// ---------- 局域网地址 ----------

// detectLAN 取本机局域网地址，用来替换 args 里的 @LAN_ADDRESS@。
//
// 取法（不是审美偏好，是事实）：先看默认路由走哪个网卡（/proc/net/route 的 dest=0），
// 就取那块网卡的私有 IPv4——LAN 客户端要连的是「通向外面的那块网卡」的地址。
// 拿不到默认路由（容器 / 无网环境）再退到「所有私有地址里排序第一个」。
// 一个都没有就用 127.0.0.1 并标记 fallback（契约 §2.1.1：输出里明说「只本机能配对」）。
func (r *runner) detectLAN() (string, bool) {
	if v := strings.TrimSpace(r.opt.LANAddr); v != "" {
		return v, false
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "127.0.0.1", true
	}
	byIface := map[string][]string{}
	var private, all []string
	ifaces, _ := net.Interfaces()
	names := map[string]string{} // index → name
	for _, ifc := range ifaces {
		names[fmt.Sprint(ifc.Index)] = ifc.Name
	}
	_ = names
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() || !ipnet.IP.To4().Equal(ipnet.IP) {
			continue
		}
		if ipnet.IP.IsLinkLocalUnicast() {
			continue
		}
		ip := ipnet.IP.String()
		all = append(all, ip)
		if ipnet.IP.IsPrivate() {
			private = append(private, ip)
		}
		if name := ifaceOf(ipnet.IP); name != "" {
			byIface[name] = append(byIface[name], ip)
		}
	}
	if dev := defaultRouteInterface(); dev != "" {
		if list := byIface[dev]; len(list) > 0 {
			sort.Strings(list)
			for _, ip := range list {
				if net.ParseIP(ip).IsPrivate() {
					return ip, false
				}
			}
			return list[0], false
		}
	}
	sort.Strings(private)
	sort.Strings(all)
	if len(private) > 0 {
		return private[0], false
	}
	if len(all) > 0 {
		return all[0], false
	}
	return "127.0.0.1", true
}

// ifaceOf 找出某个 IP 挂在哪块网卡上。
func ifaceOf(ip net.IP) string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		list, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range list {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.Equal(ip) {
				return ifc.Name
			}
		}
	}
	return ""
}

// defaultRouteInterface 读 /proc/net/route 找默认路由的网卡名（读不到就返回空）。
//
// /proc/net/route 的格式：Iface Destination Gateway Flags RefCnt Use Metric Mask ...
// Destination 00000000 就是默认路由；多条时取 metric 最小的那条。
func defaultRouteInterface() string {
	b, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	best := ""
	bestMetric := int64(1) << 62
	lines := strings.Split(string(b), "\n")
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[1] != "00000000" {
			continue
		}
		metric, err := strconv.ParseInt(fields[6], 10, 64)
		if err != nil {
			continue
		}
		if metric < bestMetric {
			best, bestMetric = fields[0], metric
		}
	}
	return best
}
