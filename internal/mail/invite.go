package mail

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // invitation time zones work on any image
)

type icsProp struct {
	name   string
	params map[string]string
	value  string
}

// unfoldICS joins folded lines (a line starting with a space or tab continues the previous one).
func unfoldICS(b []byte) []string {
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), "\r")
		if (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t")) && len(lines) > 0 {
			lines[len(lines)-1] += l[1:]
			continue
		}
		lines = append(lines, l)
	}
	return lines
}

func parseICSLine(l string) (icsProp, bool) {
	// NAME;PARAM=VALUE;PARAM="QUOTED:VALUE":VALUE — the first ':' outside quotes
	inQ := false
	cut := -1
	for i, r := range l {
		if r == '"' {
			inQ = !inQ
		}
		if r == ':' && !inQ {
			cut = i
			break
		}
	}
	if cut < 0 {
		return icsProp{}, false
	}
	head, val := l[:cut], l[cut+1:]
	parts := strings.Split(head, ";")
	p := icsProp{name: strings.ToUpper(parts[0]), params: map[string]string{}, value: val}
	for _, pp := range parts[1:] {
		if k, v, ok := strings.Cut(pp, "="); ok {
			p.params[strings.ToUpper(k)] = strings.Trim(v, `"`)
		}
	}
	return p, true
}

func unescapeICS(s string) string {
	r := strings.NewReplacer(`\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";", `\\`, `\`)
	return r.Replace(s)
}

// icsTime reads a DTSTART/DTEND value; allDay for VALUE=DATE.
func icsTime(p icsProp) (time.Time, bool, error) {
	v := strings.TrimSpace(p.value)
	if p.params["VALUE"] == "DATE" || (len(v) == 8 && !strings.Contains(v, "T")) {
		t, err := time.ParseInLocation("20060102", v, time.UTC)
		return t, true, err
	}
	if strings.HasSuffix(v, "Z") {
		t, err := time.Parse("20060102T150405Z", v)
		return t, false, err
	}
	loc := time.Local
	if tz := p.params["TZID"]; tz != "" {
		if l, err := time.LoadLocation(windowsZone(tz)); err == nil {
			loc = l
		}
	}
	t, err := time.ParseInLocation("20060102T150405", v, loc)
	if err != nil {
		t, err = time.ParseInLocation("20060102T1504", v, loc)
	}
	return t, false, err
}

// windowsZone maps the most common Outlook (Windows) time zone names.
func windowsZone(tz string) string {
	switch tz {
	case "Central Europe Standard Time", "Central European Standard Time", "W. Europe Standard Time", "Romance Standard Time":
		return "Europe/Belgrade"
	case "GMT Standard Time":
		return "Europe/London"
	case "Eastern Standard Time":
		return "America/New_York"
	case "Pacific Standard Time":
		return "America/Los_Angeles"
	case "Central Standard Time":
		return "America/Chicago"
	case "E. Europe Standard Time", "GTB Standard Time", "FLE Standard Time":
		return "Europe/Bucharest"
	case "UTC", "Coordinated Universal Time":
		return "UTC"
	}
	return tz
}

var durRe = regexp.MustCompile(`^([+-])?P(?:(\d+)W)?(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?)?$`)

func icsDuration(s string) time.Duration {
	m := durRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0
	}
	n := func(i int) time.Duration {
		var v int
		for _, c := range m[i] {
			v = v*10 + int(c-'0')
		}
		return time.Duration(v)
	}
	d := n(2)*7*24*time.Hour + n(3)*24*time.Hour + n(4)*time.Hour + n(5)*time.Minute + n(6)*time.Second
	if m[1] == "-" {
		d = -d
	}
	return d
}

func mailtoAddr(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(strings.ToLower(v), "mailto:") {
		v = v[7:]
	}
	return v
}

// ParseInvite reads the first event of a text/calendar part. Start and End
// are RFC 3339 times, or plain dates ("2026-10-30", End exclusive) for all-day events.
func ParseInvite(ics []byte) (*Invite, error) {
	lines := unfoldICS(ics)
	inv := &Invite{ICS: string(ics), Attendees: []string{}}
	inEvent, done := false, false
	var start, end time.Time
	var allDay, haveEnd bool
	var dur time.Duration
	for _, l := range lines {
		p, ok := parseICSLine(l)
		if !ok {
			continue
		}
		switch {
		case p.name == "METHOD" && !inEvent:
			inv.Method = strings.ToUpper(strings.TrimSpace(p.value))
		case p.name == "BEGIN" && strings.EqualFold(p.value, "VEVENT"):
			if done {
				continue
			}
			inEvent = true
		case p.name == "END" && strings.EqualFold(p.value, "VEVENT"):
			if inEvent {
				inEvent, done = false, true
			}
		case !inEvent:
			continue
		case p.name == "UID":
			inv.UID = strings.TrimSpace(p.value)
		case p.name == "SUMMARY":
			inv.Summary = unescapeICS(p.value)
		case p.name == "LOCATION":
			inv.Location = unescapeICS(p.value)
		case p.name == "URL":
			inv.URL = strings.TrimSpace(p.value)
		case p.name == "CONFERENCE" || p.name == "X-POCKET-CONFERENCE" || p.name == "X-GOOGLE-CONFERENCE" || p.name == "X-MICROSOFT-SKYPETEAMSMEETINGURL":
			if inv.Conference == "" && strings.TrimSpace(p.value) != "" {
				inv.Conference = strings.TrimSpace(p.value)
			}
		case p.name == "SEQUENCE":
			inv.Sequence, _ = strconv.Atoi(strings.TrimSpace(p.value))
		case p.name == "RECURRENCE-ID":
			inv.RecurrenceID = strings.TrimSpace(p.value)
		case p.name == "DTSTART":
			t, ad, err := icsTime(p)
			if err == nil {
				start, allDay = t, ad
			}
		case p.name == "DTEND":
			if t, _, err := icsTime(p); err == nil {
				end, haveEnd = t, true
			}
		case p.name == "DURATION":
			dur = icsDuration(p.value)
		case p.name == "ORGANIZER":
			inv.Organizer = Address{Name: p.params["CN"], Addr: mailtoAddr(p.value)}
		case p.name == "ATTENDEE":
			if a := mailtoAddr(p.value); a != "" {
				inv.Attendees = append(inv.Attendees, a)
				if st := strings.ToUpper(strings.TrimSpace(p.params["PARTSTAT"])); st != "" && inv.Status == "" {
					inv.Status = st
					inv.Responder = a
				}
			}
		}
	}
	if start.IsZero() {
		return nil, errors.New("the invitation has no event")
	}
	if !haveEnd {
		switch {
		case dur > 0:
			end = start.Add(dur)
		case allDay:
			end = start.AddDate(0, 0, 1)
		default:
			end = start.Add(time.Hour)
		}
	}
	inv.AllDay = allDay
	if allDay {
		inv.Start, inv.End = start.Format("2006-01-02"), end.Format("2006-01-02")
	} else {
		inv.Start, inv.End = start.Format(time.RFC3339), end.Format(time.RFC3339)
	}
	if inv.Method == "" {
		inv.Method = "PUBLISH"
	}
	if inv.Conference == "" && strings.HasPrefix(inv.URL, "https://") {
		inv.Conference = inv.URL
	}
	return inv, nil
}

func escapeICSText(s string) string {
	return strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`).Replace(s)
}

func quoteICSParam(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", `"`, "'").Replace(strings.TrimSpace(s))
	if strings.ContainsAny(s, ";:, ") {
		return `"` + s + `"`
	}
	return s
}

// BuildReplyICS builds a standard RFC 5546 METHOD:REPLY VCALENDAR for an
// incoming invitation, setting attendeeEmail's PARTSTAT to ACCEPTED, TENTATIVE
// or DECLINED.
func BuildReplyICS(origICS []byte, attendeeEmail, attendeeName, partstat string) ([]byte, error) {
	inv, err := ParseInvite(origICS)
	if err != nil {
		return nil, err
	}
	if inv.UID == "" {
		return nil, errors.New("invitation has no UID")
	}
	partstat = strings.ToUpper(strings.TrimSpace(partstat))
	switch partstat {
	case "ACCEPTED", "TENTATIVE", "DECLINED":
	default:
		return nil, fmt.Errorf("invalid RSVP status %q", partstat)
	}
	attendeeEmail = strings.TrimSpace(attendeeEmail)
	if attendeeEmail == "" {
		return nil, errors.New("attendee email is required")
	}
	// Preserve original DTSTART/DTEND/RECURRENCE-ID lines verbatim when possible.
	var dtstartLine, dtendLine, recLine, orgLine string
	inEvent, done := false, false
	for _, l := range unfoldICS(origICS) {
		p, ok := parseICSLine(l)
		if !ok {
			continue
		}
		switch {
		case p.name == "BEGIN" && strings.EqualFold(p.value, "VEVENT"):
			if !done {
				inEvent = true
			}
		case p.name == "END" && strings.EqualFold(p.value, "VEVENT"):
			if inEvent {
				inEvent, done = false, true
			}
		case !inEvent:
		case p.name == "DTSTART" && dtstartLine == "":
			dtstartLine = l
		case p.name == "DTEND" && dtendLine == "":
			dtendLine = l
		case p.name == "RECURRENCE-ID" && recLine == "":
			recLine = l
		case p.name == "ORGANIZER" && orgLine == "":
			orgLine = l
		}
	}
	now := time.Now().UTC().Format("20060102T150405Z")
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Pocket Homelab//Pocket Mail//EN\r\nCALSCALE:GREGORIAN\r\nMETHOD:REPLY\r\nBEGIN:VEVENT\r\n")
	fmt.Fprintf(&b, "UID:%s\r\nDTSTAMP:%s\r\nSEQUENCE:%d\r\n", inv.UID, now, inv.Sequence)
	if dtstartLine != "" {
		b.WriteString(dtstartLine + "\r\n")
	} else if t, err := time.Parse(time.RFC3339, inv.Start); err == nil {
		fmt.Fprintf(&b, "DTSTART:%s\r\n", t.UTC().Format("20060102T150405Z"))
	}
	if dtendLine != "" {
		b.WriteString(dtendLine + "\r\n")
	} else if t, err := time.Parse(time.RFC3339, inv.End); err == nil {
		fmt.Fprintf(&b, "DTEND:%s\r\n", t.UTC().Format("20060102T150405Z"))
	}
	if recLine != "" {
		b.WriteString(recLine + "\r\n")
	}
	if inv.Summary != "" {
		fmt.Fprintf(&b, "SUMMARY:%s\r\n", escapeICSText(inv.Summary))
	}
	if orgLine != "" {
		b.WriteString(orgLine + "\r\n")
	} else if inv.Organizer.Addr != "" {
		if inv.Organizer.Name != "" {
			fmt.Fprintf(&b, "ORGANIZER;CN=%s:mailto:%s\r\n", quoteICSParam(inv.Organizer.Name), inv.Organizer.Addr)
		} else {
			fmt.Fprintf(&b, "ORGANIZER:mailto:%s\r\n", inv.Organizer.Addr)
		}
	}
	if attendeeName != "" {
		fmt.Fprintf(&b, "ATTENDEE;CN=%s;PARTSTAT=%s:mailto:%s\r\n", quoteICSParam(attendeeName), partstat, attendeeEmail)
	} else {
		fmt.Fprintf(&b, "ATTENDEE;PARTSTAT=%s:mailto:%s\r\n", partstat, attendeeEmail)
	}
	b.WriteString("END:VEVENT\r\nEND:VCALENDAR\r\n")
	return []byte(b.String()), nil
}
