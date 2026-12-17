// mwhatsd: the WhatsApp side of Mwhats.
//
// It links to a WhatsApp account as a companion device (through the whatsmeow
// library), keeps chats and text messages in a local SQLite file, and talks to
// the Mac app over stdin/stdout, one JSON object per line.
//
// App -> mwhatsd:
//
//	{"cmd":"chats"}
//	{"cmd":"messages","chat":JID,"limit":N,"before":ID}  newest N (default 500), or N older than ID
//	{"cmd":"send","chat":JID,"text":"..."}
//	{"cmd":"sendfile","chat":JID,"path":"...","text":"caption"}  photo or document
//	{"cmd":"read","chat":JID}
//	{"cmd":"archive","chat":JID,"archive":bool}
//	{"cmd":"media","chat":JID,"id":"..."}  download a photo, answered by "media"
//	{"cmd":"logout"}
//
// mwhatsd -> app:
//
//	{"ev":"state","state":"connecting|pairing|connected|disconnected|logged_out"}
//	{"ev":"qr","code":"..."}
//	{"ev":"chats","chats":[...]}
//	{"ev":"messages","chat":JID,"before":ID,"more":bool,"messages":[...]}  more: older ones exist
//	{"ev":"message","chat":JID,"chat_name":"...","notify":bool,"message":{...}}
//	{"ev":"status","chat":JID,"id":"...","status":N}
//	{"ev":"media","chat":JID,"id":"...","path":"..."}   path is empty on failure
//	{"ev":"reload"}                       history arrived, ask again
//	{"ev":"error","text":"..."}
//
// Closing stdin stops it.
package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// Message delivery states, as stored and as sent to the app.
const (
	statusFailed    = -1
	statusPending   = 0
	statusSent      = 1
	statusDelivered = 2
	statusRead      = 3
)

const schema = `
CREATE TABLE IF NOT EXISTS chats (
	jid     TEXT PRIMARY KEY,
	name    TEXT NOT NULL DEFAULT '',
	last_ts INTEGER NOT NULL DEFAULT 0,
	unread  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
	chat        TEXT NOT NULL,
	id          TEXT NOT NULL,
	sender      TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	from_me     INTEGER NOT NULL DEFAULT 0,
	ts          INTEGER NOT NULL,
	text        TEXT NOT NULL,
	status      INTEGER NOT NULL DEFAULT 0,
	unread      INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (chat, id)
);
CREATE INDEX IF NOT EXISTS messages_by_time ON messages (chat, ts);
-- Profile pictures saved as files. pic_id is WhatsApp's ID of the saved
-- picture, empty when the chat has none; checked is when we last asked.
CREATE TABLE IF NOT EXISTS avatars (
	jid     TEXT PRIMARY KEY,
	pic_id  TEXT NOT NULL DEFAULT '',
	checked INTEGER NOT NULL DEFAULT 0
);
`

// stderrLog sends whatsmeow's warnings and errors to stderr: stdout carries
// the protocol and must stay clean.
type stderrLog struct{ module string }

func (l stderrLog) print(level, msg string, args []any) {
	fmt.Fprintf(os.Stderr, "%s [%s %s] %s\n", time.Now().Format("15:04:05"), l.module, level, fmt.Sprintf(msg, args...))
}
func (l stderrLog) Errorf(msg string, args ...any) { l.print("ERROR", msg, args) }
func (l stderrLog) Warnf(msg string, args ...any)  { l.print("WARN", msg, args) }
func (l stderrLog) Infof(msg string, args ...any)  {}
func (l stderrLog) Debugf(msg string, args ...any) {}
func (l stderrLog) Sub(module string) waLog.Logger {
	if l.module != "" {
		module = l.module + "/" + module
	}
	return stderrLog{module}
}

type app struct {
	cli *whatsmeow.Client
	db  *sql.DB
	dir string // where the databases and avatars live

	avatarsBusy atomic.Bool

	mediaMu   sync.Mutex
	mediaBusy map[string]bool // downloads in progress, by file path

	out sync.Mutex // one writer on stdout at a time

	pushMu    sync.Mutex
	pushTimer *time.Timer
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "mwhatsd:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := ""
	if len(os.Args) > 1 {
		dir = os.Args[1]
	} else {
		base, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(base, "Mwhats")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ctx := context.Background()

	// The name shown under "Linked devices" on the phone.
	store.SetOSInfo("Mwhats", [3]uint32{1, 0, 0})

	var logger waLog.Logger = stderrLog{}
	container, err := sqlstore.New(ctx, "sqlite3",
		"file:"+filepath.Join(dir, "session.db")+"?_foreign_keys=on&_busy_timeout=5000", logger)
	if err != nil {
		return fmt.Errorf("open session store: %w", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return fmt.Errorf("load session: %w", err)
	}

	db, err := sql.Open("sqlite3",
		"file:"+filepath.Join(dir, "chats.db")+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("prepare chat store: %w", err)
	}
	// Added after the first version; fails harmlessly when already there.
	db.Exec("ALTER TABLE chats ADD COLUMN archived INTEGER NOT NULL DEFAULT 0")
	// kind is "image" for photos; media is then the encoded ImageMessage,
	// which holds the keys needed to download and decrypt the picture.
	db.Exec("ALTER TABLE messages ADD COLUMN kind TEXT NOT NULL DEFAULT ''")
	db.Exec("ALTER TABLE messages ADD COLUMN media BLOB")

	a := &app{cli: whatsmeow.NewClient(device, logger), db: db, dir: dir, mediaBusy: map[string]bool{}}
	os.MkdirAll(filepath.Join(dir, "avatars"), 0o700)
	a.cli.AddEventHandler(a.handle)

	a.emit(map[string]any{"ev": "state", "state": "connecting"})
	if a.cli.Store.ID == nil {
		qr, err := a.cli.GetQRChannel(ctx)
		if err != nil {
			return err
		}
		go a.pair(qr)
	}
	if err := a.cli.Connect(); err != nil {
		// Offline at start: the app shows it and starts us again.
		return fmt.Errorf("connect: %w", err)
	}

	a.commands(ctx)
	a.cli.Disconnect()
	return nil
}

// pair forwards QR codes until the phone scans one.
func (a *app) pair(qr <-chan whatsmeow.QRChannelItem) {
	for item := range qr {
		switch item.Event {
		case "code":
			a.emit(map[string]any{"ev": "state", "state": "pairing"})
			a.emit(map[string]any{"ev": "qr", "code": item.Code})
		case "success":
			// events.Connected follows.
		default:
			// Timed out or failed. Exit; the app starts a fresh pairing.
			a.emit(map[string]any{"ev": "error", "text": "pairing ended: " + item.Event})
			os.Exit(0)
		}
	}
}

func (a *app) emit(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		return
	}
	a.out.Lock()
	defer a.out.Unlock()
	os.Stdout.Write(append(line, '\n'))
}

func (a *app) fail(what string, err error) {
	a.emit(map[string]any{"ev": "error", "text": fmt.Sprintf("%s: %v", what, err)})
}

// commands serves the app until it closes our stdin.
func (a *app) commands(ctx context.Context) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for in.Scan() {
		var c struct {
			Cmd     string `json:"cmd"`
			Chat    string `json:"chat"`
			ID      string `json:"id"`
			Text    string `json:"text"`
			Path    string `json:"path"`
			Archive bool   `json:"archive"`
			Limit   int    `json:"limit"`
			Before  string `json:"before"`
		}
		if json.Unmarshal(in.Bytes(), &c) != nil {
			continue
		}
		switch c.Cmd {
		case "chats":
			a.pushChats(ctx)
		case "messages":
			a.pushMessages(c.Chat, c.Limit, c.Before)
		case "send":
			go a.send(ctx, c.Chat, c.Text)
		case "sendfile":
			go a.sendFile(ctx, c.Chat, c.Path, c.Text)
		case "read":
			go a.markRead(ctx, c.Chat)
		case "archive":
			go a.archive(ctx, c.Chat, c.Archive)
		case "media":
			go a.fetchMedia(ctx, c.Chat, c.ID)
		case "logout":
			if err := a.cli.Logout(ctx); err != nil {
				a.fail("log out", err)
				continue
			}
			a.wipe()
			a.emit(map[string]any{"ev": "state", "state": "logged_out"})
			os.Exit(0)
		}
	}
}

// wipe forgets every stored chat, photo and avatar. Used when the account is unlinked.
func (a *app) wipe() {
	a.db.Exec("DELETE FROM messages")
	a.db.Exec("DELETE FROM chats")
	a.db.Exec("DELETE FROM avatars")
	for _, name := range []string{"media", "avatars"} {
		os.RemoveAll(filepath.Join(a.dir, name))
	}
	os.MkdirAll(filepath.Join(a.dir, "avatars"), 0o700)
	// Rewrite the database file and empty the write-ahead log so deleted rows do not linger on disk.
	a.db.Exec("VACUUM")
	a.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
}

func (a *app) handle(raw any) {
	ctx := context.Background()
	switch evt := raw.(type) {
	case *events.Connected:
		a.emit(map[string]any{"ev": "state", "state": "connected"})
		go a.syncGroups(ctx)
		go a.syncArchived(ctx)
	case *events.Disconnected, *events.KeepAliveTimeout:
		a.emit(map[string]any{"ev": "state", "state": "disconnected"})
	case *events.KeepAliveRestored:
		a.emit(map[string]any{"ev": "state", "state": "connected"})
	case *events.StreamReplaced:
		a.emit(map[string]any{"ev": "error", "text": "another Mwhats is using this session"})
		os.Exit(0)
	case *events.LoggedOut:
		// Unlinked from the phone.
		a.cli.Store.Delete(ctx)
		a.wipe()
		a.emit(map[string]any{"ev": "state", "state": "logged_out"})
		os.Exit(0)
	case *events.Message:
		a.onMessage(ctx, evt, true)
	case *events.HistorySync:
		a.onHistory(ctx, evt)
	case *events.Receipt:
		a.onReceipt(evt)
	case *events.Archive:
		// Archived or unarchived on the phone or another device.
		a.setArchived(a.phoneJID(ctx, evt.JID).String(), evt.Action.GetArchived())
		a.pushChatsSoon()
	case *events.Picture:
		// Changed or removed: ask again on the next round.
		a.db.Exec("UPDATE avatars SET checked = 0 WHERE jid = ?", a.phoneJID(ctx, evt.JID).String())
		a.pushChatsSoon()
	case *events.JoinedGroup:
		a.setChatName(evt.JID.String(), evt.Name)
		a.pushChatsSoon()
	case *events.GroupInfo:
		if evt.Name != nil {
			a.setChatName(evt.JID.String(), evt.Name.Name)
			a.pushChatsSoon()
		}
	case *events.Contact, *events.PushName, *events.AppStateSyncComplete:
		a.pushChatsSoon()
	}
}

// syncGroups stores the names of the groups the account is in.
func (a *app) syncGroups(ctx context.Context) {
	groups, err := a.cli.GetJoinedGroups(ctx)
	if err != nil {
		return
	}
	for _, g := range groups {
		a.setChatName(g.JID.String(), g.Name)
	}
	a.pushChatsSoon()
}

// syncArchived copies the archive flags WhatsApp synced into the session
// store, for chats archived before this Mac was linked.
func (a *app) syncArchived(ctx context.Context) {
	rows, err := a.db.Query("SELECT jid, archived FROM chats")
	if err != nil {
		return
	}
	type row struct {
		jid      string
		archived bool
	}
	var chats []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.jid, &r.archived) == nil {
			chats = append(chats, r)
		}
	}
	rows.Close()
	changed := false
	for _, c := range chats {
		jid, err := types.ParseJID(c.jid)
		if err != nil {
			continue
		}
		settings, err := a.cli.Store.ChatSettings.GetChatSettings(ctx, jid)
		if (err != nil || !settings.Found) && jid.Server == types.DefaultUserServer {
			// The setting may be filed under the person's hidden ID.
			if lid, lidErr := a.cli.Store.LIDs.GetLIDForPN(ctx, jid); lidErr == nil && !lid.IsEmpty() {
				settings, err = a.cli.Store.ChatSettings.GetChatSettings(ctx, lid)
			}
		}
		if err == nil && settings.Found && settings.Archived != c.archived {
			a.setArchived(c.jid, settings.Archived)
			changed = true
		}
	}
	if changed {
		a.pushChatsSoon()
	}
}

func (a *app) setArchived(jid string, archived bool) {
	a.db.Exec("INSERT INTO chats (jid, archived) VALUES (?, ?) ON CONFLICT (jid) DO UPDATE SET archived = excluded.archived",
		jid, archived)
}

// archive moves a chat in or out of the archive here and, through WhatsApp's
// settings sync, on the phone.
func (a *app) archive(ctx context.Context, chatID string, archive bool) {
	chat, err := types.ParseJID(chatID)
	if err != nil {
		return
	}
	// WhatsApp wants to know the newest message the decision covers.
	var id, sender string
	var fromMe bool
	var ts int64
	a.db.QueryRow("SELECT id, sender, from_me, ts FROM messages WHERE chat = ? ORDER BY ts DESC, rowid DESC LIMIT 1",
		chatID).Scan(&id, &sender, &fromMe, &ts)
	var last time.Time
	var key *waCommon.MessageKey
	if id != "" {
		last = time.Unix(ts, 0)
		key = &waCommon.MessageKey{RemoteJID: proto.String(chatID), FromMe: proto.Bool(fromMe), ID: proto.String(id)}
		if chat.Server == types.GroupServer && !fromMe && sender != "" {
			key.Participant = proto.String(sender)
		}
	}
	if err := a.cli.SendAppState(ctx, appstate.BuildArchive(chat, archive, last, key)); err != nil {
		a.fail("archive", err)
		return
	}
	a.setArchived(chatID, archive)
	a.pushChatsSoon()
}

func (a *app) avatarPath(jid string) string {
	return filepath.Join(a.dir, "avatars", safeName(jid)+".jpg")
}

// syncAvatars downloads the small profile picture of every listed chat that
// has not been checked in the last day. One round at a time, one request
// after another, so WhatsApp sees a trickle and not a burst.
func (a *app) syncAvatars(ctx context.Context) {
	if !a.avatarsBusy.CompareAndSwap(false, true) {
		return
	}
	defer a.avatarsBusy.Store(false)

	now := time.Now().Unix()
	rows, err := a.db.Query(`SELECT c.jid, coalesce(v.pic_id, '') FROM chats c
		LEFT JOIN avatars v ON v.jid = c.jid
		WHERE c.last_ts > 0 AND coalesce(v.checked, 0) < ?
		ORDER BY c.last_ts DESC`, now-24*3600)
	if err != nil {
		return
	}
	type row struct{ jid, picID string }
	var due []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.jid, &r.picID) == nil {
			due = append(due, r)
		}
	}
	rows.Close()

	for _, r := range due {
		if !a.cli.IsConnected() {
			return
		}
		jid, err := types.ParseJID(r.jid)
		if err != nil {
			continue
		}
		path := a.avatarPath(r.jid)
		existing := r.picID
		if _, err := os.Stat(path); err != nil {
			existing = "" // file gone: fetch again
		}
		picID, checked := existing, now
		info, err := a.cli.GetProfilePictureInfo(ctx, jid,
			&whatsmeow.GetProfilePictureParams{Preview: true, ExistingID: existing})
		switch {
		case errors.Is(err, whatsmeow.ErrProfilePictureNotSet), errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized):
			os.Remove(path)
			picID = ""
		case err != nil:
			checked = now - 23*3600 // try again in an hour
		case info == nil:
			// Unchanged.
		default:
			if download(ctx, info.URL, path) == nil {
				picID = info.ID
			} else {
				checked = now - 23*3600
			}
		}
		a.db.Exec(`INSERT INTO avatars (jid, pic_id, checked) VALUES (?, ?, ?)
			ON CONFLICT (jid) DO UPDATE SET pic_id = excluded.pic_id, checked = excluded.checked`,
			r.jid, picID, checked)
		if picID != r.picID {
			a.pushChatsSoon()
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// download saves a URL to a file, through a temporary file so a reader never
// sees half a picture.
func download(ctx context.Context, url, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".part", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}

// mergeHiddenChats folds chats stored under a person's hidden ID into the
// chat under their phone number. WhatsApp addresses the same person both
// ways, and the link between the two is sometimes learned only after the
// first message was stored. Reports whether anything moved.
func (a *app) mergeHiddenChats(ctx context.Context) bool {
	rows, err := a.db.Query("SELECT jid FROM chats WHERE jid LIKE '%@" + types.HiddenUserServer + "'")
	if err != nil {
		return false
	}
	var hidden []string
	for rows.Next() {
		var jid string
		if rows.Scan(&jid) == nil {
			hidden = append(hidden, jid)
		}
	}
	rows.Close()
	merged := false
	for _, from := range hidden {
		jid, err := types.ParseJID(from)
		if err != nil {
			continue
		}
		to := a.phoneJID(ctx, jid).String()
		if to == from {
			continue // link still unknown
		}
		// Copies of a message already under the phone number are dropped.
		a.db.Exec("UPDATE OR IGNORE messages SET chat = ? WHERE chat = ?", to, from)
		a.db.Exec("DELETE FROM messages WHERE chat = ?", from)
		a.db.Exec(`INSERT INTO chats (jid, name, last_ts, unread, archived)
			SELECT ?, name, last_ts, unread, archived FROM chats WHERE jid = ?
			ON CONFLICT (jid) DO UPDATE SET
				last_ts = max(last_ts, excluded.last_ts),
				unread = unread + excluded.unread`, to, from)
		a.db.Exec("DELETE FROM chats WHERE jid = ?", from)
		a.db.Exec("DELETE FROM avatars WHERE jid = ?", from)
		merged = true
	}
	return merged
}

// setChatName records a name without making an empty chat appear in the list:
// chats with no messages are hidden.
func (a *app) setChatName(jid, name string) {
	if name == "" {
		return
	}
	a.db.Exec("INSERT INTO chats (jid, name) VALUES (?, ?) ON CONFLICT (jid) DO UPDATE SET name = excluded.name",
		jid, name)
}

// isChat reports whether a JID is a person or a group, the only chats shown.
// Status updates, channels and broadcast lists are left out.
func isChat(jid types.JID) bool {
	switch jid.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
		return true
	}
	return false
}

// phoneJID turns a hidden-ID address into the phone number address when the
// mapping is known, so one person is one chat.
func (a *app) phoneJID(ctx context.Context, jid types.JID, hints ...types.JID) types.JID {
	jid = jid.ToNonAD()
	if jid.Server != types.HiddenUserServer {
		return jid
	}
	for _, h := range hints {
		if h.Server == types.DefaultUserServer {
			return h.ToNonAD()
		}
	}
	if pn, err := a.cli.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
		return pn.ToNonAD()
	}
	return jid
}

func contactName(c types.ContactInfo) string {
	switch {
	case c.FullName != "":
		return c.FullName
	case c.FirstName != "":
		return c.FirstName
	case c.PushName != "":
		return c.PushName
	}
	return c.BusinessName
}

func fallbackName(jid types.JID) string {
	if jid.Server == types.DefaultUserServer {
		return "+" + jid.User
	}
	return "Unknown"
}

// personName is the best name known for a person: address book, then the name
// they set themselves, then the phone number.
func (a *app) personName(ctx context.Context, jid types.JID, pushName string) string {
	if c, err := a.cli.Store.Contacts.GetContact(ctx, jid); err == nil {
		if n := contactName(c); n != "" {
			return n
		}
	}
	if pushName != "" {
		return pushName
	}
	return fallbackName(jid)
}

// messageText is what a message shows as. Media is a short label, since
// Mwhats is text only. Empty means "not something to show" (reactions,
// key exchanges and the like).
func messageText(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	label := func(what, caption string) string {
		if caption == "" {
			return what
		}
		return what + "  " + caption
	}
	switch {
	case m.GetConversation() != "":
		return m.GetConversation()
	case m.GetExtendedTextMessage() != nil:
		return m.GetExtendedTextMessage().GetText()
	case m.GetImageMessage() != nil:
		return label("[Photo]", m.GetImageMessage().GetCaption())
	case m.GetVideoMessage() != nil:
		return label("[Video]", m.GetVideoMessage().GetCaption())
	case m.GetAudioMessage() != nil:
		if m.GetAudioMessage().GetPTT() {
			return "[Voice message]"
		}
		return "[Audio]"
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		return label("[File] "+d.GetFileName(), d.GetCaption())
	case m.GetStickerMessage() != nil:
		return "[Sticker]"
	case m.GetLocationMessage() != nil, m.GetLiveLocationMessage() != nil:
		return "[Location]"
	case m.GetContactMessage() != nil:
		return "[Contact] " + m.GetContactMessage().GetDisplayName()
	case m.GetContactsArrayMessage() != nil:
		return "[Contacts]"
	case m.GetPollCreationMessage() != nil:
		return "[Poll] " + m.GetPollCreationMessage().GetName()
	case m.GetPollCreationMessageV2() != nil:
		return "[Poll] " + m.GetPollCreationMessageV2().GetName()
	case m.GetPollCreationMessageV3() != nil:
		return "[Poll] " + m.GetPollCreationMessageV3().GetName()
	}
	return ""
}

// onMessage stores one message. live is false for history, which neither
// notifies nor counts as unread.
func (a *app) onMessage(ctx context.Context, evt *events.Message, live bool) {
	info := evt.Info
	if !isChat(info.Chat) || evt.Message == nil {
		return
	}
	var chat types.JID
	if info.IsFromMe {
		chat = a.phoneJID(ctx, info.Chat, info.RecipientAlt)
	} else {
		chat = a.phoneJID(ctx, info.Chat, info.SenderAlt)
	}
	chatID := chat.String()

	// Edits and deletions change a message already stored.
	if pm := evt.Message.GetProtocolMessage(); pm != nil {
		target := pm.GetKey().GetID()
		text := ""
		switch pm.GetType() {
		case waE2E.ProtocolMessage_REVOKE:
			text = "[Deleted]"
		case waE2E.ProtocolMessage_MESSAGE_EDIT:
			text = messageText(pm.GetEditedMessage())
		}
		if target == "" || text == "" {
			return
		}
		res, err := a.db.Exec("UPDATE messages SET text = ? WHERE chat = ? AND id = ?", text, chatID, target)
		if err != nil {
			return
		}
		if n, _ := res.RowsAffected(); n > 0 && live {
			a.emit(map[string]any{"ev": "reload"})
			a.pushChatsSoon()
		}
		return
	}

	text := messageText(evt.Message)
	if text == "" {
		return
	}
	// Photos keep their download keys. View-once photos are left as a label.
	kind, media := "", []byte(nil)
	if img := evt.Message.GetImageMessage(); img != nil && !evt.IsViewOnce && !img.GetViewOnce() {
		if encoded, err := proto.Marshal(img); err == nil {
			kind, media = "image", encoded
		}
	}
	sender := a.phoneJID(ctx, info.Sender, info.SenderAlt)
	senderName := ""
	if !info.IsFromMe {
		senderName = a.personName(ctx, sender, info.PushName)
	}
	ts := info.Timestamp.Unix()
	status, unread := statusRead, 0
	if info.IsFromMe {
		status = statusSent
	} else if live {
		unread = 1
	}
	if media != nil {
		// A photo stored before Mwhats kept the keys gets them when the
		// phone sends the message again (history after linking again).
		a.db.Exec("UPDATE messages SET kind = ?, media = ? WHERE chat = ? AND id = ? AND media IS NULL",
			kind, media, chatID, info.ID)
	}
	res, err := a.db.Exec(`INSERT OR IGNORE INTO messages
		(chat, id, sender, sender_name, from_me, ts, text, status, unread, kind, media)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		chatID, info.ID, info.Sender.ToNonAD().String(), senderName, info.IsFromMe, ts, text, status, unread,
		kind, media)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return // already had it
	}
	a.db.Exec(`INSERT INTO chats (jid, last_ts, unread) VALUES (?, ?, ?)
		ON CONFLICT (jid) DO UPDATE SET
			last_ts = max(last_ts, excluded.last_ts),
			unread = unread + excluded.unread`,
		chatID, ts, unread)
	if !live {
		return
	}
	// Archived chats stay quiet.
	var archived bool
	a.db.QueryRow("SELECT archived FROM chats WHERE jid = ?", chatID).Scan(&archived)
	a.emit(map[string]any{
		"ev":        "message",
		"chat":      chatID,
		"chat_name": a.chatName(ctx, chat),
		"notify":    !info.IsFromMe && !archived,
		// The notification keeps the "[Photo]" label; the bubble does not.
		"notice":  text,
		"message": a.messageJSON(chatID, info.ID, info.IsFromMe, senderName, ts, text, status, kind, media),
	})
	a.pushChatsSoon()
}

// messageJSON is a message as the app gets it. A photo carries its size, and
// the file path once it has been downloaded; its text is only the caption.
func (a *app) messageJSON(chatID, id string, fromMe bool, senderName string, ts int64, text string,
	status int, kind string, media []byte) map[string]any {
	m := map[string]any{
		"id": id, "from_me": fromMe, "sender_name": senderName, "ts": ts, "text": text, "status": status,
		"kind": kind,
	}
	if kind == "image" {
		var img waE2E.ImageMessage
		if proto.Unmarshal(media, &img) == nil {
			m["w"], m["h"] = img.GetWidth(), img.GetHeight()
			m["text"] = img.GetCaption()
		}
		m["media"] = ""
		if path := a.mediaPath(chatID, id); fileExists(path) {
			m["media"] = path
		}
	}
	return m
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, s)
}

func (a *app) mediaPath(chatID, id string) string {
	return filepath.Join(a.dir, "media", safeName(chatID), safeName(id)+".jpg")
}

// fetchMedia downloads and decrypts one photo, once, and tells the app where
// it is. An empty path means it could not be had (WhatsApp drops old media
// from its servers).
func (a *app) fetchMedia(ctx context.Context, chatID, id string) {
	path := a.mediaPath(chatID, id)
	a.mediaMu.Lock()
	if a.mediaBusy[path] {
		a.mediaMu.Unlock()
		return
	}
	a.mediaBusy[path] = true
	a.mediaMu.Unlock()
	defer func() {
		a.mediaMu.Lock()
		delete(a.mediaBusy, path)
		a.mediaMu.Unlock()
	}()

	done := func(result string) {
		a.emit(map[string]any{"ev": "media", "chat": chatID, "id": id, "path": result})
	}
	if fileExists(path) {
		done(path)
		return
	}
	var media []byte
	a.db.QueryRow("SELECT media FROM messages WHERE chat = ? AND id = ? AND kind = 'image'", chatID, id).Scan(&media)
	var img waE2E.ImageMessage
	if media == nil || proto.Unmarshal(media, &img) != nil {
		done("")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	data, err := a.cli.Download(ctx, &img)
	if err != nil {
		fmt.Fprintf(os.Stderr, "photo %s: %v\n", id, err)
		done("")
		return
	}
	os.MkdirAll(filepath.Dir(path), 0o700)
	if os.WriteFile(path+".part", data, 0o600) != nil || os.Rename(path+".part", path) != nil {
		done("")
		return
	}
	done(path)
}

// onHistory stores the past conversations the phone sends after linking.
func (a *app) onHistory(ctx context.Context, evt *events.HistorySync) {
	for _, conv := range evt.Data.GetConversations() {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil || !isChat(jid) {
			continue
		}
		for _, m := range conv.GetMessages() {
			parsed, err := a.cli.ParseWebMessage(jid, m.GetMessage())
			if err != nil {
				continue
			}
			a.onMessage(ctx, parsed, false)
		}
		chatID := a.phoneJID(ctx, jid).String()
		if jid.Server == types.GroupServer {
			a.setChatName(chatID, conv.GetName())
		}
		if conv.GetArchived() {
			a.setArchived(chatID, true)
		}
		// The phone says how many are unread: flag the newest incoming ones,
		// so opening the chat sends the read receipts for them.
		if n := conv.GetUnreadCount(); n > 0 && n < 1000 {
			a.db.Exec(`UPDATE messages SET unread = 1 WHERE chat = ?1 AND id IN (
				SELECT id FROM messages WHERE chat = ?1 AND from_me = 0 ORDER BY ts DESC LIMIT ?2)`,
				chatID, n)
			a.db.Exec("UPDATE chats SET unread = (SELECT count(*) FROM messages WHERE chat = ?1 AND unread = 1) WHERE jid = ?1",
				chatID)
		}
	}
	a.emit(map[string]any{"ev": "reload"})
	a.pushChatsSoon()
}

// onReceipt tracks ticks on sent messages, and chats read on another device.
func (a *app) onReceipt(evt *events.Receipt) {
	ctx := context.Background()
	chatID := a.phoneJID(ctx, evt.Chat).String()
	switch evt.Type {
	case types.ReceiptTypeReadSelf:
		a.db.Exec("UPDATE messages SET unread = 0 WHERE chat = ? AND unread = 1", chatID)
		a.db.Exec("UPDATE chats SET unread = 0 WHERE jid = ?", chatID)
		a.pushChatsSoon()
		return
	case types.ReceiptTypeDelivered, types.ReceiptTypeRead:
	default:
		return
	}
	status := statusDelivered
	if evt.Type == types.ReceiptTypeRead {
		status = statusRead
	}
	for _, id := range evt.MessageIDs {
		res, err := a.db.Exec(
			"UPDATE messages SET status = ? WHERE chat = ? AND id = ? AND from_me = 1 AND status >= 0 AND status < ?",
			status, chatID, id, status)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			a.emit(map[string]any{"ev": "status", "chat": chatID, "id": id, "status": status})
		}
	}
}

func (a *app) send(ctx context.Context, chatID, text string) {
	text = strings.TrimSpace(text)
	chat, err := types.ParseJID(chatID)
	if err != nil || text == "" {
		return
	}
	a.deliver(ctx, chat, chatID, &waE2E.Message{Conversation: proto.String(text)}, "", nil, nil)
}

// maxFileSize caps what is read into memory and uploaded.
const maxFileSize = 100 << 20

// sendFile uploads a file and sends it: JPEG, PNG and GIF pictures as photos,
// anything else as a document. text, when given, is the caption.
func (a *app) sendFile(ctx context.Context, chatID, path, caption string) {
	caption = strings.TrimSpace(caption)
	chat, err := types.ParseJID(chatID)
	if err != nil || path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		a.fail("send file", err)
		return
	}
	if info.Size() > maxFileSize {
		a.fail("send file", fmt.Errorf("%s is larger than 100 MB", filepath.Base(path)))
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		a.fail("send file", err)
		return
	}
	mimeType := http.DetectContentType(data)
	if byExt := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); byExt != "" {
		mimeType = byExt
	}
	mimeType = strings.TrimSpace(strings.Split(mimeType, ";")[0])

	upCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cfg, format, imgErr := image.DecodeConfig(bytes.NewReader(data))
	if imgErr == nil && (format == "jpeg" || format == "png" || format == "gif") {
		up, err := a.cli.Upload(upCtx, data, whatsmeow.MediaImage)
		if err != nil {
			a.fail("upload photo", err)
			return
		}
		img := &waE2E.ImageMessage{
			Mimetype:      proto.String("image/" + format),
			URL:           proto.String(up.URL),
			DirectPath:    proto.String(up.DirectPath),
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    proto.Uint64(up.FileLength),
			Width:         proto.Uint32(uint32(cfg.Width)),
			Height:        proto.Uint32(uint32(cfg.Height)),
		}
		if caption != "" {
			img.Caption = proto.String(caption)
		}
		media, _ := proto.Marshal(img)
		a.deliver(ctx, chat, chatID, &waE2E.Message{ImageMessage: img}, "image", media, data)
		return
	}
	up, err := a.cli.Upload(upCtx, data, whatsmeow.MediaDocument)
	if err != nil {
		a.fail("upload file", err)
		return
	}
	name := filepath.Base(path)
	doc := &waE2E.DocumentMessage{
		Mimetype:      proto.String(mimeType),
		Title:         proto.String(name),
		FileName:      proto.String(name),
		URL:           proto.String(up.URL),
		DirectPath:    proto.String(up.DirectPath),
		MediaKey:      up.MediaKey,
		FileEncSHA256: up.FileEncSHA256,
		FileSHA256:    up.FileSHA256,
		FileLength:    proto.Uint64(up.FileLength),
	}
	if caption != "" {
		doc.Caption = proto.String(caption)
	}
	a.deliver(ctx, chat, chatID, &waE2E.Message{DocumentMessage: doc}, "", nil, nil)
}

// deliver stores an outgoing message, shows it as pending, sends it and
// reports the outcome. A photo (kind "image") keeps its keys in media, and
// its bytes in photo are saved where downloaded photos go.
func (a *app) deliver(ctx context.Context, chat types.JID, chatID string, msg *waE2E.Message,
	kind string, media, photo []byte) {
	id := a.cli.GenerateMessageID()
	ts := time.Now().Unix()
	text := messageText(msg)
	if photo != nil {
		path := a.mediaPath(chatID, id)
		os.MkdirAll(filepath.Dir(path), 0o700)
		os.WriteFile(path, photo, 0o600)
	}
	a.db.Exec(`INSERT INTO messages (chat, id, from_me, ts, text, status, kind, media) VALUES (?, ?, 1, ?, ?, ?, ?, ?)`,
		chatID, id, ts, text, statusPending, kind, media)
	a.db.Exec(`INSERT INTO chats (jid, last_ts) VALUES (?, ?)
		ON CONFLICT (jid) DO UPDATE SET last_ts = max(last_ts, excluded.last_ts)`, chatID, ts)
	a.emit(map[string]any{
		"ev": "message", "chat": chatID, "chat_name": "", "notify": false,
		"message": a.messageJSON(chatID, id, true, "", ts, text, statusPending, kind, media),
	})
	a.pushChatsSoon()

	sendCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	status := statusSent
	if _, err := a.cli.SendMessage(sendCtx, chat, msg, whatsmeow.SendRequestExtra{ID: id}); err != nil {
		status = statusFailed
		a.fail("send", err)
	}
	// A delivery receipt can beat us here; never step a status back.
	a.db.Exec("UPDATE messages SET status = ? WHERE chat = ? AND id = ? AND status = ?",
		status, chatID, id, statusPending)
	a.emit(map[string]any{"ev": "status", "chat": chatID, "id": id, "status": status})
}

// markRead tells WhatsApp the chat was read, which also clears it on the phone.
func (a *app) markRead(ctx context.Context, chatID string) {
	chat, err := types.ParseJID(chatID)
	if err != nil {
		return
	}
	rows, err := a.db.Query("SELECT id, sender FROM messages WHERE chat = ? AND unread = 1 AND from_me = 0", chatID)
	if err != nil {
		return
	}
	bySender := map[string][]types.MessageID{}
	for rows.Next() {
		var id, sender string
		if rows.Scan(&id, &sender) == nil {
			bySender[sender] = append(bySender[sender], id)
		}
	}
	rows.Close()
	a.db.Exec("UPDATE messages SET unread = 0 WHERE chat = ? AND unread = 1", chatID)
	a.db.Exec("UPDATE chats SET unread = 0 WHERE jid = ?", chatID)
	a.pushChatsSoon()
	for sender, ids := range bySender {
		senderJID, err := types.ParseJID(sender)
		if err != nil {
			continue
		}
		// Receipts go to the address the message came from.
		to := chat
		if chat.Server != types.GroupServer {
			to = senderJID
		}
		if err := a.cli.MarkRead(ctx, ids, time.Now(), to, senderJID); err != nil {
			a.fail("mark read", err)
		}
	}
}

// chatName is the title of a chat: the group name, or the person's name.
func (a *app) chatName(ctx context.Context, chat types.JID) string {
	if chat.Server == types.GroupServer {
		var name string
		a.db.QueryRow("SELECT name FROM chats WHERE jid = ?", chat.String()).Scan(&name)
		if name == "" {
			return "Group"
		}
		return name
	}
	return a.personName(ctx, chat, "")
}

// pushChatsSoon sends the chat list shortly, once, however many changes
// arrive together (a history sync touches hundreds of chats).
func (a *app) pushChatsSoon() {
	a.pushMu.Lock()
	defer a.pushMu.Unlock()
	if a.pushTimer != nil {
		return
	}
	a.pushTimer = time.AfterFunc(300*time.Millisecond, func() {
		a.pushMu.Lock()
		a.pushTimer = nil
		a.pushMu.Unlock()
		if a.mergeHiddenChats(context.Background()) {
			a.emit(map[string]any{"ev": "reload"})
		}
		a.pushChats(context.Background())
		go a.syncAvatars(context.Background())
	})
}

func (a *app) pushChats(ctx context.Context) {
	contacts, _ := a.cli.Store.Contacts.GetAllContacts(ctx)
	rows, err := a.db.Query(`SELECT c.jid, c.name, c.last_ts, c.unread, c.archived,
			coalesce(m.text, ''), coalesce(m.from_me, 0), coalesce(m.sender_name, ''), coalesce(v.pic_id, '')
		FROM chats c
		LEFT JOIN avatars v ON v.jid = c.jid
		LEFT JOIN messages m ON m.rowid = (
			SELECT rowid FROM messages WHERE chat = c.jid ORDER BY ts DESC, rowid DESC LIMIT 1)
		WHERE c.last_ts > 0
		ORDER BY c.last_ts DESC`)
	if err != nil {
		a.fail("list chats", err)
		return
	}
	defer rows.Close()
	list := []map[string]any{}
	for rows.Next() {
		var jidText, name, lastText, lastSender, picID string
		var lastTS, unread int64
		var lastFromMe, archived bool
		if rows.Scan(&jidText, &name, &lastTS, &unread, &archived, &lastText, &lastFromMe, &lastSender, &picID) != nil {
			continue
		}
		jid, err := types.ParseJID(jidText)
		if err != nil {
			continue
		}
		group := jid.Server == types.GroupServer
		if group {
			if name == "" {
				name = "Group"
			}
		} else {
			name = contactName(contacts[jid])
			if name == "" {
				name = fallbackName(jid)
			}
		}
		// The picture ID rides along so the app reloads a changed picture.
		avatar := ""
		if picID != "" {
			avatar = a.avatarPath(jidText)
		}
		list = append(list, map[string]any{
			"avatar": avatar, "avatar_id": picID,
			"jid": jidText, "name": name, "group": group, "last_ts": lastTS, "unread": unread, "archived": archived,
			"last_text": lastText, "last_from_me": lastFromMe, "last_sender": lastSender,
		})
	}
	a.emit(map[string]any{"ev": "chats", "chats": list})
}

// pushMessages sends up to limit messages of one chat, oldest first: the newest
// ones, or with before set, the ones just older than that message. The app opens
// a chat with its last message and asks for older pages as the user scrolls up.
func (a *app) pushMessages(chatID string, limit int, before string) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	older := ""
	args := []any{chatID}
	if before != "" {
		older = "AND (ts, rowid) < (SELECT ts, rowid FROM messages WHERE chat = ? AND id = ?)"
		args = append(args, chatID, before)
	}
	// One row past the limit tells whether there is more to load.
	args = append(args, limit+1)
	rows, err := a.db.Query(`SELECT id, from_me, sender_name, ts, text, status, kind, media FROM (
			SELECT rowid AS n, * FROM messages WHERE chat = ? `+older+` ORDER BY ts DESC, rowid DESC LIMIT ?)
		ORDER BY ts, n`, args...)
	if err != nil {
		a.fail("load messages", err)
		return
	}
	defer rows.Close()
	list := []map[string]any{}
	for rows.Next() {
		var id, senderName, text, kind string
		var fromMe bool
		var ts int64
		var status int
		var media []byte
		if rows.Scan(&id, &fromMe, &senderName, &ts, &text, &status, &kind, &media) != nil {
			continue
		}
		list = append(list, a.messageJSON(chatID, id, fromMe, senderName, ts, text, status, kind, media))
	}
	more := len(list) > limit
	if more {
		list = list[1:] // the extra row is the oldest
	}
	a.emit(map[string]any{"ev": "messages", "chat": chatID, "before": before, "more": more, "messages": list})
}
