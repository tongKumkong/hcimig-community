package manager

import (
	"net/http"
)

// GET /api/capabilities: the release and the endpoint families this
// manager has, so a console or the CLI can tell once that a manager is
// older (it answers 404 here, or lacks a feature) instead of failing call
// by call. Cheap: no lock, no state.

// apiFeatures: one name per family or change of shape (docs/api.md,
// "GET /api/capabilities"). Names are only ever added.
var apiFeatures = []string{
	"accounts",                  // named sign-ins, roles, scopes
	"archive",                   // /api/archive
	"backup",                    // /api/backup, /api/restore
	"batch",                     // POST /api/jobs/batch
	"batch.selects",             // several scopes in one batch / resolve
	"capabilities",              // this call
	"connections.server-name",   // server_name on a connection
	"connections.tree",          // /api/connections/{name}/tree
	"connections.tree.folder",   // ?by=folder
	"connections.vms",           // /api/connections/{name}/vms
	"connections.encrypted",     // POST /api/connections/{name}/encrypted-only; encrypted_only on a Nutanix or SCP connection; disk_data_encrypted in the report's CSV
	"hooks",                     // /api/hooks: cutover hooks; job.hook_hold, act boot without-hook
	"jobs.target",               // PUT /api/jobs/{id}/target, act set-target
	"jobs.settings",             // POST /api/jobs/{id}/settings, act settings: settings after the set-up
	"jobs.plain-disks",          // machine.plain on a source; raid_as_is on POST /api/jobs; plain_disks, plain_changes on a job
	"jobs.time-zone",            // X-Hcimig-TZ for job names
	"waves.follow",              // wave_gave on a job; a changed wave reaches its machines (applied); own in GET /api/waves/{name}
	"waves.rename",              // POST /api/waves/{name}/rename
	"machines",                  // GET /api/machines
	"machines.act",              // POST /api/machines/act
	"machines.act.operations",   // handover as an operation, GET /api/machines/act/{id}
	"machines.apply-rules",      // act apply-rules; rule in rows, as a filter and a facet
	"machines.to-decide",        // to_decide in rows, as a filter and a facet, and in a wave's counts
	"machines.plan",             // plan in rows, as a filter and a facet; plans in the summary; plan_held/plan_waiting/plan_missed in a wave's counts
	"jobs.plan-needs",           // plan_needs on a job, silent and copying in cutover.soon and cutover.moved: a planned cutover whose source or new VM does not report in, or whose copy runs beyond its time
	"options.ceilings",          // ceilings in GET /api/options: value, default, max, set
	"options.source-free",       // source_free_pct / source_free_gib in /api/options; retry_why "space" and failed_step source.space on a job
	"jobs.source-held",          // retry_why "held" and failed_step source.held on a job; cause.wait.space / cause.wait.held in the words of a cause
	"jobs.source-gone",          // retry_why "gone" and failed_step source.gone on a job; cause.wait.gone in the words of a cause
	"jobs.stood",                // how long a copy stopped its running VMware VM: stood on a pass, daily on a job that is copied once a day since a long stop
	"jobs.one-moment",           // one_moment on a job, moment on a pass, moment_hold in cutover-check, retry_why "record", failed_step source.moment
	"jobs.source-silent",        // retry_why "silent" and failed_step source.silent on a job (retry_max absent: not given up); cause.wait.silent in the words of a cause; progress.phase "opening" with progress.opening
	"jobs.source-moved",         // retry_why "moved" and failed_step source.moved on a job; cause.wait.moved in the words of a cause
	"jobs.addresses",            // POST /api/jobs/{id}/addresses, addresses on a job, new_addrs and other_net; addresses in cutover-check
	"jobs.new-vm-address",       // new_vm_back and new_vm_addr on a job, cause vm-new-address, action claim-take
	"jobs.source-elsewhere",     // source_elsewhere on a job, cause source-elsewhere, action source-take; hardware_uuid on a node
	"jobs.source-away",          // retry_why "away" and failed_step source.away on a job; cause.wait.away in the words of a cause
	"jobs.attached",             // what hangs on a source and does not come along, and what its licence is bound to: attached, see_to and keep_mac_for on a job, attached of a machine row, a wave and a group
	"jobs.hardware-id",          // keep_uuid in POST /api/jobs, a batch's setup and act settings; keep_uuid, uuid_left, keep_uuid_for and gets_uuid on a job, the last two in cutover-check, bound_to_id on a source
	"jobs.disk-serials",         // vm.disk_serials: with keep_uuid the disks get the serial numbers of the source's disks, on HCI
	"jobs.stand-in",             // who takes over from a source while it is off: stand_ins on a source's machine and on a job, with, addrs, shared_disks and takes_over of a role in cutover-check, taken and by in the addrs of source_hold
	"jobs.pair-wait",            // machines that stand in for each other are cut over one after the other: cutover_waits_for on a job and a row, pair in cutover-check, setting pair_wait, same_node on a job; at_once, parts and later of an application group, pairs in the answer of a wave's plan-cutover
	"jobs.restart-wait",         // restart_wait_since and shutdown_needs on a source's machine and in cutover-check; restart_waits and shutdown_needs of a wave and a group
	"jobs.other-start",          // other_start on a job, a wave and a group: the new VM starts with BIOS and its system with UEFI, or the other way round; firmware in hardware of a node
	"jobs.same-name",            // same_name on a job, a wave and a group: another machine that comes into the same network has its computer name; name in new_look; macs and migrated of a source in GET /api/nodes
	"jobs.source-shutting",      // source_shutting and source_power_cut on a job, action cut-power
	"jobs.old-off",              // the old machine after its cutover: old_vm and old_now on a job, old and old_off in rows, old as a filter and a facet, found in source_unsure, action old-off (act too), old_on in a wave's counts
	"jobs.off-stays-off",        // a source that is switched off: off_stays_off in POST /api/jobs and in a batch's setup, off on a node, in the dry run and in a list's preview, source_off and source_found_off on a job, check state "off", left_off in rows, as a filter and a facet, leave_off in a wave's counts, left_off of a batch and of the report's open points
	"jobs.address-ahead",        // addr_ahead on a job, taken on its addresses, address_taken in cutover-check, on a machine's row and in a wave's counts, action accept-address
	"jobs.stay-behind",          // stay_behind on a source's machine and on a job, stay_hold in cutover-check, action accept-stay-behind
	"jobs.empty-disks",          // empty_disks in POST /api/jobs, in act settings and on a job; empty_needed and disks_to_come on a job, empty_hold in cutover-check; holds and not_empty on a source's disks; new_empty in the hand-off
	"jobs.host-clock",           // host_clock on a job, failed_step source.clock, cause.held.clock in the words of a cause, action accept-clock (act too)
	"jobs.mark-checked",         // action mark-checked (act too); check.person and check.heard_at on a job
	"jobs.scheduled",            // scheduled on a source's machine and in cutover-check, due and own_times there and in cutover-time, take in cutover-time
	"jobs.start-from-copy",      // action start-from-copy (act too); last_copy and from_copy on a job, from_copy on a pass
	"report.xlsx",               // GET migration-report?format=xlsx
	"report.plan",               // GET migration-report?format=plan
	"report.marks",              // GET migration-report/open, POST migration-report/marks; marks on a job, check.settled
	"manager.new-vm-key",        // new_vm_key in GET /api/manager (generation and dates, never the key)
	"accounts.second-factor",    // a code from an app at sign-in: otp, /api/me/second-factor, second_factor_required
	"accounts.sessions",         // sessions in GET /api/accounts; POST /api/accounts/{name}/signout
	"collector.where",           // address and remote in a connection's collector
	"scp.route-policy-image",    // policies per datastore and images in an SCP route; storage_policy and image saved
	"machines.no-tools",         // vm.no_tools: the platform's tools image is not in the new VM
	"act.remove-with-vm",        // POST /api/machines/act remove with arg "with-vm": an operation
	"times",                     // /api/times: how fast copies go and when, for everything, a source, a destination or a wave; times and first_copy_at of a machine; speed_now and queue_until on a job and a row
	"nodes.far",                 // far and round_ms on a node, free on its disks: what a first copy from another site sends, and how fast
	"nodes.set-back",            // set_back on a node and cause source-set-back; record_lost.stray on a job
	"nodes.put-back",            // POST /api/connections/{hci}/detach between two copies; status src-put-back and cause source-put-back
	"nodes.signed-in",           // signed_in on the node of an agent inside a Windows: people, active_at
	"nodes.open-files",          // open_files on it: what others have open in its shared folders: files, computers
	"jobs.versions",             // versions on a job: the earlier states of its files that a Windows keeps for its users, and that stay on the source
	"nodes.forget-stops-reader", // DELETE /api/nodes/{id} stops the reader of a VM read through its platform
	"enroll.hyperv-hosts",       // hyperv_hosts in GET /api/enroll; hyperv_cluster, and uses and max_uses in hyperv_code, in its answer
	"destinations.rename",       // POST /api/destinations/{name}/rename
	"destinations.copy-network", // copy_network, copy_range, copy_gateway of an HCI destination; copy_net, vm.copy_mac, vm.copy_note on a job
	"settings.copy-priority",    // action "settings" takes copy_priority (low, normal)
	"settings.net-shut",         // action "settings" takes net_shut (auto, on, off); net_shut on a job
	"settings.virtio",           // action "settings" takes virtio (the disk type after the cutover)
	"scp.deep-check",            // POST /api/destinations/{scp destination}/check {"deep": true} makes and deletes a test VM through SCP
	"machines.half-made",        // job.half_made_vm; action remove-half-made (arg "" or "gone"); provision is refused while one is on record
	"machines.usb-disks",        // usb_disks on a source's machine and on a receiver's node: copied, or written to, only when somebody names them; usb and shares in disks_left_out
	"machines.pipeline",         // interval, step, next_sync, queue_* in rows; queued / paused filters
	"manager.network",           // /api/manager/network
	"manager.address",           // /api/manager/address; "moved" there and in /api/wan; the causes manager-moved, sites-offline
	"notifications",             // /api/notifications: who is told when hcimig needs a person
	"notifications.line",        // a destination of the kind line, and its month
	"notifications.start",       // category cutover-start: before a planned cutover, when it starts or waits, and when its time is changed; events and zone of a destination
	"after-check",               // job.check (the check after the cutover), job.back and the action go-back, a wave's hold (release-hold), checks in /api/summary
	"after-check.users",         // used_by on a source, users on a job, the row users in its check, GET /api/jobs/<id>/used-by
	"after-check.calls",         // calls on a source and on a job, the rows calls and old-works in its check, GET /api/jobs/<id>/calls; new-address, new-site and works-with among the roles of cutover-check
	"after-check.desk",          // desk on a job, the row desk in its check; desk on a source's by_hand
	"after-check.firewall",      // new_look.firewall on a job: ports that the new Windows keeps closed in a network that it takes for a public one
	"after-check.activation",    // activation on a job, the row activation in its check; the kind activation in the hosts of a licence service
	"after-check.kernels",       // kernels_left on a job, the row kernels in its check; the event ramdisks of /api/tools-report
	"after-check.added-disk",    // disks_added in cutover-check, the row added-disk in a job's check
	"after-check.clock",         // new_clock on a job, the row clock in its check, the notices clock-destination and clock-manager in /api/summary
	"after-check.services",      // services of the source on its new VM: new_services on a job, the row own-services in its check, start_by_hand in cutover-check and as a setting, services in the event look of /api/tools-report
	"after-check.drives",        // the drives of the source on its new VM: new_drives on a job, the row disks and waits_drives in its check, drives in the event look of /api/tools-report
	"after-check.web-sites",     // web_sites on a source's machine, web_look on a job, the row websites and waits_web in its check
	"after-check.udp",           // listens_udp on a source's machine, serves_udp on a job, the row serves and waits_udp in its check; the event look of /api/tools-report
	"after-check.see-why",       // no_start on a job and the actions see-why and see-why-end: hcimig reads the disks of a new VM that does not start
	"mappings",                  // /api/mappings
	"mappings.resolve",          // POST /api/mappings/resolve
	"mappings.resolve.networks", // networks per card in the dry run
	"mappings.networks",         // POST /api/mappings/networks; carries on an origin, a card and a network of SCP
	"mappings.scp-ids",          // SCP rule targets stored by id, *_name echoed, scp required with several
	"scp",                       // SCP as a destination (H)
	"scp.tenants.quota",         // quota left per pool in the tenant list
	"state.slim",                // /api/state?slim=1
	"state.lean",                // /api/state?jobs=0, ?ids=a,b; GET /api/jobs/{id} with failed_step, adapting, cutover_forecast
	"state.scoped",              // /api/state?jobs=0 for a named account, held to its scope; GET /api/nodes?free=1 and /api/nodes/{id} for an operator
	"audit",                     // GET /api/audit
	"audit.filters",             // actor, action_prefix, since, until, before; next_before
	"accounts.cookie",           // the account sign-in sets a cookie too
	"me.abilities",              // /api/me accounts + abilities; /api/auth accounts
	"connections.licence-ends",  // licence_ends on a vSphere connection and on a job, licences in /api/summary: the day on which a licence of the platform ends
	"me.works-on",               // works_on in /api/me: the source with a migration that the request comes from
	"act.target-object",         // set-target arg as an object
	"act.stop",                  // POST /api/machines/act takes stop; cutover_waits and cutover_ordered on a job and a row; took_back, plan_stays and said in the answer to stop
	"connections.inventory.own", // operators read vms / tree of connections in scope or their own
	"summary",                   // GET /api/summary
	"waves",                     // /api/waves
	"plans",                     // /api/plans: a list of machines imported, assessed, matched and applied
	"app-groups",                // /api/app-groups: application groups and their cutover (app_group, app_tier, group_wait, group_plan on a job)
	"cutover-finish",            // finish on a wave and an app group, and in cutover-time of both (only_ready for a wave): when their cutovers are finished, against the end of the window
	"cutover-time",              // GET /api/jobs/<id>/cutover-time, also of a wave and an app group: in which hours least changes, whether a time is among the busiest
	"app-groups.go-back",        // POST /api/app-groups/<group>/go-back: the whole group back to its sources after its cutover (go_back, bring_back of the group; phases going-back, went-back)
	"app-groups.together",       // GET /api/app-groups/<group>/together and /api/waves/<wave>/together: machines that are connected to those in it
}

// apiLevel goes up by one with each round of changes to the contract.
const apiLevel = 5

func (m *Manager) hCapabilities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	// "version" is "release" again: the console reads that name.
	writeJSON(w, 200, map[string]interface{}{"release": m.cfg.Version, "version": m.cfg.Version, "api": apiLevel, "features": apiFeatures})
}
