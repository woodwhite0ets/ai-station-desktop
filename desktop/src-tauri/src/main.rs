// AI Station Desktop — Tauri 2 外壳（M3）
//
// 只做「原生能力和窗口」，业务全在前端：
// 系统托盘常驻（关闭窗口最小化到托盘）、右键菜单、双击托盘唤回窗口。
// 单实例：再次启动不再开第二个进程/托盘图标，而是聚焦已有窗口。
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod tools;

use tauri::{
    menu::{Menu, MenuItem},
    tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent},
    Emitter, Manager,
};

fn main() {
    tauri::Builder::default()
        // 必须第一个注册：第二个实例只负责把已有窗口叫到前面，然后自己退出
        .plugin(tauri_plugin_single_instance::init(|app, _argv, _cwd| {
            focus_main(app);
        }))
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_http::init())
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_autostart::init(
            tauri_plugin_autostart::MacosLauncher::LaunchAgent,
            None,
        ))
        // 本机工具扫描（固定 allowlist，前端不能传命令）
        .invoke_handler(tauri::generate_handler![tools::scan_tools])
        .setup(|app| {
            let open = MenuItem::with_id(app, "open", "打开主窗口", true, None::<&str>)?;
            let selftest = MenuItem::with_id(app, "selftest", "立即自检", true, None::<&str>)?;
            let quit = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;
            let menu = Menu::with_items(app, &[&open, &selftest, &quit])?;

            TrayIconBuilder::with_id("main")
                .icon(app.default_window_icon().unwrap().clone())
                .tooltip("AI Station")
                .menu(&menu)
                .show_menu_on_left_click(false)
                .on_menu_event(|app, event| match event.id.as_ref() {
                    "open" => focus_main(app),
                    "selftest" => {
                        let _ = app.emit("run-selftest", ());
                        focus_main(app);
                    }
                    "quit" => app.exit(0),
                    _ => {}
                })
                .on_tray_icon_event(|tray, event| {
                    if let TrayIconEvent::Click {
                        button: MouseButton::Left,
                        button_state: MouseButtonState::Up,
                        ..
                    } = event
                    {
                        focus_main(tray.app_handle());
                    }
                })
                .build(app)?;

            Ok(())
        })
        // 关闭窗口 = 收进托盘，进程继续跑（才能持续探活、弹通知）
        .on_window_event(|window, event| {
            if let tauri::WindowEvent::CloseRequested { api, .. } = event {
                let _ = window.hide();
                api.prevent_close();
            }
        })
        .run(tauri::generate_context!())
        .expect("error while running AI Station");
}

fn focus_main(app: &tauri::AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.unminimize();
        let _ = win.set_focus();
    }
}
