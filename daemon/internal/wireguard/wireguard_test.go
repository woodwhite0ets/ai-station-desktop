package wireguard

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// 样例里第一行的第一列就是私钥，解析后必须彻底消失。
const sampleDump = "PRIVATEKEYSHOULDNEVERLEAK=\tPUBKEYIFACE=\t51820\toff\n" +
	"PEERPUB1=\t(none)\t203.0.113.9:63879\t10.0.0.3/32\t1700000000\t102400\t512000\t25\n" +
	"PEERPUB2=\t(none)\t(none)\t10.0.0.4/32,fd00::4/128\t0\t0\t0\toff\n"

func TestParseDumpFields(t *testing.T) {
	now := time.Unix(1700000120, 0)
	st := ParseDump("wg0", sampleDump, map[string]string{"PEERPUB1=": "ipad"}, now)

	if st.Interface != "wg0" || st.ListenPort != 51820 {
		t.Fatalf("接口信息错误: %+v", st)
	}
	if len(st.Peers) != 2 {
		t.Fatalf("对端数=%d，期望 2", len(st.Peers))
	}
	p := st.Peers[0]
	if p.Name != "ipad" {
		t.Fatalf("名字映射失败: %q", p.Name)
	}
	if p.AllowedIP != "10.0.0.3/32" {
		t.Fatalf("allowedIp 错误: %q", p.AllowedIP)
	}
	if p.Endpoint != "203.0.113.9:63879" {
		t.Fatalf("endpoint 错误: %q", p.Endpoint)
	}
	if p.LatestHandshakeSec != 120 || !p.Online {
		t.Fatalf("握手时间/在线判断错误: %+v", p)
	}
	if p.RxBytes != 102400 || p.TxBytes != 512000 {
		t.Fatalf("流量解析错误: %+v", p)
	}

	// 未握手的对端：名字用公钥短前缀兜底，endpoint 空，离线。
	off := st.Peers[1]
	if off.Online || off.LatestHandshakeSec != 0 || off.Endpoint != "" {
		t.Fatalf("离线对端解析错误: %+v", off)
	}
	if !strings.HasPrefix(off.Name, "peer-") {
		t.Fatalf("兜底名字错误: %q", off.Name)
	}
}

func TestParseDumpNeverLeaksPrivateKey(t *testing.T) {
	st := ParseDump("wg0", sampleDump, nil, time.Unix(1700000120, 0))
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "PRIVATEKEYSHOULDNEVERLEAK") {
		t.Fatalf("响应体泄漏了私钥: %s", b)
	}
	if strings.Contains(strings.ToLower(string(b)), "private") {
		t.Fatalf("响应体出现 private 字段: %s", b)
	}
}

func TestParseDumpDegrades(t *testing.T) {
	if st := ParseDump("wg0", "", nil, time.Now()); len(st.Peers) != 0 || st.Interface != "wg0" {
		t.Fatalf("空输出应返回空 peers: %+v", st)
	}
	// 字段不足的行必须被跳过而不是 panic。
	st := ParseDump("wg0", "a\tb\t51820\toff\nbroken\n", nil, time.Now())
	if len(st.Peers) != 0 {
		t.Fatalf("残缺行不应产生对端: %+v", st.Peers)
	}
}

type fakeDumper struct {
	out []byte
	err error
}

func (f fakeDumper) Dump(iface string) ([]byte, error) { return f.out, f.err }

func TestReaderGet(t *testing.T) {
	r := &Reader{Iface: "wg0", Dumper: fakeDumper{out: []byte(sampleDump)}, Now: func() time.Time { return time.Unix(1700000120, 0) }}
	st := r.Get()
	if !st.Available || st.Reason != "" || len(st.Peers) != 2 {
		t.Fatalf("正常路径失败: %+v", st)
	}

	r.Dumper = fakeDumper{err: errors.New("Operation not permitted")}
	st = r.Get()
	if st.Available || st.Reason == "" || len(st.Peers) != 0 {
		t.Fatalf("无权限时应降级为 available:false + reason: %+v", st)
	}
	if !strings.Contains(st.Reason, "无权读取") {
		t.Fatalf("错误提示不友好: %q", st.Reason)
	}

	r.Dumper = fakeDumper{err: errors.New(`exec: "wg": executable file not found in $PATH`)}
	if st = r.Get(); !strings.Contains(st.Reason, "未安装 wg") {
		t.Fatalf("wg 未安装提示错误: %q", st.Reason)
	}

	r.Dumper = fakeDumper{err: errors.New("Unable to access interface wg0")}
	if st = r.Get(); !strings.Contains(st.Reason, "接口不存在") {
		t.Fatalf("接口缺失提示错误: %q", st.Reason)
	}
}

func TestNamesFromEnv(t *testing.T) {
	names := NamesFromEnv(`{"PUB1=":"ipad","PUB2=":"iphone"}`)
	if names["PUB1="] != "ipad" || len(names) != 2 {
		t.Fatalf("映射解析错误: %+v", names)
	}
	if len(NamesFromEnv("not-json")) != 0 {
		t.Fatal("非法 JSON 应返回空映射")
	}
	if len(NamesFromEnv("  ")) != 0 {
		t.Fatal("空值应返回空映射")
	}
}
