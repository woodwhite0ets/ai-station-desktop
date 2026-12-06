// Windows 本机 AI 工具扫描（Tauri 命令）。
//
// 与 daemon 的 allowlist 保持一致：只探测固定名单 + 固定 --version 参数，
// 前端不能传入任何命令或参数。

use serde::Serialize;
use std::path::PathBuf;
use std::process::Command;
use std::sync::Mutex;
use std::time::{Duration, Instant};

#[cfg(windows)]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

#[derive(Serialize, Clone)]
pub struct ToolInfo {
    pub id: String,
    pub name: String,
    pub category: String,
    pub installed: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub version: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub path: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub note: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub hint: Option<String>,
}

struct Spec {
    id: &'static str,
    name: &'static str,
    category: &'static str,
    cmd: &'static str,
    arg: &'static str,
    hint: &'static str,
}

const ALLOWLIST: &[Spec] = &[
    Spec { id: "claude", name: "Claude Code", category: "agent", cmd: "claude", arg: "--version", hint: "npm i -g @anthropic-ai/claude-code" },
    Spec { id: "codex", name: "Codex CLI", category: "agent", cmd: "codex", arg: "--version", hint: "npm i -g @openai/codex" },
    Spec { id: "gemini", name: "Gemini CLI", category: "agent", cmd: "gemini", arg: "--version", hint: "npm i -g @google/gemini-cli" },
    Spec { id: "opencode", name: "opencode", category: "agent", cmd: "opencode", arg: "--version", hint: "见官方安装说明" },
    Spec { id: "aider", name: "aider", category: "agent", cmd: "aider", arg: "--version", hint: "pipx install aider-chat" },
    Spec { id: "cursor-agent", name: "Cursor Agent", category: "agent", cmd: "cursor-agent", arg: "--version", hint: "见 Cursor 官方文档" },
    Spec { id: "copilot", name: "GitHub Copilot CLI", category: "agent", cmd: "copilot", arg: "--version", hint: "npm i -g @github/copilot" },
    Spec { id: "qwen", name: "Qwen Code", category: "agent", cmd: "qwen", arg: "--version", hint: "npm i -g @qwen-code/qwen-code" },
    Spec { id: "crush", name: "Crush", category: "agent", cmd: "crush", arg: "--version", hint: "见 Charm 官方文档" },
    Spec { id: "node", name: "Node.js", category: "runtime", cmd: "node", arg: "--version", hint: "winget install OpenJS.NodeJS.LTS" },
    Spec { id: "python3", name: "Python 3", category: "runtime", cmd: "python", arg: "--version", hint: "winget install Python.Python.3.12" },
    Spec { id: "uv", name: "uv", category: "runtime", cmd: "uv", arg: "--version", hint: "winget install astral-sh.uv" },
    Spec { id: "docker", name: "Docker", category: "runtime", cmd: "docker", arg: "--version", hint: "安装 Docker Desktop" },
    Spec { id: "ollama", name: "Ollama", category: "localmodel", cmd: "ollama", arg: "--version", hint: "winget install Ollama.Ollama" },
    Spec { id: "git", name: "git", category: "dev", cmd: "git", arg: "--version", hint: "winget install Git.Git" },
    Spec { id: "rg", name: "ripgrep", category: "dev", cmd: "rg", arg: "--version", hint: "winget install BurntSushi.ripgrep.MSVC" },
    Spec { id: "gh", name: "GitHub CLI", category: "dev", cmd: "gh", arg: "--version", hint: "winget install GitHub.cli" },
    Spec { id: "just", name: "just", category: "dev", cmd: "just", arg: "--version", hint: "winget install Casey.Just" },
];

/// 在 PATH 里查找可执行文件（含 .exe/.cmd/.bat/.com）。
fn which(cmd: &str) -> Option<PathBuf> {
    let exts = if cfg!(windows) {
        vec![".exe", ".cmd", ".bat", ".com"]
    } else {
        vec![""]
    };
    let path = std::env::var_os("PATH")?;
    for dir in std::env::split_paths(&path) {
        for ext in &exts {
            let candidate = dir.join(format!("{cmd}{ext}"));
            if candidate.is_file() {
                return Some(candidate);
            }
        }
    }
    None
}

/// 取版本号的第一行；.cmd/.bat 走 cmd /C（CreateProcess 不能直接起批处理）。
fn version_of(path: &PathBuf, arg: &str) -> Option<String> {
    let ext = path
        .extension()
        .and_then(|e| e.to_str())
        .map(|e| e.to_ascii_lowercase());
    let is_script = matches!(ext.as_deref(), Some("cmd") | Some("bat"));

    let mut command = if is_script && cfg!(windows) {
        let mut c = Command::new("cmd");
        c.arg("/C").arg(path.as_os_str()).arg(arg);
        c
    } else {
        let mut c = Command::new(path.as_os_str());
        c.arg(arg);
        c
    };

    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        command.creation_flags(CREATE_NO_WINDOW);
    }

    let output = command.output().ok()?;
    let text = if output.stdout.is_empty() {
        String::from_utf8_lossy(&output.stderr).to_string()
    } else {
        String::from_utf8_lossy(&output.stdout).to_string()
    };
    let first = text.lines().next().unwrap_or("").trim().to_string();
    if first.is_empty() {
        None
    } else {
        Some(first.chars().take(80).collect())
    }
}

// 缓存：Windows 上起一次子进程要几十到几百毫秒，19 个串起来就是秒级；
// 扫描结果放 60 秒缓存，并且并行探测。
static CACHE: Mutex<Option<(Instant, Vec<ToolInfo>)>> = Mutex::new(None);
const CACHE_TTL: Duration = Duration::from_secs(60);

fn scan_blocking() -> Vec<ToolInfo> {
    let mut out: Vec<Option<ToolInfo>> = vec![None; ALLOWLIST.len()];
    std::thread::scope(|scope| {
        for (slot, spec) in out.iter_mut().zip(ALLOWLIST.iter()) {
            scope.spawn(move || {
                let path = which(spec.cmd);
                let (installed, version, note) = match &path {
                    Some(p) => match version_of(p, spec.arg) {
                        Some(v) => (true, Some(v), None),
                        None => (true, None, Some("已安装，版本读取失败".to_string())),
                    },
                    None => (false, None, None),
                };
                *slot = Some(ToolInfo {
                    id: spec.id.to_string(),
                    name: spec.name.to_string(),
                    category: spec.category.to_string(),
                    installed,
                    version,
                    path: path.map(|p| p.display().to_string()),
                    note,
                    hint: if installed { None } else { Some(spec.hint.to_string()) },
                });
            });
        }
    });
    out.into_iter().flatten().collect()
}

#[tauri::command]
pub async fn scan_tools(force: Option<bool>) -> Result<Vec<ToolInfo>, String> {
    let force = force.unwrap_or(false);
    if !force {
        if let Ok(guard) = CACHE.lock() {
            if let Some((at, cached)) = guard.as_ref() {
                if at.elapsed() < CACHE_TTL {
                    return Ok(cached.clone());
                }
            }
        }
    }
    // 放到阻塞线程池：命令本身异步返回，不占住 IPC / UI
    let rows = tauri::async_runtime::spawn_blocking(scan_blocking)
        .await
        .map_err(|e| e.to_string())?;
    if let Ok(mut guard) = CACHE.lock() {
        *guard = Some((Instant::now(), rows.clone()));
    }
    Ok(rows)
}
