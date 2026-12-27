package manager

// LINE as a destination of notifications (notify.go). In Thailand it is the chat that nearly
// everybody has, and for a small house often the only one; it gives no address to post to. A
// message goes to LINE's own interface (Messaging API, "push message"), with the token of an
// account that was made for this and the id of each person or group that is to get it.
//
// What LINE's reference says (developers.line.biz, read on 2026-12-26), and what follows here:
//
//   - A month has a limit, and each person who gets a message counts as one, in a group each
//     of its members. So a new destination is told only what needs a person (lineFirst) unless
//     more was asked for, and LINE's own count of the month stands beside the last result.
//   - What is sent to somebody who has not added the account as a friend is taken like any
//     other message and arrives nowhere. So nothing here says that a message arrived there.
//   - A try again carries the key of the first one (X-Line-Retry-Key). LINE answers 409 to what
//     it has taken already: nobody gets a message twice because only the answer was lost.
//
// The tests have a stand-in that answers as the reference says; no real account was used yet.

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// Tests set their own.
var lineAPI = "https://api.line.me"

// lineCountWait: how long LINE's count of the month is waited for. It is only good to know.
const lineCountWait = 5 * time.Second

// lineFirst: what a new LINE destination is told unless its maker says otherwise.
var lineFirst = []string{"problem", "platform"}

var (
	lineID = regexp.MustCompile(`^[UCR][0-9a-f]{32}$`) // a person, a group, a chat of several
	// lineSecretLike: the "channel secret", which stands where one's own id is found too.
	lineSecretLike = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// NotifyMonth is LINE's count of the messages of a month, as it was after the last one.
type NotifyMonth struct {
	At    time.Time `json:"at"`
	Used  int       `json:"used"`
	Limit *int      `json:"limit"` // nil: the account has none
}

// lineRefused: LINE answered, and did not take the message.
type lineRefused struct {
	words string
	final bool // the same message gets the same answer again
}

func (e lineRefused) Error() string { return e.words }

// lineToken accepts a channel access token.
func lineToken(s string) (string, error) {
	s = strings.TrimSpace(s)
	if lineSecretLike.MatchString(s) {
		return "", errors.New(`this is the channel secret. The channel access token is on the tab "Messaging API" of the same channel`)
	}
	if len(s) > 1000 || strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
		return "", errors.New("the channel access token must be one line without spaces")
	}
	return s, nil
}

// lineTo accepts the ids of those who get the messages.
func lineTo(ids []string) error {
	if len(ids) == 0 || len(ids) > 20 {
		return errors.New(`to: 1 to 20 ids of people or groups ("Your user ID" on the tab "Basic settings" of the channel is your own)`)
	}
	for _, id := range ids {
		if !lineID.MatchString(id) {
			return fmt.Errorf(`to: %q is not an id that LINE sends to. It is U (a group: C) and 32 characters: "Your user ID" on the tab "Basic settings" of the channel. A LINE ID or a phone number does not work`, truncRunes(id, 60))
		}
	}
	return nil
}

// lineShort is an id as a sentence shows it.
func lineShort(id string) string {
	if len(id) < 12 {
		return id
	}
	return id[:5] + "…" + id[len(id)-4:]
}

// lineKey is the key of one message to one receiver, the same for each try: a UUID in the
// form of a random one.
func lineKey(msg, to string) string {
	b := sha256.Sum256([]byte(msg + "\x00" + to))
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// lineText is a message as the chat shows it. LINE takes 5000 characters.
func lineText(msg *NotifyMessage) string {
	s := notifyFrom(msg) + truncRunes(msg.Text, 2000)
	if msg.Link != "" {
		s += "\n" + msg.Link
	}
	return s
}

// lineSend makes one try: one call for each receiver. What one of them cannot get holds up none
// of the others, and a trouble that may pass is the one that is given back, as it is tried again.
func lineSend(t notifyTarget, msg *NotifyMessage) error {
	if t.secret == "" {
		return errors.New("its token is not kept on this manager any more: enter it again")
	}
	var bad error
	for _, to := range t.To {
		body, _ := json.Marshal(map[string]interface{}{"to": to, "messages": []map[string]string{{"type": "text", "text": lineText(msg)}}})
		res := postOut(outCall{URL: lineAPI + "/v2/bot/message/push", Body: body, Timeout: notifyTimeout,
			Header: map[string]string{"Authorization": "Bearer " + t.secret, "X-Line-Retry-Key": lineKey(msg.ID, to)}})
		if err := lineAnswer(res, to); err != nil && (bad == nil || permanentRefusal(bad)) {
			bad = err
		}
	}
	return bad
}

// lineAnswer: what LINE's answer to one message means for whoever reads it.
func lineAnswer(res outResult, to string) error {
	if res.ok() || res.Status == 409 {
		return nil
	}
	if res.Status == 0 {
		return fmt.Errorf("LINE was not reached: %s. The manager needs a way out to api.line.me, TCP port 443", res.Err)
	}
	var a struct {
		Message string `json:"message"`
	}
	json.Unmarshal(res.raw, &a)
	said := outLine(trace.Redact(strings.ReplaceAll(a.Message, `"`, "'")), 200)
	if said == "" {
		said = fmt.Sprintf("HTTP %d", res.Status)
	}
	switch {
	case res.Status == 401:
		return lineRefused{`LINE does not accept this token. Enter the one that the channel shows now (LINE Developers console, tab "Messaging API")`, true}
	case res.Status == 400 && strings.HasPrefix(to, "U"):
		return lineRefused{fmt.Sprintf(`LINE does not send to %s (its answer: "%s"). The id and the token must be of the same channel`, lineShort(to), said), true}
	case res.Status == 400:
		return lineRefused{fmt.Sprintf(`LINE does not send to %s (its answer: "%s"). The account of this token must be a member of that group`, lineShort(to), said), true}
	case res.Status == 429 && strings.Contains(strings.ToLower(said), "monthly limit"):
		return lineRefused{"This LINE account has no messages left this month. It can send again next month, or with a larger plan", true}
	case res.Status == 429 || res.Status >= 500:
		return lineRefused{fmt.Sprintf(`LINE takes no messages at the moment (its answer: "%s")`, said), false}
	}
	return lineRefused{fmt.Sprintf(`LINE does not let this account send (its answer: "%s")`, said), true}
}

// lineMonth asks LINE for its count of this month; nil when it does not say.
func lineMonth(token string) *NotifyMonth {
	ask := func(path string, into interface{}) bool {
		res := getOut(outCall{URL: lineAPI + "/v2/bot/message/quota" + path, Timeout: lineCountWait, Header: map[string]string{"Authorization": "Bearer " + token}})
		return res.ok() && json.Unmarshal(res.raw, into) == nil
	}
	var limit struct {
		Type  string `json:"type"`
		Value *int   `json:"value"`
	}
	var used struct {
		Total *int `json:"totalUsage"`
	}
	if !ask("", &limit) || !ask("/consumption", &used) || used.Total == nil {
		return nil
	}
	out := &NotifyMonth{At: time.Now().UTC(), Used: *used.Total}
	if limit.Type == "limited" {
		out.Limit = limit.Value
	}
	return out
}

// notifyCount keeps LINE's count beside a destination's last result. Asked for only where LINE
// has just answered. Not under a lock.
func (m *Manager) notifyCount(t notifyTarget, ds *notifyDestState, err error) {
	var refused lineRefused
	if t.Kind != "line" || err != nil && !errors.As(err, &refused) {
		return
	}
	if mo := lineMonth(t.secret); mo != nil {
		m.ntf.mu.Lock()
		ds.month = mo
		m.ntf.mu.Unlock()
	}
}
