// App state: connection, chat list, the open chat.
import AppKit
import SwiftUI
import UserNotifications

@MainActor
final class Store: NSObject, ObservableObject, UNUserNotificationCenterDelegate {
    enum Link: Equatable {
        case connecting, pairing, connected, disconnected
    }

    @Published var link = Link.connecting
    @Published var qr = ""
    @Published var chats: [Chat] = []
    @Published var selected: String? {
        didSet { if selected != oldValue { openSelected() } }
    }
    @Published var messages: [Message] = []
    /// The open chat has messages older than those loaded.
    @Published var hasOlder = false
    /// An older page was asked for and has not arrived.
    private var loadingOlder = false
    /// Older messages come in pages of this many.
    private let olderPage = 50
    @Published var problem = ""

    private let backend = Backend()
    private var problemTimer: Timer?

    override init() {
        super.init()
        signal(SIGPIPE, SIG_IGN) // a write to a helper that just died must not kill the app
        backend.onEvent = { [weak self] event in self?.handle(event) }
        backend.onExit = { [weak self] in
            guard let self else { return }
            if self.link != .pairing { self.link = .connecting }
        }
        backend.start()

        let center = UNUserNotificationCenter.current()
        center.delegate = self
        center.requestAuthorization(options: [.alert, .sound, .badge]) { _, _ in }
        NotificationCenter.default.addObserver(
            forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main
        ) { [weak self] _ in
            Task { @MainActor in self?.markSelectedRead() }
        }
        NotificationCenter.default.addObserver(
            forName: NSApplication.willTerminateNotification, object: nil, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.backend.stop() }
        }
    }

    var selectedChat: Chat? { chats.first { $0.jid == selected } }

    func send(_ text: String) {
        guard let selected, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        backend.send(["cmd": "send", "chat": selected, "text": text])
    }

    /// Sends a file from disk: photos as photos, anything else as a document.
    func sendFile(_ url: URL, caption: String) {
        guard let selected else { return }
        backend.send(["cmd": "sendfile", "chat": selected, "path": url.path, "text": caption])
    }

    /// Archives on WhatsApp too; the list updates when the helper confirms.
    func setArchived(_ chat: Chat, _ archived: Bool) {
        backend.send(["cmd": "archive", "chat": chat.jid, "archive": archived])
    }

    /// Asks for a photo to be downloaded; the answer arrives as a "media" event.
    func loadPhoto(_ message: Message) {
        guard let selected else { return }
        backend.send(["cmd": "media", "chat": selected, "id": message.id])
    }

    /// Asks for the page of messages before the oldest one shown.
    func loadOlder() {
        guard let selected, hasOlder, !loadingOlder, let first = messages.first else { return }
        loadingOlder = true
        backend.send(["cmd": "messages", "chat": selected, "before": first.id, "limit": olderPage])
    }

    /// Reloads the open chat, as many messages as are shown (at least the last one).
    private func reloadSelected() {
        guard let selected else { return }
        backend.send(["cmd": "messages", "chat": selected, "limit": max(messages.count, 1)])
    }

    func unlink() {
        backend.send(["cmd": "logout"])
    }

    private func openSelected() {
        messages = []
        hasOlder = false
        loadingOlder = false
        guard selected != nil else { return }
        // Only the last message at first; the chat view asks for older pages as they scroll into view.
        reloadSelected()
        markSelectedRead()
    }

    /// Reading happens when the chat is on screen in the frontmost app.
    private func markSelectedRead() {
        guard let chat = selectedChat, chat.unread > 0, NSApp.isActive else { return }
        backend.send(["cmd": "read", "chat": chat.jid])
    }

    private func handle(_ e: Event) {
        switch e.ev {
        case "state":
            switch e.state {
            case "pairing": link = .pairing
            case "connected":
                link = .connected
                qr = ""
                backend.send(["cmd": "chats"])
                reloadSelected()
            case "disconnected": link = .disconnected
            case "logged_out":
                link = .connecting
                chats = []
                messages = []
                hasOlder = false
                selected = nil
            default: link = .connecting
            }
        case "qr":
            qr = e.code ?? ""
        case "chats":
            chats = e.chats ?? []
            NSApp.dockTile.badgeLabel = {
                let unread = chats.reduce(0) { $0 + ($1.archived ? 0 : $1.unread) }
                return unread > 0 ? String(unread) : nil
            }()
            markSelectedRead()
        case "messages":
            guard e.chat == selected else { return }
            let page = e.messages ?? []
            if let before = e.before, !before.isEmpty {
                // An older page: put it in front if the chat still starts where it was asked from.
                loadingOlder = false
                guard messages.first?.id == before else { return }
                let shown = Set(messages.map(\.id))
                messages.insert(contentsOf: page.filter { !shown.contains($0.id) }, at: 0)
            } else {
                messages = page
            }
            hasOlder = e.more ?? false
        case "message":
            guard let m = e.message, let chat = e.chat else { return }
            let onScreen = chat == selected && NSApp.isActive
            if chat == selected, !messages.contains(where: { $0.id == m.id }) {
                messages.append(m)
            }
            if onScreen {
                if !m.from_me { backend.send(["cmd": "read", "chat": chat]) }
            } else if e.notify == true {
                notify(chat: chat, title: e.chat_name ?? "", message: m, text: e.notice ?? m.text)
            }
        case "media":
            if e.chat == selected, let i = messages.firstIndex(where: { $0.id == e.id }) {
                messages[i].media = e.path
                messages[i].mediaFailed = (e.path ?? "").isEmpty
            }
        case "status":
            if e.chat == selected, let i = messages.firstIndex(where: { $0.id == e.id }) {
                messages[i].status = e.status ?? messages[i].status
            }
        case "reload":
            reloadSelected()
        case "error":
            show(problem: e.text ?? "")
        default:
            break
        }
    }

    private func show(problem text: String) {
        problem = text
        problemTimer?.invalidate()
        problemTimer = Timer.scheduledTimer(withTimeInterval: 6, repeats: false) { [weak self] _ in
            Task { @MainActor in self?.problem = "" }
        }
    }

    private func notify(chat: String, title: String, message: Message, text: String) {
        let content = UNMutableNotificationContent()
        content.title = title
        // In a group the title is the group, so say who wrote.
        let isGroup = chat.hasSuffix("@g.us")
        content.body = isGroup && !message.sender_name.isEmpty
            ? "\(message.sender_name): \(text)" : text
        content.sound = .default
        content.userInfo = ["chat": chat]
        // One notification per chat: a newer message replaces the older one.
        UNUserNotificationCenter.current().add(
            UNNotificationRequest(identifier: chat, content: content, trigger: nil))
    }

    // Clicking a notification opens that chat.
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse
    ) async {
        let chat = response.notification.request.content.userInfo["chat"] as? String
        await MainActor.run {
            NSApp.activate(ignoringOtherApps: true)
            if let chat { self.selected = chat }
        }
    }
}
