// The link to mwhatsd, the helper that speaks WhatsApp. One JSON object per
// line in each direction; the protocol is described in backend/main.go.
import Foundation

struct Chat: Identifiable, Decodable, Equatable {
    let jid: String
    let name: String
    let group: Bool
    let last_ts: Double
    let unread: Int
    let archived: Bool
    /// File path of the profile picture, empty when there is none.
    let avatar: String
    /// Changes when the picture does.
    let avatar_id: String
    let last_text: String
    let last_from_me: Bool
    let last_sender: String
    var id: String { jid }
}

struct Message: Identifiable, Decodable, Equatable {
    let id: String
    let from_me: Bool
    let sender_name: String
    let ts: Double
    /// For a photo, its caption.
    var text: String
    /// -1 failed, 0 sending, 1 sent, 2 delivered, 3 read.
    var status: Int
    /// "image" for a photo.
    var kind: String?
    /// File path of a downloaded photo; empty until it is asked for.
    var media: String?
    var w: Double?
    var h: Double?
    /// Set here, not by the helper: the download failed.
    var mediaFailed: Bool?

    var isPhoto: Bool { kind == "image" }
}

/// Anything mwhatsd can say. Only the fields of that event are set.
struct Event: Decodable {
    let ev: String
    var state: String?
    var code: String?
    var chat: String?
    var chat_name: String?
    var text: String?
    var id: String?
    var path: String?
    /// Notification text of a message: a photo's bubble text is only its caption.
    var notice: String?
    var status: Int?
    var notify: Bool?
    var chats: [Chat]?
    var messages: [Message]?
    /// On "messages": the message this page is older than; empty for the newest page.
    var before: String?
    /// On "messages": older messages exist.
    var more: Bool?
    var message: Message?
}

final class Backend {
    /// Called on the main thread for every event.
    var onEvent: (Event) -> Void = { _ in }
    /// Called on the main thread when the helper stops; it is started again shortly after.
    var onExit: () -> Void = {}

    private var process: Process?
    private var input: FileHandle?
    private var buffer = Data()
    private var stopping = false

    func start() {
        guard !stopping, let binary = Bundle.main.url(forAuxiliaryExecutable: "mwhatsd") else { return }
        let p = Process()
        let stdin = Pipe(), stdout = Pipe()
        p.executableURL = binary
        p.standardInput = stdin
        p.standardOutput = stdout
        p.standardError = Backend.logFile()
        buffer = Data()
        stdout.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let chunk = handle.availableData
            if chunk.isEmpty {
                handle.readabilityHandler = nil
                return
            }
            DispatchQueue.main.async { self?.received(chunk) }
        }
        p.terminationHandler = { [weak self] _ in
            DispatchQueue.main.async {
                guard let self, !self.stopping else { return }
                self.input = nil
                self.onExit()
                // Covers a QR code that timed out, a lost network at launch, an unlink.
                DispatchQueue.main.asyncAfter(deadline: .now() + 3) { self.start() }
            }
        }
        do {
            try p.run()
            process = p
            input = stdin.fileHandleForWriting
        } catch {
            NSLog("Mwhats: cannot start mwhatsd: %@", error.localizedDescription)
        }
    }

    func stop() {
        stopping = true
        try? input?.close()
        process?.terminate()
    }

    func send(_ command: [String: Any]) {
        guard let input, var data = try? JSONSerialization.data(withJSONObject: command) else { return }
        data.append(0x0A)
        try? input.write(contentsOf: data)
    }

    private func received(_ chunk: Data) {
        buffer.append(chunk)
        while let end = buffer.firstIndex(of: 0x0A) {
            let line = buffer.subdata(in: buffer.startIndex..<end)
            buffer.removeSubrange(buffer.startIndex...end)
            if let event = try? JSONDecoder().decode(Event.self, from: line) {
                onEvent(event)
            }
        }
    }

    /// The helper's warnings go to ~/Library/Logs/Mwhats.log, restarted when it grows.
    private static func logFile() -> Any {
        let url = FileManager.default.urls(for: .libraryDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("Logs/Mwhats.log")
        let size = (try? FileManager.default.attributesOfItem(atPath: url.path)[.size] as? Int) ?? 0
        if size == 0 || size > 2_000_000 {
            FileManager.default.createFile(atPath: url.path, contents: nil, attributes: [.posixPermissions: 0o600])
        }
        try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
        guard let handle = try? FileHandle(forWritingTo: url) else { return FileHandle.nullDevice }
        handle.seekToEndOfFile()
        return handle
    }
}
