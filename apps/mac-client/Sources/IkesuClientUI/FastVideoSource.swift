import AVFoundation
import IkesuClientCore
import WebKit

/// Above 2x the system player draws only a file's key frames: seconds of still
/// picture under fast speech. The viewer then plays the same frames through
/// MediaSource, which draws them all; this hands it the file in pieces from a
/// given time, without encoding it again.
final class FastVideoReader: NSObject, AVAssetWriterDelegate {
    enum Failure: Error { case unsupported, failed }
    /// A piece runs from key frame to key frame. A file with fewer key frames
    /// than this allows would pile up in memory; the ordinary player keeps it.
    static let largestPiece = 12 << 20

    /// For MediaSource.addSourceBuffer.
    let type: String
    let duration: Double
    private let reader: AVAssetReader
    private let writer: AVAssetWriter
    private var tracks: [(output: AVAssetReaderTrackOutput, input: AVAssetWriterInput, next: CMSampleBuffer?)] = []
    private var pieceStart: CMTime
    private var pieceSize = 0
    private var finished = false
    private var cancelled = false
    private let lock = NSCondition()
    private var pieces: [Data] = []

    init(url: URL, from seconds: Double) async throws {
        let asset = AVURLAsset(url: url)
        guard let video = try await asset.loadTracks(withMediaType: .video).first,
              let format = try await video.load(.formatDescriptions).first,
              let videoCodec = Self.codec(of: format) else { throw Failure.unsupported }
        let audio = try await asset.loadTracks(withMediaType: .audio).first
        let length = try await asset.load(.duration)
        duration = length.seconds
        guard duration.isFinite, duration > 0 else { throw Failure.unsupported }

        // MediaSource ignores the turn a phone writes beside the picture.
        let turn = try await video.load(.preferredTransform)
        guard turn.a == 1, turn.b == 0, turn.c == 0, turn.d == 1 else { throw Failure.unsupported }

        // Pieces begin at a key frame, so begin at the one before the time.
        var start = CMTime(seconds: max(0, min(seconds, duration - 0.05)), preferredTimescale: 90_000)
        // The cursor counts in the track's own time, which an edit list (a
        // picture that starts after the sound, say) shifts from the file's.
        let parts = try await video.load(.segments).filter { !$0.isEmpty }.map(\.timeMapping)
        if let part = parts.last(where: { $0.target.start < start }) {
            let shift = part.target.start - part.source.start
            if let cursor = video.makeSampleCursor(presentationTimeStamp: start - shift) {
                while !cursor.currentSampleSyncInfo.sampleIsFullSync.boolValue, cursor.stepInDecodeOrder(byCount: -1) == -1 {}
                start = max(part.target.start, cursor.presentationTimeStamp + shift)
            }
        } else {
            start = .zero
        }
        pieceStart = start
        reader = try AVAssetReader(asset: asset)
        reader.timeRange = CMTimeRange(start: start, end: .positiveInfinity)
        writer = AVAssetWriter(contentType: .mpeg4Movie)
        writer.outputFileTypeProfile = .mpeg4AppleHLS
        writer.preferredOutputSegmentInterval = .indefinite

        let picture = AVAssetWriterInput(mediaType: .video, outputSettings: nil, sourceFormatHint: format)
        var lines = [(AVAssetReaderTrackOutput(track: video, outputSettings: nil), picture)]
        var codecs = [videoCodec]
        if let audio, let sound = try await audio.load(.formatDescriptions).first {
            // The writer cannot encode sound beside a picture it passes on.
            guard CMFormatDescriptionGetMediaSubType(sound) == kAudioFormatMPEG4AAC else { throw Failure.unsupported }
            lines.append((AVAssetReaderTrackOutput(track: audio, outputSettings: nil),
                          AVAssetWriterInput(mediaType: .audio, outputSettings: nil, sourceFormatHint: sound)))
            codecs.append("mp4a.40.2")
        }
        type = "video/mp4; codecs=\"\(codecs.joined(separator: ","))\""
        super.init()
        writer.delegate = self
        for (output, input) in lines {
            output.alwaysCopiesSampleData = false
            guard reader.canAdd(output), writer.canAdd(input) else { throw Failure.unsupported }
            reader.add(output)
            writer.add(input)
            tracks.append((output, input, nil))
        }
        try Task.checkCancellation()
        guard reader.startReading(), writer.startWriting() else { throw Failure.unsupported }
        writer.startSession(atSourceTime: start)
        for i in tracks.indices { tracks[i].next = Self.sample(tracks[i].output) }
    }

    deinit {
        reader.cancelReading()
        if writer.status == .writing { writer.cancelWriting() }
    }

    private static func sample(_ output: AVAssetReaderTrackOutput) -> CMSampleBuffer? {
        while let buffer = output.copyNextSampleBuffer() {
            if CMSampleBufferGetNumSamples(buffer) > 0 { return buffer }
        }
        return nil
    }

    func assetWriter(_ writer: AVAssetWriter, didOutputSegmentData data: Data, segmentType: AVAssetSegmentType) {
        lock.lock()
        pieces.append(data)
        lock.signal()
        lock.unlock()
    }

    /// Makes a running or later next() give up soon.
    func cancel() {
        lock.lock()
        cancelled = true
        lock.broadcast()
        lock.unlock()
    }

    private var isCancelled: Bool {
        lock.lock()
        defer { lock.unlock() }
        return cancelled
    }

    /// The next piece, a second or more long, or nil after the last. Blocks,
    /// so call it off the main thread, one call at a time.
    func next() throws -> Data? {
        guard !finished else { return nil }
        while !isCancelled {
            // The earliest sample first keeps sound and picture together.
            let ready = tracks.indices.filter { tracks[$0].next != nil }
            guard let i = ready.min(by: { time(tracks[$0].next!) < time(tracks[$1].next!) }) else {
                guard reader.status == .completed else { throw Failure.failed }
                finished = true
                let done = DispatchSemaphore(value: 0)
                writer.finishWriting { done.signal() }
                guard done.wait(timeout: .now() + 10) == .success, writer.status == .completed else { throw Failure.failed }
                return take()
            }
            let buffer = tracks[i].next!, at = time(buffer)
            if i == 0, Self.isKeyFrame(buffer), (at - pieceStart).seconds >= 1 || pieceSize > Self.largestPiece / 3 {
                pieceStart = at
                pieceSize = 0
                writer.flushSegment()
                lock.lock()
                let deadline = Date().addingTimeInterval(10)
                // The header comes as a piece of its own before the first.
                while !cancelled, !pieces.contains(where: Self.hasMedia), lock.wait(until: deadline) {}
                lock.unlock()
                guard let data = take() else { throw Failure.failed }
                return data
            }
            let deadline = Date().addingTimeInterval(10)
            while !tracks[i].input.isReadyForMoreMediaData {
                guard writer.status == .writing, !isCancelled, Date() < deadline else { throw Failure.failed }
                usleep(500)
            }
            guard tracks[i].input.append(buffer) else { throw Failure.failed }
            pieceSize += CMSampleBufferGetTotalSampleSize(buffer)
            guard pieceSize <= Self.largestPiece else { throw Failure.unsupported }
            tracks[i].next = Self.sample(tracks[i].output)
            if tracks[i].next == nil { tracks[i].input.markAsFinished() }
        }
        throw Failure.failed
    }

    private func take() -> Data? {
        lock.lock()
        defer { lock.unlock() }
        let data = pieces.reduce(Data(), +)
        pieces = []
        return data.isEmpty ? nil : data
    }

    private func time(_ buffer: CMSampleBuffer) -> CMTime {
        let decode = CMSampleBufferGetDecodeTimeStamp(buffer)
        return decode.isNumeric ? decode : CMSampleBufferGetPresentationTimeStamp(buffer)
    }

    private static func hasMedia(_ piece: Data) -> Bool { piece.range(of: Data("moof".utf8)) != nil }

    private static func isKeyFrame(_ buffer: CMSampleBuffer) -> Bool {
        let info = CMSampleBufferGetSampleAttachmentsArray(buffer, createIfNecessary: false) as? [[CFString: Any]]
        return info?.first?[kCMSampleAttachmentKey_NotSync] as? Bool != true
    }

    /// The codecs parameter (RFC 6381) for a picture MediaSource may take.
    static func codec(of format: CMFormatDescription) -> String? {
        let atoms = CMFormatDescriptionGetExtension(format, extensionKey: kCMFormatDescriptionExtension_SampleDescriptionExtensionAtoms) as? [String: Any]
        func atom(_ name: String) -> [UInt8]? { (atoms?[name] as? Data ?? (atoms?[name] as? [Data])?.first).map { [UInt8]($0) } }
        func hex(_ byte: UInt8) -> String { String(format: "%02X", byte) }
        switch CMFormatDescriptionGetMediaSubType(format) {
        case kCMVideoCodecType_H264:
            guard let c = atom("avcC"), c.count >= 4 else { return nil }
            return "avc1." + c[1...3].map(hex).joined()
        case kCMVideoCodecType_HEVC:
            guard let c = atom("hvcC"), c.count >= 13 else { return nil }
            let space = ["", "A", "B", "C"][Int(c[1] >> 6)]
            // The 32 compatibility flags, written with their bits reversed.
            var flags: UInt32 = 0, reversed: UInt32 = 0
            for byte in c[2...5] { flags = (flags << 8) | UInt32(byte) }
            for _ in 0..<32 {
                reversed = (reversed << 1) | (flags & 1)
                flags >>= 1
            }
            var limits = Array(c[6...11])
            while limits.last == 0 { limits.removeLast() }
            let tier = c[1] & 32 == 0 ? "L" : "H"
            var parts: [String] = ["hvc1", space + String(c[1] & 31)]
            parts.append(String(reversed, radix: 16, uppercase: true))
            parts.append(tier + String(c[12]))
            for limit in limits { parts.append(String(limit, radix: 16, uppercase: true)) }
            return parts.joined(separator: ".")
        default:
            return nil
        }
    }
}

/// Answers the video viewer's requests for pieces of the video it shows.
final class FastVideoBridge: NSObject, WKScriptMessageHandlerWithReply {
    static let handlerName = "ikesuFastVideo"
    /// The video a web view's viewer page shows right now, if any.
    private let shownVideo: (WKWebView) -> URL?

    /// One start request. The reader comes later; a newer start or a stop
    /// takes its place in the meantime.
    private final class Session {
        let id = UUID().uuidString
        let url: URL
        var reader: FastVideoReader?
        var opening: Task<Void, Never>?
        let work = DispatchQueue(label: "ikesu.fast-video", qos: .userInitiated)
        init(url: URL) { self.url = url }
    }
    private let sessions = NSMapTable<WKWebView, Session>.weakToStrongObjects()

    init(shownVideo: @escaping (WKWebView) -> URL?) { self.shownVideo = shownVideo }

    func stop(_ webView: WKWebView) {
        let old = sessions.object(forKey: webView)
        old?.opening?.cancel()
        old?.reader?.cancel()
        sessions.removeObject(forKey: webView)
    }

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage, replyHandler: @escaping (Any?, String?) -> Void) {
        // The page names its own video: one being replaced must not get the
        // pieces of the next.
        guard message.frameInfo.isMainFrame, let webView = message.webView, let url = shownVideo(webView),
              let body = message.body as? [String: Any], body["video"] as? String == url.absoluteString else {
            replyHandler(nil, "unavailable")
            return
        }
        if let start = body["start"] as? Double {
            stop(webView)
            let session = Session(url: url)
            sessions.setObject(session, forKey: webView)
            session.opening = Task { @MainActor [weak self, weak webView] in
                do {
                    let reader = try await FastVideoReader(url: url, from: start)
                    guard let self, let webView, self.sessions.object(forKey: webView) === session else { return replyHandler(nil, "replaced") }
                    session.reader = reader
                    replyHandler(["session": session.id, "type": reader.type, "duration": reader.duration], nil)
                } catch { replyHandler(nil, "unsupported") }
            }
        } else if let id = body["next"] as? String, let session = sessions.object(forKey: webView), session.id == id,
                  session.url == url, let reader = session.reader {
            session.work.async {
                let result = Result { try reader.next()?.base64EncodedString() }
                DispatchQueue.main.async { [weak self, weak webView] in
                    // The page may have moved on while the piece was made.
                    guard let self, let webView, self.sessions.object(forKey: webView) === session,
                          self.shownVideo(webView) == url else { return replyHandler(nil, "replaced") }
                    switch result {
                    case .success(let data): replyHandler(data ?? "", nil)
                    case .failure: replyHandler(nil, "failed")
                    }
                }
            }
        } else if body["stop"] != nil {
            stop(webView)
            replyHandler("", nil)
        } else {
            replyHandler(nil, "unavailable")
        }
    }
}
