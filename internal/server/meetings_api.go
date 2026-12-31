package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	pmail "github.com/abjelosevic88/pocket-homelab-email/internal/mail"
	"github.com/abjelosevic88/pocket-homelab-email/internal/store"
)

func encodeJSONString(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// meetingBaseURL resolves the shared Video meetings server URL from Core
// (Services → Video meetings) or the optional MEETING_BASE_URL env var.
func (s *Server) meetingBaseURL(ctx context.Context, u *store.User) (string, string) {
	if u != nil && s.core.Configured() {
		if base, err := s.core.MeetingURLFor(ctx, u.Email); err == nil {
			if norm := core.NormalizeMeetingBase(base); norm != "" {
				return norm, ""
			}
		} else {
			var le *core.LinkError
			if errors.As(err, &le) {
				if le.Reason == "target_missing" {
					return "", "Add a Video meetings service in Pocket Core (Services → Video meetings)"
				}
				return "", firstNonEmpty(linkReason("Video meetings", le.Reason), le.Reason)
			}
		}
	}
	if base := core.NormalizeMeetingBase(os.Getenv("MEETING_BASE_URL")); base != "" {
		return base, ""
	}
	return "", "not configured"
}

// ---- New meeting (from Compose or an open message) ----

type createMeetingInput struct {
	Title       string          `json:"title"`
	Start       string          `json:"start"`
	End         string          `json:"end"`
	AllDay      bool            `json:"all_day"`
	Location    string          `json:"location"`
	Description string          `json:"description"`
	Attendees   []store.Address `json:"attendees"`
	Video       bool            `json:"video"`
	MessageID   int64           `json:"message_id"`
}

func (s *Server) handleCreateMeeting(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	var in createMeetingInput
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(in.Start) == "" {
		writeErr(w, http.StatusBadRequest, "start is required")
		return
	}
	title := firstNonEmpty(strings.TrimSpace(in.Title), "Meeting")
	sib, err := s.clients(ctx, u.ID).conn(ctx, appCalendar, "calendar:write")
	if err != nil {
		s.appErr(w, appCalendar.name, err)
		return
	}

	var srcMsg *store.Message
	desc := strings.TrimSpace(in.Description)
	if in.MessageID > 0 {
		if m, err := s.store.GetMessage(ctx, u.ID, in.MessageID); err == nil {
			srcMsg = &m
			if bl := s.appBackLink(m); bl != "" {
				if desc == "" {
					desc = "From " + appFromLine(m) + "\n" + bl
				} else {
					desc += "\n\n" + bl
				}
			}
		}
	}

	var atts []map[string]string
	seen := map[string]bool{}
	for _, a := range cleanAddrs(in.Attendees) {
		k := strings.ToLower(strings.TrimSpace(a.Addr))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		row := map[string]string{"email": k}
		if strings.TrimSpace(a.Name) != "" {
			row["name"] = strings.TrimSpace(a.Name)
		}
		atts = append(atts, row)
	}

	body := map[string]any{
		"title":       title,
		"description": desc,
		"location":    strings.TrimSpace(in.Location),
		"all_day":     in.AllDay,
		"start":       in.Start,
		"attendees":   atts,
	}
	if strings.TrimSpace(in.End) != "" {
		body["end"] = in.End
	}
	if in.Video {
		if base, _ := s.meetingBaseURL(ctx, u); base != "" {
			body["conference"] = core.NewMeetingURL(base, title)
		} else {
			body["create_meeting"] = true
		}
	}

	var ev struct {
		EventID    int64  `json:"event_id"`
		ID         any    `json:"id"`
		Title      string `json:"title"`
		Conference string `json:"conference"`
	}
	if err := sib.client.JSON(ctx, "POST", "/api/v1/events", nil, body, &ev); err != nil {
		s.appErr(w, appCalendar.name, err)
		return
	}
	id := appIDString(ev.ID)
	if ev.EventID > 0 {
		id = strconv.FormatInt(ev.EventID, 10)
	}
	itemURL := appURL(sib.public, "/event/"+id)
	var link *store.AppLink
	if srcMsg != nil {
		l := s.appLink(ctx, u.ID, *srcMsg, "calendar", "meeting", firstNonEmpty(ev.Title, title), id, itemURL)
		link = &l
	}
	msg := "Meeting created in " + appCalendar.name
	if len(atts) > 0 {
		msg = "Meeting created and invitations queued"
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"event_id":   id,
		"title":      firstNonEmpty(ev.Title, title),
		"conference": ev.Conference,
		"url":        itemURL,
		"link":       link,
		"message":    msg,
	})
}

// ---- RSVP (Accept / Maybe / Decline on received invitations) ----

func (s *Server) handleRSVP(w http.ResponseWriter, r *http.Request) {
	m, ok := s.appOwnMessage(w, r)
	if !ok {
		return
	}
	var in struct {
		Status string `json:"status"` // ACCEPTED | TENTATIVE | DECLINED
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	status := strings.ToUpper(strings.TrimSpace(in.Status))
	switch status {
	case "ACCEPTED", "TENTATIVE", "DECLINED":
	default:
		writeErr(w, http.StatusBadRequest, "status must be ACCEPTED, TENTATIVE or DECLINED")
		return
	}
	ctx := r.Context()
	uid := actorID(ctx)
	inv := s.appInviteOf(ctx, uid, m)
	if inv == nil {
		writeErr(w, http.StatusBadRequest, "this message has no calendar invitation")
		return
	}
	a, err := s.store.GetAccount(ctx, uid, m.AccountID)
	if err != nil {
		a, err = s.pickAccount(ctx, uid, 0)
		if err != nil {
			writeErr(w, http.StatusConflict, "no mail account available to send the reply")
			return
		}
	}
	orgAddr := strings.TrimSpace(inv.Organizer.Addr)
	if orgAddr == "" {
		orgAddr = strings.TrimSpace(m.From.Addr)
	}
	replySent := false
	if orgAddr != "" && !strings.EqualFold(orgAddr, a.Email) {
		replyICS, err := pmail.BuildReplyICS([]byte(inv.ICS), a.Email, a.Name, status)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		verb := map[string]string{"ACCEPTED": "Accepted", "TENTATIVE": "Tentative", "DECLINED": "Declined"}[status]
		subj := fmt.Sprintf("%s: %s", verb, firstNonEmpty(inv.Summary, m.Subject, "Invitation"))
		bodyHTML := fmt.Sprintf(`<p>%s %s: <strong>%s</strong></p>`,
			html.EscapeString(firstNonEmpty(a.Name, a.Email)), strings.ToLower(verb), html.EscapeString(firstNonEmpty(inv.Summary, m.Subject, "Invitation")))
		mid := m.ID
		d := store.Draft{
			UserID:    uid,
			AccountID: a.ID,
			Kind:      "reply",
			ReplyToID: &mid,
			To:        []store.Address{{Name: inv.Organizer.Name, Addr: orgAddr}},
			Subject:   subj,
			BodyHTML:  bodyHTML,
			Source:    "imip-rsvp",
		}
		if err := s.store.CreateDraft(ctx, &d); err != nil {
			s.fail(w, err, "reply")
			return
		}
		df := store.DraftFile{
			UserID:   uid,
			DraftID:  d.ID,
			Filename: "reply.ics",
			MIME:     "text/calendar; charset=utf-8; method=REPLY",
			Data:     replyICS,
		}
		if err := s.store.AddDraftFile(ctx, &df); err != nil {
			s.fail(w, err, "attach reply")
			return
		}
		d, _ = s.store.GetDraft(ctx, uid, d.ID)
		if _, _, err := s.queue(ctx, uid, d, time.Now()); err != nil {
			s.fail(w, err, "send reply")
			return
		}
		replySent = true
	}

	// Upsert the event in Pocket Calendar with the chosen PARTSTAT if Calendar is connected.
	calItemID, calItemURL := "", ""
	calSynced := false
	if sib, err := s.clients(ctx, uid).conn(ctx, appCalendar, "calendar:imip"); err == nil {
		var res struct {
			EventID int64 `json:"event_id"`
		}
		if err := sib.client.JSON(ctx, "POST", "/api/v1/events/imip", nil, map[string]any{"ics": inv.ICS, "status": status}, &res); err == nil && res.EventID > 0 {
			calItemID = strconv.FormatInt(res.EventID, 10)
			calItemURL = appURL(sib.public, "/event/"+calItemID)
			calSynced = true
		}
	} else if status != "DECLINED" {
		// Fallback to calendar:write if Calendar hasn't enabled calendar:imip yet.
		if sib, err := s.clients(ctx, uid).conn(ctx, appCalendar, "calendar:write"); err == nil {
			body := map[string]any{
				"title": firstNonEmpty(inv.Summary, m.Subject, "Event"), "location": inv.Location,
				"all_day": inv.AllDay, "start": inv.Start, "end": inv.End,
			}
			if inv.Conference != "" {
				body["conference"] = inv.Conference
			}
			var ev struct {
				EventID int64 `json:"event_id"`
			}
			if err := sib.client.JSON(ctx, "POST", "/api/v1/events", nil, body, &ev); err == nil && ev.EventID > 0 {
				calItemID = strconv.FormatInt(ev.EventID, 10)
				calItemURL = appURL(sib.public, "/event/"+calItemID)
				calSynced = true
			}
		}
	}

	label := map[string]string{"ACCEPTED": "Accepted", "TENTATIVE": "Maybe", "DECLINED": "Declined"}[status]
	l := s.appLink(ctx, uid, m, "calendar", "rsvp:"+strings.ToLower(status), label+": "+firstNonEmpty(inv.Summary, m.Subject, "Invitation"), calItemID, calItemURL)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          status,
		"reply_sent":      replySent,
		"calendar_synced": calSynced,
		"link":            l,
		"message":         label + " — reply sent to " + firstNonEmpty(inv.Organizer.Name, orgAddr, "organizer"),
	})
}

// ---- Inbound METHOD:REPLY forwarding (Mail → Calendar via durable pocket_actions) ----

type imipReplyPayload struct {
	MessageID int64  `json:"message_id"`
	From      string `json:"from"`
	ICS       string `json:"ics"`
}

func (s *Server) pokeIMIPReply() {
	select {
	case s.imipPoke <- struct{}{}:
	default:
	}
}

// maybeQueueIMIPReply checks whether a received message contains a METHOD:REPLY
// .ics and queues a durable pocket_action to forward it to Pocket Calendar.
func (s *Server) maybeQueueIMIPReply(ctx context.Context, m store.Message) {
	key := fmt.Sprintf("imip-reply-seen:%d:%d", m.UserID, m.ID)
	if _, _, seen := s.store.CacheGet(ctx, key); seen {
		return
	}
	inv := s.appInviteOf(ctx, m.UserID, m)
	if inv == nil {
		return
	}
	_ = s.store.CachePut(ctx, key, inv.Method)
	if inv.Method != "REPLY" || inv.UID == "" {
		return
	}
	tx, err := s.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	if _, err := core.QueueAction(ctx, tx, m.UserID, "calendar.imip_reply", imipReplyPayload{
		MessageID: m.ID, From: m.From.Addr, ICS: inv.ICS,
	}); err != nil {
		return
	}
	if err := tx.Commit(); err == nil {
		s.pokeIMIPReply()
	}
}

func (s *Server) imipReplyLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		s.drainIMIPReplies(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.imipPoke:
		}
	}
}

func (s *Server) drainIMIPReplies(ctx context.Context) {
	s.imipMu.Lock()
	defer s.imipMu.Unlock()
	actions, err := core.PendingActions(ctx, s.store.DB, 0)
	if err != nil {
		return
	}
	for _, a := range actions {
		if a.Kind != "calendar.imip_reply" {
			continue
		}
		if err := s.runIMIPReplyAction(ctx, a); err != nil {
			s.log.Warn("imip reply forward will retry", "action", a.ID, "user", a.UserID, "err", err)
			_ = core.RetryAction(ctx, s.store.DB, a, err)
		}
	}
}

func (s *Server) runIMIPReplyAction(ctx context.Context, a core.Action) error {
	var p imipReplyPayload
	if err := json.Unmarshal(a.Payload, &p); err != nil || p.ICS == "" {
		return core.FinishAction(ctx, s.store.DB, a)
	}
	sib, err := s.clients(ctx, a.UserID).conn(ctx, appCalendar, "calendar:imip")
	if err != nil {
		if isNotConnected(err) {
			// Calendar not connected or scope not enabled yet; don't block forever if off/not set up.
			if strings.Contains(err.Error(), "switched off") || strings.Contains(err.Error(), "not set up") || strings.Contains(err.Error(), "not registered") {
				return core.FinishAction(ctx, s.store.DB, a)
			}
		}
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out map[string]any
	if err := sib.client.JSON(tctx, "POST", "/api/v1/events/imip", nil, map[string]any{"ics": p.ICS, "from": p.From}, &out); err != nil {
		return err
	}
	return core.FinishAction(ctx, s.store.DB, a)
}
