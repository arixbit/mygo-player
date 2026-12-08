// swift-tools-version: 6.0
import Foundation
import PackageDescription

// Mobilempv ships LGPL-2.1+ Libmpv.xcframework and configures AVAudioSession
// for iOS playback. macOS is intentionally excluded from platforms so desktop
// macOS builds continue using zero-cgo mygo/ffi without compiling this package.
let env = ProcessInfo.processInfo.environment

// Managed by scripts/update-manifest (do not rename these constants).
let libmpvXCFrameworkURL = "https://github.com/arixbit/mygo-player/releases/download/native-mpv/Libmpv-ios-53f3c5646e1d.xcframework.zip"
let libmpvXCFrameworkChecksum = "53f3c5646e1d415b8c1862523c5af4d9c51823954037a0477108b1599c8c2060"

let libmpvTarget: Target
if let localPath = env["MYGO_NATIVE_MPV_IOS_XCFRAMEWORK"], !localPath.isEmpty {
    libmpvTarget = .binaryTarget(name: "Libmpv", path: localPath)
} else {
    libmpvTarget = .binaryTarget(
        name: "Libmpv",
        url: libmpvXCFrameworkURL,
        checksum: libmpvXCFrameworkChecksum
    )
}

let package = Package(
    name: "Mobilempv",
    platforms: [.iOS(.v16)],
    products: [.library(name: "Mobilempv", type: .dynamic, targets: ["Mobilempv"])],
    dependencies: [],
    targets: [
        libmpvTarget,
        .target(
            name: "Mobilempv",
            dependencies: ["Libmpv"],
            linkerSettings: [
                .linkedFramework("AVFoundation"),
                .linkedFramework("AudioToolbox"),
                .linkedFramework("CoreMedia"),
                .linkedFramework("CoreVideo"),
                .linkedFramework("IOSurface"),
                .linkedFramework("OpenGLES"),
                .linkedFramework("VideoToolbox"),
            ]
        ),
    ],
    swiftLanguageModes: [.v5]
)
