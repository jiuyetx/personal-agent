// swift-tools-version: 6.0
import PackageDescription

// Run the protocol tests on a Mac without an iOS simulator. The Xcode project
// builds these same source files directly into the app and its test bundle.
let package = Package(
    name: "PersonalAgentProtocol",
    platforms: [.iOS(.v17), .macOS(.v14)],
    targets: [
        .target(name: "PersonalAgent", path: "App/Cloud"),
        .testTarget(name: "WebchatTests", dependencies: ["PersonalAgent"],
                    path: "Tests", exclude: ["AccountTests.swift", "ConnectorTests.swift"])
    ]
)
