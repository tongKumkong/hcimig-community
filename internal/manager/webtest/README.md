# Console tests

Two runners, both plain Node (no packages), both part of `scripts/check.sh`.

## Page tests: `node internal/manager/webtest/run.js`

The console files in a fake DOM (`fakedom.js`) against the demo manager
(`web/demo*.js`): every page, both languages, the sample states, the
actions and their refusals. `WT_ONLY=<part of a test name>` runs some;
`WT_TRACE=1` names each test as it starts.

## Contract run: `node internal/manager/webtest/contract.js`

The real console against the real manager, so the two cannot drift apart.

- Builds the manager's test binary for this machine through `scripts/go.sh`
  (into `build/contract/`) and starts `TestContractServer`
  (`internal/manager/contractserver_test.go`): the manager's own HTTP
  handler on `127.0.0.1`, with the fakes of the Go tests (an SCP, a vCenter
  inventory) and a filled state. Nothing leaves `127.0.0.1`.
- Loads the console files (no demo) in the fake DOM with `fetch` pointed at
  that server, signs in with the admin token, then as a named operator, and
  walks Today, All machines (search, each group, a facet, paging, choose all
  and a bulk action), a machine in several states (copying, in sync, failed,
  done, hand-over failed), Add (connections, tree, batch set-up with the
  picker, the rules' dry run, an SCP pool and tenant), waves, application groups, destinations,
  every settings group, the archive, the audit record and accounts.
- On every page: no script error, no call answered 4xx/5xx that the page
  did not expect, and every field read is present. Each answer is wrapped
  in a Proxy that records reads of missing keys: "console reads X.y of
  <call>, the manager does not send it".
- Then the demo is asked the same calls, and its answers are compared with
  the manager's key by key and type by type.
- Budgets: each page may fetch only so much in all (sign-in 200 KB, Today
  100 KB, a list or wave page 200 KB, a machine 150 KB, Add 600 KB, others
  300 KB; `BUDGETS` in `contract.js`), and no single call above 1 MB except
  an export (report, CSV, backup, diagnostics). Above a budget is a
  mismatch, so the whole state cannot creep back into a page.
- Prints one line per page (machines, time, calls, bytes) and the list of
  mismatches; exit status 1 on any.

Options: `--sizes 20,3000` (machines in the state; default), `--big 20000`
(list pages only at that size; `--big 0` skips), `--no-build` (reuse the
binary), `--verbose` (also fields the manager has but this run had no data
for). `CONTRACT_CALLS=1` prints every call, `CONTRACT_TRACE=1` the bodies
of changes.

Lists next to it:

- `contract-optional.txt`: fields the manager leaves out on purpose; reads
  of these are not reported. Say why on the line above.
- `contract-open.txt`: mismatches on the manager's side, reported and not
  yet closed. Printed as OPEN, they do not fail the run; a line no longer
  seen is noted so it can go.
- `contract-demo-ok.txt` (optional): what the demo may send that the
  manager does not.
