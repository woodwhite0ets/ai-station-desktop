import { useEffect, useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { PageHead, Panel } from "../components/Panel";
import { StatusDot, type DotState } from "../components/StatusDot";
import {
  loadSettings,
  saveSettings,
  StationClient,
  type Settings,
} from "../api/client";
import { explainFailure, type Guidance } from "../api/failures";
import { ManifestEditor } from "../components/ManifestEditor";
import { getAutostart, isTauri, setAutostart } from "../lib/tauri";
import {
  activeStationId,
  ensureCurrentStation,
  loadStations,
  saveStations,
  switchStation,
  type Station,
} from "../lib/stations";

export function SettingsPage({
  mode,
  stationError,
  onSaved,
  onRerunSetup,
  onManifestSaved,
  onManifestDirty,
}: {
  mode: "live" | "mock" | "local";
  stationError: string | null;
  onSaved: () => void;
  onRerunSetup: () => void;
  onManifestSaved: () => void;
  /** 有未保存的服务清单修改时通知外层，切页要先确认 */
  onManifestDirty: (dirty: boolean) => void;
}) {
  const [form, setForm] = useState<Settings>(loadSettings());
  const [test, setTest] = useState<{
    state: DotState;
    guidance?: Guidance;
    message: string;
  } | null>(null);
  const [testing, setTesting] = useState(false);
  const [autostart, setAutostartState] = useState(false);
  const [stations, setStations] = useState<Station[]>([]);
  const [activeId, setActiveId] = useState<string | null>(null);
  const [newName, setNewName] = useState("");

  useEffect(() => {
    setForm(loadSettings());
    setStations(ensureCurrentStation());
    setActiveId(activeStationId());
    if (isTauri)
      void getAutostart()
        .then(setAutostartState)
        .catch(() => setAutostartState(false));
  }, []);

  const addStation = () => {
    const s = loadSettings();
    const station: Station = {
      id: `st-${Date.now()}`,
      name:
        newName.trim() ||
        (s.baseUrl ? new URL(s.baseUrl).hostname : "新工作站"),
      baseUrl: s.baseUrl,
      token: s.token,
    };
    const next = [...loadStations(), station];
    saveStations(next);
    setStations(next);
    setNewName("");
  };

  const removeStation = (id: string) => {
    const next = loadStations().filter((st) => st.id !== id);
    saveStations(next);
    setStations(next);
  };

  const useStation = (station: Station) => {
    switchStation(station);
    setActiveId(station.id);
    setForm(loadSettings());
    onSaved();
  };

  const save = () => {
    saveSettings({
      baseUrl: form.baseUrl.trim(),
      token: form.token.trim(),
      forceMock: form.forceMock,
      localOnly: form.localOnly,
    });
    onSaved();
  };

  const runTest = async () => {
    setTesting(true);
    try {
      const health = await new StationClient({
        ...form,
        forceMock: false,
      }).health();
      setTest({
        state: "ok",
        message: `连通 · ${health.hostname} · v${health.version}`,
      });
    } catch (err) {
      const g = explainFailure(err, {
        baseUrl: form.baseUrl.trim(),
        pageProtocol:
          typeof window !== "undefined" ? window.location.protocol : undefined,
      });
      setTest({ state: "fail", message: g.title, guidance: g });
    } finally {
      setTesting(false);
    }
  };

  return (
    <div className="space-y-4">
      <PageHead
        index="05"
        kicker="SETTINGS"
        title="连接与偏好"
        lead="工作站地址和令牌只存在本机；地址不写进源码，令牌不下发到界面以外的任何地方。"
      />

      <div className="max-w-[780px] space-y-4">
        <Panel index="01" title="连接" unit="DAEMON">
          {isTauri && !form.baseUrl.trim() ? (
            <p className="mb-3 border border-warn/40 bg-warn-dim px-3 py-2 text-[12px] leading-relaxed text-warn">
              安装版必须填工作站地址（页面 origin 是{" "}
              <span className="mono">tauri://localhost</span>，没有同源接口）。
              例：<span className="mono">https://station.你的域名</span> 或{" "}
              <span className="mono">http://内网IP:端口</span>。
            </p>
          ) : null}
          <div className="space-y-3">
            <Field label="工作站地址（仅 Tauri 外壳 / 跨机直连时需要）">
              <input
                className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-line-3"
                value={form.baseUrl}
                onChange={(e) =>
                  setForm((f) => ({ ...f, baseUrl: e.target.value }))
                }
                placeholder="留空 = 同源 /api（推荐：本机 dev 走 vite 代理，部署走 nginx 反代）"
                spellCheck={false}
              />
            </Field>
            <Field label="Bearer Token（daemon 设置 AI_STATION_TOKEN 时必填）">
              <input
                type="password"
                className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-line-3"
                value={form.token}
                onChange={(e) =>
                  setForm((f) => ({ ...f, token: e.target.value }))
                }
                placeholder="留空则只能由 daemon 本机回环访问"
                spellCheck={false}
              />
            </Field>
            <label className="flex items-center gap-2 pt-1 text-[12.5px] text-muted">
              <input
                type="checkbox"
                checked={form.localOnly}
                onChange={(e) =>
                  setForm((f) => ({ ...f, localOnly: e.target.checked }))
                }
                className="h-3.5 w-3.5 accent-[#a9bcc3]"
              />
              只在本机当启动台用（不连工作站，也不显示任何样例指标）
            </label>
            <label className="flex items-center gap-2 text-[12.5px] text-muted">
              <input
                type="checkbox"
                checked={form.forceMock}
                onChange={(e) =>
                  setForm((f) => ({ ...f, forceMock: e.target.checked }))
                }
                className="h-3.5 w-3.5 accent-[#a9bcc3]"
              />
              强制离线预览（用样例数据看界面长什么样）
            </label>

            <div className="flex flex-wrap items-center gap-2 border-t border-line pt-3">
              <button
                className="cut bg-accent px-3.5 py-1.5 text-[12.5px] text-ground hover:bg-white"
                onClick={save}
              >
                保存并重连
              </button>
              <button
                className="cut border border-line-2 px-3.5 py-1.5 text-[12.5px] text-muted hover:border-line-3 hover:text-ink"
                onClick={onRerunSetup}
                title="重新走一遍连接 → 生成入口 → 完成的流程"
              >
                重新运行向导
              </button>
              <button
                className="cut border border-line-2 px-3.5 py-1.5 text-[12.5px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-50"
                onClick={runTest}
                disabled={testing}
              >
                {testing ? "测试中…" : "测试连接"}
              </button>
              {test ? (
                <span className="flex items-center gap-1.5">
                  <StatusDot state={test.state} />
                  <span
                    className={`mono text-[11px] ${test.state === "ok" ? "text-ok" : "text-err"}`}
                  >
                    {test.message}
                  </span>
                </span>
              ) : null}
            </div>

            {test?.guidance ? (
              <div className="border border-err/40 bg-err-dim px-3 py-2.5">
                <ul className="space-y-1">
                  {test.guidance.hints.map((h) => (
                    <li
                      key={h}
                      className="mono text-[10.5px] leading-relaxed text-muted"
                    >
                      · {h}
                    </li>
                  ))}
                </ul>
                {test.guidance.command ? (
                  <code className="mono mt-2 block overflow-x-auto border border-line bg-ground px-2 py-1 text-[10px] text-accent">
                    {test.guidance.command}
                  </code>
                ) : null}
              </div>
            ) : null}
          </div>
        </Panel>

        <Panel index="02" title="客户端" unit="CLIENT">
          <div className="space-y-3">
            <label className="flex items-start gap-2 text-[12.5px] text-muted">
              <input
                type="checkbox"
                checked={autostart}
                disabled={!isTauri}
                onChange={async (e) => {
                  const next = e.target.checked;
                  try {
                    setAutostartState(await setAutostart(next));
                  } catch {
                    setAutostartState(!next);
                  }
                }}
                className="mt-0.5 h-3.5 w-3.5 accent-[#a9bcc3]"
              />
              <span>
                开机自动启动
                <span className="meta mt-0.5 block text-[10px]">
                  {isTauri
                    ? "登录后静默常驻托盘，持续探活与通知"
                    : "浏览器预览不支持；安装版可用"}
                </span>
              </span>
            </label>
            <p className="meta border-t border-line pt-3 leading-relaxed">
              关闭窗口 = 收进托盘（进程继续探活）；托盘右键可「打开主窗口 /
              立即自检 / 退出」。
            </p>
          </div>

          <div className="mt-4 border-t border-line pt-4">
            <p className="meta mb-2 flex items-center justify-between">
              <span>多工作站</span>
              <span className="text-line-3">{stations.length} 台</span>
            </p>
            <ul className="space-y-1.5">
              {stations.map((st) => {
                const act = st.id === activeId;
                return (
                  <li
                    key={st.id}
                    className={`flex items-center gap-2 border px-2.5 py-2 ${
                      act ? "border-ok-line bg-ok-dim/40" : "border-line"
                    }`}
                  >
                    <StatusDot state={act ? "ok" : "skip"} pulse={act} />
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-[12.5px] text-ink">
                        {st.name}
                      </p>
                      <p className="mono truncate text-[10px] text-faint">
                        {st.baseUrl || "同源 /api"}
                      </p>
                    </div>
                    {act ? (
                      <span className="mono text-[10px] text-ok">当前</span>
                    ) : (
                      <button
                        className="cut border border-line-2 px-2 py-0.5 text-[11px] text-muted hover:border-line-3 hover:text-ink"
                        onClick={() => useStation(st)}
                      >
                        切换
                      </button>
                    )}
                    <button
                      className="text-faint hover:text-err disabled:opacity-30"
                      title={act ? "当前工作站不可删除" : "删除"}
                      disabled={act}
                      onClick={() => removeStation(st.id)}
                    >
                      <Trash2 size={12} />
                    </button>
                  </li>
                );
              })}
              {stations.length === 0 ? (
                <li className="hatch px-2.5 py-6 text-center text-[12px] text-faint">
                  还没有保存过工作站
                </li>
              ) : null}
            </ul>
            <div className="mt-3 flex items-center gap-2 border-t border-line pt-3">
              <input
                value={newName}
                onChange={(e) => setNewName(e.target.value)}
                placeholder="给当前地址起个名字（如 家里服务器）"
                className="min-w-0 flex-1 border border-line bg-ground px-2 py-1.5 text-[12px] text-ink outline-none focus:border-line-3"
              />
              <button
                className="cut flex items-center gap-1 border border-line-2 px-2.5 py-1 text-[12px] text-muted hover:border-line-3 hover:text-ink"
                onClick={addStation}
              >
                <Plus size={11} /> 存为工作站
              </button>
            </div>
          </div>
        </Panel>
      </div>

      {/* 服务清单：表单比上面两块宽（每条 6 个字段 + 探针），单独给一栅格 */}
      <div className="max-w-[1080px]">
        <ManifestEditor
          mode={mode}
          stationError={stationError}
          onSaved={onManifestSaved}
          onDirtyChange={onManifestDirty}
        />
      </div>
    </div>
  );
}

function Field({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}) {
  return (
    <label className="block">
      <span className="meta mb-1 block">{label}</span>
      {children}
    </label>
  );
}
