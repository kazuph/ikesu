import AppKit

/// The browser consumes JPEGs directly. Keep the original per-frame scene metric,
/// burst stabilization, thresholds, and AVFoundation fallback used by the panel.
enum BrowserVideoScenes {
    struct Frame {
        let time: Double
        let jpeg: Data
    }

    private static let cache: NSCache<NSString, NSData> = {
        let cache = NSCache<NSString, NSData>()
        cache.totalCostLimit = 16 * 1024 * 1024
        return cache
    }()

    static func payload(for url: URL) -> String {
        let key = cacheKey(url)
        if let key, let data = cache.object(forKey: key), let json = String(data: data as Data, encoding: .utf8) {
            return json
        }
        let frames = extract(url)
        let items: [[String: Any]] = frames.map {
            ["time": $0.time, "label": VideoSceneExtractor.formatTimestamp($0.time),
             "dataUrl": "data:image/jpeg;base64," + $0.jpeg.base64EncodedString()]
        }
        guard let data = try? JSONSerialization.data(withJSONObject: items) else { return "[]" }
        if !items.isEmpty, let key, key == cacheKey(url) {
            cache.setObject(data as NSData, forKey: key, cost: data.count)
        }
        return String(decoding: data, as: UTF8.self)
    }

    private static func cacheKey(_ url: URL) -> NSString? {
        guard let attrs = try? FileManager.default.attributesOfItem(atPath: url.path),
              let modified = attrs[.modificationDate] as? Date, let size = attrs[.size],
              let inode = attrs[.systemFileNumber] else { return nil }
        return "\(url.path):\(inode):\(size):\(modified.timeIntervalSinceReferenceDate)" as NSString
    }

    static func extract(_ url: URL) -> [Frame] {
        if let binary = VideoSceneExtractor.findFFmpegPath(),
           let frames = try? scan(url, binary: binary), !frames.isEmpty { return frames }
        return VideoSceneExtractor.extract(videoURL: url) { _ in }.compactMap { scene in
            guard let cg = scene.image.cgImage(forProposedRect: nil, context: nil, hints: nil),
                  let jpeg = NSBitmapImageRep(cgImage: cg).representation(using: .jpeg, properties: [.compressionFactor: 0.8])
            else { return nil }
            return Frame(time: scene.time, jpeg: jpeg)
        }
    }

    static func candidates(_ log: String) -> [(time: Double, value: Int)] {
        let times = VideoSceneExtractor.parseShowinfoTimestamps(log)
        let scores = log.components(separatedBy: "lavfi.scene_score=").dropFirst().compactMap {
            Double($0.prefix { !$0.isWhitespace })
        }
        guard !times.isEmpty, times.count == scores.count else { return [] }
        let strong = scores.contains { $0 > 0.05 }
        let raw = times.indices.compactMap { index -> (time: Double, value: Int)? in
            guard index == 0 || !strong || scores[index] > 0.05 else { return nil }
            return (index == 0 ? 0 : times[index], index + 1)
        }
        return VideoSceneExtractor.stabilize(raw)
    }

    private static func scan(_ url: URL, binary: String) throws -> [Frame] {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("ikesu-scenes-\(UUID())")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false,
                                                attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: dir) }
        // Compare frames in RGB. ffmpeg's scene score on YUV video looks at
        // brightness only, so a cut between two colors of the same brightness
        // (red to green, say) scored 0 and the scene was lost. A small RGB copy
        // keeps the color and costs less than comparing full-size frames.
        let (status, log) = VideoSceneExtractor.runFFmpeg(binary, args: [
            "-hide_banner", "-nostats", "-nostdin", "-hwaccel", "videotoolbox", "-i", url.path,
            "-an", "-sn", "-vf", VideoSceneExtractor.sceneFilter(select: "eq(n,0)+gt(scene,0.01)", extra: "metadata=print:key=lavfi.scene_score"),
            "-fps_mode", "vfr", "-q:v", "4", dir.appendingPathComponent("%08d.jpg").path
        ], registerProcess: { _ in })
        guard status == 0 else { return [] }
        let count = try FileManager.default.contentsOfDirectory(atPath: dir.path).count
        guard VideoSceneExtractor.parseShowinfoTimestamps(log).count == count else { return [] }
        return try candidates(log).map { item in
            let file = dir.appendingPathComponent(String(format: "%08d.jpg", item.value))
            return Frame(time: item.time, jpeg: try Data(contentsOf: file))
        }
    }
}
