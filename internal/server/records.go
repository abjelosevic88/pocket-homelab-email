package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// Listed fields only (docs/records.md in pocket-homelab-core): a reader that
// analyses, such as Pocket Insights, reads GET /api/v1/pocket/records under
// its own link scope, pocket:records. It gets who wrote to whom, when, in
// which folder and how big, for the messages kept here. Never a subject, a
// text, a snippet, an attachment's name or bytes, a password or a token:
// none of them is listed, so the SDK never sends them.

// recordsWindow bounds one listing: the messages kept here from the last
// recordsMonths months, at most recordsMax of them (newest first).
const (
	recordsMonths = 24
	recordsMax    = 50000
)

// messageFields are the fields a message lets out.
var messageFields = []string{"id", "date", "account_id", "folder", "folder_role", "from.name", "from.addr", "to[]", "cc[]",
	"thread", "attachments", "size", "seen"}

// records is the route's declaration (the offer, the link check and the
// contract); recordsRoute binds it to a server's store.
var records = &core.Records{
	Schema: "1",
	Meta: func(r *http.Request) (map[string]any, error) {
		return map[string]any{"app": "pocket-mail", "version": Version, "source": "the copy of your mail kept in Pocket Mail",
			"window": fmt.Sprintf("messages dated in the last %d months, at most %d (newest first)", recordsMonths, recordsMax)}, nil
	},
	Kinds: []core.RecordKind{{Kind: "message", Fields: messageFields}},
}

// messageRecord is one message as listed (only metadata).
type messageRecord struct {
	ID         int64  `json:"id"`
	Date       string `json:"date"`
	AccountID  int64  `json:"account_id"`
	Folder     string `json:"folder"`
	FolderRole string `json:"folder_role"`
	From       struct {
		Name string `json:"name"`
		Addr string `json:"addr"`
	} `json:"from"`
	To          []string `json:"to"`
	Cc          []string `json:"cc"`
	Thread      string   `json:"thread"`
	Attachments int      `json:"attachments"`
	Size        int64    `json:"size"`
	Seen        bool     `json:"seen"`
}

func (s *Server) recordsRoute() *core.Records {
	rs := *records
	rs.Kinds = []core.RecordKind{{Kind: "message", Fields: messageFields, List: s.listMessageRecords}}
	return &rs
}

func (s *Server) listMessageRecords(r *http.Request) (map[string]any, error) {
	u := userFrom(r.Context())
	if u == nil {
		return nil, fmt.Errorf("no person")
	}
	since := time.Now().UTC().AddDate(0, -recordsMonths, 0).Format(time.RFC3339)
	ms, err := s.store.RecordMessages(r.Context(), u.ID, since, recordsMax)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(ms))
	for _, m := range ms {
		rec := messageRecord{ID: m.ID, Date: m.Date, AccountID: m.AccountID, Folder: m.Folder, FolderRole: m.FolderRole,
			Thread: threadID(m.AccountID, m.ThreadKey), Attachments: m.Attachments, Size: m.Size, Seen: m.Seen, To: []string{}, Cc: []string{}}
		rec.From.Name, rec.From.Addr = m.From.Name, strings.ToLower(m.From.Addr)
		for _, a := range m.To {
			if a.Addr != "" {
				rec.To = append(rec.To, strings.ToLower(a.Addr))
			}
		}
		for _, a := range m.Cc {
			if a.Addr != "" {
				rec.Cc = append(rec.Cc, strings.ToLower(a.Addr))
			}
		}
		out[fmt.Sprint(m.ID)] = rec
	}
	return out, nil
}

// threadID names a conversation without its Message-ID (which can carry a
// sender's host or a tracking token): a short hash, the same for every
// message of the conversation.
func threadID(accountID int64, key string) string {
	if key == "" {
		return ""
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", accountID, key)))
	return hex.EncodeToString(h[:8])
}
