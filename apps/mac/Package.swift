// swift-tools-version: 5.9
import PackageDescription

var targets: [Target] = [
    .target(name: "XuanCore"),
    .testTarget(name: "XuanCoreTests", dependencies: ["XuanCore"]),
]

#if os(macOS)
targets.append(.executableTarget(name: "Xuan", dependencies: ["XuanCore"]))
#endif

let package = Package(
    name: "Xuan",
    platforms: [.macOS(.v13)],
    targets: targets
)
