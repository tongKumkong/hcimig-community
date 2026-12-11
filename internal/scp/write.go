package scp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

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
// "task log not found" for a VM edit, 2026-12-05). Whether the task ran is
// not known from the task: a caller that can reads the resource back.
type TaskLostError struct {
	ID  string
	Err error
}

func (e *TaskLostError) Error() string { return fmt.Sprintf("following SCP task %s: %v", e.ID, e.Err) }
func (e *TaskLostError) Unwrap() error { return e.Err }

// Wait polls a task (GET /janus/20180725/tasks/{id}) until it finishes and
// returns its description, which lists what the task did. A failed task is
// a *TaskError carrying SCP's description.
func (c *Client) Wait(ctx context.Context, taskID string) (string, error) {
	if taskID == "" {
		return "", errors.New("scp: no task id given")
	}
	ctx, cancel := context.WithTimeout(ctx, c.taskTimeout)
	defer cancel()
	start := time.Now()
	lastProg := start
	var unreadSince time.Time
	for {
		var t struct {
			Status      str `json:"status"`
			Progress    num `json:"progress"`
			Description str `json:"description"`
			Action      str `json:"action"`
		}
		if err := c.call(ctx, http.MethodGet, "/janus/20180725/tasks/"+url.PathEscape(taskID), nil, nil, &t); err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return "", fmt.Errorf("SCP task %s still running after %s: it may still finish; look it up in SCP's operation log", taskID, c.taskTimeout)
			}
			// SCP answers 5xx for a task it has only just written down
			// (seen on 6.12.0: about 15 s). The task itself goes on, so
			// asking goes on too, for up to taskUnread.
			var se *Error
			if errors.As(err, &se) && se.Status >= 500 && ctx.Err() == nil {
				if unreadSince.IsZero() {
					unreadSince = time.Now()
				}
				if time.Since(unreadSince) < c.taskUnread() {
					if serr := sleep(ctx, c.pollEvery); serr == nil {
						continue
					}
				} else {
					return "", &TaskLostError{ID: taskID, Err: err}
				}
			}
			return "", fmt.Errorf("following SCP task %s: %v", taskID, err)
		}
		unreadSince = time.Time{}
		desc := strings.TrimSpace(string(t.Description))
		f := trace.F{"task": taskID, "status": string(t.Status), "progress": t.Progress.Int(), "action": string(t.Action),
			"scp_message": desc, "dur_ms": time.Since(start).Milliseconds()}
		switch {
		case t.Status == "finish":
			c.tr.Event(trace.Debug, "api.scp", fmt.Sprintf("SCP task %s finished after %s", taskID, time.Since(start).Round(time.Second)), f)
			return desc, nil
		case t.Status == "failure" || t.Progress.Int() == -1:
			c.tr.Event(trace.Warn, "api.scp", fmt.Sprintf("SCP task %s failed after %s: %s", taskID, time.Since(start).Round(time.Second), desc), f)
			return desc, &TaskError{ID: taskID, Action: string(t.Action), Description: desc}
		}
		if time.Since(lastProg) >= trace.ProgressEvery {
			lastProg = time.Now()
			c.tr.Log(trace.Event{Level: trace.Debug, Step: "api.scp", Ph: trace.PhProgress,
				Msg: fmt.Sprintf("SCP task %s at %d%%", taskID, t.Progress.Int()), F: f})
		}
		if err := sleep(ctx, c.pollEvery); err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return "", fmt.Errorf("SCP task %s still running after %s: it may still finish; look it up in SCP's operation log", taskID, c.taskTimeout)
			}
			return "", err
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

// run sends a write that SCP carries out as a task, and waits for it.
func (c *Client) run(ctx context.Context, method, path string, body interface{}) (string, error) {
	var r struct {
		TaskID str `json:"task_id"`
	}
	if err := c.call(ctx, method, path, nil, body, &r); err != nil {
		return "", err
	}
	if r.TaskID == "" {
		return "", nil // done at once
	}
	return c.Wait(ctx, string(r.TaskID))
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
	_, err := c.run(ctx, http.MethodPost, "/janus/20190725/servers/"+url.PathEscape(serverID)+"/allocation", map[string]string{"project_id": tenantID})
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
	return c.run(ctx, http.MethodPut, "/janus/20210725/servers/"+url.PathEscape(serverID), body)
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
// SCP did not change is an error.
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
	if err != nil {
		return nil, "", err
	}
	after, err := c.Server(ctx, serverID)
	if err != nil {
		return changed, said, fmt.Errorf("scp: the edit was taken, but the VM could not be read back to check its cards: %w", err)
	}
	var not []string
	for _, ch := range changed {
		for _, a := range after.Cards {
			if a.VIFID == ch.VIFID && a.Connected != on {
				not = append(not, ch.VIFID)
			}
		}
	}
	if len(not) > 0 {
		return changed, said, fmt.Errorf("scp: SCP took the edit but left %s as it was", strings.Join(not, ", "))
	}
	return changed, said, nil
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

// Start powers a VM on (POST /janus/20180725/servers/{id}/start).
func (c *Client) Start(ctx context.Context, serverID string) error {
	if serverID == "" {
		return errors.New("scp: Start needs the VM id")
	}
	_, err := c.run(ctx, http.MethodPost, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/start", nil)
	return err
}

// Stop shuts a VM down (POST /janus/20180725/servers/{id}/stop); force
// cuts the power instead of asking the guest.
func (c *Client) Stop(ctx context.Context, serverID string, force bool) error {
	if serverID == "" {
		return errors.New("scp: Stop needs the VM id")
	}
	f := 0
	if force {
		f = 1
	}
	_, err := c.run(ctx, http.MethodPost, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/stop", map[string]int{"force": f})
	return err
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
