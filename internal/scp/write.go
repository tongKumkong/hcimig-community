package scp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// ---------------------------------------------------------------------------
// Tasks

// TaskError is a task that SCP ended in failure. Its text is SCP's own
// description, verbatim: it names what went wrong (for an allocation, the
// quota that is short in which pool).
type TaskError struct {
	ID          string
	Action      string
	Description string
}

func (e *TaskError) Error() string {
	if strings.TrimSpace(e.Description) == "" {
		return fmt.Sprintf("SCP task %s (%s) failed without saying why: look it up in SCP's operation log", e.ID, orText(e.Action, "no action name"))
	}
	return e.Description
}

// TaskLostError: SCP gave a task id and then could not show that task (its
// record answered 5xx for longer than taskUnread; seen on SCP 6.12.0 as
// "task log not found" for a VM edit, 2026-12-05), or did not answer at all
// for as long as the caller waits (Patient). Whether the task ran is
// not known from the task: a caller that can reads the resource back.
type TaskLostError struct {
	ID  string
	Err error
	// NotBegun: SCP knew nothing of the task all the time, and what it was to change is as
	// it was (proof.begin).
	NotBegun bool
}

func (e *TaskLostError) Error() string { return fmt.Sprintf("following SCP task %s: %v", e.ID, e.Err) }
func (e *TaskLostError) Unwrap() error { return e.Err }

// TaskStillError: a task that SCP leaves as it is, neither done nor failed, of
// an order that the caller can do without (Optional). Whether it was carried
// out is not known.
type TaskStillError struct {
	ID, Status string
	For        time.Duration
	Seen       string // what SCP shows of the thing itself, in words
}

func (e *TaskStillError) Error() string {
	return fmt.Sprintf("SCP does not say whether it did this: its task %s has said %q for %s without moving%s", e.ID, e.Status, e.For.Round(time.Second), seenText(e.Seen))
}

func seenText(seen string) string {
	if seen == "" {
		return ""
	}
	return " (" + seen + ")"
}

type optionalKey struct{}

// Optional is for an order that the caller can do without: its task is not
// waited for any longer when it has not moved for d (TaskStillError), or for a
// quarter of it where SCP leaves its tasks as they are, and the last look at the
// thing itself does not show it done.
func Optional(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, optionalKey{}, d)
}

func optional(ctx context.Context) time.Duration {
	d, _ := ctx.Value(optionalKey{}).(time.Duration)
	return d
}

type longerKey struct{}

// Longer: the tasks of ctx may take so much longer than others (the creation of a
// VM with large disks).
func Longer(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, longerKey{}, d)
}

type tellKey struct{}

// Telling: what a person who waits for an order should know is said to tell
// (the record of a machine) instead of the client's own trace.
func Telling(ctx context.Context, tell func(string)) context.Context {
	return context.WithValue(ctx, tellKey{}, tell)
}

func (c *Client) tell(ctx context.Context, msg string, f trace.F) {
	if t, _ := ctx.Value(tellKey{}).(func(string)); t != nil {
		t(msg)
		return
	}
	c.tr.Event(trace.Info, "api.scp", msg, f)
}

// proof is how SCP shows elsewhere than in an order's task that the order was
// carried out.
type proof struct {
	// look looks at the thing itself: whether it is as asked for, and what was
	// seen, in words.
	look func(context.Context) (there bool, seen string, err error)
	// still: the task must not have moved for this long first. One that works
	// moves or ends within it and then decides alone: SCP may show what it is
	// still at work on.
	still time.Duration
	held  bool // it ended the wait
	// begin: SCP says for so long that it knows no such task, and the thing does not show
	// the change: the order was not begun. For one that can be given twice (0: it is
	// waited for as long as for any other).
	begin time.Duration
}

// soon is still for what SCP shows as it is (a VM's power), settled for what
// it may have written down before it was done.
func (c *Client) soon() time.Duration    { return 5 * c.pollEvery }
func (c *Client) settled() time.Duration { return 15 * c.pollEvery }

// taskStill: how long a task stays as it is before a person is told; then
// after twice that, and so on. Var for tests.
var taskStill = 2 * time.Minute

// Wait polls a task (GET /janus/20180725/tasks/{id}) until it finishes and
// returns its description, which lists what the task did. A failed task is
// a *TaskError carrying SCP's description.
func (c *Client) Wait(ctx context.Context, taskID string) (string, error) {
	return c.follow(ctx, taskID, nil)
}

// taskState is how SCP shows a task, by itself and in its list.
type taskState struct {
	ID          str `json:"id"` // in the list
	Status      str `json:"status"`
	Progress    num `json:"progress"`
	Description str `json:"description"`
	Action      str `json:"action"`
}

func (t taskState) failed() bool { return t.Status == "failure" || t.Progress.Int() == -1 }

// newestTasks is SCP's list of the 100 tasks that began last.
type newestTasks struct {
	asked time.Time
	took  time.Duration
	all   map[string]taskState
}

// taskReader reads the task of an order that is waited for. An order alone asks for its own
// every two seconds. As soon as a second one waits, they read SCP's list of its newest tasks
// together: one question for all of them, however many there are.
type taskReader struct {
	c      *Client
	id     string
	asked  time.Time     // when the last look was asked for, and how long SCP took for it
	took   time.Duration //
	missed int           // so often the list did not have a task that SCP knows
}

// noTasksFor: for so long nobody asks for the list after it failed or took too long.
const noTasksFor = 10 * time.Minute

// next is the task as SCP shows it now. The reason of one that failed is asked for by its id.
func (r *taskReader) next(ctx context.Context) (t taskState, err error) {
	c := r.c
	listed := c.waiting.Load() > 1 && r.missed < 3 && time.Now().UnixNano() >= c.noTasks.Load()
	if listed {
		l, err := c.tasks.Get(ctx, "", func(age, took time.Duration) bool { return age+took < time.Since(r.asked) }, 0, func() (newestTasks, error) { return c.newest(ctx) })
		if t = l.all[r.id]; err == nil && t.Status != "" && !t.failed() {
			r.asked, r.took, r.missed = l.asked, l.took, 0
			return t, nil
		}
	}
	r.asked, t = time.Now(), taskState{}
	err = c.call(ctx, http.MethodGet, "/janus/20180725/tasks/"+url.PathEscape(r.id), nil, nil, &t)
	if r.took = time.Since(r.asked); err == nil {
		c.taskTook.Store(int64(r.took))
		if listed {
			r.missed++
		}
	}
	return t, err
}

// pause is how long to wait after a look before the next one. The orders that share an answer
// look again at the same time, and share the next one.
func (r *taskReader) pause() time.Duration {
	return askonce.Pause(r.c.pollEvery, r.took) - (time.Since(r.asked) - r.took)
}

// newest reads the list. One that fails, or twice in a row takes much longer than a task by
// itself, would keep the orders waiting: they ask for their own again for a while.
func (c *Client) newest(ctx context.Context) (newestTasks, error) {
	var l struct {
		Data []taskState `json:"data"`
	}
	n := newestTasks{asked: time.Now(), all: map[string]taskState{}}
	err := c.call(ctx, http.MethodGet, "/janus/20180725/tasks", url.Values{"page_size": {"100"}, "page_num": {"0"}}, nil, &l)
	n.took = time.Since(n.asked)
	one := time.Duration(c.taskTook.Load())
	slow := one > 0 && n.took > c.pollEvery+2*one
	if again := c.tasksSlow.Swap(slow); err != nil && ctx.Err() == nil || slow && again {
		c.noTasks.Store(time.Now().Add(noTasksFor).UnixNano())
	}
	for _, t := range l.Data {
		n.all[string(t.ID)] = t
	}
	return n, err
}

// follow is Wait for an order that SCP shows elsewhere, too. SCP 6.12 was seen
// carrying out its orders and leaving their tasks on "waiting" for good
// (2026-12-25: a VM off after half a minute, its task the same four minutes
// later). So once a task stands still, the thing itself is looked at beside it,
// half as often, and two looks in a row that show what was asked for end the
// wait. The same day SCP could not show its tasks at all (HTTP 500 after 20
// seconds each) and answered for the VMs: the thing is looked at right after
// the first of these. A task that says it failed, and why, counts at once.
func (c *Client) follow(ctx context.Context, taskID string, there *proof) (string, error) {
	if taskID == "" {
		return "", errors.New("scp: no task id given")
	}
	longer, _ := ctx.Value(longerKey{}).(time.Duration)
	ctx, cancel := context.WithTimeout(ctx, c.taskTimeout+longer)
	defer cancel()
	one := singly(ctx)
	start := time.Now()
	c.waiting.Add(1)
	defer c.waiting.Add(-1)
	reader := taskReader{c: c, id: taskID, asked: start}
	lastProg, moved, tellAt := start, start, taskStill
	var looked, unreadSince time.Time
	word, status, desc, seen, agree, unread := "", "", "", "", 0, 0
	away := false // SCP did not answer the last look either
	limit := func() error {
		return fmt.Errorf("SCP task %s still says %q after %s%s: it may still finish; look it up in SCP's operation log", taskID, status, time.Since(start).Round(time.Second), seenText(seen))
	}
	// shown looks at the thing. blind: the task has nothing to say.
	shown := func(blind bool) bool {
		if there == nil || !blind && time.Since(moved) < there.still || time.Since(looked) < 2*c.pollEvery {
			return false
		}
		looked = time.Now()
		yes, what, err := there.look(one)
		if away = Unanswered(err); err == nil {
			seen = what
		}
		if agree++; err != nil || !yes {
			agree = 0
		}
		if agree < 2 || time.Since(moved) < there.still {
			return false
		}
		says := fmt.Sprintf("its task %s still says %q after %s", taskID, status, time.Since(start).Round(time.Second))
		switch {
		case blind && status == "failure":
			says = fmt.Sprintf("its task %s ended as failed (%s)", taskID, orText(desc, "without a reason"))
		case blind:
			says = "it could not show the record of its own task " + taskID
		case status == "waiting" || time.Since(moved) >= c.settled():
			c.leaves.Store(true)
		}
		c.tell(ctx, fmt.Sprintf("SCP carried out the order (%s), though %s", seen, says), trace.F{"task": taskID, "status": status, "dur_ms": time.Since(start).Milliseconds()})
		there.held = true
		return true
	}
	// blindly is shown(true). Once the thing shows, the second look comes
	// before another question for the task, which may take SCP half a minute.
	blindly := func() bool {
		if shown(true) {
			return true
		}
		return agree == 1 && time.Since(moved) >= there.still && sleep(ctx, 2*c.pollEvery) == nil && shown(true)
	}
	for {
		t, err := reader.next(one)
		pause := reader.pause()
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return "", limit()
			}
			var se *Error
			if ctx.Err() != nil || !Unanswered(err) && !(errors.As(err, &se) && se.Status >= 500) {
				return "", fmt.Errorf("following SCP task %s: %w", taskID, err)
			}
			// SCP answers 5xx for a task it has only just written down (seen
			// on 6.12.0: about 15 s), and for any task when it is overloaded.
			// The task itself goes on, so asking goes on too: for taskUnread,
			// or as long as the caller waits for an SCP that says nothing.
			if unread++; unread == 1 {
				unreadSince = time.Now()
			}
			if blindly() {
				return desc, nil
			}
			if there != nil && there.begin > 0 && agree == 0 && !away && !looked.IsZero() && time.Since(unreadSince) >= there.begin && logLost(err.Error()) {
				return "", &TaskLostError{ID: taskID, Err: err, NotBegun: true}
			}
			give := c.taskUnread()
			if p := patience(ctx); p > give && Unanswered(err) && (there == nil || away) {
				give = p
			}
			if agree == 0 && unread > 2 && time.Since(unreadSince) >= give {
				return "", &TaskLostError{ID: taskID, Err: err}
			}
			if sleep(ctx, pause) == context.DeadlineExceeded {
				return "", limit()
			}
			continue
		}
		unread = 0
		status, desc = string(t.Status), strings.TrimSpace(string(t.Description))
		f := trace.F{"task": taskID, "status": status, "progress": t.Progress.Int(), "action": string(t.Action),
			"scp_message": desc, "dur_ms": time.Since(start).Milliseconds()}
		switch {
		case t.Status == "finish":
			c.leaves.Store(false)
			c.tr.Event(trace.Debug, "api.scp", fmt.Sprintf("SCP task %s finished after %s", taskID, time.Since(start).Round(time.Second)), f)
			return desc, nil
		case t.failed():
			c.tr.Event(trace.Warn, "api.scp", fmt.Sprintf("SCP task %s failed after %s: %s", taskID, time.Since(start).Round(time.Second), desc), f)
			status = "failure"
			lost := logLost(desc)
			// SCP 6.12 ended tasks as failed whose orders it had carried out
			// (2026-12-25): with "the task log was not found", and without a
			// reason. The thing itself decides then. While it shows what was asked
			// for, the looks go on until one of them may count (there.still).
			for end := time.Now().Add(c.settled()); there != nil && (lost || desc == ""); {
				if blindly() {
					return "", nil
				}
				if agree == 0 && !time.Now().Before(end) || sleep(ctx, c.pollEvery) != nil {
					break
				}
			}
			if lost || desc == "" && away {
				return desc, &TaskLostError{ID: taskID, Err: errors.New(orText(desc, "it failed without saying why"))}
			}
			return desc, &TaskError{ID: taskID, Action: string(t.Action), Description: desc}
		case shown(false):
			return desc, nil
		}
		if now := fmt.Sprint(status, t.Progress.Int()); now != word {
			word, moved, tellAt = now, time.Now(), taskStill
		}
		still := time.Since(moved)
		// Not when the last look showed what was asked for (agree): one look can
		// take an overloaded SCP longer than this, and the next one decides.
		if d := optional(ctx); d > 0 && agree == 0 && (still >= d || c.leaves.Load() && still >= d/4) {
			return "", &TaskStillError{ID: taskID, Status: status, For: still, Seen: seen}
		}
		if still >= tellAt {
			tellAt *= 2
			c.tell(ctx, fmt.Sprintf("SCP's task %s has said %q for %s without moving%s: waiting goes on. Look at the task in SCP", taskID, status, still.Round(time.Second), seenText(seen)), f)
		}
		if time.Since(lastProg) >= trace.ProgressEvery {
			lastProg = time.Now()
			c.tr.Log(trace.Event{Level: trace.Debug, Step: "api.scp", Ph: trace.PhProgress,
				Msg: fmt.Sprintf("SCP task %s at %d%%", taskID, t.Progress.Int()), F: f})
		}
		if err := sleep(ctx, pause); err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return "", limit()
			}
			return "", err
		}
	}
}

// NotBegunError: SCP takes orders and does not begin them. On the lab's 6.12
// (2026-12-26, for an hour and more) it answered 200 with a task id, said of that task
// "the task log was not found" from then on, and changed nothing; its own list showed
// seven tasks that had not ended for up to three and a half hours, and none that was newer
// than them. A VM was still switched on at that time.
type NotBegunError struct {
	For time.Duration // it was waited for so long, for two orders
	// Open: so many of its tasks have not ended (-1: not known), the oldest since Oldest, as
	// SCP writes it.
	Open   int
	Oldest string
	Err    error
}

func (e *NotBegunError) Error() string {
	open := ""
	if e.Open > 0 {
		open = fmt.Sprintf(" %d of its tasks have not ended, the oldest since %s by SCP's clock.", e.Open, e.Oldest)
	}
	return fmt.Sprintf("SCP took this order twice and in %s did not begin it.%s Look at the tasks in SCP: it carries out no change of a VM as long as they stand still. It may carry out this one later", e.For.Round(time.Second), open)
}
func (e *NotBegunError) Unwrap() error { return e.Err }

// notBegun is the error for an order that SCP did not begin at the second try either.
func (c *Client) notBegun(ctx context.Context, since time.Time, err error) error {
	n, oldest, lerr := c.OpenTasks(ctx)
	if lerr != nil {
		n = -1
	}
	return &NotBegunError{For: time.Since(since), Open: n, Oldest: oldest, Err: err}
}

// OpenTasks: how many of the newest 100 tasks of SCP have not ended, and when the oldest of
// them began, as SCP writes it.
func (c *Client) OpenTasks(ctx context.Context) (n int, oldest string, err error) {
	var l struct {
		Data []struct {
			Status str `json:"status"`
			Began  str `json:"begin_time"`
		} `json:"data"`
	}
	if err := c.call(singly(ctx), http.MethodGet, "/janus/20180725/tasks", url.Values{"page_size": {"100"}, "page_num": {"0"}}, nil, &l); err != nil {
		return 0, "", err
	}
	for _, t := range l.Data {
		if t.Status == "doing" || t.Status == "waiting" {
			if n++; oldest == "" || string(t.Began) < oldest {
				oldest = string(t.Began)
			}
		}
	}
	return n, oldest, nil
}

// Begins gives SCP an order that changes nothing, a VM's own description once more, and
// returns nil once SCP knows its task: it began it. (Its own group is no such order: SCP 6.12
// refuses the default one, which has no id.)
func (c *Client) Begins(ctx context.Context, s Server) error {
	var r struct {
		TaskID str `json:"task_id"`
	}
	same := map[string]string{"description": s.Description}
	if s.Description == "" {
		same = map[string]string{"name": s.Name}
	}
	if err := c.call(ctx, http.MethodPut, "/janus/20210725/servers/"+url.PathEscape(s.ID), nil, same, &r); err != nil || r.TaskID == "" {
		return err
	}
	for end := time.Now().Add(c.begins()); ; {
		err := c.call(singly(ctx), http.MethodGet, "/janus/20180725/tasks/"+url.PathEscape(string(r.TaskID)), nil, nil, nil)
		if err == nil {
			return nil
		}
		if time.Now().After(end) || sleep(ctx, c.pollEvery) != nil {
			return &TaskLostError{ID: string(r.TaskID), Err: err, NotBegun: true}
		}
	}
}

// begins: how long an order that can be given twice may take to be begun. SCP 6.12 was seen
// not to know a task for the first 15 s.
func (c *Client) begins() time.Duration { return 20 * c.pollEvery }

// logLost: a task that ended as failed because SCP no longer finds its record
// ("the task log was not found, please check the task id"). That says nothing
// about the order.
func logLost(desc string) bool {
	return strings.Contains(desc, "任务日志未找到") || strings.Contains(strings.ToLower(desc), "task log") && strings.Contains(desc, "not found")
}

// watch looks at the thing itself until it is as an order asked for, twice in a
// row, or d has passed.
func (c *Client) watch(ctx context.Context, there *proof, d time.Duration, why error) bool {
	if there == nil {
		return false
	}
	for agree, began := 0, time.Now(); ; {
		yes, seen, err := there.look(singly(ctx))
		if agree++; err != nil || !yes {
			agree = 0
		}
		if agree == 2 {
			there.held = true
			c.tell(ctx, fmt.Sprintf("SCP carried out the order (%s), though it did not say so (%v)", seen, why), nil)
			return true
		}
		if agree == 0 && time.Since(began) >= d || sleep(ctx, 2*c.pollEvery) != nil {
			return false
		}
	}
}

// taskUnread: how long a task's record may answer 5xx before the wait gives
// up: 40 polls, at least 5 s (2 s polls: 80 s).
func (c *Client) taskUnread() time.Duration {
	if taskUnreadForTest > 0 {
		return taskUnreadForTest
	}
	if d := 40 * c.pollEvery; d > 5*time.Second {
		return d
	}
	return 5 * time.Second
}

// taskUnreadForTest: tests only (a task that stays unreadable).
var taskUnreadForTest time.Duration

// run sends a write that SCP carries out as a task, and waits for it. An
// edit says how a VM is to be, so the same one twice changes nothing twice:
// when SCP does not say what became of it, it is sent once more.
func (c *Client) run(ctx context.Context, method, path string, body interface{}) (string, error) {
	return c.runShown(ctx, method, path, body, nil)
}

// runShown is run for an order that SCP shows elsewhere than in its task.
func (c *Client) runShown(ctx context.Context, method, path string, body interface{}, there *proof) (string, error) {
	said, err := c.runOnce(ctx, method, path, body, there)
	if method != http.MethodPut || !Unanswered(err) || ctx.Err() != nil {
		return said, err
	}
	// The task of an order that was taken has been waited for, beside the
	// thing itself. Of one without an answer nothing has been looked at yet.
	taken := errors.As(err, new(*TaskLostError))
	if !taken && c.watch(ctx, there, c.settled(), err) {
		return "", nil
	}
	if taken && optional(ctx) > 0 {
		return said, err
	}
	c.tr.Event(trace.Info, "api.scp", fmt.Sprintf("SCP does not say what became of an edit (%v): sent once more", err), trace.F{"path": path})
	if serr := sleep(ctx, c.pollEvery); serr != nil {
		return said, err
	}
	again, aerr := c.runOnce(ctx, method, path, body, there)
	if aerr != nil && !Unanswered(aerr) && c.watch(ctx, there, c.settled(), err) {
		return "", nil // the first one was in its way
	}
	return again, aerr
}

// runOnce gives an order and waits for it. An edit that SCP puts off, because
// something else is under way on the VM ("Updating this VM, please try again
// later."), was not made: it is asked for again for a while.
func (c *Client) runOnce(ctx context.Context, method, path string, body interface{}, there *proof) (string, error) {
	limit := 60 * c.pollEvery
	if d := optional(ctx); d > 0 && d/4 < limit {
		limit = d / 4
	}
	for began, pause := time.Now(), 5*c.pollEvery; ; pause *= 2 {
		var r struct {
			TaskID str `json:"task_id"`
		}
		said, err := "", c.call(ctx, method, path, nil, body, &r)
		if err == nil && r.TaskID != "" { // without one: done at once
			said, err = c.follow(ctx, string(r.TaskID), there)
		}
		c.lately.ordered(path) // what was read of the VM meanwhile may be half of it
		if method != http.MethodPut || !Later(err) || time.Since(began) >= limit {
			return said, err
		}
		c.tell(ctx, fmt.Sprintf("SCP is at work on something else there and puts the order off (%v): it is given again in %s", err, pause), trace.F{"path": path})
		if c.watch(ctx, there, pause, err) {
			return "", nil
		}
		if there == nil && sleep(ctx, pause) != nil || ctx.Err() != nil {
			return said, err
		}
	}
}

// Later: SCP refused, or ended an order as failed, and says itself to come
// again later. It did not do it.
func Later(err error) bool {
	var no *Error
	var failed *TaskError
	said := ""
	switch {
	case errors.As(err, &failed):
		said = failed.Description
	case errors.As(err, &no):
		said = no.Message
	}
	return strings.Contains(strings.ToLower(said), "try again later") || strings.Contains(said, "请稍后")
}

// vmShows is the proof of an order on a VM: its record says so, and does not
// say that something is under way (a backup, a start, a word not known here).
func (c *Client) vmShows(serverID string, done func(Server) bool) *proof {
	return &proof{still: c.soon(), look: func(ctx context.Context) (bool, string, error) {
		s, err := c.Server(ctx, serverID)
		if err != nil {
			return false, "", err
		}
		return (s.On() || s.Off()) && done(s), "SCP shows the VM as " + orText(s.Status, orText(s.PowerState, "nothing")), nil
	}}
}

// vmEdited is vmShows for an edit. Where SCP is known to leave its tasks, not
// every edit of a cutover waits for so long.
func (c *Client) vmEdited(serverID string, done func(Server) bool) *proof {
	there := c.vmShows(serverID, done)
	there.still = c.editStill()
	return there
}

func (c *Client) editStill() time.Duration {
	if c.leaves.Load() {
		return c.soon()
	}
	return c.settled()
}

// vmGone is the proof of a VM's deletion.
func (c *Client) vmGone(serverID string) *proof {
	return &proof{still: c.soon(), look: func(ctx context.Context) (bool, string, error) {
		s, err := c.Server(ctx, serverID)
		if IsNotFound(err) {
			return true, "SCP does not have the VM any more", nil
		}
		return false, "SCP still shows the VM as " + orText(s.Status, orText(s.PowerState, "nothing")), err
	}}
}

// power gives an order to start or stop a VM. The VM's record proves it only
// when it said something else before (was: as the caller has just read it).
func (c *Client) power(ctx context.Context, serverID, order string, body interface{}, done func(Server) bool, was []Server) error {
	other := false
	if len(was) > 0 {
		other = !done(was[0])
	} else if s, known := c.Known(serverID, time.Minute); known {
		other = !done(s)
	} else if s, err := c.Server(singly(ctx), serverID); err == nil {
		other = !done(s)
	}
	_, err := c.runShown(ctx, http.MethodPost, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/"+order, body, c.vmShows(serverID, func(s Server) bool {
		yes := done(s)
		other = other || !yes
		return yes && other
	}))
	return err
}

// cardsAre: the VM's cards are as an edit asked for them (cardBody: each on a
// subnet or a switch).
func cardsAre(s Server, want []Card) bool {
	for _, w := range want {
		same := false
		for _, c := range s.Cards {
			on := c.SwitchID == w.SwitchID
			if w.SubnetID != "" { // SCP may leave the VPC out
				on = c.SubnetID == w.SubnetID && (c.VPCID == "" || c.VPCID == w.VPCID)
			}
			same = same || on && c.VIFID == w.VIFID && c.Connected == w.Connected && (w.IP == "" || c.IP == "" || c.IP == w.IP) &&
				(w.MAC == "" || normMAC(c.MAC) == normMAC(w.MAC)) && (w.Model == "" || strings.EqualFold(c.Model, w.Model))
		}
		if !same {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Writes

// Allocate hands a VM to a tenant (POST /janus/20190725/servers/{id}/
// allocation) and returns when SCP's task finished. Seen on SCP 6.12: SCP
// checks the tenant's quota in the VM's pool and fails the task with a
// message naming what is short; on success the VM is in the tenant's
// "Default group", disks, MAC and name are unchanged, and its network card
// is detached (no network, still "connected"): put it on one of the
// tenant's networks with Place.
//
// A VM that stays under SCP's admin project needs no Allocate.
func (c *Client) Allocate(ctx context.Context, serverID, tenantID string) error {
	if serverID == "" || tenantID == "" {
		return errors.New("scp: Allocate needs the VM id and the tenant id")
	}
	// The VM is the tenant's and its cards are detached, as SCP leaves it.
	there := c.vmShows(serverID, func(s Server) bool {
		for _, cd := range s.Cards {
			if cd.SwitchID != "" || cd.VPCID != "" || cd.SubnetID != "" {
				return false
			}
		}
		return s.TenantID == tenantID
	})
	there.still = c.settled()
	_, err := c.runShown(ctx, http.MethodPost, "/janus/20190725/servers/"+url.PathEscape(serverID)+"/allocation", map[string]string{"project_id": tenantID}, there)
	return err
}

// Place puts a VM into a group and its cards onto networks with one edit
// (PUT /janus/20210725/servers/{id}), and returns the finished task's
// description: SCP lists there every change it made, for the caller to log.
// groupID "" keeps the group; no cards keep the network. Either works with
// or without a tenant hand-over (a group of the admin project for a VM that
// stays there).
//
// Call it only after the VM boots from its own disk. Seen on SCP 6.12: the
// task text of an edit that sent only group_id also listed the CD/DVD image
// ejected and the disks' async IO mode set to native, yet HCI's own config
// of that VM still had the ISO afterwards, so the text may describe SCP
// bringing its own record in line rather than a change on HCI. Which one
// it is, is not settled; hence the rule.
func (c *Client) Place(ctx context.Context, serverID, groupID string, cards []Card) (string, error) {
	if serverID == "" {
		return "", errors.New("scp: Place needs the VM id")
	}
	if groupID == "" && len(cards) == 0 {
		return "", errors.New("scp: Place needs a group, cards, or both")
	}
	body := map[string]interface{}{}
	if groupID != "" {
		body["group_id"] = groupID
	}
	if len(cards) > 0 {
		nets := make([]map[string]interface{}, 0, len(cards))
		for i, cd := range cards {
			n, err := cardBody(cd, true)
			if err != nil {
				return "", fmt.Errorf("scp: card %d (%s): %v", i+1, orText(cd.VIFID, "no vif id"), err)
			}
			nets = append(nets, n)
		}
		body["networks"] = nets
	}
	desc, err := c.runShown(ctx, http.MethodPut, "/janus/20210725/servers/"+url.PathEscape(serverID), body, c.vmEdited(serverID, func(s Server) bool {
		return (groupID == "" || s.GroupID == groupID) && cardsAre(s, cards)
	}))
	if Refused(err) {
		c.placeAlone.Store(false) // it was not for the switch that SCP refused them: they may be gone
	}
	return desc, err
}

// SetCardsConnected switches network cards of a VM off the network
// (on=false) or back on it (on=true) by each card's own "connect" setting,
// with the same edit Place sends: every card goes back as SCP returned it
// (network, MAC address, model, address), only "connect" differs, so going
// back is the same setting and nobody has to know where a card was. only
// names the cards to touch by their vif id ("net0"); empty means every
// card. A card that is already as asked is left alone. It returns the cards
// it changed and SCP's own description of the edit (the finished task's
// text, which lists every change SCP made), and reads the VM back: a card
// SCP did not change is an error. With an error it returns the cards that it
// changed, or may have changed when nobody can say.
//
// Seen on SCP 6.12 over HCI 6.12 (2026-12-10, a running VM that was made on
// the HCI side): the card went down inside the guest within seconds, the CD
// images stayed loaded, and HCI's settings of the VM gained aio=native on
// its disk, which SCP writes with any edit of such a VM. That is a change
// beyond the cards, so the text goes to the caller for the record.
//
// For a source VM that is to go off the network at its cutover, and to come
// back when the cutover did not happen. A card that is on no network at all
// cannot be sent back in an edit (cardBody): then nothing is changed and the
// error says so, because an edit that left a card out could take it away.
func (c *Client) SetCardsConnected(ctx context.Context, serverID string, on bool, only []string) ([]Card, string, error) {
	if serverID == "" {
		return nil, "", errors.New("scp: SetCardsConnected needs the VM id")
	}
	s, err := c.Server(ctx, serverID)
	if err != nil {
		return nil, "", err
	}
	pick := map[string]bool{}
	for _, v := range only {
		pick[v] = true
	}
	cards := append([]Card(nil), s.Cards...)
	var changed []Card
	for i := range cards {
		if (len(pick) == 0 || pick[cards[i].VIFID]) && cards[i].Connected != on {
			changed = append(changed, cards[i])
			cards[i].Connected = on
		}
	}
	if len(changed) == 0 {
		return nil, "", nil
	}
	said, err := c.Place(ctx, serverID, "", cards)
	if err != nil && !Unsure(err) {
		return nil, "", err
	}
	for end := time.Now().Add(c.taskUnread()); ; {
		after, rerr := c.Server(ctx, serverID)
		var not []string
		var did []Card
		for _, ch := range changed {
			was := false
			for _, a := range after.Cards {
				was = was || a.VIFID == ch.VIFID && a.Connected != on
			}
			if was {
				not = append(not, ch.VIFID)
			} else {
				did = append(did, ch)
			}
		}
		switch {
		case rerr == nil && len(not) == 0:
			return changed, said, nil
		case err == nil && rerr != nil:
			return changed, said, fmt.Errorf("scp: the edit was taken, but the VM could not be read back to check its cards: %w", rerr)
		case err == nil:
			return did, said, fmt.Errorf("scp: SCP took the edit but left %s as it was", strings.Join(not, ", "))
		case !time.Now().Before(end) || sleep(ctx, c.pollEvery) != nil:
			// Without an answer to the edit the VM's record says whether it was
			// made: it was asked for as long as a task that SCP lost.
			return did, "", err
		}
	}
}

// Where says where a card is connected, in words for a record.
func (cd Card) Where() string {
	name := func(keys ...string) string {
		for _, k := range keys {
			if v, _ := cd.Extra[k].(string); v != "" {
				return v
			}
		}
		return ""
	}
	switch {
	case cd.VPCID != "" || cd.SubnetID != "":
		v, sn := name("vpc_name"), name("subnet_name")
		if v == "" {
			v = cd.VPCID
		}
		if sn == "" {
			sn = cd.SubnetID
		}
		return "VPC " + v + ", subnet " + sn
	case cd.SwitchName != "":
		return "switch " + cd.SwitchName
	case cd.SwitchID != "":
		return "switch " + cd.SwitchID
	}
	return "no network"
}

// cardNetKeys: fields of a card that say its network (or are set from
// Card): not copied from Extra into an edit.
var cardNetKeys = map[string]bool{"vif_id": true, "connect": true, "mac_address": true, "model": true, "vpc_id": true, "subnet_id": true,
	"device_id": true, "name": true, "port_id": true, "network_type": true, "cidr": true, "subnet_gateway_ip": true, "ip_address": true,
	"ip_info": true, "vpc_name": true, "subnet_name": true, "switch_name": true, "network_name": true}

// cardBody is one entry of "networks" in an edit (needMAC: the card's MAC
// must be kept) or a creation (an empty MAC lets SCP choose one).
func cardBody(cd Card, needMAC bool) (map[string]interface{}, error) {
	if cd.VIFID == "" {
		return nil, errors.New("no vif id (net0, net1, ...)")
	}
	if cd.MAC == "" && needMAC {
		return nil, errors.New("no MAC address: send the card's current MAC so the guest keeps its network setup")
	}
	vpc := cd.VPCID != "" || cd.SubnetID != ""
	classic := cd.SwitchID != ""
	switch {
	case vpc && classic:
		return nil, errors.New("both a VPC and a classic switch given: a card goes onto one of them")
	case !vpc && !classic:
		return nil, errors.New("no network: give a VPC and subnet, or a classic switch")
	case vpc && (cd.VPCID == "" || cd.SubnetID == ""):
		return nil, errors.New("a VPC card needs both the VPC and the subnet")
	}
	connect := 0
	if cd.Connected {
		connect = 1
	}
	// What SCP returned for the card goes back unchanged, but for the
	// network's own fields, set below.
	n := map[string]interface{}{}
	for k, v := range cd.Extra {
		if !cardNetKeys[k] {
			n[k] = v
		}
	}
	n["vif_id"], n["connect"] = cd.VIFID, connect
	if cd.MAC != "" {
		n["mac_address"] = cd.MAC
	}
	if cd.Model != "" {
		n["model"] = cd.Model
	}
	if vpc {
		// Run on a real SCP 6.12.
		n["vpc_id"] = cd.VPCID
		n["subnet_id"] = cd.SubnetID
	} else {
		// From the document (§4.11.2.4.4 networks, §4.11.2.5.3 example),
		// not yet tried on a real SCP: the switch id as device_id, its
		// name, and port_id "12345678" ("currently fixed").
		n["device_id"] = cd.SwitchID
		if cd.SwitchName != "" {
			n["name"] = cd.SwitchName
		}
		n["port_id"] = "12345678"
		if cd.PortID != "" {
			// An edge: its VLAN port group, as SCP shows the admin's
			// VMs on an edge (lab SCP 6.12, 2026-12-04).
			n["port_id"] = cd.PortID
		}
	}
	if cd.IP != "" {
		n["ip_info"] = map[string]interface{}{"ip_address": cd.IP}
	}
	return n, nil
}

// Start powers a VM on (POST /janus/20180725/servers/{id}/start). was: the VM's
// record, when the caller has just read it.
func (c *Client) Start(ctx context.Context, serverID string, was ...Server) error {
	if serverID == "" {
		return errors.New("scp: Start needs the VM id")
	}
	err := c.power(ctx, serverID, "start", nil, Server.On, was)
	if !Unsure(err) || ctx.Err() != nil {
		return err
	}
	// The lab, 2026-12-26: SCP 6.12 answers "500, <attribute 'message' ...>" to the start of
	// a VM whose CD drive holds an image that is gone from the storage, each time.
	if s, serr := c.Server(ctx, serverID); serr == nil && s.Off() {
		for _, cd := range s.CDs {
			if cd.ImageID == "" && cd.Location == "" {
				continue
			}
			disc := "an image"
			if f := path.Base(cd.Location); strings.HasSuffix(f, ".iso") {
				disc = "the image " + f
			}
			return fmt.Errorf("%w. The VM is still off, and its CD drive holds %s: SCP does not start a VM when that is gone from the storage. Take it out of the drive in the VM's settings and try again", err, disc)
		}
	}
	return err
}

// Stop shuts a VM down (POST /janus/20180725/servers/{id}/stop); force
// cuts the power instead of asking the guest. was: as for Start.
func (c *Client) Stop(ctx context.Context, serverID string, force bool, was ...Server) error {
	if serverID == "" {
		return errors.New("scp: Stop needs the VM id")
	}
	f := 0
	if force {
		f = 1
	}
	return c.power(ctx, serverID, "stop", map[string]int{"force": f}, Server.Off, was)
}

// ShutDown asks the guest of a VM to shut down and returns when the VM is off.
// When SCP does not say what became of that (Unsure), the guest may be in the
// middle of its shutdown, and nobody may read its disks as those of a VM that
// goes on running. So the VM is watched for up to wait, and asked once more when
// it still runs after a fifth of that. An error that SCP answered with is most
// often a no: it gets a fifth of the time. A no that comes at once is
// platform.NotAsked.
func (c *Client) ShutDown(ctx context.Context, serverID string, wait time.Duration) error {
	began := time.Now()
	err := c.Stop(ctx, serverID, false)
	if !Unsure(err) {
		if err != nil && time.Since(began) < platform.SaysNoWithin {
			return platform.NotAsked{Err: err}
		}
		return err
	}
	if !Unanswered(err) {
		wait /= 5
	}
	c.tr.Event(trace.Warn, "api.scp", fmt.Sprintf("SCP does not say whether it asked the VM to shut down (%v): the VM is watched for up to %s", err, wait), trace.F{"server": serverID})
	for again := false; ; {
		asked := time.Now()
		s, serr := c.Server(ctx, serverID)
		if serr == nil && s.Off() {
			return nil
		}
		gone := time.Since(began)
		if gone >= wait || sleep(ctx, askonce.Pause(c.pollEvery, time.Since(asked))) != nil {
			return err
		}
		if serr == nil && !again && gone >= wait/5 {
			again = true
			if c.Stop(ctx, serverID, false) == nil {
				return nil
			}
		}
	}
}

// CreateGroup makes a VM group for a tenant in a pool (POST /janus/
// 20180725/servers/groups; SCP answers at once). For a VM that stays
// under the admin project, give the admin project's id (AdminTenant).
func (c *Client) CreateGroup(ctx context.Context, tenantID, poolID, name string) (Group, error) {
	if tenantID == "" || poolID == "" || strings.TrimSpace(name) == "" {
		return Group{}, errors.New("scp: CreateGroup needs the tenant (or admin project), the pool and a name")
	}
	var r groupRow
	if err := c.call(ctx, http.MethodPost, "/janus/20180725/servers/groups", nil,
		map[string]string{"name": name, "az_id": poolID, "project_id": tenantID}, &r); err != nil {
		return Group{}, err
	}
	g := r.group()
	if g.ID == "" {
		return Group{}, errors.New("SCP created the group but did not return its id: look it up with Groups")
	}
	if g.TenantID == "" {
		g.TenantID = tenantID
	}
	if g.PoolID == "" {
		g.PoolID = poolID
	}
	return g, nil
}
