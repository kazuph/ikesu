import AppKit
import ImageIO
import IkesuClientCore

struct ReviewImage {
    let label: String
    let png: Data

    // Materialize only on explicit add/send. Pane agents open local paths, just as
    // they do for files dropped into a terminal. Never write beside the original.
    static func save(_ images: [ReviewImage]) throws -> [ReviewAttachment] {
        guard !images.isEmpty else { return [] }
        let directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("ikesu-review-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false,
                                                attributes: [.posixPermissions: 0o700])
        do {
            return try images.enumerated().map { index, image in
                let url = directory.appendingPathComponent("\(index + 1).png")
                try image.png.write(to: url, options: .atomic)
                return ReviewAttachment(label: image.label, file: url)
            }
        } catch {
            try? FileManager.default.removeItem(at: directory)
            throw error
        }
    }

    /// Same private (0700) per-comment directory as attachments. Returns nil
    /// instead of throwing: a screenshot is context and must not block sending.
    static func saveScreenshot(_ png: Data?) -> URL? {
        guard let png, !png.isEmpty else { return nil }
        let directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("ikesu-review-\(UUID().uuidString)", isDirectory: true)
        do {
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false,
                                                    attributes: [.posixPermissions: 0o700])
            let url = directory.appendingPathComponent("screenshot.png")
            try png.write(to: url, options: .atomic)
            return url
        } catch {
            try? FileManager.default.removeItem(at: directory)
            return nil
        }
    }

    /// PNG bytes of an image the browser rendered (WKWebView snapshot or cached view).
    static func pngData(_ image: NSImage) -> Data? {
        guard let cg = image.cgImage(forProposedRect: nil, context: nil, hints: nil) else { return nil }
        return NSBitmapImageRep(cgImage: cg).representation(using: .png, properties: [:])
    }

    static func orientedImage(_ data: Data) -> CGImage? {
        guard let src = CGImageSourceCreateWithData(data as CFData, nil),
              let info = CGImageSourceCopyPropertiesAtIndex(src, 0, nil) as? [CFString: Any],
              let width = info[kCGImagePropertyPixelWidth] as? Int,
              let height = info[kCGImagePropertyPixelHeight] as? Int else { return nil }
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: max(width, height)
        ]
        return CGImageSourceCreateThumbnailAtIndex(src, 0, options as CFDictionary)
    }
}

struct ReviewStroke {
    enum Tool: Int, CaseIterable {
        case pencil, pen, marker, eraser, hand
        var title: String { ["鉛筆", "ボールペン", "蛍光ペン", "消しゴム", "移動"][rawValue] }
    }
    let tool: Tool
    let color: CGColor
    let width: CGFloat
    var points: [CGPoint]

    var path: CGPath {
        let path = CGMutablePath()
        path.addLines(between: points)
        if points.count == 1 { path.addLine(to: CGPoint(x: points[0].x + 0.01, y: points[0].y)) }
        return path
    }

    func intersects(_ point: CGPoint, radius: CGFloat) -> Bool {
        path.copy(strokingWithWidth: width + radius * 2, lineCap: .round, lineJoin: .round,
                  miterLimit: 1).contains(point)
    }

    func draw(_ context: CGContext) {
        context.saveGState()
        context.setLineWidth(width)
        context.setLineJoin(.round)
        context.setLineCap(tool == .marker ? .square : .round)
        context.setStrokeColor(color)
        context.setAlpha(tool == .marker ? 0.33 : tool == .pencil ? 0.72 : 1)
        context.addPath(path)
        context.strokePath()
        context.restoreGState()
    }
}

/// Page-local coordinates are independent of the viewport, zoom and backing scale.
final class ReviewPage {
    private let pdf: CGPDFPage?
    private let image: CGImage?
    let frame: CGRect
    var strokes: [ReviewStroke] = []

    init(pdf: CGPDFPage?, image: CGImage?, frame: CGRect) {
        self.pdf = pdf
        self.image = image
        self.frame = frame
    }

    var bounds: CGRect { CGRect(origin: .zero, size: frame.size) }

    func location(at point: CGPoint, zoom: CGFloat) -> ReviewLocation {
        let w = min(frame.width, max(160, 560 / zoom))
        let h = min(frame.height, max(120, 380 / zoom))
        let detail = CGRect(x: min(max(0, point.x - w/2), frame.width - w),
                            y: min(max(0, point.y - h/2), frame.height - h), width: w, height: h)
        return ReviewLocation(page: pdf?.pageNumber, size: frame.size, point: point, detail: detail)
    }

    func draw(in context: CGContext) {
        context.saveGState()
        context.clip(to: bounds)
        context.setFillColor(CGColor(gray: 1, alpha: 1))
        context.fill(bounds)
        context.saveGState()
        context.translateBy(x: 0, y: frame.height)
        context.scaleBy(x: 1, y: -1)
        if let pdf {
            context.concatenate(pdf.getDrawingTransform(.cropBox, rect: bounds, rotate: 0, preserveAspectRatio: true))
            context.drawPDFPage(pdf)
        } else if let image {
            context.draw(image, in: bounds)
        }
        context.restoreGState()
        for stroke in strokes { stroke.draw(context) }
        context.restoreGState()
    }

    func snapshot(_ rect: CGRect, point: CGPoint, limit: CGFloat) throws -> Data {
        let scale = min(3, limit / max(rect.width, rect.height))
        let width = Int(ceil(rect.width * scale)), height = Int(ceil(rect.height * scale))
        guard let context = CGContext(data: nil, width: width, height: height, bitsPerComponent: 8,
                                      bytesPerRow: 0, space: CGColorSpaceCreateDeviceRGB(),
                                      bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else {
            throw CocoaError(.fileWriteUnknown)
        }
        context.translateBy(x: 0, y: CGFloat(height))
        context.scaleBy(x: scale, y: -scale)
        context.translateBy(x: -rect.minX, y: -rect.minY)
        draw(in: context)
        // Hollow, high-contrast locator keeps even small lettering visible.
        context.translateBy(x: point.x, y: point.y)
        context.scaleBy(x: 1/scale, y: 1/scale)
        for (color, lineWidth) in [(CGColor(gray: 1, alpha: 1), 6.0),
                                   (CGColor(red: 0, green: 0.36, blue: 1, alpha: 1), 3.0)] {
            context.setStrokeColor(color)
            context.setLineWidth(lineWidth)
            context.strokeEllipse(in: CGRect(x: -17, y: -17, width: 34, height: 34))
        }
        guard let cg = context.makeImage(),
              let png = NSBitmapImageRep(cgImage: cg).representation(using: .png, properties: [:]) else {
            throw CocoaError(.fileWriteUnknown)
        }
        return png
    }

    func capture(_ location: ReviewLocation) throws -> [ReviewImage] {
        var result = [ReviewImage(label: "指摘周辺（青い円の中心）",
                                  png: try snapshot(location.detail, point: location.point, limit: 1440))]
        if location.detail != bounds {
            result.append(ReviewImage(label: "赤入れ全体（同じページ）",
                                      png: try snapshot(bounds, point: location.point, limit: 1800)))
        }
        return result
    }
}

final class ReviewDocument {
    let url: URL
    let pages: [ReviewPage]
    let size: CGSize
    private let pdf: CGPDFDocument?

    init?(url: URL, data: Data) {
        self.url = url
        if data.prefix(1024).range(of: Data("%PDF-".utf8)) != nil {
            guard let provider = CGDataProvider(data: data as CFData), let document = CGPDFDocument(provider),
                  document.isUnlocked, document.numberOfPages > 0 else { return nil }
            pdf = document
            var sizes: [CGSize] = []
            for i in 1...document.numberOfPages {
                guard let page = document.page(at: i) else { return nil }
                let box = page.getBoxRect(.cropBox).intersection(page.getBoxRect(.mediaBox))
                guard !box.isEmpty, !box.isInfinite else { return nil }
                sizes.append(page.rotationAngle % 180 == 0 ? box.size : CGSize(width: box.height, height: box.width))
            }
            let width = sizes.map(\.width).max() ?? 0
            var y: CGFloat = 0
            pages = sizes.enumerated().map { index, size in
                defer { y += size.height + 12 }
                let frame = CGRect(origin: CGPoint(x: (width - size.width)/2, y: y), size: size)
                return ReviewPage(pdf: document.page(at: index + 1), image: nil, frame: frame)
            }
            size = CGSize(width: width, height: y - 12)
        } else {
            guard let image = ReviewImage.orientedImage(data) else { return nil }
            pdf = nil
            size = CGSize(width: image.width, height: image.height)
            pages = [ReviewPage(pdf: nil, image: image, frame: CGRect(origin: .zero, size: size))]
        }
    }

    func page(for location: ReviewLocation) -> ReviewPage? {
        let index = (location.page ?? 1) - 1
        guard pages.indices.contains(index), pages[index].frame.size == location.size,
              (pdf == nil) == (location.page == nil) else { return nil }
        return pages[index]
    }
}
