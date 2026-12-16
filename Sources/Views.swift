import CoreImage.CIFilterBuiltins
import SwiftUI

/// `@State` is a macro in the macOS 27 SDK and its plugin ships only with Xcode.
/// Going through a typealias uses the plain property wrapper, so the app builds
/// with the Command Line Tools alone.
typealias ViewState<T> = SwiftUI.State<T>

@main
struct MwhatsApp: App {
    @StateObject private var store = Store()
    @ViewState private var confirmUnlink = false

    var body: some Scene {
        WindowGroup("Mwhats") {
            RootView()
                .environmentObject(store)
                .frame(minWidth: 720, minHeight: 440)
                .confirmationDialog("Unlink this Mac from WhatsApp?", isPresented: $confirmUnlink) {
                    Button("Unlink", role: .destructive) { store.unlink() }
                } message: {
                    Text("Chats stored on this Mac are removed. Your phone keeps everything.")
                }
        }
        .defaultSize(width: 960, height: 640)
        .commands {
            CommandGroup(replacing: .newItem) {}
            CommandGroup(after: .appSettings) {
                Button("Unlink This Mac...") { confirmUnlink = true }
                    .disabled(store.link == .pairing)
            }
        }
    }
}

struct RootView: View {
    @EnvironmentObject var store: Store

    var body: some View {
        Group {
            if store.link == .pairing {
                PairingView()
            } else if store.chats.isEmpty && store.link != .connected {
                VStack(spacing: 12) {
                    ProgressView()
                    Text("Connecting to WhatsApp...").foregroundStyle(.secondary)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                NavigationSplitView {
                    ChatList()
                        .navigationSplitViewColumnWidth(min: 240, ideal: 300, max: 420)
                } detail: {
                    if let chat = store.selectedChat {
                        ChatView(chat: chat)
                    } else {
                        Text(store.chats.isEmpty ? "Waiting for your chats from the phone..." : "Select a chat")
                            .foregroundStyle(.secondary)
                    }
                }
            }
        }
        .overlay(alignment: .bottom) {
            if !store.problem.isEmpty {
                Text(store.problem)
                    .font(.callout)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 8)
                    .background(.red.opacity(0.9), in: Capsule())
                    .foregroundStyle(.white)
                    .padding(.bottom, 64)
            }
        }
    }
}

struct PairingView: View {
    @EnvironmentObject var store: Store

    var body: some View {
        VStack(spacing: 20) {
            Text("Link Mwhats to WhatsApp").font(.title2.bold())
            if let image = qrImage(store.qr) {
                Image(nsImage: image)
                    .interpolation(.none)
                    .resizable()
                    .frame(width: 260, height: 260)
                    .padding(14)
                    .background(.white, in: RoundedRectangle(cornerRadius: 14))
            } else {
                ProgressView().frame(width: 288, height: 288)
            }
            VStack(alignment: .leading, spacing: 6) {
                Text("1. Open WhatsApp on your phone.")
                Text("2. Settings, then Linked Devices, then Link a Device.")
                Text("3. Point the phone at this code.")
            }
            .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private func qrImage(_ text: String) -> NSImage? {
        guard !text.isEmpty else { return nil }
        let filter = CIFilter.qrCodeGenerator()
        filter.message = Data(text.utf8)
        filter.correctionLevel = "L"
        guard let output = filter.outputImage else { return nil }
        let rep = NSCIImageRep(ciImage: output)
        let image = NSImage(size: rep.size)
        image.addRepresentation(rep)
        return image
    }
}

struct ChatList: View {
    @EnvironmentObject var store: Store
    @ViewState private var search = ""
    @ViewState private var showArchived = false

    private var archivedCount: Int { store.chats.filter(\.archived).count }

    /// Chats or the archive; a search looks through both.
    private var shown: [Chat] {
        if !search.isEmpty {
            return store.chats.filter { $0.name.localizedCaseInsensitiveContains(search) }
        }
        return store.chats.filter { $0.archived == showArchived }
    }

    var body: some View {
        List(shown, selection: $store.selected) { chat in
            ChatRow(chat: chat)
                .tag(chat.jid)
                .contextMenu {
                    Button(chat.archived ? "Unarchive" : "Archive") {
                        store.setArchived(chat, !chat.archived)
                    }
                }
        }
        .searchable(text: $search, placement: .sidebar, prompt: "Search chats")
        .safeAreaInset(edge: .top, spacing: 0) {
            if search.isEmpty && (showArchived || archivedCount > 0) {
                Button {
                    showArchived.toggle()
                } label: {
                    HStack {
                        Image(systemName: showArchived ? "chevron.left" : "archivebox")
                        Text(showArchived ? "Chats" : "Archived")
                        Spacer()
                        if !showArchived { Text(String(archivedCount)).foregroundStyle(.secondary) }
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .padding(.horizontal, 16)
                .padding(.vertical, 8)
                .background(.bar)
            }
        }
        .safeAreaInset(edge: .bottom) {
            if store.link != .connected {
                Label(store.link == .disconnected ? "Offline. Reconnecting..." : "Connecting...",
                      systemImage: "wifi.slash")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, 6)
                    .background(.bar)
            }
        }
    }
}

struct ChatRow: View {
    let chat: Chat

    private var preview: String {
        if chat.last_from_me { return "You: " + chat.last_text }
        if chat.group && !chat.last_sender.isEmpty { return chat.last_sender + ": " + chat.last_text }
        return chat.last_text
    }

    var body: some View {
        HStack(spacing: 10) {
            Avatar(chat: chat, size: 38)
            VStack(alignment: .leading, spacing: 2) {
                HStack {
                    Text(chat.name).fontWeight(.semibold).lineLimit(1)
                    Spacer()
                    Text(listTime(chat.last_ts))
                        .font(.caption)
                        .foregroundStyle(chat.unread > 0 ? Color.accentColor : .secondary)
                }
                HStack {
                    Text(preview).font(.callout).foregroundStyle(.secondary).lineLimit(1)
                    Spacer()
                    if chat.unread > 0 {
                        Text(String(chat.unread))
                            .font(.caption2.bold())
                            .padding(.horizontal, 6)
                            .padding(.vertical, 2)
                            .background(Color.accentColor, in: Capsule())
                            .foregroundStyle(.white)
                    }
                }
            }
        }
        .padding(.vertical, 4)
    }
}

/// The chat's profile picture, or a coloured initial when it has none.
struct Avatar: View {
    let chat: Chat
    let size: CGFloat

    private static let cache = NSCache<NSString, NSImage>()

    private var picture: NSImage? {
        guard !chat.avatar.isEmpty else { return nil }
        let key = (chat.avatar + chat.avatar_id) as NSString
        if let hit = Avatar.cache.object(forKey: key) { return hit }
        guard let image = NSImage(contentsOfFile: chat.avatar) else { return nil }
        Avatar.cache.setObject(image, forKey: key)
        return image
    }

    var body: some View {
        if let picture {
            Image(nsImage: picture)
                .resizable()
                .aspectRatio(contentMode: .fill)
                .frame(width: size, height: size)
                .clipShape(Circle())
        } else {
            // A stable colour per name.
            let hue = Double(chat.name.unicodeScalars.reduce(0) { ($0 &* 31 &+ Int($1.value)) % 360 }) / 360
            ZStack {
                Circle().fill(Color(hue: hue, saturation: 0.45, brightness: 0.75))
                if chat.group {
                    Image(systemName: "person.2.fill").font(.system(size: size * 0.4))
                } else {
                    Text(String(chat.name.first { $0.isLetter || $0.isNumber } ?? "?").uppercased())
                        .font(.system(size: size * 0.45, weight: .semibold))
                }
            }
            .foregroundStyle(.white)
            .frame(width: size, height: size)
        }
    }
}

struct ChatView: View {
    @EnvironmentObject var store: Store
    let chat: Chat
    @ViewState private var draft = ""
    @FocusState private var typing: Bool

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(spacing: 2) {
                    if store.hasOlder {
                        // Seen at the top: fetch the next older page. A new id per page makes it
                        // appear again, so pages keep coming while it stays on screen.
                        ProgressView()
                            .controlSize(.small)
                            .padding(.vertical, 8)
                            .id("older-" + (store.messages.first?.id ?? ""))
                            .onAppear { store.loadOlder() }
                    }
                    ForEach(Array(store.messages.enumerated()), id: \.element.id) { index, message in
                        let previous = index > 0 ? store.messages[index - 1] : nil
                        if previous == nil || !sameDay(previous!.ts, message.ts) {
                            Text(dayLabel(message.ts))
                                .font(.caption)
                                .foregroundStyle(.secondary)
                                .padding(.horizontal, 10)
                                .padding(.vertical, 3)
                                .background(.quaternary, in: Capsule())
                                .padding(.vertical, 8)
                        }
                        Bubble(
                            message: message,
                            // In a group, name the sender at the start of each run of their messages.
                            showSender: chat.group && !message.from_me
                                && (previous == nil || previous!.from_me
                                    || previous!.sender_name != message.sender_name)
                        )
                        .id(message.id)
                    }
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 10)
            }
            .defaultScrollAnchor(.bottom)
            .onChange(of: store.messages.last?.id) {
                if let last = store.messages.last?.id { proxy.scrollTo(last, anchor: .bottom) }
            }
            .onChange(of: store.messages.first?.id) { oldFirst, _ in
                // An older page went in above: keep the message that was at the top where it was.
                guard let oldFirst, store.messages.contains(where: { $0.id == oldFirst }),
                    store.messages.first?.id != oldFirst
                else { return }
                proxy.scrollTo(oldFirst, anchor: .top)
            }
        }
        .safeAreaInset(edge: .bottom) { composer }
        .navigationTitle(chat.name)
        .onAppear { typing = true }
        .onChange(of: chat.jid) {
            draft = ""
            typing = true
        }
    }

    private var composer: some View {
        HStack(alignment: .bottom, spacing: 8) {
            Button(action: pickFiles) {
                Image(systemName: "plus.circle.fill").font(.system(size: 26))
            }
            .buttonStyle(.plain)
            .foregroundStyle(store.link == .connected ? Color.accentColor : Color.secondary)
            .disabled(store.link != .connected)
            .help("Send a photo or file")
            TextField("Message", text: $draft, axis: .vertical)
                .textFieldStyle(.plain)
                .lineLimit(1...6)
                .focused($typing)
                .onSubmit(sendDraft)
                .padding(.horizontal, 12)
                .padding(.vertical, 8)
                .background(.quaternary, in: RoundedRectangle(cornerRadius: 16))
            Button(action: sendDraft) {
                Image(systemName: "arrow.up.circle.fill").font(.system(size: 26))
            }
            .buttonStyle(.plain)
            .foregroundStyle(canSend ? Color.accentColor : Color.secondary)
            .disabled(!canSend)
        }
        .padding(10)
        .background(.bar)
    }

    private var canSend: Bool {
        store.link == .connected && !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// Picks files to send. The draft, if any, goes along as the first file's caption.
    private func pickFiles() {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = true
        panel.canChooseDirectories = false
        panel.message = "Send to \(chat.name)"
        panel.prompt = "Send"
        guard panel.runModal() == .OK, !panel.urls.isEmpty else { return }
        let caption = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        for (index, url) in panel.urls.enumerated() {
            store.sendFile(url, caption: index == 0 ? caption : "")
        }
        draft = ""
        typing = true
    }

    private func sendDraft() {
        guard canSend else { return }
        store.send(draft)
        draft = ""
        typing = true
    }
}

struct Bubble: View {
    let message: Message
    let showSender: Bool

    var body: some View {
        HStack {
            if message.from_me { Spacer(minLength: 60) }
            VStack(alignment: .leading, spacing: 2) {
                if showSender {
                    Text(message.sender_name)
                        .font(.caption.bold())
                        .foregroundStyle(Color.accentColor)
                }
                if message.isPhoto { Photo(message: message) }
                if !message.isPhoto || !message.text.isEmpty {
                    Text(linked(message.text))
                        .textSelection(.enabled)
                        // A long caption wraps under the photo instead of widening the bubble.
                        .frame(maxWidth: message.isPhoto ? Photo.size(of: message).width : nil, alignment: .leading)
                }
                HStack(spacing: 3) {
                    Spacer(minLength: 0)
                    Text(clock(message.ts))
                    if message.from_me { Image(systemName: tick).foregroundStyle(tickColor) }
                }
                .font(.caption2)
                .foregroundStyle(.secondary)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 6)
            .background(
                message.from_me ? Color.accentColor.opacity(0.22) : Color.secondary.opacity(0.16),
                in: RoundedRectangle(cornerRadius: 12))
            .fixedSize(horizontal: true, vertical: false)
            .frame(maxWidth: 520, alignment: message.from_me ? .trailing : .leading)
            if !message.from_me { Spacer(minLength: 60) }
        }
        .padding(.top, showSender ? 6 : 0)
    }

    private var tick: String {
        switch message.status {
        case ..<0: return "exclamationmark.circle"
        case 0: return "clock"
        case 1: return "checkmark"
        default: return "checkmark.circle" + (message.status >= 3 ? ".fill" : "")
        }
    }

    private var tickColor: Color {
        if message.status < 0 { return .red }
        return message.status >= 3 ? .blue : .secondary
    }
}

/// A photo in a bubble. It is downloaded when it first scrolls into view;
/// a click opens it in the default image viewer.
struct Photo: View {
    @EnvironmentObject var store: Store
    let message: Message

    private static let cache = NSCache<NSString, NSImage>()

    /// The photo's shape, fitted into 320 x 360.
    static func size(of message: Message) -> CGSize {
        guard let w = message.w, let h = message.h, w > 1, h > 1 else { return CGSize(width: 240, height: 240) }
        let scale = min(320 / w, 360 / h, 1)
        return CGSize(width: max(w * scale, 80), height: max(h * scale, 60))
    }

    private var image: NSImage? {
        guard let path = message.media, !path.isEmpty else { return nil }
        if let hit = Photo.cache.object(forKey: path as NSString) { return hit }
        guard let loaded = NSImage(contentsOfFile: path) else { return nil }
        Photo.cache.setObject(loaded, forKey: path as NSString)
        return loaded
    }

    var body: some View {
        let size = Photo.size(of: message)
        Group {
            if let image, let path = message.media {
                Image(nsImage: image)
                    .resizable()
                    .aspectRatio(contentMode: .fill)
                    .frame(width: size.width, height: size.height)
                    .clipped()
                    .onTapGesture { NSWorkspace.shared.open(URL(fileURLWithPath: path)) }
            } else {
                ZStack {
                    Rectangle().fill(.quaternary)
                    if message.mediaFailed == true {
                        Label("Photo not available", systemImage: "photo")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        ProgressView().controlSize(.small)
                    }
                }
                .frame(width: size.width, height: size.height)
                .onAppear { if message.mediaFailed != true { store.loadPhoto(message) } }
            }
        }
        .clipShape(RoundedRectangle(cornerRadius: 8))
        .padding(.top, 2)
    }
}

// MARK: - Text and dates

private let linkDetector = try? NSDataDetector(types: NSTextCheckingResult.CheckingType.link.rawValue)

/// The message with its web addresses made clickable.
private func linked(_ text: String) -> AttributedString {
    var result = AttributedString(text)
    let whole = NSRange(text.startIndex..., in: text)
    for match in linkDetector?.matches(in: text, range: whole) ?? [] {
        guard let url = match.url, let range = Range(match.range, in: text),
              let lower = AttributedString.Index(range.lowerBound, within: result),
              let upper = AttributedString.Index(range.upperBound, within: result) else { continue }
        result[lower..<upper].link = url
    }
    return result
}

private func date(_ ts: Double) -> Date { Date(timeIntervalSince1970: ts) }

private func sameDay(_ a: Double, _ b: Double) -> Bool {
    Calendar.current.isDate(date(a), inSameDayAs: date(b))
}

private func clock(_ ts: Double) -> String {
    date(ts).formatted(date: .omitted, time: .shortened)
}

private func dayLabel(_ ts: Double) -> String {
    let d = date(ts)
    if Calendar.current.isDateInToday(d) { return "Today" }
    if Calendar.current.isDateInYesterday(d) { return "Yesterday" }
    return d.formatted(date: .abbreviated, time: .omitted)
}

/// Time for today, short weekday within a week, date before that.
private func listTime(_ ts: Double) -> String {
    let d = date(ts)
    if Calendar.current.isDateInToday(d) { return clock(ts) }
    if d.timeIntervalSinceNow > -6 * 86400 { return d.formatted(.dateTime.weekday(.abbreviated)) }
    return d.formatted(date: .numeric, time: .omitted)
}
