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

    /// Renders a single comment's target highlight, pin marker, leader line, and
    /// comment callout directly onto a clean (pin-free) browser screenshot so
    /// each comment gets its own unobstructed, self-explanatory visual context.
    static func annotateScreenshot(
        basePNG: Data,
        pinNumber: Int,
        commentText: String,
        viewportPoint: CGPoint?,
        viewportSize: CGSize?,
        elementRect: CGRect?,
        pageZoom: CGFloat = 1.0
    ) -> Data {
        guard let cgImage = orientedImage(basePNG) else { return basePNG }
        let pixelW = cgImage.width
        let pixelH = cgImage.height
        guard pixelW > 0, pixelH > 0 else { return basePNG }

        // Determine coordinate scale from CSS viewport points to image pixels.
        let scaleX: CGFloat
        let scaleY: CGFloat
        if let vs = viewportSize, vs.width > 0, vs.height > 0 {
            let z = pageZoom > 0 ? pageZoom : 1.0
            scaleX = CGFloat(pixelW) / (vs.width * z)
            scaleY = CGFloat(pixelH) / (vs.height * z)
        } else {
            scaleX = 1.0
            scaleY = 1.0
        }
        let z = pageZoom > 0 ? pageZoom : 1.0
        let uiScale = max(1.0, min(scaleX, scaleY))

        // Map top-left CSS viewport coordinates to top-left pixel coordinates.
        let toPixelPoint: (CGPoint) -> CGPoint = { pt in
            CGPoint(
                x: max(0, min(CGFloat(pixelW), pt.x * z * scaleX)),
                y: max(0, min(CGFloat(pixelH), pt.y * z * scaleY))
            )
        }
        let toPixelRect: (CGRect) -> CGRect = { r in
            let p1 = toPixelPoint(CGPoint(x: r.minX, y: r.minY))
            let p2 = toPixelPoint(CGPoint(x: r.maxX, y: r.maxY))
            return CGRect(x: p1.x, y: p1.y, width: max(0, p2.x - p1.x), height: max(0, p2.y - p1.y))
        }

        let targetRect: CGRect? = elementRect.flatMap { r in
            guard r.width > 0, r.height > 0 else { return nil }
            let pr = toPixelRect(r)
            return pr.width > 1 && pr.height > 1 ? pr : nil
        }
        let pinPt: CGPoint? = viewportPoint.map(toPixelPoint) ?? targetRect.map { CGPoint(x: $0.midX, y: $0.midY) }

        guard let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: pixelW,
            pixelsHigh: pixelH,
            bitsPerSample: 8,
            samplesPerPixel: 4,
            hasAlpha: true,
            isPlanar: false,
            colorSpaceName: .deviceRGB,
            bytesPerRow: 0,
            bitsPerPixel: 0
        ), let nsCtx = NSGraphicsContext(bitmapImageRep: rep) else {
            return basePNG
        }

        // Draw base image in standard bottom-left coordinates first.
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = nsCtx
        let ctx = nsCtx.cgContext
        ctx.draw(cgImage, in: CGRect(x: 0, y: 0, width: pixelW, height: pixelH))

        // Switch to a flipped top-left NSGraphicsContext so both NSBezierPath
        // and NSString.draw render right-side-up in CSS viewport coordinates.
        ctx.saveGState()
        ctx.translateBy(x: 0, y: CGFloat(pixelH))
        ctx.scaleBy(x: 1, y: -1)
        let flippedCtx = NSGraphicsContext(cgContext: ctx, flipped: true)
        NSGraphicsContext.current = flippedCtx

        // 1. Highlight target element rect (if available and not the whole page).
        if let tr = targetRect, tr.width < CGFloat(pixelW) * 0.95 || tr.height < CGFloat(pixelH) * 0.95 {
            let insetRect = tr.insetBy(dx: -2 * uiScale, dy: -2 * uiScale)
            let path = NSBezierPath(roundedRect: insetRect, xRadius: 4 * uiScale, yRadius: 4 * uiScale)
            NSColor(srgbRed: 0.94, green: 0.27, blue: 0.27, alpha: 0.12).setFill()
            path.fill()
            NSColor(srgbRed: 0.94, green: 0.27, blue: 0.27, alpha: 0.92).setStroke()
            path.lineWidth = 2.5 * uiScale
            path.stroke()
        }

        let trimmedComment = commentText.trimmingCharacters(in: .whitespacesAndNewlines)

        // 2. Draw pin + callout bubble at pinPt (or top-left fallback if no point).
        let anchor = pinPt ?? CGPoint(x: 24 * uiScale, y: 24 * uiScale)
        let pinRadius = 13 * uiScale

        // Measure callout box.
        let margin = 12 * uiScale
        let gap = 22 * uiScale
        let padX = 12 * uiScale
        let padY = 9 * uiScale
        let maxBubbleW = min(340 * uiScale, max(160 * uiScale, CGFloat(pixelW) * 0.44))
        let headerFont = NSFont.systemFont(ofSize: 11 * uiScale, weight: .bold)
        let bodyFont = NSFont.systemFont(ofSize: 12.5 * uiScale, weight: .medium)
        let headerText = "#\(pinNumber) コメント"
        let displayComment = trimmedComment.isEmpty ? "(コメント)" : (trimmedComment.count > 220 ? String(trimmedComment.prefix(219)) + "…" : trimmedComment)

        let headerAttrs: [NSAttributedString.Key: Any] = [
            .font: headerFont,
            .foregroundColor: NSColor(srgbRed: 0.58, green: 0.77, blue: 0.99, alpha: 1.0),
        ]
        let bodyParagraph = NSMutableParagraphStyle()
        bodyParagraph.lineBreakMode = .byWordWrapping
        bodyParagraph.lineSpacing = 2 * uiScale
        let bodyAttrs: [NSAttributedString.Key: Any] = [
            .font: bodyFont,
            .foregroundColor: NSColor(srgbRed: 0.96, green: 0.97, blue: 0.99, alpha: 1.0),
            .paragraphStyle: bodyParagraph,
        ]
        let innerMaxW = max(80 * uiScale, maxBubbleW - padX * 2)
        let headerSize = (headerText as NSString).size(withAttributes: headerAttrs)
        let bodyBounds = (displayComment as NSString).boundingRect(
            with: CGSize(width: innerMaxW, height: 140 * uiScale),
            options: [.usesLineFragmentOrigin, .usesFontLeading],
            attributes: bodyAttrs
        )
        let bubbleW = max(headerSize.width, ceil(bodyBounds.width)) + padX * 2
        let headerGap = 4 * uiScale
        let bubbleH = ceil(headerSize.height) + headerGap + ceil(bodyBounds.height) + padY * 2

        // Place callout on the side with more room so it does not cover the target.
        let spaceRight = CGFloat(pixelW) - (anchor.x + gap + margin)
        let placeRight = spaceRight >= bubbleW || anchor.x < CGFloat(pixelW) * 0.5
        var bubbleX = placeRight ? (anchor.x + gap) : (anchor.x - gap - bubbleW)
        bubbleX = max(margin, min(CGFloat(pixelW) - margin - bubbleW, bubbleX))

        var bubbleY = anchor.y - bubbleH * 0.5
        if let tr = targetRect, tr.intersects(CGRect(x: bubbleX, y: bubbleY, width: bubbleW, height: bubbleH)) {
            // Try placing below or above the highlighted element to keep it visible.
            let belowY = tr.maxY + 12 * uiScale
            let aboveY = tr.minY - 12 * uiScale - bubbleH
            if belowY + bubbleH + margin <= CGFloat(pixelH) {
                bubbleY = belowY
            } else if aboveY >= margin {
                bubbleY = aboveY
            }
        }
        bubbleY = max(margin, min(CGFloat(pixelH) - margin - bubbleH, bubbleY))
        let bubbleRect = CGRect(x: bubbleX, y: bubbleY, width: bubbleW, height: bubbleH)

        // Leader line from pin center to nearest edge of callout.
        let targetEdgeX = max(bubbleRect.minX, min(bubbleRect.maxX, anchor.x))
        let targetEdgeY = max(bubbleRect.minY, min(bubbleRect.maxY, anchor.y))
        let leader = NSBezierPath()
        leader.move(to: anchor)
        leader.line(to: CGPoint(x: targetEdgeX, y: targetEdgeY))
        NSColor.white.withAlphaComponent(0.9).setStroke()
        leader.lineWidth = 4.0 * uiScale
        leader.stroke()
        NSColor(srgbRed: 0.94, green: 0.27, blue: 0.27, alpha: 0.95).setStroke()
        leader.lineWidth = 2.0 * uiScale
        leader.stroke()

        // Callout card with shadow.
        ctx.saveGState()
        ctx.setShadow(offset: CGSize(width: 0, height: -3 * uiScale), blur: 10 * uiScale, color: NSColor.black.withAlphaComponent(0.42).cgColor)
        let bubblePath = NSBezierPath(roundedRect: bubbleRect, xRadius: 9 * uiScale, yRadius: 9 * uiScale)
        NSColor(srgbRed: 0.11, green: 0.13, blue: 0.19, alpha: 0.94).setFill()
        bubblePath.fill()
        ctx.restoreGState()
        NSColor(srgbRed: 0.94, green: 0.27, blue: 0.27, alpha: 0.85).setStroke()
        bubblePath.lineWidth = 1.5 * uiScale
        bubblePath.stroke()

        // Draw header & comment text inside callout (flipped context).
        let textX = bubbleRect.minX + padX
        let headerY = bubbleRect.minY + padY
        (headerText as NSString).draw(at: CGPoint(x: textX, y: headerY), withAttributes: headerAttrs)
        let bodyRect = CGRect(
            x: textX,
            y: headerY + ceil(headerSize.height) + headerGap,
            width: bubbleRect.width - padX * 2,
            height: bubbleRect.height - padY * 2 - ceil(headerSize.height) - headerGap
        )
        (displayComment as NSString).draw(with: bodyRect, options: [.usesLineFragmentOrigin, .usesFontLeading], attributes: bodyAttrs)

        // Pin target ring + numbered badge at exact click point.
        if pinPt != nil {
            let outerRing = NSBezierPath(ovalIn: CGRect(
                x: anchor.x - (pinRadius + 4 * uiScale),
                y: anchor.y - (pinRadius + 4 * uiScale),
                width: (pinRadius + 4 * uiScale) * 2,
                height: (pinRadius + 4 * uiScale) * 2
            ))
            NSColor(srgbRed: 0.94, green: 0.27, blue: 0.27, alpha: 0.28).setFill()
            outerRing.fill()

            let pinCircle = NSBezierPath(ovalIn: CGRect(
                x: anchor.x - pinRadius,
                y: anchor.y - pinRadius,
                width: pinRadius * 2,
                height: pinRadius * 2
            ))
            NSColor(srgbRed: 0.94, green: 0.27, blue: 0.27, alpha: 1.0).setFill()
            pinCircle.fill()
            NSColor.white.setStroke()
            pinCircle.lineWidth = 2.5 * uiScale
            pinCircle.stroke()

            let numStr = "\(pinNumber)" as NSString
            let numAttrs: [NSAttributedString.Key: Any] = [
                .font: NSFont.systemFont(ofSize: 12 * uiScale, weight: .bold),
                .foregroundColor: NSColor.white,
            ]
            let numSize = numStr.size(withAttributes: numAttrs)
            numStr.draw(
                at: CGPoint(x: anchor.x - numSize.width / 2, y: anchor.y - numSize.height / 2),
                withAttributes: numAttrs
            )
        }

        ctx.restoreGState()
        NSGraphicsContext.restoreGraphicsState()
        return rep.representation(using: .png, properties: [:]) ?? basePNG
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
    var isImage: Bool { pdf == nil }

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
