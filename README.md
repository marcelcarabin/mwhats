# Mwhats

A small native WhatsApp client for macOS: a SwiftUI app plus a Go helper.

- `backend/`: `mwhatsd`, the WhatsApp side. It links to an account as a companion device through the [whatsmeow](https://github.com/tulir/whatsmeow) library, keeps chats and text messages in a local SQLite file, and talks to the app over stdin/stdout, one JSON object per line.
- `Sources/`: the Mac app.

`./build.sh` builds `/Applications/Mwhats.app`. It needs Go (`brew install go`) and the Xcode Command Line Tools.

Not affiliated with WhatsApp or Meta. Unofficial clients can break WhatsApp's terms of service; use at your own risk.
