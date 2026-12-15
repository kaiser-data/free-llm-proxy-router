#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

use serde::Serialize;
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::PathBuf;
use std::process::{Child, Command, Stdio};
use std::sync::Mutex;
use tauri::{Manager, State};
use tauri_plugin_opener::OpenerExt;

#[derive(Default)]
struct ProxyProcess(Mutex<Option<Child>>);

#[derive(Serialize)]
struct ProxyStatus {
    running: bool,
    port: Option<u16>,
    configured_keys: Vec<String>,
}

const PROVIDER_KEYS: &[&str] = &[
    "GROQ_API_KEY",
    "GEMINI_API_KEY",
    "OPENROUTER_API_KEY",
    "HF_API_KEY",
    "MISTRAL_API_KEY",
    "CEREBRAS_API_KEY",
    "GITHUB_TOKEN",
    "NVIDIA_API_KEY",
];

fn data_dir() -> Result<PathBuf, String> {
    let home = std::env::var_os("HOME")
        .or_else(|| std::env::var_os("USERPROFILE"))
        .ok_or_else(|| "Could not find your home folder.".to_string())?;
    Ok(PathBuf::from(home).join(".free-llm-proxy-router"))
}

fn env_file() -> Result<PathBuf, String> {
    Ok(data_dir()?.join(".env"))
}

fn configured_keys() -> Result<Vec<String>, String> {
    let mut keys = Vec::new();
    let content = fs::read_to_string(env_file()?).unwrap_or_default();
    let entries: Vec<(&str, &str)> = content
        .lines()
        .filter_map(|line| line.split_once('='))
        .map(|(key, value)| (key.trim(), value.trim().trim_matches(|ch| ch == '"' || ch == '\'')))
        .collect();

    for key in PROVIDER_KEYS {
        let in_env = std::env::var(key).map(|value| !value.trim().is_empty()).unwrap_or(false);
        let in_file = entries.iter().any(|(name, value)| name == key && !value.is_empty());
        if in_env || in_file {
            keys.push((*key).to_string());
        }
    }
    Ok(keys)
}

#[tauri::command]
fn proxy_status(state: State<'_, ProxyProcess>) -> Result<ProxyStatus, String> {
    let mut child = state.0.lock().map_err(|_| "Router state unavailable.".to_string())?;
    let running = match child.as_mut() {
        Some(process) => match process.try_wait() {
            Ok(Some(_)) => {
                *child = None;
                false
            }
            Ok(None) => true,
            Err(error) => return Err(format!("Could not check the router: {error}")),
        },
        None => false,
    };
    let port = if running {
        std::env::var("FREE_LLM_PROXY_PORT").ok().and_then(|value| value.parse().ok())
    } else {
        None
    };
    Ok(ProxyStatus { running, port, configured_keys: configured_keys()? })
}

#[tauri::command]
fn save_provider_key(key: String, value: String) -> Result<(), String> {
    if !PROVIDER_KEYS.contains(&key.as_str()) {
        return Err("Unknown provider.".into());
    }
    let value = value.trim();
    if value.is_empty() || value.contains('\n') || value.contains('\r') {
        return Err("The API key cannot be empty.".into());
    }

    let directory = data_dir()?;
    fs::create_dir_all(&directory).map_err(|error| format!("Could not create the config folder: {error}"))?;
    let path = directory.join(".env");
    let original = fs::read_to_string(&path).unwrap_or_default();
    let mut output = String::new();
    let mut replaced = false;

    for line in original.lines() {
        let name = line.split_once('=').map(|(name, _)| name.trim());
        if name == Some(key.as_str()) {
            if !replaced {
                output.push_str(&format!("{key}=\"{}\"\n", value.replace('"', "\\\"")));
                replaced = true;
            }
        } else {
            output.push_str(line);
            output.push('\n');
        }
    }
    if !replaced {
        if !output.is_empty() && !output.ends_with('\n') { output.push('\n'); }
        output.push_str(&format!("{key}=\"{}\"\n", value.replace('"', "\\\"")));
    }

    let mut file = OpenOptions::new().create(true).write(true).truncate(true).open(&path)
        .map_err(|error| format!("Could not save the key: {error}"))?;
    #[cfg(unix)] {
        use std::os::unix::fs::PermissionsExt;
        file.set_permissions(fs::Permissions::from_mode(0o600))
            .map_err(|error| format!("Could not protect the keys file: {error}"))?;
    }
    file.write_all(output.as_bytes()).map_err(|error| format!("Could not write the key: {error}"))
}

fn find_proxy_binary(app: &tauri::AppHandle) -> Result<PathBuf, String> {
    if let Some(path) = std::env::var_os("FREE_LLM_PROXY_BIN") {
        let path = PathBuf::from(path);
        if path.is_file() { return Ok(path); }
        return Err(format!("The configured binary does not exist: {}", path.display()));
    }

    if let Ok(resource_dir) = app.path().resource_dir() {
        for candidate in [
            resource_dir.join("free-llm-proxy"),
            resource_dir.join("_up_").join("bin/free-llm-proxy"),
            resource_dir.join("bin/free-llm-proxy"),
            resource_dir.join("free-llm-proxy.exe"),
            resource_dir.join("_up_").join("bin/free-llm-proxy.exe"),
        ] {
            if candidate.is_file() { return Ok(candidate); }
        }
    }

    let exe = std::env::current_exe().map_err(|error| format!("Could not locate the application: {error}"))?;
    if let Some(parent) = exe.parent() {
        for name in ["free-llm-proxy", "free-llm-proxy.exe"] {
            let candidate = parent.join(name);
            if candidate.is_file() { return Ok(candidate); }
        }
    }
    #[cfg(debug_assertions)]
    {
        let candidate = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../bin/free-llm-proxy");
        if candidate.is_file() { return Ok(candidate); }
    }
    let name = if cfg!(windows) { "free-llm-proxy.exe" } else { "free-llm-proxy" };
    Ok(PathBuf::from(name))
}

#[tauri::command]
fn start_proxy(app: tauri::AppHandle, port: u16, strategy: String, state: State<'_, ProxyProcess>) -> Result<(), String> {
    if port == 0 { return Err("Choose a port between 1 and 65535.".into()); }
    let allowed = ["adaptive", "performance", "speed", "volume", "balanced", "small", "tiny", "coding", "long_context", "similar", "parallel", "reliable", "economical"];
    if !allowed.contains(&strategy.as_str()) { return Err("Unknown strategy.".into()); }

    let mut slot = state.0.lock().map_err(|_| "Router state unavailable.".to_string())?;
    if let Some(child) = slot.as_mut() {
        if child.try_wait().map_err(|error| format!("Could not check the router: {error}"))?.is_none() {
            return Err("The router is already running.".into());
        }
        *slot = None;
    }

    let binary = find_proxy_binary(&app)?;
    let port_arg = port.to_string();
    let mut command = Command::new(&binary);
    command.args(["--host", "127.0.0.1", "--port", port_arg.as_str(), "--strategy", strategy.as_str()])
        .stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
    let resource_dir = app.path().resource_dir().ok();
    let resource_root = resource_dir.as_ref().and_then(|root| {
        if root.join("configs").is_dir() { Some(root.clone()) }
        else if root.join("_up_/configs").is_dir() { Some(root.join("_up_")) }
        else { None }
    });
    if let Some(parent) = binary.parent() {
        let source_root = parent.parent().filter(|root| root.join("configs").is_dir()).map(PathBuf::from);
        let working_dir = if parent.join("configs").is_dir() {
            Some(parent.to_path_buf())
        } else {
            source_root.or(resource_root)
        };
        if let Some(directory) = working_dir { command.current_dir(directory); }
    }
    let child = command.spawn().map_err(|error| format!("Could not start the proxy ({}): {error}. Build it with make build-proxy.", binary.display()))?;
    *slot = Some(child);
    std::env::set_var("FREE_LLM_PROXY_PORT", port.to_string());
    Ok(())
}

#[tauri::command]
fn stop_proxy(state: State<'_, ProxyProcess>) -> Result<(), String> {
    let mut slot = state.0.lock().map_err(|_| "Router state unavailable.".to_string())?;
    if let Some(mut child) = slot.take() {
        child.kill().map_err(|error| format!("Could not stop the router: {error}"))?;
        let _ = child.wait();
    }
    Ok(())
}

#[tauri::command]
fn open_external_url(app: tauri::AppHandle, url: String) -> Result<(), String> {
    if !(url.starts_with("https://") || url.starts_with("http://")) {
        return Err("Only HTTP and HTTPS links can be opened.".into());
    }
    app.opener()
        .open_url(url, None::<&str>)
        .map_err(|error| format!("Could not open the link: {error}"))
}

fn stop_child(state: &ProxyProcess) {
    if let Ok(mut slot) = state.0.lock() {
        if let Some(mut child) = slot.take() {
            let _ = child.kill();
            let _ = child.wait();
        }
    }
}

fn configure_linux_webkit() {
    #[cfg(target_os = "linux")]
    {
        if std::env::var_os("WEBKIT_DISABLE_DMABUF_RENDERER").is_some() {
            return;
        }

        let nvidia_offload = std::env::var_os("__NV_PRIME_RENDER_OFFLOAD").is_some()
            || std::env::var_os("NVIDIA_VISIBLE_DEVICES").is_some();
        let nvidia_card = (0..8).any(|index| {
            let vendor = format!("/sys/class/drm/card{index}/device/vendor");
            std::fs::read_to_string(vendor)
                .map(|value| value.trim() == "0x10de")
                .unwrap_or(false)
        });

        if nvidia_card || nvidia_offload {
            std::env::set_var("WEBKIT_DISABLE_DMABUF_RENDERER", "1");
        }
    }
}

fn main() {
    configure_linux_webkit();
    tauri::Builder::default()
        .plugin(tauri_plugin_opener::init())
        .manage(ProxyProcess::default())
        .invoke_handler(tauri::generate_handler![proxy_status, save_provider_key, start_proxy, stop_proxy, open_external_url])
        .build(tauri::generate_context!())
        .expect("error while starting Free LLM Router")
        .run(|app, event| {
            if let tauri::RunEvent::Exit = event {
                if let Some(state) = app.try_state::<ProxyProcess>() { stop_child(&state); }
            }
        });
}
