# Mwhats

A small native WhatsApp client for macOS: a SwiftUI app plus a Go helper.

- `backend/`: `mwhatsd`, the WhatsApp side. It links to an account as a companion device through the [whatsmeow](https://github.com/tulir/whatsmeow) library, keeps chats, text messages and photo messages in a local SQLite file, downloads photos and contact avatars to disk, can send text, photos and documents, and talks to the app over stdin/stdout, one JSON object per line.
- `Sources/`: the Mac app.

## Requirements

- macOS 14 or later
- Go 1.27.4 or later (`brew install go`), as set in `backend/go.mod`
- Xcode Command Line Tools

## Build and install

```
./build.sh [destination.app]
```

This builds the helper, builds the app, signs both ad-hoc, and writes `Mwhats.app` to `/Applications` by default. Open it from there.

## First run: link your phone

1. Open Mwhats. It shows a QR code.
2. On your phone, open WhatsApp, then Settings, Linked Devices, Link a Device.
3. Scan the code. Chats sync after linking. The device appears under Linked Devices as "Mwhats".

## Data

Everything is stored in `~/Library/Application Support/Mwhats`:

- `session.db`: the linked-device session and its keys, written by whatsmeow as plain, unencrypted SQLite. Anyone who can read this file can use your session.
- `chats.db`: chats, messages and photo message metadata.
- `media/`: downloaded photos.
- `avatars/`: contact and group pictures.

The helper's warnings go to `~/Library/Logs/Mwhats.log`, readable only by your user.

## Unlink

Use Unlink This Mac in the app, or remove the device under Linked Devices on your phone. Both log the session out and delete the stored chats, messages and avatar records, the contents of `media/` and `avatars/`, and the session rows. The database files are then compacted so deleted text does not stay in free pages. The `session.db` file itself is not rewritten, so remove `~/Library/Application Support/Mwhats` if you want no trace of it.

## Notes

Mwhats uses whatsmeow, an unofficial reimplementation of the WhatsApp Web protocol. It can break whenever WhatsApp changes its protocol. Use of an unofficial client may be subject to WhatsApp's terms of service, and accounts can be restricted; use it at your own risk. Not affiliated with WhatsApp or Meta.

## License

MIT. See [LICENSE](LICENSE).
