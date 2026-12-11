import Foundation
import IkesuClientCore

/// Manages background `yunomi` review servers launched when the user Cmd+Clicks
/// a local Markdown file in `Ikesu.app`.
final class YunomiSessionManager {
    private struct SessionKey: Hashable {
        let filePath: String
        let paneID: String
    }

    private final class RunningSession {
        let process: Process
        let servingURL: String

        init(process: Process, servingURL: String) {
            self.process = process
            self.servingURL = servingURL
        }
    }

    private struct LaunchCommand {
        let executable: String
        let prefixArgs: [String]
    }

    private let lock = NSLock()
    private var sessions: [SessionKey: RunningSession] = [:]
    private let queue = DispatchQueue(label: "com.kazuph.ikesu.client.yunomi", qos: .userInitiated)

    /// Opens `filePath` via `yunomi` (bound to `paneID` when available) and invokes
    /// `completion` on the main queue with the loopback URL, or `nil` on failure.
    func openMarkdown(
        filePath: String,
        paneID: String?,
        ikesuBin: String,
        sessionName: String,
        completion: @escaping (String?) -> Void
    ) {
        let key = SessionKey(filePath: filePath, paneID: paneID ?? "")
        lock.lock()
        if let existing = sessions[key], existing.process.isRunning {
            let url = existing.servingURL
            lock.unlock()
            DispatchQueue.main.async {
                completion(url)
            }
            return
        }
        sessions.removeValue(forKey: key)
        lock.unlock()

        queue.async { [weak self] in
            guard let self else { return }
            let candidates = Self.resolveLaunchCandidates()
            let yunomiArgs = YunomiMarkdownPolicy.buildArguments(filePath: filePath, paneID: paneID)
            let env = Self.childEnvironment(ikesuBin: ikesuBin, sessionName: sessionName)

            for candidate in candidates {
                if let running = self.tryStart(
                    candidate: candidate,
                    yunomiArgs: yunomiArgs,
                    workingDir: URL(fileURLWithPath: filePath).deletingLastPathComponent(),
                    env: env,
                    timeoutSeconds: 15.0
                ) {
                    self.lock.lock()
                    self.sessions[key] = running
                    self.lock.unlock()
                    DispatchQueue.main.async {
                        completion(running.servingURL)
                    }
                    return
                }
            }

            DispatchQueue.main.async {
                completion(nil)
            }
        }
    }

    /// Terminates all `yunomi` servers launched by this manager.
    func shutdownAll() {
        lock.lock()
        let active = Array(sessions.values)
        sessions.removeAll()
        lock.unlock()
        for session in active where session.process.isRunning {
            session.process.terminate()
        }
    }

    // MARK: - Process launch

    private func tryStart(
        candidate: LaunchCommand,
        yunomiArgs: [String],
        workingDir: URL,
        env: [String: String],
        timeoutSeconds: TimeInterval
    ) -> RunningSession? {
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: candidate.executable)
        proc.arguments = candidate.prefixArgs + yunomiArgs
        proc.environment = env
        if FileManager.default.fileExists(atPath: workingDir.path) {
            proc.currentDirectoryURL = workingDir
        }

        let outPipe = Pipe()
        let errPipe = Pipe()
        proc.standardOutput = outPipe
        proc.standardError = errPipe

        let sem = DispatchSemaphore(value: 0)
        let stateLock = NSLock()
        var accumulated = ""
        var resolvedURL: String?
        var signaled = false

        let finish: (String?) -> Void = { url in
            stateLock.lock()
            defer { stateLock.unlock() }
            if signaled { return }
            resolvedURL = url
            signaled = true
            sem.signal()
        }

        let handleChunk: (Data) -> Void = { data in
            guard !data.isEmpty, let chunk = String(data: data, encoding: .utf8) else { return }
            stateLock.lock()
            accumulated += chunk
            let current = accumulated
            let alreadyDone = signaled
            stateLock.unlock()
            if !alreadyDone, let url = YunomiMarkdownPolicy.extractServingURL(from: current) {
                finish(url)
            }
        }

        outPipe.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if data.isEmpty {
                handle.readabilityHandler = nil
                return
            }
            handleChunk(data)
        }
        errPipe.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if data.isEmpty {
                handle.readabilityHandler = nil
                return
            }
            handleChunk(data)
        }

        proc.terminationHandler = { _ in
            finish(nil)
        }

        do {
            try proc.run()
        } catch {
            outPipe.fileHandleForReading.readabilityHandler = nil
            errPipe.fileHandleForReading.readabilityHandler = nil
            return nil
        }

        let waitResult = sem.wait(timeout: .now() + timeoutSeconds)
        outPipe.fileHandleForReading.readabilityHandler = nil
        errPipe.fileHandleForReading.readabilityHandler = nil

        stateLock.lock()
        let url = resolvedURL
        stateLock.unlock()

        if waitResult == .success, let url, proc.isRunning {
            return RunningSession(process: proc, servingURL: url)
        }

        if proc.isRunning {
            proc.terminate()
        }
        return nil
    }

    private static func resolveLaunchCandidates() -> [LaunchCommand] {
        var candidates: [LaunchCommand] = []
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        let fm = FileManager.default

        // 1. Direct `yunomi` binary (prefer non-shim concrete binaries first, then shims).
        let yunomiPaths = [
            "\(home)/.local/share/mise/installs/node/lts/bin/yunomi",
            "/opt/homebrew/bin/yunomi",
            "/usr/local/bin/yunomi",
            "\(home)/.local/bin/yunomi",
            "\(home)/.local/share/mise/shims/yunomi",
        ]
        var seenExec = Set<String>()
        for path in yunomiPaths where fm.isExecutableFile(atPath: path) {
            if seenExec.insert(path).inserted {
                candidates.append(LaunchCommand(executable: path, prefixArgs: []))
            }
        }

        // 2. Fallback to `npx --yes yunomi` so yunomi works even if not globally installed.
        let npxPaths = [
            "\(home)/.local/share/mise/installs/node/lts/bin/npx",
            "/opt/homebrew/bin/npx",
            "/usr/local/bin/npx",
            "\(home)/.local/share/mise/shims/npx",
        ]
        for path in npxPaths where fm.isExecutableFile(atPath: path) {
            if seenExec.insert(path).inserted {
                candidates.append(LaunchCommand(executable: path, prefixArgs: ["--yes", "yunomi"]))
            }
        }
        return candidates
    }

    private static func childEnvironment(ikesuBin: String, sessionName: String) -> [String: String] {
        var env = IkesuBridge.sanitizedChildEnvironmentDict()
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        let ikesuDir = URL(fileURLWithPath: ikesuBin).deletingLastPathComponent().path
        let extraDirs = [
            ikesuDir,
            "\(home)/.local/share/mise/installs/node/lts/bin",
            "\(home)/.local/bin",
            "/opt/homebrew/bin",
            "/usr/local/bin",
            "\(home)/.local/share/mise/shims",
        ]
        let existingPath = env["PATH"] ?? "/usr/bin:/bin"
        var parts = existingPath.split(separator: ":").map(String.init)
        for dir in extraDirs.reversed() where !dir.isEmpty && !parts.contains(dir) {
            parts.insert(dir, at: 0)
        }
        env["PATH"] = parts.joined(separator: ":")
        env["IKESU_BIN_PATH"] = ikesuBin
        if !sessionName.isEmpty && sessionName != "default" {
            env["IKESU_SESSION"] = sessionName
        }
        return env
    }
}
