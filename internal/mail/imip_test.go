package mail

import (
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-email/internal/store"
)

func TestBuildMessageIMIPAndReplyICS(t *testing.T) {
	inviteICS := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:meet-999@pocket-calendar\r\nSEQUENCE:1\r\nSUMMARY:Tuesday Sync\r\nDTSTART:20261201T090000Z\r\nDTEND:20261201T100000Z\r\nCONFERENCE;VALUE=URI;FEATURE=VIDEO:https://meeting.apolyx.com/tuesday-sync-abc\r\nORGANIZER;CN=Alice:mailto:alice@apolyx.com\r\nATTENDEE;CN=Bob;RSVP=TRUE:mailto:bob@gmail.com\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

	inv, err := ParseInvite([]byte(inviteICS))
	if err != nil {
		t.Fatal(err)
	}
	if inv.Conference != "https://meeting.apolyx.com/tuesday-sync-abc" || inv.Sequence != 1 || inv.Method != "REQUEST" {
		t.Fatalf("parsed invite: %+v", inv)
	}

	raw, err := BuildMessage(
		store.Account{Email: "alice@apolyx.com", Name: "Alice"},
		store.Draft{
			To:       []store.Address{{Name: "Bob", Addr: "bob@gmail.com"}},
			Subject:  "Invitation: Tuesday Sync",
			BodyHTML: "<p>See you there</p>",
		},
		[]store.DraftFile{{Filename: "invite.ics", MIME: "text/calendar; charset=utf-8; method=REQUEST", Data: []byte(inviteICS)}},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	msg := string(raw)
	if !strings.Contains(msg, "text/calendar") || !strings.Contains(msg, "method=REQUEST") {
		t.Fatalf("expected inline text/calendar with method=REQUEST in MIME:\n%s", msg)
	}
	if !strings.Contains(msg, "application/ics") {
		t.Fatalf("expected application/ics attachment in MIME:\n%s", msg)
	}

	reply, err := BuildReplyICS([]byte(inviteICS), "bob@gmail.com", "Bob", "ACCEPTED")
	if err != nil {
		t.Fatal(err)
	}
	parsedReply, err := ParseInvite(reply)
	if err != nil {
		t.Fatal(err)
	}
	if parsedReply.Method != "REPLY" || parsedReply.UID != "meet-999@pocket-calendar" || parsedReply.Status != "ACCEPTED" || parsedReply.Responder != "bob@gmail.com" {
		t.Fatalf("unexpected parsed reply: %+v\n%s", parsedReply, string(reply))
	}
}
