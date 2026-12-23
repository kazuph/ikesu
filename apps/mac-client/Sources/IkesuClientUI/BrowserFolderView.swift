import AppKit
import ImageIO
import IkesuClientCore
import QuickLookThumbnailing
import UniformTypeIdentifiers
import WebKit

/// A folder in the browser pane: a grid of its files with previews that keeps
/// up with the folder. The page has its own scheme, so back, forward and
/// reload work like on any other page.
enum BrowserFolder {
    static let scheme = "ikesu-folder"

    enum Kind: String {
        case folder, image, video, audio, document, other
    }

    struct Entry: Equatable {
        let url: URL
        let kind: Kind
        let size: Int
        let modified: Date

        var json: [String: Any] {
            ["name": url.lastPathComponent, "path": url.path, "kind": kind.rawValue, "size": size,
             "modified": Int(modified.timeIntervalSince1970 * 1000)]
        }
    }

    /// Whether the pane shows this URL as a folder. A package such as an app
    /// is one file to a person, as in Finder.
    static func isFolder(_ url: URL) -> Bool {
        guard url.isFileURL, let values = try? url.resolvingSymlinksInPath().resourceValues(forKeys: [.isDirectoryKey, .isPackageKey]) else { return false }
        return values.isDirectory == true && values.isPackage != true
    }

    private static func address(_ action: String, _ path: String) -> URL {
        var parts = URLComponents()
        parts.scheme = scheme
        parts.host = "local"
        parts.path = "/" + action
        parts.queryItems = [URLQueryItem(name: "path", value: path)]
        return parts.url!
    }

    static func pageURL(for folder: URL) -> URL { address("open", folder.standardizedFileURL.path) }

    /// The folder a page of this scheme shows.
    static func folder(ofPage url: URL?) -> URL? {
        guard let url, let (action, path) = request(url), action == "open" else { return nil }
        return URL(fileURLWithPath: path, isDirectory: false)
    }

    /// The file or folder a click in the grid asks for.
    static func clickedItem(_ url: URL) -> URL? {
        guard let (action, path) = request(url), action == "go" else { return nil }
        return URL(fileURLWithPath: path, isDirectory: false)
    }

    static func request(_ url: URL) -> (action: String, path: String)? {
        guard url.scheme == scheme, let parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let path = parts.queryItems?.first(where: { $0.name == "path" })?.value, path.hasPrefix("/") else { return nil }
        return (String(parts.path.dropFirst()), path)
    }

    static func kind(of url: URL) -> Kind {
        isFolder(url) ? .folder : fileKind(of: url)
    }

    private static func fileKind(of url: URL) -> Kind {
        if LocalDocumentRenderer.isVideoFile(url) { return .video }
        if isAudioSource(url.path) { return .audio }
        if LocalDocumentRenderer.shouldRender(url) { return .document }
        guard let type = UTType(filenameExtension: url.pathExtension) else { return .other }
        if type.conforms(to: .image) { return .image }
        if type.conforms(to: .pdf) || type.conforms(to: .html) { return .document }
        return .other
    }

    /// The visible files of a folder. Throws when it is gone or unreadable.
    static func entries(of folder: URL) throws -> [Entry] {
        let keys: Set<URLResourceKey> = [.fileSizeKey, .contentModificationDateKey, .isDirectoryKey, .isSymbolicLinkKey]
        return try FileManager.default.contentsOfDirectory(at: folder.resolvingSymlinksInPath(), includingPropertiesForKeys: Array(keys), options: .skipsHiddenFiles).map { url in
            // A file may go away while the folder is read.
            let values = try? url.resourceValues(forKeys: keys)
            // Only a directory or a link needs the slower look at what it is.
            let plain = values?.isDirectory == false && values?.isSymbolicLink == false
            return Entry(url: url, kind: plain ? fileKind(of: url) : kind(of: url), size: values?.fileSize ?? 0,
                         modified: values?.contentModificationDate ?? .distantPast)
        }
    }

    static func page(for folder: URL, theme: IkesuTheme) -> String {
        func literal(_ value: String) -> String {
            let data = try? JSONSerialization.data(withJSONObject: value, options: .fragmentsAllowed)
            // "</script>" in a folder name must not end the script.
            return data.map { String(decoding: $0, as: UTF8.self).replacingOccurrences(of: "<", with: "\\u003c") } ?? "\"\""
        }
        return template
            .replacingOccurrences(of: "%BG%", with: theme.terminalBG.hexString)
            .replacingOccurrences(of: "%SURFACE%", with: theme.surface.hexString)
            .replacingOccurrences(of: "%TEXT%", with: theme.text.hexString)
            .replacingOccurrences(of: "%SUBTLE%", with: theme.subtle.hexString)
            .replacingOccurrences(of: "%ACCENT%", with: theme.accent.hexString)
            .replacingOccurrences(of: "%PATH%", with: literal(folder.path))
    }

    private static let template = #"""
    <!DOCTYPE html>
    <html lang="ja"><head><meta charset="utf-8"><title></title><style>
      * { box-sizing: border-box; }
      body { margin: 0; background: %BG%; color: %TEXT%; font: 13px -apple-system, sans-serif; }
      header { position: sticky; top: 0; z-index: 1; display: flex; flex-wrap: wrap; gap: 6px 14px; align-items: center;
               padding: 9px 14px; background: %SURFACE%; }
      nav { flex: 1 1 220px; min-width: 0; overflow-wrap: anywhere; }
      nav a { color: %SUBTLE%; text-decoration: none; }
      nav a:hover { text-decoration: underline; }
      nav a:last-child { color: %TEXT%; font-weight: 600; }
      #count { color: %SUBTLE%; }
      select { font: inherit; }
      main { display: grid; gap: 12px; padding: 14px; grid-template-columns: repeat(auto-fill, minmax(min(var(--size), 100%), 1fr)); }
      .card { display: block; min-width: 0; padding: 7px; border-radius: 8px; color: inherit; text-decoration: none; }
      .card:hover { background: %SURFACE%; }
      .card:focus-visible { outline: 2px solid %ACCENT%; }
      .card img { display: block; width: 100%; aspect-ratio: 1; object-fit: contain; }
      .name { margin-top: 6px; overflow-wrap: anywhere; display: -webkit-box; -webkit-box-orient: vertical; -webkit-line-clamp: 2; overflow: hidden; }
      .info { margin-top: 2px; color: %SUBTLE%; font-size: 11px; }
      #note { padding: 28px 14px; color: %SUBTLE%; }
    </style></head><body>
    <header><nav></nav><span id="count"></span>
      <select id="sort" aria-label="並び順"><option value="new">新しい順</option><option value="name">名前順</option></select>
      <input id="size" type="range" min="90" max="480" step="10" aria-label="プレビューの大きさ">
    </header><main></main><div id="note" hidden></div>
    <script>
    (() => {
      const root = %PATH%;
      const $ = s => document.querySelector(s);
      const grid = $('main'), sort = $('#sort'), size = $('#size'), note = $('#note');
      const link = (action, path) => 'ikesu-folder://local/' + action + '?path=' + encodeURIComponent(path);
      const saved = key => { try { return localStorage.getItem(key); } catch { return null; } };
      const save = (key, value) => { try { localStorage.setItem(key, value); } catch {} };
      document.title = root.split('/').pop() || '/';

      const parts = root.split('/').filter(Boolean);
      ['/', ...parts].forEach((name, i) => {
        const a = document.createElement('a');
        a.href = link('go', '/' + parts.slice(0, i).join('/'));
        a.textContent = name;
        if (i > 1) $('nav').append(' / ');
        $('nav').append(a);
        if (i === 0) $('nav').append(' ');
      });

      const bytes = n => {
        if (n < 1000) return n + ' B';
        const units = ['KB', 'MB', 'GB', 'TB'];
        let i = -1;
        do { n /= 1000; i++; } while (n >= 1000 && i < 3);
        return n.toFixed(n < 10 ? 1 : 0) + ' ' + units[i];
      };
      const when = new Intl.DateTimeFormat('ja-JP', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
      const names = new Intl.Collator('ja', { numeric: true });
      const cards = new Map();
      let last = '', files = [];

      function card(file) {
        let item = cards.get(file.path);
        if (!item) {
          const a = document.createElement('a');
          a.className = 'card';
          a.href = link('go', file.path);
          a.title = file.name;
          const img = document.createElement('img');
          img.loading = 'lazy';
          img.alt = '';
          img.draggable = false;
          const name = document.createElement('div'), info = document.createElement('div');
          name.className = 'name';
          info.className = 'info';
          name.textContent = file.name;
          a.append(img, name, info);
          cards.set(file.path, item = { a, img, info, stamp: '' });
        }
        const stamp = file.modified + '-' + file.size;
        if (item.stamp !== stamp) {
          item.stamp = stamp;
          item.img.src = link('thumb', file.path) + '&v=' + stamp;
          item.info.textContent = when.format(file.modified) + (file.kind === 'folder' ? '' : ' ・ ' + bytes(file.size));
        }
        return item.a;
      }

      function draw() {
        const byName = (a, b) => names.compare(a.name, b.name);
        files.sort(sort.value === 'name'
          ? (a, b) => (b.kind === 'folder') - (a.kind === 'folder') || byName(a, b)
          : (a, b) => b.modified - a.modified || byName(a, b));
        // A file added above must not move what the reader is looking at.
        const edge = $('header').offsetHeight;
        const anchor = scrollY > 0 ? [...grid.children].find(e => e.getBoundingClientRect().bottom > edge) : null;
        const before = anchor?.getBoundingClientRect().top;
        const live = new Set(files.map(f => f.path));
        for (const [path, item] of cards) if (!live.has(path)) { item.a.remove(); cards.delete(path); }
        files.forEach((file, i) => {
          const a = card(file);
          if (grid.children[i] !== a) grid.insertBefore(a, grid.children[i] ?? null);
        });
        if (anchor?.isConnected) scrollBy(0, anchor.getBoundingClientRect().top - before);
        $('#count').textContent = files.length + '件';
        note.hidden = files.length > 0;
        note.textContent = 'このフォルダは空です。ファイルが増えると、ここに出ます。';
      }

      let busy = false;
      async function refresh() {
        if (busy) return;
        busy = true;
        try {
          const response = await fetch(link('list', root), { cache: 'no-store' });
          if (!response.ok) throw new Error();
          const text = await response.text();
          if (text !== last) { last = text; files = JSON.parse(text); draw(); }
        } catch {
          last = '';
          files = [];
          draw();
          $('#count').textContent = '';
          note.textContent = 'フォルダを読めません。';
        } finally { busy = false; }
      }
      window.__ikesuFolderRefresh = refresh;

      sort.value = saved('sort') === 'name' ? 'name' : 'new';
      size.value = saved('size') || 180;
      const resize = () => document.documentElement.style.setProperty('--size', size.value + 'px');
      resize();
      sort.onchange = () => { save('sort', sort.value); draw(); };
      size.oninput = () => { save('size', size.value); resize(); };
      // A folder that takes long to read is read less often.
      (async function keepUp() {
        const start = performance.now();
        if (!document.hidden || !last) await refresh();
        setTimeout(keepUp, Math.min(5000, Math.max(1500, 10 * (performance.now() - start))));
      })();
      document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
    })();
    </script></body></html>
    """#
}

/// Answers the folder page: the page, its file list and the previews.
final class BrowserFolderSchemeHandler: NSObject, WKURLSchemeHandler {
    private let theme: IkesuTheme
    /// The unfinished requests, with the preview being made for them.
    private var running: [ObjectIdentifier: Operation?] = [:]
    /// The folders the app itself opened in each web view.
    private let opened = NSMapTable<WKWebView, NSMutableSet>.weakToStrongObjects()
    private let lists = DispatchQueue(label: "ikesu.folder.list", qos: .userInitiated)
    private let previews: OperationQueue = {
        let queue = OperationQueue()
        queue.maxConcurrentOperationCount = 4
        queue.qualityOfService = .userInitiated
        return queue
    }()
    private let cache: NSCache<NSString, NSData> = {
        let cache = NSCache<NSString, NSData>()
        cache.totalCostLimit = 64 << 20
        return cache
    }()

    init(theme: IkesuTheme) { self.theme = theme }

    /// The only way to show a folder: a page cannot open one by its address.
    func open(_ folder: URL, in webView: WKWebView) {
        let page = BrowserFolder.pageURL(for: folder)
        let folders = opened.object(forKey: webView) ?? NSMutableSet()
        if let path = BrowserFolder.folder(ofPage: page)?.path { folders.add(path) }
        opened.setObject(folders, forKey: webView)
        webView.load(URLRequest(url: page))
    }

    /// Only a folder page the app opened in this web view may ask, and only
    /// for its own folder. The list and previews are never pages themselves.
    private func allows(_ action: String, _ path: String, for task: WKURLSchemeTask, in webView: WKWebView) -> Bool {
        guard let folder = BrowserFolder.folder(ofPage: task.request.mainDocumentURL),
              opened.object(forKey: webView)?.contains(folder.path) == true else { return false }
        guard action == "thumb" else { return path == folder.path }
        return URL(fileURLWithPath: path).deletingLastPathComponent().resolvingSymlinksInPath().path == folder.resolvingSymlinksInPath().path
    }

    func webView(_ webView: WKWebView, start task: WKURLSchemeTask) {
        guard let url = task.request.url, let (action, path) = BrowserFolder.request(url),
              allows(action, path, for: task, in: webView) else {
            task.didFailWithError(URLError(.noPermissionsToReadFile))
            return
        }
        let id = ObjectIdentifier(task)
        running[id] = .some(nil)
        let reply: (Int, String, Data) -> Void = { [weak self] status, type, body in
            DispatchQueue.main.async {
                // WebKit raises an exception for an answer to a stopped task.
                guard let self, self.running.removeValue(forKey: id) != nil else { return }
                task.didReceive(HTTPURLResponse(url: url, statusCode: status, httpVersion: "HTTP/1.1",
                                                headerFields: ["Content-Type": type, "Cache-Control": "no-store"])!)
                task.didReceive(body)
                task.didFinish()
            }
        }
        let file = URL(fileURLWithPath: path)
        switch action {
        case "open":
            reply(200, "text/html; charset=utf-8", Data(BrowserFolder.page(for: file, theme: theme).utf8))
        case "list":
            lists.async {
                guard let entries = try? BrowserFolder.entries(of: file),
                      let body = try? JSONSerialization.data(withJSONObject: entries.map(\.json), options: .sortedKeys) else {
                    reply(404, "text/plain", Data())
                    return
                }
                reply(200, "application/json", body)
            }
        case "thumb":
            let key = url.absoluteString as NSString
            if let data = cache.object(forKey: key) {
                reply(200, "image/png", data as Data)
                return
            }
            let work = BlockOperation()
            work.addExecutionBlock { [cache, weak work] in
                guard let data = Self.preview(of: file, isCancelled: { work?.isCancelled ?? true }) else {
                    reply(404, "text/plain", Data())
                    return
                }
                cache.setObject(data as NSData, forKey: key, cost: data.count)
                reply(200, "image/png", data)
            }
            running[id] = work
            previews.addOperation(work)
        default:
            reply(404, "text/plain", Data())
        }
    }

    func webView(_ webView: WKWebView, stop task: WKURLSchemeTask) {
        // Previews of a page that was left must not hold up the next one.
        if let work = running.removeValue(forKey: ObjectIdentifier(task)) { work?.cancel() }
    }

    /// A PNG preview: the picture itself, Quick Look's for other files, or the
    /// icon Finder shows. Runs off the main thread.
    static func preview(of file: URL, pixels: Int = 640, isCancelled: () -> Bool = { false }) -> Data? {
        let kind = BrowserFolder.kind(of: file)
        if kind == .image, let source = CGImageSourceCreateWithURL(file as CFURL, nil),
           let image = CGImageSourceCreateThumbnailAtIndex(source, 0, [
               kCGImageSourceCreateThumbnailFromImageAlways: true,
               kCGImageSourceCreateThumbnailWithTransform: true,
               kCGImageSourceThumbnailMaxPixelSize: pixels
           ] as CFDictionary) {
            return png(image)
        }
        if kind != .folder {
            let side = CGFloat(pixels) / 2
            let request = QLThumbnailGenerator.Request(fileAt: file, size: CGSize(width: side, height: side), scale: 2, representationTypes: .thumbnail)
            let done = DispatchSemaphore(value: 0)
            var image: CGImage?
            QLThumbnailGenerator.shared.generateBestRepresentation(for: request) { result, _ in
                image = result?.cgImage
                done.signal()
            }
            let deadline = Date().addingTimeInterval(10)
            var finished = false
            while !finished, !isCancelled(), Date() < deadline {
                finished = done.wait(timeout: .now() + 0.1) == .success
            }
            if !finished {
                QLThumbnailGenerator.shared.cancel(request)
                if isCancelled() { return nil }
            } else if let image {
                return png(image)
            }
        }
        var box = CGRect(x: 0, y: 0, width: 256, height: 256)
        return NSWorkspace.shared.icon(forFile: file.path).cgImage(forProposedRect: &box, context: nil, hints: nil).flatMap(png)
    }

    private static func png(_ image: CGImage) -> Data? {
        NSBitmapImageRep(cgImage: image).representation(using: .png, properties: [:])
    }
}
