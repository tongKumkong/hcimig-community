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
	"machines.plan",             // plan in rows, as a filter and a facet; plans in the summary; plan_held/plan_waiting/plan_missed in a wave's counts
	"options.ceilings",          // ceilings in GET /api/options: value, default, max, set
	"options.source-free",       // source_free_pct / source_free_gib in /api/options; retry_why "space" and failed_step source.space on a job
	"jobs.source-held",          // retry_why "held" and failed_step source.held on a job; cause.wait.space / cause.wait.held in the words of a cause
	"jobs.source-gone",          // retry_why "gone" and failed_step source.gone on a job; cause.wait.gone in the words of a cause
	"jobs.one-moment",           // one_moment on a job, moment on a pass, moment_hold in cutover-check, retry_why "record", failed_step source.moment
	"jobs.source-silent",        // retry_why "silent" and failed_step source.silent on a job (retry_max absent: not given up); cause.wait.silent in the words of a cause; progress.phase "opening" with progress.opening
	"jobs.source-moved",         // retry_why "moved" and failed_step source.moved on a job; cause.wait.moved in the words of a cause
	"jobs.new-vm-address",       // new_vm_back and new_vm_addr on a job, cause vm-new-address, action claim-take
	"jobs.source-away",          // retry_why "away" and failed_step source.away on a job; cause.wait.away in the words of a cause
	"jobs.stay-behind",          // stay_behind on a source's machine and on a job, stay_hold in cutover-check, action accept-stay-behind
	"jobs.host-clock",           // host_clock on a job, failed_step source.clock, cause.held.clock in the words of a cause, action accept-clock (act too)
	"manager.new-vm-key",        // new_vm_key in GET /api/manager (generation and dates, never the key)
	"accounts.sessions",         // sessions in GET /api/accounts; POST /api/accounts/{name}/signout
	"collector.where",           // address and remote in a connection's collector
	"scp.route-policy-image",    // policies per datastore and images in an SCP route; storage_policy and image saved
	"machines.no-tools",         // vm.no_tools: the platform's tools image is not in the new VM
	"act.remove-with-vm",        // POST /api/machines/act remove with arg "with-vm": an operation
	"nodes.set-back",            // set_back on a node and cause source-set-back; record_lost.stray on a job
	"nodes.signed-in",           // signed_in on the node of an agent inside a Windows: people, active_at
	"nodes.forget-stops-reader", // DELETE /api/nodes/{id} stops the reader of a VM read through its platform
	"enroll.hyperv-hosts",       // hyperv_hosts in GET /api/enroll; hyperv_cluster, and uses and max_uses in hyperv_code, in its answer
	"destinations.rename",       // POST /api/destinations/{name}/rename
	"settings.copy-priority",    // action "settings" takes copy_priority (low, normal)
	"settings.net-shut",         // action "settings" takes net_shut (auto, on, off); net_shut on a job
	"settings.virtio",           // action "settings" takes virtio (the disk type after the cutover)
	"scp.deep-check",            // POST /api/destinations/{scp destination}/check {"deep": true} makes and deletes a test VM through SCP
	"machines.half-made",        // job.half_made_vm; action remove-half-made (arg "" or "gone"); provision is refused while one is on record
	"machines.pipeline",         // interval, step, next_sync, queue_* in rows; queued / paused filters
	"manager.network",           // /api/manager/network
	"notifications",             // /api/notifications: who is told when hcimig needs a person
	"after-check",               // job.check (the check after the cutover), job.back and the action go-back, a wave's hold (release-hold), checks in /api/summary
	"mappings",                  // /api/mappings
	"mappings.resolve",          // POST /api/mappings/resolve
	"mappings.resolve.networks", // networks per card in the dry run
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
	"act.target-object",         // set-target arg as an object
	"act.stop",                  // POST /api/machines/act takes stop; cutover_waits and cutover_ordered on a job and a row; took_back, plan_stays and said in the answer to stop
	"connections.inventory.own", // operators read vms / tree of connections in scope or their own
	"summary",                   // GET /api/summary
	"waves",                     // /api/waves
	"plans",                     // /api/plans: a list of machines imported, assessed, matched and applied
	"app-groups",                // /api/app-groups: application groups and their cutover (app_group, app_tier, group_wait on a job)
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
