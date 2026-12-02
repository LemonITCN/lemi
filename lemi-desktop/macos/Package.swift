// swift-tools-version:6.2
// Lemi 原生客户端 macOS 端（Swift 6 + AppKit，不用 SwiftUI、不用 WebView）。
// 全部逻辑在 Go 公共核心（lemi-core desktop --rpc stdio），界面经标准输入输出上的 NDJSON RPC 调用它（docs/desktop.md）。
// 开发：swift build；打包成通用二进制 .app 与 DMG：lemi-desktop/scripts/build-macos.sh。
import PackageDescription

let isolation: [SwiftSetting] = [
    // 界面程序几乎全部代码都在主线程：默认隔离到 MainActor，后台读管道、JSON 解析等显式标 nonisolated
    .defaultIsolation(MainActor.self),
]

let package = Package(
    name: "Lemi",
    platforms: [.macOS(.v12)],
    products: [
        .executable(name: "Lemi", targets: ["Lemi"]),
    ],
    targets: [
        // 全部界面代码：Core（RPC/模型）、Components（表格/编辑器/绘制/Markdown/表单）、Features（各功能页）、App（窗口/菜单/菜单栏）
        .target(
            name: "LemiKit",
            path: "Sources/LemiKit",
            swiftSettings: isolation + [.unsafeFlags(["-Osize"], .when(configuration: .release))],
            linkerSettings: [
                .linkedFramework("AppKit"),
                .linkedFramework("CoreText"),
                .linkedFramework("QuartzCore"),
            ]
        ),
        // 入口只有几行：解析参数后交给 LemiKit
        .executableTarget(
            name: "Lemi",
            dependencies: ["LemiKit"],
            path: "Sources/Lemi",
            swiftSettings: isolation + [.unsafeFlags(["-Osize"], .when(configuration: .release))]
        ),
        .testTarget(
            name: "LemiKitTests",
            dependencies: ["LemiKit"],
            path: "Tests/LemiKitTests"
        ),
    ]
)
