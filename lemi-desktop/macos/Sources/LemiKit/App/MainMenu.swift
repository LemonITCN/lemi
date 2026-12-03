import AppKit

/// 完整的系统菜单栏（docs/desktop.md §9.4）：Lemi、文件、编辑、视图、连接、窗口、帮助。
/// 命令都发给第一响应者，由当前标签（控制台、表格）或主窗口在响应链上接住；没有接收者的菜单项自动变灰。
enum MainMenu {
    static func build() -> NSMenu {
        let main = NSMenu()
        main.addItem(sub(tr("mac.menu.app"), appMenu()))
        main.addItem(sub(tr("menu.file"), fileMenu()))
        main.addItem(sub(tr("menu.edit"), editMenu()))
        main.addItem(sub(tr("menu.view"), viewMenu()))
        main.addItem(sub(tr("menu.connection"), connectionMenu()))
        let win = windowMenu()
        main.addItem(sub(tr("menu.window"), win))
        NSApp.windowsMenu = win
        let help = helpMenu()
        main.addItem(sub(tr("menu.help"), help))
        NSApp.helpMenu = help
        return main
    }

    private static func sub(_ title: String, _ m: NSMenu) -> NSMenuItem {
        m.title = title
        let i = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        i.submenu = m
        return i
    }

    private static func item(_ title: String, _ action: Selector?, _ key: String = "", _ mods: NSEvent.ModifierFlags = [.command], tag: Int = 0) -> NSMenuItem {
        let i = NSMenuItem(title: title, action: action, keyEquivalent: key)
        i.keyEquivalentModifierMask = mods
        i.tag = tag
        return i
    }

    private static func appMenu() -> NSMenu {
        let m = NSMenu()
        m.addItem(item(tr("menu.about"), #selector(NSApplication.orderFrontStandardAboutPanel(_:))))
        m.addItem(item(tr("menu.check_update"), #selector(AppDelegate.checkForUpdates(_:))))
        m.addItem(.separator())
        m.addItem(item(tr("menu.settings"), #selector(MainWindowController.showPreferences(_:)), ","))
        m.addItem(.separator())
        let services = NSMenu()
        m.addItem(sub(tr("mac.menu.services"), services))
        NSApp.servicesMenu = services
        m.addItem(.separator())
        m.addItem(item(tr("menu.hide"), #selector(NSApplication.hide(_:)), "h"))
        m.addItem(item(tr("menu.hide_others"), #selector(NSApplication.hideOtherApplications(_:)), "h", [.command, .option]))
        m.addItem(item(tr("menu.show_all"), #selector(NSApplication.unhideAllApplications(_:))))
        m.addItem(.separator())
        m.addItem(item(tr("menu.quit"), #selector(NSApplication.terminate(_:)), "q"))
        return m
    }

    private static func fileMenu() -> NSMenu {
        let m = NSMenu()
        m.addItem(item(tr("menu.new_console"), #selector(MainWindowController.newConsole(_:)), "t"))
        m.addItem(item(tr("explorer.newConnection") + "…", #selector(MainWindowController.newConnection(_:)), "n", [.command, .shift]))
        m.addItem(item(tr("server.add") + "…", #selector(MainWindowController.addServer(_:))))
        m.addItem(.separator())
        // 「打开…」按文件类型分流：.sql 在控制台打开，SQLite 数据库建本机连接（docs/desktop.md §5.3）
        m.addItem(item(tr("menu.open_file"), #selector(MainWindowController.openDocument(_:)), "o"))
        m.addItem(item(tr("client.open_sqlite"), #selector(MainWindowController.openSQLiteFile(_:)), "o", [.command, .option]))
        m.addItem(item(tr("client.new_sqlite"), #selector(MainWindowController.newSQLiteFile(_:))))
        let recent = NSMenu()
        recent.delegate = RecentMenuDelegate.shared
        m.addItem(sub(tr("mac.menu.recent"), recent))
        m.addItem(.separator())
        m.addItem(item(tr("menu.save_file"), #selector(ConsoleTab.lemiSave(_:)), "s"))
        m.addItem(item(tr("menu.save_as"), #selector(ConsoleTab.lemiSaveAs(_:)), "s", [.command, .shift]))
        m.addItem(.separator())
        m.addItem(item(tr("menu.close_tab"), #selector(MainWindowController.closeTab(_:)), "w"))
        m.addItem(item(tr("mac.menu.closeWindow"), #selector(NSWindow.performClose(_:)), "w", [.command, .shift]))
        return m
    }

    private static func editMenu() -> NSMenu {
        let m = NSMenu()
        m.addItem(item(tr("mac.menu.undo"), Selector(("undo:")), "z"))
        m.addItem(item(tr("mac.menu.redo"), Selector(("redo:")), "z", [.command, .shift]))
        m.addItem(.separator())
        m.addItem(item(tr("mac.menu.cut"), #selector(NSText.cut(_:)), "x"))
        m.addItem(item(tr("common.copy"), #selector(NSText.copy(_:)), "c"))
        m.addItem(item(tr("grid.paste"), #selector(NSText.paste(_:)), "v"))
        m.addItem(item(tr("common.delete"), #selector(NSText.delete(_:))))
        m.addItem(item(tr("mac.menu.selectAll"), #selector(NSText.selectAll(_:)), "a"))
        m.addItem(.separator())
        let find = NSMenu()
        find.addItem(item(tr("mac.menu.find"), #selector(NSTextView.performFindPanelAction(_:)), "f", tag: Int(NSFindPanelAction.showFindPanel.rawValue)))
        find.addItem(item(tr("mac.menu.findReplace"), #selector(NSTextView.performFindPanelAction(_:)), "f", [.command, .option], tag: 12))
        find.addItem(item(tr("mac.menu.findNext"), #selector(NSTextView.performFindPanelAction(_:)), "g", tag: Int(NSFindPanelAction.next.rawValue)))
        find.addItem(item(tr("mac.menu.findPrevious"), #selector(NSTextView.performFindPanelAction(_:)), "g", [.command, .shift], tag: Int(NSFindPanelAction.previous.rawValue)))
        find.addItem(item(tr("mac.menu.useSelection"), #selector(NSTextView.performFindPanelAction(_:)), "e", tag: Int(NSFindPanelAction.setFindString.rawValue)))
        m.addItem(sub(tr("mac.menu.findGroup"), find))
        m.addItem(.separator())
        m.addItem(item(tr("mac.menu.format"), #selector(ConsoleTab.formatCode(_:)), "f", [.command, .shift]))
        m.addItem(item(tr("mac.menu.toggleComment"), #selector(CodeTextView.toggleLineComment(_:)), "/"))
        m.addItem(item(tr("mac.menu.indent"), #selector(CodeTextView.indentSelection(_:)), "]"))
        m.addItem(item(tr("mac.menu.outdent"), #selector(CodeTextView.outdentSelection(_:)), "["))
        m.addItem(item(tr("mac.menu.complete"), #selector(CodeTextView.showCompletions(_:)), " ", [.control]))
        return m
    }

    private static func viewMenu() -> NSMenu {
        let m = NSMenu()
        m.addItem(item(tr("mac.menu.toggleSidebar"), #selector(NSSplitViewController.toggleSidebar(_:)), "s", [.command, .control]))
        m.addItem(item(tr("agent.title"), #selector(MainWindowController.toggleAIPanel(_:)), "j"))
        m.addItem(.separator())
        m.addItem(item(tr("settings.zoomIn"), #selector(MainWindowController.zoomInApp(_:)), "+"))
        m.addItem(item(tr("settings.zoomOut"), #selector(MainWindowController.zoomOutApp(_:)), "-"))
        m.addItem(item(tr("settings.zoomReset"), #selector(MainWindowController.zoomResetApp(_:)), "0"))
        m.addItem(.separator())
        let ap = NSMenu()
        ap.addItem(item(tr("shell.themeSystem"), #selector(MainWindowController.setAppearanceSystem(_:))))
        ap.addItem(item(tr("shell.themeLight"), #selector(MainWindowController.setAppearanceLight(_:))))
        ap.addItem(item(tr("shell.themeDark"), #selector(MainWindowController.setAppearanceDark(_:))))
        m.addItem(sub(tr("shell.theme"), ap))
        m.addItem(.separator())
        m.addItem(item(tr("common.refresh"), #selector(TableTab.refreshTab(_:)), "r"))
        m.addItem(item(tr("menu.full_screen"), #selector(NSWindow.toggleFullScreen(_:)), "f", [.command, .control]))
        return m
    }

    private static func connectionMenu() -> NSMenu {
        let m = NSMenu()
        m.addItem(item(tr("console.run"), #selector(ConsoleTab.runStatement(_:)), "\r"))
        m.addItem(item(tr("console.runAll"), #selector(ConsoleTab.runAll(_:)), "\r", [.command, .shift]))
        m.addItem(item(tr("console.cancel"), #selector(ConsoleTab.cancelQuery(_:)), "."))
        m.addItem(item(tr("console.explain"), #selector(ConsoleTab.explainQuery(_:)), "e", [.command, .option]))
        m.addItem(.separator())
        m.addItem(item(tr("console.begin"), #selector(ConsoleTab.txBegin(_:))))
        m.addItem(item(tr("console.commit"), #selector(ConsoleTab.txCommit(_:))))
        m.addItem(item(tr("console.rollback"), #selector(ConsoleTab.txRollback(_:))))
        m.addItem(.separator())
        m.addItem(item(tr("explorer.newConnection") + "…", #selector(MainWindowController.newConnection(_:))))
        m.addItem(item(tr("server.add") + "…", #selector(MainWindowController.addServer(_:))))
        m.addItem(item(tr("mac.menu.refreshTree"), #selector(MainWindowController.refreshTree(_:)), "r", [.command, .shift]))
        return m
    }

    private static func windowMenu() -> NSMenu {
        let m = NSMenu()
        m.addItem(item(tr("menu.minimize"), #selector(NSWindow.performMiniaturize(_:)), "m"))
        m.addItem(item(tr("mac.menu.zoom"), #selector(NSWindow.performZoom(_:))))
        m.addItem(.separator())
        m.addItem(item(tr("mac.menu.nextTab"), #selector(MainWindowController.nextTab(_:)), "}", [.command]))
        m.addItem(item(tr("mac.menu.previousTab"), #selector(MainWindowController.previousTab(_:)), "{", [.command]))
        m.addItem(.separator())
        m.addItem(item(tr("mac.menu.showMain"), #selector(AppDelegate.showMainWindow(_:)), "1"))
        m.addItem(item(tr("mac.menu.bringAll"), #selector(NSApplication.arrangeInFront(_:))))
        return m
    }

    private static func helpMenu() -> NSMenu {
        let m = NSMenu()
        m.addItem(item(tr("mac.menu.helpSite"), #selector(AppDelegate.openHelp(_:))))
        m.addItem(item(tr("mac.menu.diagnostics"), #selector(AppDelegate.showDiagnostics(_:))))
        return m
    }
}

/// 「打开最近使用」子菜单：客户端设置里的 recent_files。
final class RecentMenuDelegate: NSObject, NSMenuDelegate {
    static let shared = RecentMenuDelegate()
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        let files = ClientSettings.shared.recentFiles
        for f in files {
            let it = menuItem((f as NSString).lastPathComponent) { LemiApp.delegate?.openDocuments([f]) }
            it.toolTip = f
            menu.addItem(it)
        }
        if files.isEmpty { menu.addItem(menuItem(tr("common.empty"), enabled: false)) } else {
            menu.addItem(.separator())
            menu.addItem(menuItem(tr("mac.menu.clearRecent")) { ClientSettings.shared.update(["recent_files": []]) })
        }
    }
}
