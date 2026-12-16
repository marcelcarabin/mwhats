// Draws the app icon into an .iconset folder: swiftc icon.swift && ./icon out.iconset
import AppKit

func render(_ px: Int) -> Data? {
    guard let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: px, pixelsHigh: px, bitsPerSample: 8,
                                     samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                                     colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0),
          let gc = NSGraphicsContext(bitmapImageRep: rep) else { return nil }
    NSGraphicsContext.current = gc
    let ctx = gc.cgContext
    let s = CGFloat(px)
    let inset = s * 0.09
    let rect = CGRect(x: inset, y: inset, width: s - inset * 2, height: s - inset * 2)
    let shape = CGPath(roundedRect: rect, cornerWidth: rect.width * 0.225, cornerHeight: rect.width * 0.225, transform: nil)
    func color(_ hex: UInt32, _ a: CGFloat = 1) -> CGColor {
        CGColor(red: CGFloat((hex >> 16) & 255) / 255, green: CGFloat((hex >> 8) & 255) / 255,
                blue: CGFloat(hex & 255) / 255, alpha: a)
    }

    ctx.saveGState()
    ctx.addPath(shape)
    ctx.clip()
    let bg = CGGradient(colorsSpace: CGColorSpaceCreateDeviceRGB(),
                        colors: [color(0x4F7CFF), color(0x7A3FE0)] as CFArray, locations: [0, 1])!
    ctx.drawLinearGradient(bg, start: CGPoint(x: 0, y: s), end: CGPoint(x: s, y: 0), options: [])
    ctx.restoreGState()

    // Speech bubble with a tail at the bottom left.
    let bubble = CGRect(x: s * 0.24, y: s * 0.34, width: s * 0.52, height: s * 0.40)
    ctx.setFillColor(color(0xFFFFFF))
    ctx.addPath(CGPath(roundedRect: bubble, cornerWidth: s * 0.11, cornerHeight: s * 0.11, transform: nil))
    ctx.fillPath()
    ctx.move(to: CGPoint(x: s * 0.31, y: s * 0.38))
    ctx.addLine(to: CGPoint(x: s * 0.27, y: s * 0.24))
    ctx.addLine(to: CGPoint(x: s * 0.44, y: s * 0.36))
    ctx.closePath()
    ctx.fillPath()

    // The letter M inside it.
    let font = NSFont.systemFont(ofSize: s * 0.27, weight: .heavy)
    let text = NSAttributedString(string: "M", attributes: [
        .font: font, .foregroundColor: NSColor(cgColor: color(0x5B5BEA)) ?? .blue,
    ])
    let size = text.size()
    text.draw(at: CGPoint(x: bubble.midX - size.width / 2, y: bubble.midY - size.height / 2))

    NSGraphicsContext.current = nil
    return rep.representation(using: .png, properties: [:])
}

let out = URL(fileURLWithPath: CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "AppIcon.iconset")
try? FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)
for (name, px) in [("icon_16x16", 16), ("icon_16x16@2x", 32), ("icon_32x32", 32), ("icon_32x32@2x", 64),
                   ("icon_128x128", 128), ("icon_128x128@2x", 256), ("icon_256x256", 256),
                   ("icon_256x256@2x", 512), ("icon_512x512", 512), ("icon_512x512@2x", 1024)] {
    if let data = render(px) { try? data.write(to: out.appendingPathComponent(name + ".png")) }
}
