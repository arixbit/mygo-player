import Foundation
#if os(iOS)
import AVFoundation
import UIKit
#elseif canImport(AppKit)
import AppKit
#endif

func makeRuntime() throws -> any Runtime { NativeRuntime() }

final class NativeRuntime: Runtime {
    func prepare() throws -> String {
        #if os(iOS)
        // Configure playback audio session so video plays with sound even when
        // the hardware mute switch is engaged.
        let session = AVAudioSession.sharedInstance()
        try? session.setCategory(.playback, mode: .moviePlayback, options: [])
        try? session.setActive(true)

        let fm = FileManager.default
        var candidates: [String] = []
        if let fwDir = Bundle.main.privateFrameworksPath {
            candidates.append((fwDir as NSString).appendingPathComponent("Libmpv.framework/Libmpv"))
            candidates.append((fwDir as NSString).appendingPathComponent("libmpv.framework/libmpv"))
            candidates.append((fwDir as NSString).appendingPathComponent("mpv.framework/mpv"))
        }
        if let selfFw = Bundle(for: NativeRuntime.self).bundleURL.deletingLastPathComponent().path as String? {
            candidates.append((selfFw as NSString).appendingPathComponent("Libmpv.framework/Libmpv"))
        }
        for path in candidates where fm.fileExists(atPath: path) {
            return path
        }
        return ""
        #else
        throw NativeError.unsupported
        #endif
    }
}

@MainActor func makeSurface() throws -> any Surface {
    // iOS renders zero-copy through IOSurface + native.Texture (Metal), so it
    // does not use a platform NativeView hole-punch surface.
    throw NativeError.unsupported
}
