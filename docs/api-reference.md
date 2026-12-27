# hcimig manager API: reference

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

This is the second part of the API document. Start with [api.md](api.md): the address, the token, the first
calls, recipes for what people do most, and one table of every call. This file has every call in the same
shape, then the [objects](#objects) the calls return and the [behaviour worth knowing](#behaviour-worth-knowing).

## Reference

Every call, grouped by what you work with. Each entry has the same shape: what the call does and who may call it, its parameters, an example request and a trimmed answer, the status codes with the error a caller sees, and notes. The fields of the objects most calls return are described once, under [Objects](#objects).

- [Manager and sign-in](#manager-and-sign-in)
- [Accounts](#accounts)
- [Connections](#connections)
- [Destinations](#destinations)
- [Sources and nodes](#sources-and-nodes)
- [Machines and state](#machines-and-state)
- [Jobs](#jobs)
- [Job actions](#job-actions)
- [Actions on many machines](#actions-on-many-machines)
- [Batches](#batches)
- [Mappings](#mappings)
- [Waves](#waves)
- [Application groups](#application-groups)
- [Plans from a list](#plans-from-a-list)
- [SCP](#scp)
- [Hooks](#hooks)
- [Notifications](#notifications)
- [Reports](#reports)
- [Audit](#audit)
- [Housekeeping](#housekeeping)
- [Other sites](#other-sites)
- [Calls hcimig's own programs use](#calls-hcimigs-own-programs-use)

## Manager and sign-in

How a caller signs in, what the manager says about itself, and the manager machine's own certificate
and network. Scripts and `hcimig ctl` use the admin token or a named account's token as
`Authorization: Bearer`; the console password and its cookie are for browsers.

### GET /api/auth

Tells the console's sign-in page what to show: whether a password exists, whether the first set-up is
still open, whether named accounts exist. Only the console uses it; scripts use a token. No sign-in.
It never carries the setup code.

No parameters.

```sh
curl -sk "$M/api/auth"
```
```json
{"accounts": false, "min_length": 10, "password_set": true, "persistent": true, "setup": false, "signed_in": false}
```

| Field | Meaning |
|---|---|
| `password_set` | the console password is set |
| `setup` | the first set-up is open (no password yet): [POST /api/setup](#post-apisetup) |
| `persistent` | the manager keeps its data on disk (false: data in memory only) |
| `signed_in` | this request already carries a valid sign-in (cookie or token) |
| `min_length` | the shortest console password, in characters (10) |
| `accounts` | named accounts exist: the sign-in page shows a name field only then |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

### POST /api/setup

The first set-up of the console in a browser: the 8-digit setup code (shown only on the manager's own
screen or the terminal that started it) and the console password. Only for that first set-up; scripts
use the admin token and never need it. No sign-in.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `code` | body | string | | the setup code; spaces and dashes are ignored (`"1122 5283"`) |
| `password` | body | string | | the new console password, 10 to 1024 characters, no other rule |

```sh
curl -sk -H 'X-Hcimig: 1' -X POST "$M/api/setup" -d '{"code":"1122 5283","password":"a long console password"}'
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the password is set; the answer sets the console cookie `hcimig_admin` | |
| 400 | password too short (`"code": "weak"`) | `the password needs at least 10 characters` |
| 400 | password over 1024 bytes (`"code": "weak"`) | `the password is too long` |
| 401 | wrong code (`"code": "wrong_code"`) | `wrong setup code` |
| 405 | not POST | `this call takes POST only` |
| 409 | a password exists (`"code": "already_set"`) | `this manager already has a password: sign in with it` |
| 429 | too many wrong codes from this address | `too many failed attempts from this address; try again in 2 s` |

Notes: wrong codes slow the address down as in [Sign-in, sessions and lock-out](#sign-in-sessions-and-lock-out)
(their own count, apart from passwords). After 20 wrong codes from any address the code is replaced
by a new one, shown again only on the manager's own screen. A forgotten password is reset only on the
manager machine (`hcimig manager --reset-password` or key 8 of its boot console), which opens the
set-up again with a new code. Audit `console.setup` (actor `admin` when it is done, `anonymous` for a
wrong code; never the password or the code).

### POST /api/login

Signs in. Three forms, chosen by the body:

- `{"name", "password"}`: a named account. Answers a **token** for `Authorization: Bearer` and sets the
  cookie `hcimig_account` (the same session). This is the form for scripts that act as a person.
- `{"password"}`: the console password (break-glass); sets the cookie `hcimig_admin`. For browsers.
- `{"token"}`: the admin token; sets the cookie `hcimig_admin`. For browsers that have only the token.

No sign-in.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | body | string | | a named account (spaces around it are dropped); when given, `password` is that account's |
| `password` | body | string | | the account's password, or without `name` the console password |
| `token` | body | string | | the admin token (used only when `name` is empty) |
| `otp` | body | string | | where the sign-in has a second factor: the code of the authenticator app, or a recovery code. Blanks and dashes do not count |

```sh
curl -sk -H 'X-Hcimig: 1' -X POST "$M/api/login" -d '{"name":"operator1","password":"operator1 password"}'
```
```json
{"token": "1a7c9c6b9ed1…", "expires": "2026-12-12T03:18:14Z",
 "account": {"name": "operator1", "role": "operator", "disabled": false, "created": "2026-12-11T15:18:14Z", "created_by": "admin",
             "scope": {"connections": ["vc-a"], "destinations": ["hci-a"], "tenants": [], "waves": ["wave-1"], "add_sources": true}}}
```

With the console password or the admin token the answer is `{"ok": true}` and the cookie.
`"second_factor_setup": true` beside it: this manager asks for a second factor and the sign-in has none
yet. It can call only [POST /api/me/second-factor](#post-apimesecond-factor), `GET /api/me`,
`GET /api/capabilities` and `POST /api/logout` before it has one (anything else: `403` with
`"code": "second_factor_setup"`).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | signed in | |
| 401 | named account: wrong name, wrong password, or the account is disabled (one answer for all three) | `wrong name or password` |
| 401 | console password wrong | `wrong password` |
| 401 | admin token wrong | `wrong admin token` |
| 401 | the password is right and the sign-in has a second factor, but there is no `otp` (`"code": "second_factor"`; not counted as a failure) | `this sign-in has a second factor: send the code of the authenticator app, or a recovery code, as otp as well` |
| 401 | `otp` wrong or used before (`"code": "second_factor_wrong"`) | `this code is not right. The app shows a new one every 30 seconds, and a code that was used counts no more` |
| 401 | `otp` right for another time within the hour (`"code": "second_factor_clock"`, `clock`: the manager's time) | `this code is right for another time. The manager's clock shows 2026-12-26T12:16:11Z: set its clock or that of the phone right, or use a recovery code` |
| 401 | the manager's `second-factor.key` is missing (`"code": "second_factor_key"`); recovery codes work | `the codes of the app cannot be checked: the manager's file second-factor.key is missing or another one. Use a recovery code, or have the second factor turned off` |
| 405 | not POST | `this call takes POST only` |
| 409 | `{"password"}` while no console password is set (`"code": "setup"`) | `this manager has no password yet: set it up with the setup code` |
| 429 | too many failures from this address (`Retry-After` header in seconds) | `too many failed attempts from this address; try again in 2 s` |
| 429 | too many wrong `otp` for this sign-in (`Retry-After`) | `too many wrong codes for this sign-in: try again in 2 s` |

Notes: `token` is 80 hex characters; `expires` is 12 hours after the sign-in and does not move, and
the session also ends after 2 hours unused (see
[Sign-in, sessions and lock-out](#sign-in-sessions-and-lock-out)). `account` is the
[account](#the-account-object) without `sessions`. Every attempt is in the audit record: `account.login`
for a name, `console.login` for the password or the admin token. Capability `accounts.cookie`: the
account sign-in also sets the cookie.

### POST /api/logout

Ends the caller's session: the console cookie session and the named account's session of the token or
cookie sent, and clears both cookies. Any signed-in account.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/logout"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done (also when there was no session to end) | |
| 405 | not POST | `this call takes POST only` |

Notes: the token is refused from then on (`401`). With the admin token nothing ends: the admin token
does not expire. It is replaced with `POST /api/manager {"rotate_admin_token": true}`
([POST /api/manager](#post-apimanager)).

### POST /api/password

Changes the console password (the break-glass sign-in). Every other console session is signed out;
the caller's own console session stays. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `current` | body | string | | the console password now |
| `new` | body | string | | the new one, 10 to 1024 characters |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/password" \
  -d '{"current":"a long console password","new":"another long password"}'
```
```json
{"ok": true, "signed_out": 4}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | changed; `signed_out`: console sessions ended | |
| 400 | wrong `current` (`"code": "wrong_current"`) | `the current password is not right` |
| 400 | `new` too short or too long (`"code": "weak"`) | `the password needs at least 10 characters` |
| 405 | not POST | `this call takes POST only` |
| 409 | no console password yet (`"code": "setup"`) | `this manager has no password yet: set it up with the setup code` |
| 429 | too many failures from this address | `too many failed attempts from this address; try again in 2 s` |

Notes: a wrong `current` counts as a failed sign-in of the address. Named accounts change their own
password with [POST /api/me/password](#post-apimepassword). Named sessions and the admin token are not
touched.

### GET /api/tls

The console's own certificate ("Secure address"): whether one is installed, its names, dates and
fingerprint, and the fingerprint of the built-in certificate. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/tls"
```
```json
{"custom": true, "names": ["mgr.example.com"], "subject": "CN=mgr.example.com,O=Example", "issuer": "CN=mgr.example.com,O=Example",
 "not_before": "2026-12-11T14:18:14Z", "not_after": "2027-12-11T15:18:14Z", "days_left": 364, "expired": false, "self_signed": true,
 "fingerprint": "e6b1a2412ed8…", "builtin_fingerprint": "9c41d07f3a…"}
```

Without one installed: `{"custom": false, "builtin_fingerprint": "9c41d07f3a…"}`. Fingerprints are the
SHA-256 of the certificate, in hex.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET, POST or DELETE | `this call takes GET, POST or DELETE only` |

### POST /api/tls

Installs a certificate of the organisation for the console. It is checked first and used at once,
without a restart. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `cert` | body | string | | the certificate (and its chain) as PEM text |
| `key` | body | string | | its private key as PEM text, without a passphrase |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/tls" \
  -d "{\"cert\": $(jq -Rs . < mgr.crt), \"key\": $(jq -Rs . < mgr.key)}"
```
```json
{"custom": true, "names": ["mgr.example.com"], "not_after": "2027-12-11T15:18:14Z", "days_left": 364, "expired": false,
 "fingerprint": "e6b1a2412ed8…", "builtin_fingerprint": "9c41d07f3a…", …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | installed; the answer is as [GET /api/tls](#get-apitls) | |
| 400 | the body is not JSON | `send the certificate and the private key as PEM text` |
| 400 | not PEM | `the certificate is not in PEM form (it starts with -----BEGIN CERTIFICATE-----)` |
| 400 | key not PEM | `the private key is not in PEM form (it starts with -----BEGIN ... PRIVATE KEY-----); an encrypted key must be decrypted first` |
| 400 | key with a passphrase | `the private key is protected with a passphrase; export it without one` |
| 400 | key of another certificate | `the private key does not belong to this certificate` |
| 400 | dates | `the certificate is not valid yet (from 2027-01-01 00:00 UTC)`, `the certificate expired on 2026-01-01` |
| 400 | no Subject Alternative Name | `the certificate names no address (no Subject Alternative Name): browsers would refuse it` |
| 500 | the files cannot be written | the system's message |

Notes: the body is at most 256 KiB. The certificate is served to clients that offer ALPN (browsers,
and curl); hcimig's own programs (agents, new VMs, collectors, Hyper-V hosts, `hcimig ctl`) keep
getting the built-in certificate they pinned. A script that pins with curl should pin both
(`builtin_fingerprint` and `fingerprint`). The public listener and the relay port always use the
built-in certificate.

### DELETE /api/tls

Removes the installed certificate: the built-in one is served again. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/tls"
```
```json
{"custom": false, "builtin_fingerprint": "9c41d07f3a…"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done (also when none was installed) | |

### GET /api/me

Who the caller is and what it may do: the answer a console or script reads once to know which calls
make sense. Any signed-in account.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/me"
```
```json
{"actor": "operator1", "role": "operator", "break_glass": false, "accounts": true,
 "scope": {"connections": ["vc-a"], "destinations": ["hci-a"], "tenants": [], "waves": ["wave-1"], "add_sources": true},
 "abilities": ["view", "password.own", "jobs.create", "jobs.act", "jobs.target", "batch", "resolve", "plans", "waves.act", "sources.add"]}
```

With the admin token or the console password: `{"actor": "admin", "role": "admin", "break_glass": true,
"accounts": false, "abilities": [every name below]}` and no `scope`.

| Field | Meaning |
|---|---|
| `actor` | the name in the audit record: the account's name, `admin` for the break-glass sign-in |
| `role` | `admin`, `operator` or `read-only` |
| `break_glass` | the admin token or the console password |
| `accounts` | named accounts exist on this manager |
| `scope` | the account's scope (see [the account object](#the-account-object)); not for break-glass |
| `abilities` | what the caller may do, by name (below). Names are only added |
| `second_factor` | that of the caller's own sign-in: `on`, `since`, `recovery_left` (recovery codes not used yet), `required` (this manager asks for one), `setup` (the sign-in can do nothing else before it has one). For the admin token: that of the console password |
| `works_on` | the machine with a migration that this request comes from, when its cutover is still ahead: `job`, `name`, `group`, `wave`, `after` (what the cutover does to it: `keep`, `disconnect`, `shutdown`). Known by the address: absent where that is not one machine's own (a proxy, a site's address translation) |

| Ability | Who has it | What it allows |
|---|---|---|
| `view` | everyone | read the lists in scope |
| `password.own` | everyone | [POST /api/me/password](#post-apimepassword) (break-glass: [POST /api/password](#post-apipassword)) |
| `jobs.create`, `jobs.act`, `jobs.target`, `batch`, `resolve`, `plans` | operator, admin | add machines, act on them, change their target, batches, the mapping dry run, lists of machines |
| `waves.act` | operator with waves in its scope, admin | the actions of its waves |
| `sources.add` | operator with `add_sources`, admin | add its own source connections |
| `jobs.takeover`, `mappings.edit`, `destinations.edit`, `connections.edit`, `scp.edit`, `settings`, `network`, `accounts`, `audit`, `archive`, `backup`, `restore` | admin | the admin-only calls |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: capability `me.abilities` announces `accounts` and `abilities`, `me.works-on` announces `works_on`,
`accounts.second-factor` announces `second_factor`.

### POST /api/me/password

A named account changes its own password. Its other sessions end; the session of this call stays. Any
signed-in named account.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `current` | body | string | | the password now |
| `new` | body | string | | the new password, at least 12 characters |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/me/password" \
  -d '{"current":"operator1 password","new":"operator1 new password"}'
```
```json
{"ok": true, "signed_out": 0}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | changed; `signed_out`: the account's other sessions ended | |
| 400 | the admin token or the console password | `the break-glass sign-in changes its password with POST /api/password` |
| 400 | wrong `current` (`"code": "wrong_current"`) | `the current password is not right` |
| 400 | `new` too short (`"code": "weak"`) | `a password of at least 12 characters` |
| 405 | not POST | `this call takes POST only` |
| 429 | too many failures from this address | `too many failed attempts from this address; try again in 2 s` |

Notes: a wrong `current` counts as a failed sign-in of the address.

### POST /api/me/second-factor

Sets up, renews or turns off the second factor of the caller's own sign-in: a named account, or for
break-glass the console password. In two calls: the first gives the key for the authenticator app, the
second shows that the app has it and turns the second factor on. Any signed-in account.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `current` | body | string | | the password now. Not needed where the sign-in said `second_factor_setup` |
| `otp` | body | string | | with `current`: a code of the second factor that is on now (needed to renew it or to turn it off). Alone: the first code of the new key, which turns it on |
| `off` | body | bool | false | turn it off |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/me/second-factor" \
  -d '{"current":"operator1 password"}'
```
```json
{"key": "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP", "valid_s": 900,
 "uri": "otpauth://totp/hcimig:operator1@192.0.2.10?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=hcimig",
 "qr": ["11111110…", "10000010…"]}
```

`qr` is `uri` as a QR code, a string for each row, `1` for a dark square (leave four light ones around
it). Nothing changes before the second call:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/me/second-factor" -d '{"otp":"287082"}'
```
```json
{"on": true, "signed_out": 1, "recovery": ["k7mq-4xnp-w2hd", "…"]}
```

`recovery`: ten codes, each works once in place of the app's. They are given only here. `signed_out`:
the other sessions of this sign-in that ended. The answer to `off` is `{"on": false}`.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the key, turned on, or turned off | |
| 400 | wrong `current` (`"code": "wrong_current"`) | `the current password is not right` |
| 400 | `otp` is missing or not taken: `code` and `error` as for [POST /api/login](#post-apilogin) | `this code is not right. The app shows a new one every 30 seconds, and a code that was used counts no more` |
| 405 | not POST | `this call takes POST only` |
| 409 | the key was given more than 15 minutes ago, or none was (`"code": "expired"`) | `the key for the app is too old, or none was asked for: begin again` |
| 409 | `off` while this manager asks for a second factor (`"code": "required"`) | `this manager asks for a second factor, so it cannot be turned off. For another phone, set it up again` |
| 409 | `off`, and there is none (`"code": "off"`) | `there is no second factor to turn off` |
| 409 | break-glass, and the console has no password yet (`"code": "no_password"`) | `the console has no password yet, so there is nothing to add a second factor to: set the password first` |
| 429 | too many wrong passwords from this address, or wrong codes for this sign-in | as for [POST /api/login](#post-apilogin) |

Notes: capability `accounts.second-factor`. Audited as `account.second-factor`, never with a key or a
code. An admin turns it off for another account with [PUT /api/accounts/{name}](#put-apiaccountsname);
`second_factor_required` of [POST /api/options](#post-apioptions) asks everybody who can order something
for one.

### GET /api/capabilities

What this manager can do: its release, the API level and one name per family of calls or change of
shape. Ask it once per run and test a name with "contains" before using what it covers. A manager
that answers `404` here is older than this call: treat every feature as missing. Any signed-in
account. Cheap: no lock, no state.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/capabilities"
```
```json
{"release": "2026.12.11.0900", "version": "2026.12.11.0900", "api": 5,
 "features": ["accounts", "archive", "backup", "batch", "batch.selects", "capabilities", …, "plans", "app-groups"]}
```

| Field | Meaning |
|---|---|
| `release` | the manager's build |
| `version` | the same value as `release` (kept for the console) |
| `api` | the contract level; it goes up by one with each round of changes (now 5) |
| `features` | the names below, in no particular order. Names are only added, never renamed or removed |

| Feature | What it covers |
|---|---|
| `accounts` | named accounts, roles and scopes: [Accounts](#accounts) |
| `accounts.cookie` | the account sign-in also sets the cookie `hcimig_account` |
| `accounts.second-factor` | [POST /api/me/second-factor](#post-apimesecond-factor); `otp` in [POST /api/login](#post-apilogin); `second_factor` in [GET /api/me](#get-apime) and of an account; `second_factor_required` in [GET /api/options](#get-apioptions) |
| `accounts.sessions` | `sessions` in [GET /api/accounts](#get-apiaccounts); [POST /api/accounts/{name}/signout](#post-apiaccountsnamesignout) |
| `act.remove-with-vm` | `POST /api/machines/act` `remove` with arg `with-vm` runs as an operation |
| `act.target-object` | the `set-target` arg of `POST /api/machines/act` may be an object |
| `act.stop` | `POST /api/machines/act` takes `stop`; `cutover_waits` and `cutover_ordered` on a job and in the machine list; `took_back`, `plan_stays` and `said` in the answer to stop |
| `after-check` | the job's `check` (the check after the cutover; `why_th` and, in its row `report`, `text_th` since 2026-12-27: the statement of the migration report in Thai), `back` and the action `go-back`, a wave's hold (`release-hold`), checks in `/api/summary` |
| `after-check.calls` | whom a source connects to itself, and whether its new VM reaches them: `calls` on a source and on a job, the rows `calls` and `old-works` in its `check`, the kinds `new-address`, `new-site` and `works-with` of `roles` in the cutover check, [GET /api/jobs/{id}/calls](#get-apijobsidcalls) |
| `after-check.desk` | programs that ran on a Windows source at the desktop of somebody who was signed in: `desk` on a job, the row `desk` in its `check`, `desk` in the `by_hand` of a source's `machine`; `desk` with the event `look` of [POST /api/tools-report](#post-apitools-report) and in its answer |
| `after-check.firewall` | ports that a new Windows keeps closed because it takes its network for a public one: `firewall` in `new_look` on a job, named as the cause in the row `answers` of its `check`; `firewall` with the event `look` of [POST /api/tools-report](#post-apitools-report) and in its answer |
| `after-check.activation` | whether the Windows of a new VM is activated: `activation` on a job, the row `activation` in its `check`, `activation` with the event `look` of [POST /api/tools-report](#post-apitools-report); `bound` `activation` of a licence service in the cutover check, `kind` `activation` in its `hosts` |
| `after-check.kernels` | the kernels that a new Linux does not start by itself and that have no ramdisk for the new VM: `kernels_left` on a job, the row `kernels` in its `check`, the event `ramdisks` of [POST /api/tools-report](#post-apitools-report) |
| `after-check.added-disk` | disks that the source got after the set-up, which no copy has: `disks_added` in [the cutover check](#get-apijobsidcutover-check), the row `added-disk` in a job's `check` |
| `after-check.clock` | the clock of a new VM's system: `new_clock` on a job, the row `clock` in its `check`; the notices `clock-destination` and `clock-manager` in `/api/summary` |
| `after-check.services` | the services of a source on its new VM: `new_services` on a job, the row `own-services` in its `check`, `start_by_hand` in the cutover check and as a setting, `services` with the event `look` of [POST /api/tools-report](#post-apitools-report) |
| `after-check.drives` | the drives of a source on its new VM: `new_drives` on a job, the row `disks` and `waits_drives` in its `check`, `drives` with the event `look` of [POST /api/tools-report](#post-apitools-report) |
| `after-check.users` | who used a source and has come back to the new VM: `used_by` on a source, `users` on a job, the row `users` in its `check`, [GET /api/jobs/{id}/used-by](#get-apijobsidused-by) |
| `after-check.web-sites` | the web sites of a machine, asked for by their names: `web_sites` on a source's `machine`, `web_look` on a job, the row `websites` and `waits_web` in its `check` |
| `after-check.udp` | what a machine serves by UDP: `listens_udp` on a source's `machine`, `serves_udp` on a job, the row `serves` and `waits_udp` in its `check`, the event `look` of [POST /api/tools-report](#post-apitools-report) |
| `after-check.see-why` | [see-why](#post-apijobsidsee-why) and [see-why-end](#post-apijobsidsee-why-end): hcimig reads the disks of a new VM that does not start; `no_start` on a job |
| `app-groups` | `/api/app-groups`: application groups and their cutover; `app_group`, `app_tier`, `group_wait`, `group_plan` on a job |
| `app-groups.go-back` | [POST /api/app-groups/{group}/go-back](#post-apiapp-groupsgroupgo-back): the whole group back to its sources after its cutover; `go_back` and `bring_back` of a group, phases `going-back` and `went-back` of its cutover |
| `app-groups.together` | `GET /api/app-groups/{group}/together` and `GET /api/waves/{wave}/together`: machines that are connected to those in it and are in none |
| `archive` | [GET /api/archive](#get-apiarchive), [POST /api/archive/run](#post-apiarchiverun) |
| `audit` | [GET /api/audit](#get-apiaudit) |
| `audit.filters` | the audit filters `actor`, `action_prefix`, `since`, `until`, `before` and `next_before` |
| `backup` | [GET /api/backup](#get-apibackup), [POST /api/restore](#post-apirestore) |
| `batch` | `POST /api/jobs/batch` |
| `batch.selects` | several scopes (`selects`) in one batch or dry run |
| `capabilities` | this call |
| `collector.where` | `address` and `remote` in a connection's `collector` |
| `connections.inventory.own` | operators read `vms` and `tree` of the connections in their scope or added by them |
| `connections.licence-ends` | the day on which a licence of a vSphere platform ends: `licence_ends` on a connection and on a job, `licences` in `GET /api/summary` |
| `connections.server-name` | `server_name` on a connection |
| `connections.tree` | `GET /api/connections/{name}/tree` |
| `connections.tree.folder` | the tree `?by=folder` |
| `connections.vms` | `GET /api/connections/{name}/vms` |
| `cutover-finish` | [`finish`](#when-several-cutovers-are-finished) of a wave and of an application group: when their cutovers are finished, against the end of the window; also in `cutover-time` of both, with `only_ready` for a wave |
| `cutover-time` | [GET /api/jobs/{id}/cutover-time](#get-apijobsidcutover-time), also of a wave and of an application group: in which hours least changes on a machine, and whether a time is among its busiest |
| `destinations.rename` | `POST /api/destinations/{name}/rename` |
| `enroll.hyperv-hosts` | `hyperv_hosts` in [GET /api/enroll](#get-apienroll); `hyperv_cluster`, and `uses` and `max_uses` in `hyperv_code`, in its answer |
| `hooks` | `/api/hooks` (cutover hooks); `hook_hold` on a job; act `boot` with `without-hook` |
| `jobs.plain-disks` | `plain` on a source machine; `raid_as_is` on `POST /api/jobs`; `plain_disks`, `plain_changes` on a job |
| `jobs.settings` | `POST /api/jobs/{id}/settings` and act `settings`: settings after the set-up |
| `jobs.target` | `PUT /api/jobs/{id}/target`, act `set-target` |
| `jobs.time-zone` | the header `X-Hcimig-TZ` for job names: [Time zone of job names](#time-zone-of-job-names) |
| `machines` | `GET /api/machines` |
| `machines.act` | `POST /api/machines/act` |
| `machines.act.operations` | `handover` as an operation; `GET /api/machines/act/{id}` |
| `machines.apply-rules` | act `apply-rules`; `rule` in rows, as a filter and a facet |
| `machines.half-made` | `half_made_vm` on a job; the action `remove-half-made`; `provision` refused while one is on record |
| `machines.no-tools` | `vm.no_tools`: the platform's tools image is not in the new VM |
| `machines.usb-disks` | `usb_disks` on a source's `machine` (and in its `plain`) and on a receiver's node; without `disks`, [POST /api/jobs](#post-apijobs) leaves them out; `usb` and `shares` in `disks_left_out` of the hand-off record |
| `machines.pipeline` | `interval`, `step`, `next_sync`, `queue_*` in rows; the `queued` and `paused` filters |
| `machines.to-decide` | `to_decide` in rows, as a filter and a facet, and in a wave's counts |
| `machines.plan` | `plan` in rows, as a filter and a facet; `plans` in the summary; `plan_held` / `plan_waiting` / `plan_missed` in a wave's counts |
| `jobs.plan-needs` | `plan_needs` on a job, `silent`, `copying` and `failed` in the messages `cutover.soon` and `cutover.moved`: a planned cutover whose source or new VM does not report in, whose copy runs beyond its time, or whose last copy failed |
| `manager.address` | [/api/manager/address](#get-apimanageraddress); `moved` there and in [GET /api/wan](#get-apiwan); the causes `manager-moved` and `sites-offline` |
| `manager.network` | [/api/manager/network](#get-apimanagernetwork) |
| `manager.new-vm-key` | `new_vm_key` in [GET /api/manager](#get-apimanager) |
| `mappings` | `/api/mappings` |
| `mappings.networks` | [POST /api/mappings/networks](#post-apimappingsnetworks); `carries` on an [origin](#origin), on a source's card, on a network of an SCP place and in an HCI's options; `net_said` on a job |
| `mappings.resolve` | `POST /api/mappings/resolve` |
| `mappings.resolve.networks` | networks per card in the dry run |
| `mappings.scp-ids` | SCP rule targets stored by id, `*_name` echoed, `scp` required with several SCPs |
| `times` | [GET](#get-apitimes) and [POST /api/times](#post-apitimes), [POST /api/times/ask](#post-apitimesask); `times` and `first_copy_at` of a machine (creation, batch, settings) and `times` of a wave; `speed_now` on a job and a row; `queue_until` on a job, a row and the answer to an order to copy |
| `nodes.far` | `far` and `round_ms` on a node, `free` on its disks: what a first copy from another site sends at the most, and how fast copies from there were |
| `nodes.set-back` | `set_back` on a source's node, cause `source-set-back`; `record_lost.stray` on a job |
| `nodes.put-back` | [detach](#post-apiconnectionsnamedetach) puts the VM of an HCI back between two copies of its migration; status `src-put-back`, cause `source-put-back` |
| `nodes.signed-in` | `signed_in` on the node of an agent inside a Windows |
| `nodes.open-files` | `open_files` on the node of an agent inside a Windows |
| `jobs.versions` | `versions` on a job: the earlier states of its files that a Windows keeps for its users |
| `nodes.forget-stops-reader` | `DELETE /api/nodes/{id}` stops the reader of a VM read through its platform |
| `notifications` | `/api/notifications`: who is told when hcimig needs a person |
| `notifications.line` | a destination of the kind `line` (`token`, `to`), and LINE's count of the month in `month` |
| `notifications.start` | the category `cutover-start`: before a planned cutover, when it starts or has to wait, and when its time is changed. `events` of a destination always names its categories, and `zone` is the time zone of its messages |
| `options.ceilings` | `ceilings` in `GET /api/options` (value, default, max, set) |
| `options.source-free` | `source_free_pct` / `source_free_gib` in `/api/options`; `retry_why` `space` and `failed_step` `source.space` on a job |
| `jobs.source-held` | `retry_why` `held` and `failed_step` `source.held` on a job; `cause.wait.space` and `cause.wait.held` in the words of a cause |
| `jobs.source-gone` | `retry_why` `gone` and `failed_step` `source.gone` on a job; `cause.wait.gone` in the words of a cause |
| `jobs.addresses` | another address on the new VM than on its source: [POST /api/jobs/{id}/addresses](#post-apijobsidaddresses); `addresses`, `new_addrs` and `other_net` on a job, `addresses` in the cutover check, `other_network` in rows (also a filter and a facet) and in a wave's counts, `chosen` in the hand-off record ([Another address on the new VM](#another-address-on-the-new-vm)) |
| `jobs.attached` | what hangs on a source and does not come along, and what its licence is bound to: `attached`, `see_to`, `keep_mac_for` on a job, `keep_mac_for` and more of `roles` in the cutover check, `attached` on a source's `machine`, a machine row (also a filter), a wave and an application group ([What does not come along](#what-does-not-come-along-devices-cards-and-licences)) |
| `jobs.hardware-id` | the new VM can get the hardware id (BIOS UUID) of its source: `keep_uuid` in [POST /api/jobs](#post-apijobs), in the set-up of a batch and in the [settings](#post-apijobsidsettings); `keep_uuid`, `uuid_left`, `keep_uuid_for` and `gets_uuid` on a job, the last two in the cutover check, `bound_to_id` on a source ([What does not come along](#what-does-not-come-along-devices-cards-and-licences)) |
| `destinations.copy-network` | `copy_network`, `copy_range` and `copy_gateway` in an HCI destination's [`params`](#post-apidestinations): new VMs copy over another network than their system's; `copy_net` on a job, `vm.copy_mac` and `vm.copy_note` |
| `jobs.disk-serials` | with `keep_uuid` the disks of a new VM on HCI get the serial numbers of the source's disks; `vm.disk_serials` on a job |
| `jobs.scheduled` | what a source starts by itself at certain times ([Scheduled jobs](#scheduled-jobs)): `scheduled` on its `machine`, `due` and `own_times` in the cutover check and with a time for a cutover, `scheduled` in the check, `take` with a time |
| `jobs.stand-in` | who takes over from a source while it is off: `stand_ins` on a source's `machine` and on a job, more of `roles` in the cutover check, `taken` and `by` in the `addrs` of `source_hold` ([Servers that stand in for each other](#servers-that-stand-in-for-each-other)) |
| `jobs.pair-wait` | machines that stand in for each other are cut over one after the other ([Taking turns](#servers-that-stand-in-for-each-other)): `cutover_waits_for` on a job and a row, `pair` in the cutover check, the setting `pair_wait`, `same_node` on a job; `at_once` for a group's [cutover](#post-apiapp-groupsgroupcutover) and [plan](#post-apiapp-groupsgroupplan), `parts` of a group, `later` of its cutover; `pairs` in the answer to a wave's [plan-cutover](#post-apiwaveswaveplan-cutover) |
| `jobs.restart-wait` | `restart_wait_since` and `shutdown_needs` on a source's `machine` and in the cutover check; `restart_waits` and `shutdown_needs` in [GET /api/waves/{wave}](#get-apiwaveswave) and [GET /api/app-groups/{group}](#get-apiapp-groupsgroup) |
| `jobs.other-start` | `other_start` on a job, in [GET /api/waves/{wave}](#get-apiwaveswave) and in [GET /api/app-groups/{group}](#get-apiapp-groupsgroup); `firmware` in the `hardware` of a node |
| `jobs.same-name` | `same_name` on a job, in [GET /api/waves/{wave}](#get-apiwaveswave) and in [GET /api/app-groups/{group}](#get-apiapp-groupsgroup): machines of one computer name whose new VMs come into one network; `name` in `new_look` on a job; `macs` and `migrated` of a source in [GET /api/nodes](#get-apinodes) |
| `jobs.source-shutting` | `source_shutting` and `source_power_cut` on a job; `failed_step` `power.source-wait`; [cut-power](#post-apijobsidcut-power) |
| `jobs.empty-disks` | `empty_disks` in [POST /api/jobs](#post-apijobs), in the action [settings](#post-apijobsidsettings) and on a job: disks that the new VM gets new and empty; `holds` and `not_empty` on the disks of a source's `machine`; `empty_hold` in the cutover check; `written_over` on a job; `new_empty` in `disks` of the hand-off record |
| `jobs.address-ahead` | `addr_ahead` on a job, `taken` on its `addresses`, `address_taken` in the cutover check, in rows (also a filter and a facet) and in a wave's counts, [accept-address](#post-apijobsidaccept-address) |
| `jobs.stay-behind` | `stay_behind` on a source's `machine` (disks it uses that no copy has: `name`, `size`, `on`) and on a job, `stay_hold` in the cutover check, [accept-stay-behind](#post-apijobsidaccept-stay-behind) |
| `jobs.host-clock` | `host_clock` and `failed_step` `source.clock` on a job whose first copy waits for a word on the clock of its VM's host; `cause.held.clock` in the words of a cause; [accept-clock](#post-apijobsidaccept-clock), also for many machines |
| `jobs.start-from-copy` | [start-from-copy](#post-apijobsidstart-from-copy), also for many machines; `last_copy` and `from_copy` on a job, `from_copy` on a pass |
| `jobs.mark-checked` | [mark-checked](#post-apijobsidmark-checked), also for many machines; `person` and `heard_at` in a job's `check` |
| `jobs.old-off` | the source after the cutover: [old-off](#post-apijobsidold-off), also for many machines; `old_vm` and `old_now` on a job, `found` in its `source_unsure`; `old` and `old_off` in rows, `old` as a filter and a facet; `old_on` in a wave's counts |
| `jobs.off-stays-off` | a source that is switched off: `off_stays_off` in [POST /api/jobs](#post-apijobs) and in a batch's `setup`; `off` on a node, in the dry run and in a list's preview; `source_off` and `source_found_off` on a job; the state `off` of a job's `check`; `left_off` in rows, as a filter and a facet, of a batch and of the report's open points; `leave_off` in a wave's counts, `off` in the `sources` of a wave and a group |
| `jobs.stood` | how long a copy stopped its running VMware VM: `stood` on a pass, and `daily` on a job that is copied once a day since a long stop |
| `jobs.one-moment` | `one_moment` on a job, `moment` on a pass, `moment_hold` in the cutover check, `retry_why` `record` and `failed_step` `source.moment`; `cause.wait.record` in the words of a cause; [accept-live](#post-apijobsidaccept-live) for them |
| `jobs.source-silent` | `retry_why` `silent` and `failed_step` `source.silent` on a job whose source's SCP does not answer (an ordinary copy is not given up for it, and has no `retry_max`); `cause.wait.silent` in the words of a cause; `progress.phase` `opening` with `progress.opening` |
| `jobs.source-moved` | `retry_why` `moved` and `failed_step` `source.moved` on a job whose VM is on another Hyper-V host now; `cause.wait.moved` in the words of a cause |
| `jobs.new-vm-address` | `new_vm_back`, `new_vm_addr` and `claimed.ips` on a job, cause `vm-new-address`, [claim-take](#post-apijobsidclaim-take) |
| `jobs.source-elsewhere` | `source_elsewhere` on a job, cause `source-elsewhere`, [source-take](#post-apijobsidsource-take); `hardware_uuid` on a node |
| `jobs.source-away` | `retry_why` `away` and `failed_step` `source.away` on a job that waits for its PC; `cause.wait.away` in the words of a cause |
| `plans` | `/api/plans`: a list of machines imported, assessed, matched and applied |
| `report.marks` | [GET /api/migration-report/open](#get-apimigration-reportopen), [POST /api/migration-report/marks](#post-apimigration-reportmarks); `marks` on a job, `settled` in its `check` |
| `report.plan` | [GET /api/migration-report?format=plan](#get-apimigration-reportformatplan) |
| `report.xlsx` | [GET /api/migration-report?format=xlsx](#get-apimigration-reportformatxlsx) |
| `scp` | SCP as a destination |
| `scp.deep-check` | `POST /api/destinations/{scp destination}/check` `{"deep": true}` makes and deletes a test VM through SCP |
| `scp.route-policy-image` | storage policies per datastore and images in an SCP route; `storage_policy` and `image` saved |
| `scp.tenants.quota` | quota left per pool in the tenant list |
| `settings.net-shut` | the action `settings` takes `net_shut`; `net_shut` on a job |
| `settings.virtio` | the action `settings` takes `virtio` (the disk type after the cutover) |
| `state.lean` | `/api/state?jobs=0`, `?ids=a,b`; `GET /api/jobs/{id}` with `failed_step`, `adapting`, `cutover_forecast` |
| `state.slim` | `/api/state?slim=1` |
| `summary` | `GET /api/summary` |
| `waves` | `/api/waves` |
| `waves.follow` | `wave_gave` on a job; a changed wave reaches its machines; `own` in `GET /api/waves/{name}` |
| `waves.rename` | `POST /api/waves/{name}/rename` |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET | `this call takes GET only` |

### GET /api/manager

This manager's id, display name, release, the boot images it uploaded, and the generation of its new
VMs' key. Admin. The fields are in [the manager object](#the-manager-object).

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/manager"
```
```json
{"id": "3f9c0a12", "name": "Main DC", "display_name": "Main DC", "version": "2026.12.11.0900",
 "images": [{"name": "hcimig-boot-2026.12.11.iso", "datastore": "DS1", "destination": "hci-a", "at": "2026-12-11T09:00:00Z", "current": true, "removable": false}],
 "image_delete": "not supported by the HCI driver: removable images are listed, not deleted",
 "new_vm_key": {"gen": 1, "created": "2026-12-11T15:18:14Z", "renews": "2027-01-10T15:18:14Z", "why": "first"}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET or POST | `this call takes GET or POST only` |

Notes: the id is what other managers name in "manager … is copying this VM" (see
[Several managers on the same platforms](#several-managers-on-the-same-platforms)).

### POST /api/manager

Sets the display name, or replaces the admin token. Answers like [GET /api/manager](#get-apimanager)
(the rotation answers as below). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | body | string | unchanged | the display name, at most 64 characters, no quotes, backslashes or line breaks; `""` goes back to the host name |
| `rotate_admin_token` | body | bool | false | a new admin token: the old one stops at once (in scripts, on other machines and in old backups too), and the browser sessions opened with it end; those opened with the console password, and named accounts, go on. The new token is written only to `<data>/admin-token` on the manager machine (mode 600), never in the answer. `name` is not read in the same call |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/manager" -d '{"name":"Main DC"}'
```
```json
{"id": "3f9c0a12", "name": "Main DC", "display_name": "Main DC", "version": "2026.12.11.0900", "images": [], …}
```

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/manager" -d '{"rotate_admin_token":true}'
```
```json
{"ok": true, "admin_token_file": "<data>/admin-token", "signed_out": false,
 "note": "the old admin token no longer works and the console sign-ins made with it have ended; the new token is only in this file on the manager machine"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done | |
| 400 | bad name | `name: at most 64 characters, without quotes, backslashes or line breaks` |
| 400 | the body is not JSON | the decoder's message |
| 409 | `rotate_admin_token` on a manager whose token is set by `HCIMIG_ADMIN_TOKEN` | `this manager's admin token is set by HCIMIG_ADMIN_TOKEN when it starts (on the boot image: admin_token in its configuration): change it there and restart the manager` |
| 500 | the new token could not be written to its file | `the new admin token could not be written to … (the old one stays in force): …` |

Notes: audited as `manager.rename`, and a rotation as `manager.change` (`admin_token: rotated`).
`signed_out` is true when the caller's own sign-in ended with the old token (the token itself, or a
browser session opened with it): sign in again. The same with `hcimig ctl manager --name "Main DC"`,
`hcimig ctl manager rotate-admin-token --yes`, and in the console under Settings > Sign-in and security
> Console password > *Renew the admin token* (admins). After a rotation, `hcimig ctl` on the manager machine reads the new token from the file; a script elsewhere needs
the new token copied to it. The console password does not change.

### GET /api/manager/address

How machines call this manager, in its own network: by the IP of one of its cards, or by a name. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/manager/address"
```
```json
{"name": "hcimig.example.com", "card": "", "ip": "192.0.2.5", "port": 8443, "called": "hcimig.example.com:8443",
 "fixed": "", "suggest": "", "know": 41, "of": 42,
 "moved": {"was": "192.0.2.4", "at": "2026-12-26T02:10:00Z", "know": 40, "of": 41,
           "not": [{"name": "app01", "kind": "agent", "why": "silent", "do": "install", "last_seen": "2026-12-26T02:09:41Z"}]}}
```

| Field | Meaning |
|---|---|
| `name` | the name a person gave it (`""`: machines use its IP) |
| `card` | the MAC of the card whose IP is used, when a person chose one (`""`: the first that has an address) |
| `ip`, `port` | its IP now, and the port it listens on |
| `called` | what new install commands and images carry, and what connected machines are told |
| `fixed` | the address it was started with (`--advertise`), while no name or card is set here |
| `suggest` | a name from the installed console certificate, for a form (`""`: none) |
| `know`, `of` | of the connected machines that can be told (`of`), those that know the present addresses |
| `moved` | only after its IP changed, while machines that called until then have not called since: the IP before (`was`), when, and those machines (`not`): `why` is `silent` or `older` (its program cannot be told), `do` what brings it back: `install` (the install command once more), `screen` (key 3 on its screen), `itself` (hcimig restarts this new VM) |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET or POST | `this call takes GET or POST only` |

Notes: `hcimig ctl network` shows it as `machines_call`. What machines do when an address changes:
[operations.md](operations.md), section 10.4.

### POST /api/manager/address

Gives the manager a name by which machines call it, or goes back to its IP. Connected machines are told at once
and change over by themselves. Answers like [GET /api/manager/address](#get-apimanageraddress). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | body | string | required | a name in your DNS; an IP of one of this machine's cards chooses that card; `""` goes back to the IP of the first card |
| `anyway` | body | boolean | false | save the name although it does not lead here as seen from the manager |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/manager/address" -d '{"name":"hcimig.example.com"}'
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | not a name, or an IP that is none of its own | `"a b" is not a name that a DNS server can know (hcimig.example.com)`, `192.0.2.9 is not an address of this manager (it has 192.0.2.5). …` |
| 400 | another port in it | `this manager listens on port 8443 in its own network, not on 443: give the name alone` |
| 409 | the name is not known (`"check": "lookup"`) | `the DNS server that this manager asks does not know hcimig.example.com. Enter it there first, for 192.0.2.5, or check the spelling` |
| 409 | it leads elsewhere (`"check": "elsewhere"`, `"leads_to": ["192.0.2.9"]`) | `hcimig.example.com leads to 192.0.2.9, and this manager does not answer there. Its own address is 192.0.2.5: correct the entry in your DNS` |

Notes: audited as `manager.address`. The same with `hcimig ctl network --name NAME` (`none` for the IP, `--anyway`).

### GET /api/manager/network

The manager machine's own network: the settings it was given, the addresses in use, the gateway and
DNS servers, and a change waiting to be confirmed. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/manager/network"
```
```json
{"managed": true, "kept": true,
 "settings": {"net": "static", "ip": "192.0.2.5/24", "gw": "192.0.2.1", "dns": "192.0.2.53", "nic": "eth0"},
 "addresses": [{"nic": "eth0", "mac": "00:50:56:00:01:05", "addr": "192.0.2.5/24"}],
 "gateway": "192.0.2.1", "dns": ["192.0.2.53"]}
```

| Field | Meaning |
|---|---|
| `managed` | the manager runs from the hcimig boot image: only then can the calls below change the network |
| `settings` | `net` (`static` or `dhcp`), and for a static address `ip` (with prefix), `gw`, `dns` (space separated), `nic` |
| `addresses` | the IPv4 addresses on the machine's cards now: `nic`, `mac`, `addr` |
| `gateway` | the default gateway in use (`""` when none) |
| `dns` | the DNS servers in use (`null` when none) |
| `kept` | the manager has a data disk: a confirmed change still holds after a restart |
| `pending` | only while a change waits: `{"settings", "rolls_back_at"}` |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always (also on a manager not started from the boot image: `managed` false) | |

Notes: the same with `hcimig ctl network`.

### PUT /api/manager/network

Changes the manager machine's address, gateway or DNS servers at once. The change is **rolled back
after 60 seconds** unless [POST /api/manager/network/confirm](#post-apimanagernetworkconfirm) arrives
(at the new address if the address changed), so a wrong address cannot lock anyone out. Admin. Only on
a manager started from the hcimig boot image.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `net` | body | string | as now; `static` when `ip` is given | `static` or `dhcp` |
| `ip` | body | string | as now (static) | an IPv4 address with its prefix, `192.0.2.50/24` |
| `gw` | body | string | as now (static) | the gateway, IPv4 |
| `dns` | body | string | as now (static) | DNS servers, space separated; `""` removes them; refused with `dhcp` |
| `nic` | body | string | as now, else the first card | the card's name (letters, digits, `.`, `_`, `-`, at most 15), one of this machine's |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X PUT "$M/api/manager/network" -d '{"dns":"192.0.2.53 192.0.2.54"}'
```
```json
{"applied": {"net": "static", "ip": "192.0.2.5/24", "gw": "192.0.2.1", "dns": "192.0.2.53 192.0.2.54", "nic": "eth0"},
 "rolls_back_at": "2026-12-11T15:19:14Z",
 "confirm": "POST /api/manager/network/confirm within 1m0s (at the new address if it changed), or the old settings come back"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | applied, waiting for the confirmation | |
| 400 | bad value | `ip: an IPv4 address with its prefix, e.g. 192.0.2.50/24 (not "192.0.2.300/24")`, `gw: an IPv4 address (not "x")`, `dns: addresses of DNS servers, space separated (not "dns.example.com")`, `net: "static" or "dhcp"`, `nic: a card name such as ens18 (not "x")`, `nic: this manager has no card called "ens99"` |
| 400 | `dns` with `dhcp` | `with DHCP the DNS server comes from DHCP: set a static address (ip, gw, dns) to choose one` |
| 409 | not started from the boot image | `this manager was not started from the hcimig boot image: its network is the operating system's to set` |
| 409 | another change waits | `a network change is waiting to be confirmed or rolled back: confirm it first` |
| 500 | it could not be applied | `the network could not be changed (the old settings are back): …` |

Notes: on a static address `ip`, `gw`, `dns` and `nic` not given stay as they are; `"dns": ""` removes
the DNS servers. Audited as `manager.network.set`, and
`manager.network.rollback` when it goes back by itself. `hcimig ctl network --ip A/P --gw G --dns "D1 D2"`
(or `--dhcp`) makes the change and confirms it itself, at the new address first.

### POST /api/manager/network/confirm

Keeps the waiting change: it is written to the data disk as the console screen writes it, so it holds
after a restart and with a newer image. Admin.

No parameters (send `{}`).

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/manager/network/confirm" -d '{}'
```
```json
{"ok": true, "kept": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | kept; `kept` false: the manager has no data disk (it holds until a restart) | |
| 409 | nothing waits | `there is no network change waiting to be confirmed (it may have been rolled back)` |
| 409 | not started from the boot image | `this manager was not started from the hcimig boot image: its network is the operating system's to set` |
| 405 | another method (on a manager started from the boot image; on another one a change is 409 first) | `this call takes POST only` (`this call takes GET or PUT only` on /api/manager/network) |

## Accounts

Named sign-ins with a role and a scope. The admin token and the console password are the break-glass
account (`admin` in the audit record) and are never limited. Only admins manage accounts; the
[account object](#the-account-object) describes the fields and the scope rule.

### GET /api/accounts

Every named account, by name, with how many sessions each has open. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/accounts"
```
```json
{"accounts": [
  {"name": "operator1", "role": "operator", "disabled": false, "created": "2026-12-11T15:18:14Z", "created_by": "admin",
   "scope": {"connections": ["vc-a"], "destinations": ["hci-a"], "tenants": [], "waves": ["wave-1"], "add_sources": true}, "sessions": 1},
  {"name": "viewer1", "role": "read-only", "disabled": false, "created": "2026-12-11T15:18:14Z", "created_by": "admin",
   "scope": {"connections": ["*"], "destinations": ["*"], "tenants": null, "waves": null}, "sessions": 1}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | another method; `GET /api/accounts/{name}`: there is no call for one account | `this call takes GET or POST only` (`this call takes PUT or DELETE only` on /api/accounts/{name}) |

### POST /api/accounts

Creates an account. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | body | string | | the account's name; not `admin`, no spaces, `/`, `?` or `#` |
| `role` | body | string | | `admin`, `operator` or `read-only` |
| `password` | body | string | | at least 12 characters |
| `scope` | body | object | empty (nothing) | `connections`, `destinations`, `tenants`, `waves` (lists), `add_sources` (bool): see [the account object](#the-account-object) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/accounts" \
  -d '{"name":"operator1","role":"operator","password":"operator1 password","scope":{"connections":["vc-a"],"destinations":["hci-a"],"waves":["wave-1"],"add_sources":true}}'
```
```json
{"name": "operator1", "role": "operator", "disabled": false, "created": "2026-12-11T15:18:14Z", "created_by": "admin",
 "scope": {"connections": ["vc-a"], "destinations": ["hci-a"], "tenants": null, "waves": ["wave-1"], "add_sources": true}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | created | |
| 400 | bad name | `an account needs a name that is not admin, anonymous, node or manager, with no spaces or / ? #` |
| 400 | bad role | `role: admin, operator or read-only` |
| 400 | password missing or short | `a password of at least 12 characters` |
| 400 | the body is not JSON | the decoder's message |
| 400 | a new `scope.tenants` entry that the last-read tenant list of that SCP has only in another letter case, or under several tenants | `scope entry "scp-a/TENANT-ONE": SCP scp-a has no tenant named exactly "TENANT-ONE" (…)`, `scope entry "scp-a/tenant-one": SCP scp-a has 2 tenants named "tenant-one" (…)` |
| 409 | the name exists | `there is already an account called "operator1"` |

Notes: audited as `account.create` with the role and the scope. The password is stored as a salted
PBKDF2-SHA256 hash and never returned. There is no `hcimig ctl` command for accounts.

### PUT /api/accounts/{name}

Changes an account: only the fields sent. Disabling it, setting its password, or turning its second
factor off ends its sessions.
Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the account |
| `role` | body | string | unchanged | `admin`, `operator` or `read-only` |
| `scope` | body | object | unchanged | the whole new scope (it replaces the old one) |
| `disabled` | body | bool | unchanged | a disabled account cannot sign in (it answers like a wrong password) |
| `password` | body | string | unchanged | a new password, at least 12 characters |
| `second_factor` | body | bool | unchanged | only `false`: turns the account's second factor off, for a person who has lost the phone and the recovery codes |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X PUT "$M/api/accounts/viewer1" -d '{"disabled":true}'
```
```json
{"name": "viewer1", "role": "read-only", "disabled": true, "created": "2026-12-11T15:18:14Z", "created_by": "admin",
 "scope": {"connections": ["*"], "destinations": ["*"], "tenants": null, "waves": null}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | changed | |
| 400 | password short | `a password of at least 12 characters` |
| 400 | bad role | `role: admin, operator or read-only` |
| 400 | `"second_factor": true` | `second_factor: only false. Each person sets up their own, after signing in` |
| 400 | a new `scope.tenants` entry that the last-read tenant list of that SCP has only in another letter case, or under several tenants | `scope entry "scp-a/TENANT-ONE": SCP scp-a has no tenant named exactly "TENANT-ONE" (…)`, `scope entry "scp-a/tenant-one": SCP scp-a has 2 tenants named "tenant-one" (…)` |
| 404 | no such account | `no such account` |

Notes: audited as `account.change`. A change of role or scope applies to the account's next call;
its open sessions stay. Disabling it or making it read-only also revokes the install and source image
codes it made and cancels its running batches (their waiting machines are not added:
"adding was stopped before this VM was added"); enabled again, it is shown a new install code.

### DELETE /api/accounts/{name}

Removes an account and ends its sessions. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the account |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/accounts/viewer1"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 404 | no such account | `no such account` |

Notes: audited as `account.remove`. Its install and source image codes are revoked and its running
batches cancelled. What it owned (connections, machines, jobs, batches, application groups, imported
lists, operations) keeps the name with ` (removed)` after it in `account`, for example
`operator1 (removed)`: an admin still sees it and who made it, and a new account of the same name takes
none of it over. Creating an account releases the same way anything that still names that name.

### POST /api/accounts/{name}/signout

Ends every session of one account ("sign out everywhere"). The account and its password stay. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the account |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/accounts/operator1/signout"
```
```json
{"ok": true, "signed_out": 1}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done; `signed_out`: sessions ended | |
| 404 | no such account | `no account "nobody"` |

Notes: capability `accounts.sessions`. Audited as `account.signout`.

## Connections

A connection is a sign-in to a platform: vSphere (vCenter or ESXi), Nutanix
AHV, HCI or SCP. Sources are read through it, and HCI and SCP connections
are where new VMs are made. A Hyper-V host is not added here: it becomes a
connection when its host agent enrolls (`GET /api/enroll`, field `hyperv`).

### GET /api/connections

Lists every connection with its last check, its collector and the VMs it
reads. Any signed-in account; an account that is not an admin sees only the
connections in its scope (named in `scope.connections`, or added by that
account).

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections"
```
```json
{"connections": [
  {"name": "hci-a", "kind": "hci", "url": "https://192.0.2.10", "user": "admin", "about": "",
   "unlocked": true, "checking": false, "sources": [],
   "check": {"kind": "hci", "target": "hci-a", "product": "Sangfor HCI", "version": "6.12.0", "verdict": "ok", "checks": […]}},
  {"name": "vc-a", "kind": "vsphere", "url": "https://vc-a.example.com/sdk", "user": "migrate@vsphere.local",
   "unlocked": true, "checking": false,
   "check": {"kind": "vsphere", "verdict": "ok", "checks": […]},
   "collector": {"name": "hcimig-collector-vc-a", "state": "ready", "online": true, "place": "cl-1", "vms": 2, …},
   "sources": [{"vm": "vm-101", "name": "web01", "running": true, "via": "hcimig-collector-vc-a", "added": true, "error": "", "last_error": "", "restarts": 0}, …]}
]}
```

Each item is a [connection](#the-connection-object), sorted by name.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

### POST /api/connections

Adds a connection, or signs in again to one that exists under the same
name. The manager reads the server's certificate and pins it (unless
`thumbprint` is given), proves the sign-in works, then runs the
connection's check in the background (`checking: true`; follow it with
[`GET /api/connections/{name}/check`](#get-apiconnectionsnamecheck)).
Admin; an operator whose scope has `add_sources`, for a source platform
only (not `scp`).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `kind` | body | string | `vsphere` | `vsphere`, `nutanix`, `hci` or `scp`. `hyperv` is refused (a Hyper-V host enrolls itself) |
| `name` | body | string | the address without `https://` | the connection's name; the same name again is a new sign-in |
| `url` | body | string | | the address; `https://` is added when there is no scheme |
| `user` | body | string | | user name (not for `scp` with keys) |
| `password` | body | string | | password; kept only in memory, or on the data disk when sign-ins are kept (Settings) |
| `access_key`, `secret_key` | body | string | | `scp` only: both together, instead of `user` and `password` (recommended) |
| `thumbprint` | body | string | the certificate seen now | SHA-256 of the server certificate to trust (SHA-1 also taken for vSphere and Nutanix) |
| `server_name` | body | string | | `scp` only: the host name the server answers under when `url` gives its address (capability `connections.server-name`) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections" \
  -d '{"kind":"vsphere","name":"vc-b","url":"https://vc-b.example.com","user":"migrate@vsphere.local","password":"…"}'
```
```json
{"name": "vc-b", "about": "VMware vCenter Server 8.0.2 build-22617221", "checking": true,
 "certificate": {"sha256": "468174fd18ae990a…", "by": "first-use", "at": "2026-12-11T09:00:00Z", "ca": false,
                 "subject": "O=Example", "issuer": "O=Example", "not_after": "2028-01-29T16:00:00Z"}}
```

An SCP with keys:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections" \
  -d '{"kind":"scp","name":"scp-a","url":"https://192.0.2.30","access_key":"…","secret_key":"…"}'
```
```json
{"name": "scp-a", "about": "Sangfor SCP 6.12.0", "checking": true, "certificate": {"sha256": "…", "by": "first-use", …}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | signed in; the check runs in the background | |
| 400 | a field is missing | `address, user name and password are required` |
| 400 | only one SCP key | `give both the access key and the secret key` |
| 400 | `server_name` with a scheme, port or path, or not for `scp` | `server_name: a host name only (no scheme, port or path), for an SCP connection` |
| 400 | `kind` is `hyperv` | `a Hyper-V host is added by running the command from Add a machine > Hyper-V VM on it; it needs no password` |
| 400 | unknown `kind` | `connection kind "nope" is not available` |
| 400 | the server cannot be reached, or the sign-in is refused | `could not sign in to https://vc-b.example.com: …` (a plain sentence for name and address problems, see the note) |
| 400 | the server shows another certificate than the one pinned | `the certificate of vc-b changed since it was added: it was SHA-256 …, it is now … (…). Nothing was sent to it. If the change is expected (a new certificate on the server), an admin accepts the new one on the connection's card; otherwise someone may be in between` |
| 400 | an SCP address given as `kind: hci` | `{"code": "is_scp", "url": "…", "error": "https://192.0.2.30 is a Sangfor SCP, not an HCI (its certificate says CN=SCP,…). Add it with \"Add an SCP\": …"}` |
| 403 | an operator adds an SCP | `your account operator1 may add sources, not destinations` |
| 409 | an operator signs in again under a name another account added | `there is already a connection called "vc-a"` |
| 409 | an operator adds a connection under the name of a removed connection that machines or jobs still name | `the name "vc-a" is still used by machines of a removed connection: choose another name (an admin can add that connection again under it)` |
| 501 | this build has no such platform | `{"code": "not_available", "error": "…"}` |

The plain sentences for name and address problems (also in checks and other calls that reach a platform):

- no DNS server, or it does not answer: `this manager cannot look up names (no DNS server is set, or it does not answer): set one in the manager's network settings (Settings > Network, PUT /api/manager/network, hcimig ctl network --dns, or key 2 on the manager's console screen), or use the IP address instead of the name`
- an unknown name: `the DNS server of this manager does not know the name vc-b.example.com: check the name, or use the IP address instead`
- an address that closes the connection: `192.0.2.40 closed the connection as soon as HTTPS began, also with older TLS settings. Behind a proxy it may answer only under its name: ...` (hcimig retries with older TLS settings (RSA cipher suites, TLS 1.0/1.1) by itself first; the proxy advice only for an IP address)

Notes: the password or secret key is never returned and never written to a
log. Signing in again under the same name keeps the collector, the VMs read
by the manager, the SCP pool links and, at the same address, the pinned
certificate. An SCP added by an admin may get its pools made ready through
SCP by itself (see [The SCP route](#the-scp-route)).

### GET /api/connections/{name}

One connection, the same item as in the list. Any signed-in account, for a
connection in its scope (others answer 404 `not found`).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a"
```
```json
{"name": "vc-a", "kind": "vsphere", "url": "https://vc-a.example.com/sdk", "user": "migrate@vsphere.local", "about": "",
 "unlocked": true, "checking": false, "check": {…}, "collector": {…}, "sources": […]}
```

See [the connection object](#the-connection-object).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | no such connection | `no such connection` |

### DELETE /api/connections/{name}

Removes a connection. Nothing on the platform changes. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/connections/vc-b"
```
```json
{"ok": true}
```

A Hyper-V host answers `{"ok": true, "removing": true, "command": ""}`:
its host agent stops its readers (each removes its reference point),
removes itself and is then forgotten. A host that is not reporting is
forgotten at once and `command` is what to run on it by hand.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed (Hyper-V: removing) | |
| 400 | it has a collector | `remove the collector hcimig-collector-vc-a of this connection first` |
| 400 | an HCI connection still has VMs being read from it as sources | the reason, in a sentence |
| 400 | a copy runs through a Hyper-V host agent | `a copy of db01_20261211-0900 is running through the host agent on hv-a; remove it after the copy has finished` |
| 404 | no such connection | `no such connection` |
| 409 | an SCP that is still used | `SCP scp-a is still in use: destination scp-pool-a makes its VMs through this SCP: remove it first. Then remove it` |

### GET /api/connections/{name}/vms

The VMs of a source connection, filtered and in pages, with where each
comes from ([origin](#origin)) and whether it is already added. The list is
kept in memory: one younger than 10 minutes is answered from memory, and
several requests at once share one listing. A Hyper-V host's list is its
host agent's last report (asked again when older than 30 s). Any signed-in
account, for a connection in its scope (capability `connections.vms`,
`connections.inventory.own`).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name (vSphere, Nutanix, Hyper-V, HCI or SCP) |
| `q` | query | string | | part of the name or guest OS (any case), or the exact `ref` |
| `datacenter`, `cluster`, `host` | query | string | | exact match on the origin |
| `folder` | query | string | | that VM folder and its sub-folders (`Apps` matches `Apps/Web`) |
| `power` | query | string | | `poweredOn` or `poweredOff` |
| `added` | query | string | | `yes` (already added) or `no` |
| `page` | query | number | 1 | page, from 1 |
| `page_size` | query | number | 0 (every match) | 1 to 5000 |
| `refresh` | query | `1` | | list the platform again now |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/vms?cluster=cl-1&page=1&page_size=100"
```
```json
{"vms": [
   {"ref": "vm-102", "name": "db01", "power": "poweredOn", "guest": "Microsoft Windows Server 2019 (64-bit)",
    "cpus": 4, "memory_mb": 16384, "disk_bytes": 279172874240, "disks": 2, "snapshots": false,
    "origin": {"site": "local", "connection": "vc-a", "platform": "vsphere", "datacenter": "DC1", "cluster": "cl-1",
               "host": "esx-02.example.com", "folder": "Apps/DB", "networks": ["VM Network"], "datastores": ["ds-1"], "at": "2026-12-11T09:00:00Z"},
    "added": "jdb01bbbbb"},
   {"ref": "vm-101", "name": "web01", …, "added": "jweb01aaaa"}],
 "total": 2, "listed": 4, "page": 1, "page_size": 100,
 "listed_at": "2026-12-11T09:00:00Z", "age_seconds": 0, "took_ms": 0}
```

Each row is a [VM row](#the-vm-row-of-a-connection). `total` counts the
matches, `listed` the whole list. Extra top-level fields come from the
platform: a vCenter adds `tags` (a sentence on how its tags were read); a
Hyper-V host adds `listed_at` and `list_error` of its host agent.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | listed | |
| 400 | bad page | `page is a number from 1` |
| 400 | bad page size | `page_size is a number from 1 to 5000` |
| 400 | the platform could not be listed | the reason, for example `sign in to this connection again: this manager does not have its password any more` |
| 400 | a kind without VMs | `a manual connection has no VMs to pick` |
| 404 | no such connection, or not in the account's scope | `no such connection` / `not found` |
| 501 | this build cannot read that platform | `{"code": "not_available", "error": "…"}` |

### GET /api/connections/{name}/vms?format=csv

The same filter (no paging) as a CSV list in hcimig's own columns: the
header of a machine list (`GET /api/plans/{id}/csv`), with hcimig's first
look at each VM (system, verdict, route, why) and the plan columns empty, to
fill in and import with `POST /api/plans`. A machine already added is named
by what its copied disks said. Same roles as above.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `format` | query | `csv` | | this form |
| the filters | query | | | as above (`q`, `datacenter`, `cluster`, `host`, `folder`, `power`, `added`, `refresh`) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/vms?format=csv&cluster=cl-2" -o vc-a.csv
```
```
name,ref,uuid,bios_uuid,platform,datacenter,cluster,host,folder,power,os,cpus,memory_mb,disks,provisioned_mb,used_mb,guest_used_mb,networks,firmware,flags,system,verdict,route,why,wave,group,order,destination,datastore,network_map,window_start,window_end,owner,note,problems
app01,vm-103,,,vmware,DC1,cl-2,esx-03.example.com,Apps,on,Red Hat Enterprise Linux 9 (64-bit),2,8192,1,81920,,,VM Network,,,Red Hat Enterprise Linux,tested,agentless,…,,,,,,,,,,,
mail01,vm-104,,,vmware,DC1,cl-2,esx-03.example.com,Ops,off,Microsoft Windows Server 2016 (64-bit),2,8192,1,122880,,,VM Network,,,Windows Server 2016,tested,agentless,…,,,,,,,,,,,
```

The answer is `text/csv` with a file name. Status codes as above.

### GET /api/connections/{name}/tree

Datacenter > cluster > host, with how many VMs each holds and how many are
added. A level the platform does not have is named `""` (a standalone ESXi
host has cluster `""`; Nutanix and Hyper-V have datacenter `""`). Any
signed-in account, for a connection in its scope (capability
`connections.tree`).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `by` | query | string | `host` | `host` (this form) or `folder` (next entry) |
| `refresh` | query | `1` | | list the platform again now |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/tree"
```
```json
{"connection": "vc-a", "by": "host", "vms": 4, "added": 3, "listed_at": "2026-12-11T09:00:00Z", "age_seconds": 0,
 "datacenters": [
   {"name": "DC1", "vms": 4, "added": 3, "children": [
     {"name": "cl-1", "vms": 2, "added": 2, "children": [
       {"name": "esx-01.example.com", "vms": 1, "added": 1},
       {"name": "esx-02.example.com", "vms": 1, "added": 1}]},
     {"name": "cl-2", "vms": 2, "added": 1, "children": [
       {"name": "esx-03.example.com", "vms": 2, "added": 1}]}]}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | listed | |
| 400 | another `by` | `by is host (datacenter > cluster > host) or folder (datacenter > VM folders)` |
| 400 | the platform could not be listed | the reason |
| 404 | no such connection, or not in scope | `no such connection` / `not found` |

### GET /api/connections/{name}/tree?by=folder

Datacenter > VM folder > sub-folder, with the same counts. Each folder node
has `path` (`"Apps/Web"`), the value a batch's `select.folder` takes. A VM
counts in its folder and in every folder above it; VMs in no folder are
under a node named `""`. On HCI and SCP the VM groups are the folders.
Platforms without VM folders (Nutanix, Hyper-V) answer one `""` node per
datacenter. Same roles (capability
`connections.tree.folder`).

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/tree?by=folder"
```
```json
{"connection": "vc-a", "by": "folder", "vms": 4, "added": 3, "listed_at": "…", "age_seconds": 0,
 "datacenters": [
   {"name": "DC1", "vms": 4, "added": 3, "children": [
     {"name": "Apps", "path": "Apps", "vms": 3, "added": 3, "children": [
       {"name": "DB", "path": "Apps/DB", "vms": 1, "added": 1},
       {"name": "Web", "path": "Apps/Web", "vms": 1, "added": 1}]},
     {"name": "Ops", "path": "Ops", "vms": 1, "added": 0}]}]}
```

Status codes as for the tree.

### GET /api/connections/{name}/check

The connection's last check: every call hcimig will need from the platform,
tried read-only, with what fails, what that blocks and how to fix it.
Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-b/check"
```
```json
{"checking": false,
 "report": {"kind": "vsphere", "target": "vc-b", "about": "VMware vCenter Server 8.0.2", "product": "VMware vCenter Server",
            "version": "8.0.2", "tested": true, "when": "2026-12-11T09:00:00Z", "verdict": "ok",
            "checks": [{"id": "signin", "title": "Sign in", "status": "ok", "core": true, "detail": "as migrate@vsphere.local", "dur_ms": 210},
                       {"id": "list-vms", "title": "List the VMs", "status": "ok", "core": true, "detail": "4 VMs", "dur_ms": 380}, …]}}
```

`report` is null before the first check. `verdict`: `ok`, `limited` (a
check that is not core failed) or `blocked` (a core check failed). Each
line: `status` (`ok`, `warn`, `fail`, `running`, `skip`), `detail`, and on
a failure `blocks`, `fix` and `needs` (what it takes away). A check that
failed only because the server did not answer is repeated by itself after
1, 5 and 15 minutes.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 404 | no such connection | `no such connection` |
| 405 | another method than GET or POST | `this call takes GET or POST only` |

### POST /api/connections/{name}/check

Runs the check again now and answers with its report. Destinations that
use this HCI or SCP are checked again with it, in the background. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `deep` | body | boolean | false | also try the writes, on a test object that is removed again |
| `vm` | body | string | | a VM to try the reads on |
| `remove_left_over` | body | boolean | false | Hyper-V only: also remove hcimig's checkpoints that no copy reads from any more, and the reference points named `hcimig-<job>-<time>` that hcimig's record does not hold |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/vc-b/check" -d '{"deep":false}'
```
```json
{"asked": "2026-12-11T09:00:00Z", "report": {"kind": "vsphere", "target": "vc-b", "verdict": "ok", "checks": […]}}
```

A Hyper-V host agent answers on its own time: until its answer comes, the
report is the last one it had. `asked` is the manager's time of this
request; a report whose `when` is older is not the answer yet (poll the GET
until it is). The body may be empty.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | checked | |
| 400 | a check runs already | `a check of this connection is already running; wait for it` |
| 400 | `remove_left_over` for another kind | `only a Hyper-V host keeps checkpoints and reference points: removing those left over is asked of a Hyper-V connection` |
| 404 | no such connection | `no such connection` |

### POST /api/connections/{name}/encrypted-only

Whether the disks of a Nutanix cluster or an SCP are read over encrypted connections or not at all (capability
`connections.encrypted`; [security.md](security.md), section 2). Off unless chosen. It holds from the next copy on. A
Nutanix cluster is then read over HTTPS, and every copy compares the whole disks; a machine of an SCP that offers
no encrypted way is refused. A reader of an earlier release gets no copy to make until it is updated. Audited as
`connection.encrypted-only`. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `on` | body | bool | | on or off (required) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/prism-1/encrypted-only" -d '{"on":true}'
```
```json
{"name": "prism-1", "encrypted_only": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | kept | |
| 400 | no `on` | `give {"on": true} or {"on": false}` |
| 400 | another kind of connection | `the disks of this connection are always read encrypted: there is nothing to choose` |
| 404 | no such connection | `no such connection` |

### POST /api/connections/{name}/certificate

Trusts the certificate the server shows now, after it changed (the
connection carries `certificate_changed`), or for a connection that has
no certificate pinned yet (`certificate_unpinned`; a check puts the
certificate the server shows in `certificate_changed`). The given SHA-256
must be the one the server shows: no blind accept. Audited as
`connection.certificate-accepted`. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `accept` | body | string | | the SHA-256 shown in `certificate_changed` (colons and case do not matter) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/vc-b/certificate" \
  -d '{"accept":"468174fd18ae990a0a1e10568e30f9819a8acd23224c319f4ec3eb4f6f2980d9"}'
```
```json
{"name": "vc-b", "certificate": {"sha256": "468174fd18ae990a…", "by": "accepted", "at": "2026-12-11T09:00:00Z", "ca": false, "subject": "…", "issuer": "…", "not_after": "…"}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | pinned | |
| 400 | no `accept` | `give {"accept": "<the SHA-256 the card shows>"}` |
| 400 | the server cannot be reached | `could not reach vc-b.example.com:443: …` |
| 404 | no such connection | `no such connection` |
| 405 | not POST | `this call takes POST only` |
| 409 | the server shows another one | `the server shows SHA-256 468174fd… now, not 00112233…: look again before accepting` |

See [Platform certificates are pinned on first use](#platform-certificates-are-pinned-on-first-use).

### POST /api/connections/{name}/attach

Starts reading one VM of the connection as a source, without an agent in
it: through the connection's collector when it has one that reports, on a
Hyper-V host through its host agent, otherwise by the manager itself. The
source enrolls like any other and appears in
[`GET /api/nodes`](#get-apinodes); an HCI VM is started from the boot image
to be read. Admin. Scripts that add many VMs use `POST /api/jobs/batch`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `vm` | query | string | | the VM's `ref` |
| `name` | query | string | | the VM's name, for the source |
| `disk_may_move` | query | string | | only for an HCI VM: `yes` is the caller's word to start it although HCI may move its disk from VirtIO to IDE (status 409 below). Recorded with the account's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/vc-a/attach?vm=vm-104&name=mail01"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | handed to its reader | |
| 400 | no `vm` | `which VM?` |
| 400 | the last check found that reading cannot work | the check's sentence |
| 400 | no password in memory | `sign in to this connection again: this manager does not have its password any more` |
| 400 | read already by the manager | `this VM is already added` |
| 400 | the collector is being updated | `the collector hcimig-collector-vc-a is being updated; add the VM again when it reports in (a few minutes)` |
| 400 | a Hyper-V host agent not reporting | `the host agent on hv-a is not reporting in: check that the host is on and that the task hcimig-hyperv-host runs in its Task Scheduler. …` |
| 404 | no such connection | `no such connection` |
| 409 | an HCI VM with a Windows without HCI's tools, and no `disk_may_move=yes`: HCI does not tell what its disk is on, or (`both`) some of its disks are on VirtIO and some on IDE. Nothing was changed | `{"code": "disk_may_move", "vm": "erp-app", "both": false, "error": "VM erp-app is a Windows without HCI's tools, and HCI does not tell whether its disk is on VirtIO or on IDE. …"}` |
| 501 | not in this build | `{"code": "not_available", …}` |

### POST /api/connections/{name}/detach

Stops reading one VM. Nothing changes on the VM. On an HCI connection this
is "Put back": the VM is returned to how it was before it was started from
the boot image. A migration of it that is not finished stands from then on
(`status` `src-put-back`) and goes on when the VM is attached again; a VM
without a migration leaves the list of sources. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `vm` | query | string | | the VM's `ref` |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/vc-a/detach?vm=vm-104"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | stopped | |
| 400 | no `vm` | `which VM?` |
| 400 | not read | `this VM is not being read`; HCI: `hcimig has not changed this VM`, `this VM is already put back as it was` |
| 400 | HCI: a copy of it runs, or its cutover is not over (also one that was ordered and waits to begin, and while the new VM waits to be started) | `a copy of web01 runs and needs this VM as it is: let it end, or stop it. Between two copies the VM can be put back, and added again later` |
| 404 | no such connection | `no such connection` |

### GET /api/connections/{name}/places

Where a collector can go on a vSphere, Nutanix or SCP connection: each
host or cluster (Nutanix: the cluster; SCP: an HCI resource pool) with its
datastores and networks, and the recommended defaults. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/places"
```
```json
{"default_place": "cl-1",
 "places": [{"name": "cl-1", "datacenter": "DC1", "cluster": "cl-1",
             "datastores": [{"name": "ds-1", "type": "VMFS", "free_bytes": 2199023255552}],
             "networks": [{"name": "VM Network", "distributed": false, "vms": 40}],
             "default_datastore": "ds-1", "default_network": "VM Network", "default_cpus": 4}]}
```

(Shape from the code; not run against a platform for this document.)
`default_place` is the place with the datastore with most room;
`default_network` the network with most VMs; `default_cpus` is 4, or fewer
when the hosts there have fewer.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | read | |
| 400 | the platform could not be read | the reason |
| 400 | a connection of another kind | `a hci connection has no places` |
| 404 | no such connection | `no such connection` |
| 405 | another method | `this call takes GET only` |

### GET /api/connections/{name}/options

What an HCI offers a destination: its release, datastores (with kind,
free space, storage policies and the default one), networks (edges and
port groups, then virtual switches; `carries`: [what one hands to a
card](#what-a-network-hands-to-a-card), of an edge only) and ISO files. Used to fill in
[`POST /api/destinations`](#post-apidestinations). HCI connections only.
Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | an HCI connection |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/hci-a/options"
```
```json
{"version": "6.12.0",
 "storages": [{"name": "DS1", "free_gb": 2150, "shared": true, "kind": "virtual", "policies": ["2_replica", "3_replica"], "policy": "2_replica"}],
 "networks": ["Edge", "Edge/vlan10", "vs-1"], "switches": ["vs-1"],
 "carries": {"Edge": {"vlan": 1, "tagged": "all"}, "Edge/vlan10": {"vlan": 10}}, "isos": ["…"]}
```

(Shape from the code; not run against a platform for this document.)

| Status | When | The error a caller sees |
|---|---|---|
| 200 | read | |
| 400 | no password in memory | `sign in to this connection again: this manager does not have its password any more` |
| 400 | the HCI could not be read | the reason |
| 400 | not an HCI connection | `a vsphere connection has no options` |
| 404 | no such connection | `no such connection` |

### GET /api/connections/{name}/collector

The connection's collector (vSphere, Nutanix, SCP), with the VMs it reads.
The same object is in the connection as `collector`, here with `sources`.
Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/collector"
```
```json
{"name": "hcimig-collector-vc-a", "state": "ready", "detail": "", "progress": 0, "late": false,
 "vm_ref": "vm-900", "place": "cl-1", "datastore": "ds-1", "network": "VM Network", "iso": "hcimig/hcimig-collector-vc-a.iso",
 "online": true, "node_id": "ccol0000", "ips": ["192.0.2.40"], "last_seen": "2026-12-11T09:00:00Z",
 "version": "2026.12.01.0900", "manager_version": "2026.12.11.0900", "vms": 2, "started": "2026-12-10T07:00:00Z",
 "update": {"state": "waiting-copy", "from": "2026.12.01.0900", "to": "2026.12.11.0900", "auto": true, "job": "db01_20261211-0900"},
 "sources": [{"vm": "vm-101", "name": "web01", "running": true, "error": "", "last_error": "", "restarts": 0, "via": "hcimig-collector-vc-a", "added": true}, …]}
```

Fields: see the `collector` row of [the connection object](#the-connection-object).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | it has one | |
| 404 | none | `this connection has no collector` |
| 404 | no such connection | `no such connection` |

### POST /api/connections/{name}/collector

Deploys a collector: the manager uploads a collector ISO, creates a small
VM from it on the platform, starts it and waits for it to report in. It
runs in the background; follow `collector.state` (`uploading`, `creating`,
`starting`, `waiting`, `ready`, `failed`). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | a vSphere, Nutanix or SCP connection |
| `place` | body | string | `default_place` | host or cluster (Nutanix: the cluster; SCP: the HCI resource pool), from [`places`](#get-apiconnectionsnameplaces) |
| `datastore` | body | string | the place's default | datastore (Nutanix: storage container) |
| `network` | body | string | the place's default | network (SCP: a classic network or "Edge/port group" of the admin project) |
| `ip` | body | string | DHCP | address; `/24` is added without a prefix |
| `gw`, `dns` | body | string | | gateway and DNS server with `ip` |
| `cpus` | body | integer | the place's `default_cpus` | CPUs of the collector VM, 1 to 32 |
| `memory_mb` | body | integer | 4096 | its memory, 2048 to 262144 in steps of 4; it limits how many VMs the collector reads at the same time (docs/operations.md 2.1) |
| `remote` | body | boolean | false | the collector is at another site and reaches the manager on its public address |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/vc-a/collector" \
  -d '{"place":"cl-1","ip":"192.0.2.40/24","gw":"192.0.2.1","dns":"192.0.2.53"}'
```
```json
{"name": "hcimig-collector-1a2b", "place": "cl-1", "datastore": "ds-1", "network": "VM Network", "cpus": 4, "memory_mb": 4096, "remote": false, "join_expires": "…"}
```

(Answer shape from the code; the fixture's connection already has one.)

| Status | When | The error a caller sees |
|---|---|---|
| 200 | deployment started | |
| 400 | it has one | `this connection already has the collector hcimig-collector-vc-a` |
| 400 | a failed one whose VM exists | `remove the collector hcimig-collector-vc-a that failed first (its VM exists in vSphere)` |
| 400 | another kind | `a collector is for vCenter, ESXi, Nutanix AHV or Sangfor SCP connections` |
| 400 | the check found a collector cannot work | the check's sentence |
| 400 | unknown place | `no host or cluster named "cl-9"` (Nutanix: `this connection is the cluster …`; SCP: `SCP has no HCI resource pool named …`) |
| 400 | unknown datastore or network | `cl-1 has no datastore "ds-9" or no network "VM Network"` |
| 400 | `cpus` out of range | `cpus: 1 to 32 for a collector` |
| 400 | `memory_mb` out of range | `memory_mb: 2048 to 262144 for a collector, in steps of 4` |
| 400 | `remote` while other sites are off | `{"code": "wan_off", "error": "machines at other sites are not switched on: open Settings > Other sites and closed networks, switch it on and give the public address"}` |
| 404 | no such connection | `no such connection` |

### DELETE /api/connections/{name}/collector

Removes the collector: its readers are told to stop, its VM is powered off
and deleted, its ISO file is deleted, and its join code is revoked. It runs
in the background (`state: removing`, `step` `stopping-readers` then
`deleting-vm`). Audited as `collector.remove`. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `wait` | query | `1` | | if copies or a cutover hold it back, do it by itself when they end |
| `force` | query | `1` | | go ahead over running copies (never over a cutover) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/connections/vc-a/collector?wait=1"
```
```json
{"ok": true, "pending": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removing, or `pending: true` (waits) | |
| 400 | none | `this connection has no collector` |
| 400 | deploying or removing | `the collector is uploading; wait until that is finished` |
| 400 | being updated | `the collector is being updated; wait until that is finished` |
| 400 | no password in memory | `sign in to this connection again: this manager does not have its password any more` |
| 400 | a cutover runs or is planned within 30 minutes | `not now: …, and a cutover goes first; say --wait to have it removed after that` |
| 409 | copies run through it | `{"code": "busy", "jobs": ["db01_20261211-0900"], "job": "db01_20261211-0900", "error": "1 copy runs through this collector (db01_20261211-0900): it is removed when they end; say --force to interrupt them now"}` |

See [Collector updates and running copies](#collector-updates-and-running-copies).

### POST /api/connections/{name}/collector/update

Replaces the collector VM with one started from the manager's current
image, keeping its name, place, addresses and the VMs it reads. Audited as
`collector.update`. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the connection's name |
| `wait` | body | boolean | false | if copies or a cutover hold it back, do it by itself when they end |
| `force` | body | boolean | false | go ahead over running copies (never over a cutover); `interrupt` is the older name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/vc-a/collector/update" -d '{"wait":true}'
```
```json
{"ok": true, "pending": true}
```

Without `wait` while a copy runs:

```json
{"code": "busy", "jobs": ["db01_20261211-0900"], "job": "db01_20261211-0900",
 "error": "1 copy runs through this collector (db01_20261211-0900): it is updated when they end; say --force to interrupt them now"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started, or `pending: true` | |
| 400 | none | `this connection has no collector` |
| 400 | an update runs | `the collector is already being updated` |
| 400 | deploying, removing or waiting | `the collector is waiting; wait until that is finished` |
| 400 | never set up | `this collector was not set up: remove it, or put a collector there again` |
| 400 | no password in memory | `sign in to this connection again: this manager does not have its password any more` |
| 400 | a cutover runs or is planned within 30 minutes | `not now: the cutover of db01_20261211-0900 is planned for 22:30, and a cutover goes first; say --wait to have it updated after that` |
| 400 | another kind | `only a collector at a VMware site or on a Nutanix cluster can be updated` |
| 405 | not POST | `this call takes POST only` |
| 409 | copies run through it | as above |

## Destinations

A destination is where new VMs are made: an HCI with a datastore and a
network (driver `hci`), an SCP resource pool made through SCP (driver
`scp`, see [SCP](#scp)), or VMs a person makes by hand (driver `manual`;
one called `manual` always exists).

### GET /api/destinations

Every destination with its last check and boot image. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/destinations"
```
```json
{"destinations": [
  {"name": "hci-a", "driver": "hci",
   "params": {"connection": "hci-a", "storage": "DS1", "storage_policy": "2_replica", "network": "Edge/vlan10"},
   "check": {"kind": "hci-destination", "target": "hci-a", "verdict": "ok", "checks": […]},
   "image": {"state": "ready", "name": "hcimig-boot-2026.12.11.iso", "datastore": "DS1", "result": "uploaded", "when": "2026-12-11T09:00:00Z"}},
  {"name": "manual", "driver": "manual"},
  {"name": "scp-pool-a", "driver": "scp", "checking": true,
   "params": {"connection": "scp-a", "pool": "az-0000-a", "pool_name": "Pool-A", "network": "dvs-admin", "network_name": "copy-net",
              "group": "grp-admin-mig", "group_name": "migrated"}}]}
```

Each item is a [destination](#the-destination-object), sorted by name.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | another method than GET or POST | `this call takes GET or POST only` |

### POST /api/destinations

Adds a destination, or replaces the one of that name. An HCI destination is
then checked with exactly these settings and its boot image is put on the
datastore, in the background (`checking: true`). An SCP destination is made
with [`POST …/scp/pools/{az}/route`](#post-apiconnectionsnamescppoolsazroute)
instead. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | body | string | | the destination's name |
| `driver` | body | string | | `hci` or `manual` |
| `params` | body | object | | `hci`: `connection` (an HCI connection), `storage` (datastore; empty: the virtual datastore with most room), `storage_policy`, `network` (an edge, `Edge/port group` or virtual switch), `networks` (one network per card, one per line), `copy_network` (as `network`: new VMs copy over one more card there, which the cutover takes out; empty: they copy in the network of their system), and where that network has no DHCP `copy_range` (`first-last/length`: each new VM takes a free one) and `copy_gateway`. No secrets: a key whose name holds `pass`, `secret` or is `sk` is refused unless it ends in `_env` |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/destinations" \
  -d '{"name":"hci-b","driver":"hci","params":{"connection":"hci-a","storage":"DS1","network":"Edge/vlan10"}}'
```
```json
{"ok": true, "checking": true}
```

A `manual` destination answers `{"ok": true, "checking": false}`.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | no name or driver | `name and driver are required` |
| 400 | a secret in `params` | `do not store secrets here: give the NAME of an environment variable in "password"_env instead` |
| 400 | `copy_range` is no range (`"code": "copy_network"`) | `enter the addresses as first-last/length of the network, such as 198.51.100.200-198.51.100.220/24` |
| 400 | `copy_range` or `copy_gateway` without `copy_network` (`"code": "copy_network"`) | `these addresses are for the network while copying: choose that network too` |
| 400 | `copy_range` for a destination that names a boot image of its own (`iso`; `"code": "copy_network"`) | `new VMs of this destination start from a boot image of its own (iso), which does not know these addresses: take iso out of its settings, or leave the addresses empty` |
| 400 | no `copy_gateway`, and the manager is outside that network (`"code": "copy_network"`) | `this manager (192.0.2.5) is not in that network: enter the gateway of that network too` |
| 400 | any of the three for another driver (`"code": "copy_network"`) | `copy_network, copy_range and copy_gateway are settings of an HCI that hcimig signs in to itself (driver hci). …` |

Notes: `check`, `image` and `capacity` in the body are ignored. The check
answers on [`GET /api/destinations/{name}/check`](#get-apidestinationsnamecheck).
A setting that the body leaves out is gone afterwards. `hcimig ctl destination hci-b
--set network=Edge/vlan11` reads the settings first and changes only those it names.

### GET /api/destinations/{name}/check

The destination's last check and boot image. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the destination's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/destinations/hci-a/check"
```
```json
{"checking": false,
 "image": {"state": "ready", "name": "hcimig-boot-2026.12.11.iso", "datastore": "DS1", "result": "uploaded", "when": "2026-12-11T09:00:00Z"},
 "report": {"kind": "hci-destination", "target": "hci-a", "product": "Sangfor HCI", "version": "6.12.0", "verdict": "ok", "checks": […]}}
```

An SCP destination's report (`kind: scp-destination`) has the lines
`signin`, `scp-datastore`, `scp-network`, `scp-room`, `scp-image` and
`scp-vm` (the deep check's test VM).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 404 | no such destination | `no such destination` |
| 405 | another method | `this call takes GET or POST only` |

### POST /api/destinations/{name}/check

Checks an HCI or SCP destination again now. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the destination's name |
| `deep` | body | boolean | false | HCI: also try the writes; SCP: make, read and delete a test VM through SCP, never started (capability `scp.deep-check`) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/destinations/hci-a/check" -d '{"deep":false}'
```
```json
{"report": {"kind": "hci-destination", "target": "hci-a", "verdict": "ok", "checks": […]}}
```

When the boot image is not on the datastore yet, its line `boot-image` is
`running` and the image is put there in the background.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | checked | |
| 400 | a manual destination | `only HCI and SCP destinations can be checked (manual-a is manual)` |
| 400 | a check runs already | `a check of this destination is already running; wait for it` |
| 404 | no such destination | `no such destination` |

### POST /api/destinations/{name}/rename

Gives a destination another name. Everything that names it moves with it:
the machines that go or went there, mapping rules, site defaults, waves,
accounts limited to it. Nothing on the platform changes. Admin
(capability `destinations.rename`).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the current name |
| `to` | body | string | | the new name: at most 64 characters, no `/ ? # " \`, no control characters |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/destinations/manual-a/rename" -d '{"to":"manual-b"}'
```
```json
{"name": "manual-b", "was": "manual-a", "machines": 0}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | renamed; `machines` is how many moved with it | |
| 400 | a bad name | `a destination needs a name` / `a destination's name has at most 64 characters` / ``a destination's name has no / ? # " or \`` |
| 404 | no such destination | `no such destination` |
| 409 | the name is taken | `there is already a destination called "hci-a"` |
| 409 | a check runs | `destination hci-a is being checked: rename it when the check has finished (a moment)` |
| 409 | a batch adds machines to it | `machines are still being added to destination hci-a: rename it when that has finished` |

### DELETE /api/destinations/{name}

Forgets a destination: no new VM is made there. Refused while anything
still sends machines there. Nothing on the platform is touched (the VMs and
the boot image stay), and the connection stays. An SCP destination removed
by a person is not made again by itself. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | the destination's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/destinations/manual-b"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 404 | no such destination | `no such destination` |
| 404 | a path under a destination that names nothing | `there is no call /api/destinations/hci-a/dance: a destination has GET or POST .../check, POST .../rename and DELETE` |
| 405 | another method, also `GET /api/destinations/{name}` (there is no call for one destination: it is in `GET /api/destinations`) | `this call takes DELETE only` (`this call takes POST only` on .../rename) |
| 409 | still in use | `destination hci-a is still in use: 3 machine(s) not cut over go there (app01_20261211-0900, db01_20261211-0900, web01_20261211-0900): change where they go, or remove them. Then remove it` |

## Sources and nodes

A node is a program that reports to the manager: a source (`agent`: an
agent in the machine, or a reader of a VM through its platform), a new VM
started from the boot image (`receiver`), a `collector`, or a Hyper-V host
agent (`hyperv-host`). Machines are added as sources with the install
commands of [`GET /api/enroll`](#get-apienroll), or through a connection.

### GET /api/nodes

The nodes, short (no inventory, no status), sorted by name. Admin; an operator with `free=1`: the
sources in its scope that have no migration yet (its own agents, the VMs of its connections), nothing else.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `kind` | query | string | all | `agent`, `receiver`, `collector` or `hyperv-host` |
| `free` | query | `1` | | only nodes that belong to no job |
| `q` | query | string | | words that must all be in the name, id, address, OS, platform, connection, collector or the origin's site, cluster or host (any case) |
| `offset` | query | number | 0 | skip this many |
| `limit` | query | number | 0 (all) | at most this many |
| `count` | query | `1` | | only the counts |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/nodes?q=web01"
```
```json
{"nodes": [
   {"id": "rweb010000", "kind": "receiver", "name": "hcimig-web01", "online": true, "remote": "192.0.2.111:50000",
    "version": "2026.12.11.0900", "last_seen": "2026-12-11T09:00:00Z", "job_id": "jweb01aaaa", "disk_mb": [61440],
    "ips": ["192.0.2.111"], "disk_data": [true], "usb_disks": [{"name": "sdb", "size": 4000787030016}]},
   {"id": "sweb010000", "kind": "agent", "name": "web01", "online": true, "remote": "192.0.2.21:50000",
    "version": "2026.12.11.0900", "last_seen": "2026-12-11T09:00:00Z", "job_id": "jweb01aaaa",
    "via": "hcimig-collector-vc-a", "connection": "vc-a", "vm_ref": "vm-101", "platform": "vmware", "os": "Ubuntu 22.04.5 LTS",
    "origin": {"site": "hcimig-collector-vc-a", "connection": "vc-a", "platform": "vsphere", "cluster": "cl-1", …}}],
 "total": 2, "kinds": {"agent": 1, "receiver": 1}, "offset": 0}
```

With `count=1`: `{"total": 7, "kinds": {"agent": 4, "collector": 1, "receiver": 2}}`.
With `free=1`, an admin also gets `fetched`: the addresses that fetched the program in the last quarter
of an hour, the newest first: `[{"ip": "192.0.2.21", "at": "2026-12-11T09:00:00Z", "waits": true}]`
(`waits`: an install command fetched it and no machine has signed in from that address since).
`total` and `kinds` count every match, before `offset` and `limit`. Each
row is a [node](#the-node-object).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET | `this call takes GET only` |

### GET /api/nodes/{id}

One node whole: the list's fields plus its inventory (`machine`), addresses,
status and install record. Never its secret. Admin; an operator for a source in its scope (`404` otherwise).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the node's id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/nodes/sweb010000"
```
```json
{"id": "sweb010000", "kind": "agent", "name": "web01", "online": true, "remote": "192.0.2.21:50000", "version": "2026.12.11.0900",
 "last_seen": "2026-12-11T09:00:00Z", "job_id": "jweb01aaaa", "via": "hcimig-collector-vc-a", "connection": "vc-a", "vm_ref": "vm-101",
 "ips": ["192.0.2.21"], "macs": ["00:50:56:00:00:01"],
 "machine": {"hostname": "web01", "platform": "vmware", "host": "esx-01.example.com", "os": "Ubuntu 22.04.5 LTS", "firmware": "bios",
             "cpus": 2, "memory_mb": 4096,
             "disks": [{"index": 0, "name": "Hard disk 1", "size": 64424509440, "boot": true, "bootable": true, "table": "gpt"}],
             "nics": [{"name": "Network adapter 1", "mac": "00:50:56:00:00:01", "network": "VM Network", "addrs": ["192.0.2.21/24"]}]},
 "origin": {…}, "inventory_at": "0001-01-01T00:00:00Z", "power_at": "0001-01-01T00:00:00Z"}
```

An agent installed on its machine also has `uninstall_command` (what to
run there by hand to remove it). `off` is `true` for a VM read through its
platform that is switched off, as far as is known.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | no such node | `no such node` |

### DELETE /api/nodes/{id}

Forgets a node that belongs to no job. A VM read through its platform has
its reader stopped first (`reader_stopped`), so it does not report in again;
nothing changes on the VM. Not for an HCI source (that is "Put back":
[`detach`](#post-apiconnectionsnamedetach)). Admin (capability
`nodes.forget-stops-reader`).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the node's id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/nodes/sfile010000"
```
```json
{"ok": true}
```

A reader of a platform VM answers `{"ok": true, "reader_stopped": true}`.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | forgotten | |
| 400 | it belongs to a job | `this node belongs to a job; delete the job first` |
| 404 | no such node | `no such node` |

### POST /api/nodes/{id}/uninstall

Asks an agent installed on its machine to remove itself (its service and
files); the node is then forgotten. For an agent of a job, the job keeps
going without it. An agent that does not answer is told again when it
reports in, at most three times, also after a restart of the manager. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the node's id |
| `forget` | query | `1` | | also forget the node once removed (only for a source that belongs to no job) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/nodes/sfile010000/uninstall?forget=1"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | asked | |
| 400 | nothing installed | `{"command": "", "error": "nothing was installed on this machine: it is read without an agent (or the agent is too old to remove itself)"}` |
| 400 | not an agent | `nothing of hcimig is installed by a collector node` |
| 400 | a Hyper-V host | `a Hyper-V host is removed under Add a machine > Hyper-V VM (Remove on the host)` |
| 400 | `forget` on a job's source | `this source belongs to a migration; remove the agent from the machine page` |
| 400 | a copy runs | `a copy of web01_20261211-0900 is running; remove the agent after it has finished` |
| 400 | removing already | `the agent is already removing itself` |
| 400 | not reporting | `{"command": "<what to run on the machine>", "error": "the agent on file01 is not reporting in: run this on that machine instead: …"}` |
| 404 | no such node | `no such node` |
| 404 | a path under a node that names nothing | `there is no call /api/nodes/n1/dance: a node has GET and DELETE /api/nodes/{id} and POST .../uninstall` |
| 405 | another method | `this call takes POST only` (`this call takes GET or DELETE only` on /api/nodes/{id}) |

### GET /api/enroll

The install commands under "Add a machine", with an install code made for
the caller. The caller's current code is given again while it has at least
half its life left; otherwise a new one is made. Admin; an operator (its
code admits machines into the operator's own source scope). Never the new
VMs' key or any permanent secret.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `valid` | query | string | `24h` | how long the code works: `24h`, `7d` or `30d` |
| `hyperv_hosts` | query | int | 1 | how many Hyper-V hosts the command in `hyperv` is good for, 1 to 64 |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/enroll?valid=7d"
```
```json
{"manager_url": "https://192.0.2.5:8443#sha256=…",
 "linux": "case \"$(uname -r)\" in … HCIMIG_ENROLL=hj1-… ./hcimig agent --manager 'https://192.0.2.5:8443#sha256=…'; …",
 "windows": "$f=\"$PWD\\hcimig-agent.exe\"; … &{… iwr -UseBasicParsing 'http://…' -OutFile $f}; if(!(Test-Path $f)){…}elseif((Get-FileHash $f).Hash -eq '…'){… & $f agent --manager '…'}…",
 "linux_old": "…", "windows_old": "…",
 "run": {"linux": "chmod +x hcimig && …", "windows": "$env:HCIMIG_ENROLL='hj1-…'; .\\hcimig.exe agent --manager '…'"},
 "vmware": "export VSPHERE_USER='administrator@vsphere.local' VSPHERE_PASS='...' HCIMIG_ENROLL=hj1-…\n./hcimig agent --vsphere https://VCENTER-OR-ESXI --vm NAME --manager '…'",
 "nutanix": "export NUTANIX_USER='admin' NUTANIX_PASS='...' HCIMIG_ENROLL=hj1-…\n./hcimig agent --nutanix https://PRISM:9440 --vm NAME --manager '…'",
 "hyperv": "… .\\hcimig.exe hyperv-host --manager '…'",
 "hyperv_code": {"id": "e78af9e8", "expires": "2026-12-12T09:00:00Z", "account": "", "uses": 0, "max_uses": 1},
 "install_code": {"id": "b1893419", "expires": "2026-12-18T09:00:00Z", "valid": "7d", "valid_choices": ["24h", "7d", "30d"], "uses": 0, "account": ""},
 "iso": "https://192.0.2.5:8443/dl/site.iso",
 "downloads": [{"id": "linux-amd64", "os": "linux", "label": "Linux 64-bit (x86_64) (kernel 3.2 or newer)", "url": "https://192.0.2.5:8443/dl/hcimig-linux-amd64"}, …]}
```

- `linux_old`, `windows_old`, `hyperv_old`: the same for older systems (RHEL/CentOS 6
  and 7, SLES 11 and 12; Windows 7 to 8.1, Server 2008 R2 to 2012 R2, 32-bit): long,
  as they work round what those systems' own download programs cannot do
- `linux`, `windows`: one-line install commands; they fetch the right build
  from [`/dl/auto`](#get-dlauto), check its SHA-256, and install the agent
  as a service. `run`: the same without the download.
- `install_code`: the code in the commands. It admits agents (sources)
  only, any number of machines, until `expires`.
- `hyperv`, `hyperv_code`: the command for a Hyper-V host carries its own
  code (one use, or `hyperv_hosts` uses; 24 hours); once it is used up, the
  next call shows a new one. `hyperv_cluster`, only with `hyperv_hosts` above
  1: the line that runs the command on every node of a failover cluster
  through PowerShell remoting.
  Like the install code it belongs to the caller (`account`, `""` for an
  admin): an account's code enrols a host whose Hyper-V connection is in
  that account's scope, or a new host, whose connection is then that
  account's own. An admin's code enrols any host.
- `downloads`: every build, for a manual download.
- The code itself is in the commands only; `GET /api/wan` lists the codes
  by id.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 400 | another `valid` | `valid: 24h, 7d or 30d` |
| 400 | `hyperv_hosts` is no number from 1 to 64 | `hyperv_hosts: how many Hyper-V hosts one command is for, 1 to 64` |

See [Install codes and the new VMs' key](#install-codes-and-the-new-vms-key).

### POST /api/enroll/renew

Makes a new generation of the new VMs' key now. New VMs already created
keep working; each destination gets a boot image with the new key at its
next new VM, or now with `upload=now` (a few destinations at a time).
Audited as `enroll.renew`. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `upload` | query | `now` | | upload the new image to every destination now |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/enroll/renew"
```
```json
{"gen": 2,
 "destinations": [{"destination": "hci-a", "done": "next-vm", "image_before": "hcimig-boot-2026.12.11.iso", "image": "…"},
                  {"destination": "manual", "done": "manual", "image": ""}]}
```

`done`: `next-vm` (uploaded at its next new VM), `uploading` (with
`upload=now`; an SCP destination's line "Boot image in SCP" says the
result), `manual` (VMs made by hand get a code per job). `image` is the
name of the image with the new key (empty when the base image is not in
the manager's files).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | renewed | |
| 405 | not POST | `this call takes POST only` |

## Machines and state

The lists of machines, the counts of the Today page, the whole state for admins and the stream that
says when something changed. At thousands of machines, read [GET /api/machines](#get-apimachines)
and [GET /api/summary](#get-apisummary), and wait on [GET /api/events](#get-apievents) instead of
polling the state: see [Following progress at scale](#following-progress-at-scale).

### GET /api/state

The whole state the console started from: every job with its log and passes, every node, every
connection and destination with its check lines, the options and the manager's own facts. Admin.
Its size grows with every machine and its history: a script reads
[GET /api/machines](#get-apimachines), [GET /api/jobs/{id}](#get-apijobsid) or one of the lighter
forms below instead.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/state"
```
```json
{"nodes": [{"id": "sweb010000", "kind": "agent", "name": "web01", "online": true, "job_id": "jweb01aaaa", "machine": {…}, …}, …],
 "jobs": [{"id": "jweb01aaaa", "name": "web01_20261211-0900", "state": "synced", "log": […], "passes": […], "pause_hold": {…}, …}, …],
 "destinations": [{"name": "hci-a", "driver": "hci", "params": {…}, "check": {…}, "image": {…}}, {"name": "manual", "driver": "manual"}],
 "connections": [{"name": "vc-a", "kind": "vsphere", "check": {…}, "checking": false, "about": "", "sources": [], …}, …],
 "platforms": […], "hci_sources": [], "manager_url": "https://192.0.2.5:8443#sha256=…", "relay": "192.0.2.5:7443",
 "now": "2026-12-11T15:25:16Z", "options": {…}, "report_in": {…}, "adapt_in": {"of": 0}, "host_pace": [],
 "wan": {"enabled": false, "running": false, "public_url": ""}}
```

| Key | Meaning |
|---|---|
| `jobs` | every job as [the job object](#the-job-object), whole, oldest first, plus `failed_step` (while failed), `adapting`, `cutover_forecast`, `pause_hold`, `net_shut`; never its token |
| `nodes` | every node as [the node object](#the-node-object), by name, with `online` and `uninstall_command`; never its secret |
| `destinations`, `connections` | as [GET /api/destinations](#get-apidestinations) and [GET /api/connections](#get-apiconnections) list them |
| `options` | as [GET /api/options](#get-apioptions) |
| `manager_url`, `relay`, `now`, `wan` | the address agents use (with the certificate's fingerprint), the relay address, the manager's clock, the state of the public listener |
| `platforms`, `hci_sources`, `report_in`, `adapt_in`, `host_pace` | what the console's pages show about platforms, HCI sources, how long new VMs take to report in and to be adapted, and the measured copies per source host or Nutanix cluster |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 403 | a named account that is not an admin | `your account viewer1 (read-only) may not GET /api/state` |
| 405 | not GET | `this call takes GET only` |

### GET /api/state?slim=1

The state without what grows with each machine's history. Each job leaves out `log`, `passes`, `memo`,
`plan`, the rows of its `check`, `answer_before`, `answer_between`, `serves_udp`, `web_look`, `users`, `calls`, `new_look`, `new_clock`, `desk`, `activation`, `kernels_left`, `new_services`, `new_drives`, `no_start`, the manager's own note of lines written, and the VM's
notes in `origin`; it carries instead `pass_count`, `last_pass` (the last pass without its
`finalize` text), `ok_copies`, `last_ok_pass` and `log_lines`. Admin. Capability `state.slim`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `slim` | query | `1` | | leave the history out |
| `ids` | query | list | | with `ids`: only these jobs, see [GET /api/state?ids={ids}](#get-apistateidsids) |
| `jobs` | query | `0` | | see [GET /api/state?jobs=0](#get-apistatejobs0) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/state?slim=1&ids=jweb01aaaa"
```
```json
{"jobs": [{"id": "jweb01aaaa", "name": "web01_20261211-0900", "state": "synced", "source_after": "keep",
   "pass_count": 1, "ok_copies": 1, "log_lines": 0,
   "last_pass": {"start": "2026-12-11T13:55:16Z", "seconds": 595, "ok": true, "final": false, "compared": 64424509440, "changed": 3221225472, "wire": 1073741824, …},
   "last_ok_pass": {"start": "2026-12-11T13:55:16Z", "ok": true, …},
   "cutover_forecast": {"how": "VMware changed-block tracking", "reads": "all", "last_copy_age_s": 4805, …},
   "pause_hold": {"chosen": "", "fits": false, "machine": false, "on": false}, …}],
 "nodes": [{"id": "rweb010000", "kind": "receiver", …}, {"id": "sweb010000", "kind": "agent", …}], …}
```

| Field of a job | Meaning |
|---|---|
| `pass_count` | how many passes the job has had |
| `last_pass` | the latest pass, without `finalize` |
| `ok_copies` | finished copies before the cutover (passes ok and not final); 0: the first copy is still to come or under way |
| `last_ok_pass` | the latest pass that ended well (the final one included), without `finalize` |
| `log_lines` | lines logged in all; it changes when a line is added |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: [GET /api/jobs/{id}](#get-apijobsid) carries `ok_copies`, `last_ok_pass` and `log_lines` too,
next to the whole `passes` and `log`.

### GET /api/state?jobs=0

The shell every page needs: connections, destinations, options, platforms, the manager's facts, and
of the nodes only the collectors and Hyper-V hosts (without their `status`). No jobs. Its size does not
grow with the number of machines. Admin. Capability `state.lean`.

A named account (operator, read-only) gets the same call held to its scope, with `scoped: true`: its
connections; the destinations in its scope and those its machines go to (the latter with
`seen_only: true`: not to be chosen for a new machine), each with `name`, `driver` and the verdict of
its last check, never its settings; the platforms and a few options. Capability `state.scoped`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `jobs` | query | `0` | | leave the jobs out |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/state?jobs=0"
```
```json
{"connections": [{"name": "hci-a", "kind": "hci", "source_count": 0, "unlocked": true, "url": "https://192.0.2.10", "user": "admin",
   "check": {"product": "Sangfor HCI", "version": "6.12.0", "tested": true, "verdict": "ok", "when": "2026-12-11T15:25:16Z"}}, …],
 "destinations": [{"name": "hci-a", "driver": "hci", "check": {"verdict": "ok", …}, …}, …],
 "jobs": [], "nodes": [], "options": {…}, "platforms": […], "relay": "192.0.2.5:7443", "wan": {…}, …}
```

What the shell leaves out, and where it is:

| Left out | Where it is |
|---|---|
| the check lines of each connection and destination (the shell keeps `check` with `product`, `version`, `tested`, `when`, `deep`, `verdict`, `leftover`) | [GET /api/connections](#get-apiconnections), [GET /api/destinations](#get-apidestinations) |
| each connection's `sources` (the shell has `source_count`) | [GET /api/connections](#get-apiconnections) |
| `checking` when false, `about` when empty | |
| every job, and every node that is not a collector or Hyper-V host (sources without a job, new VMs) | [GET /api/machines](#get-apimachines), [GET /api/nodes](#get-apinodes) (`free=1` for those without a job) |
| the `status` of collectors and Hyper-V hosts | [GET /api/connections](#get-apiconnections) (`sources`) |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

### GET /api/state?ids={ids}

Only these jobs, whole or (with `slim=1`) slim, and of the nodes only those jobs' own source and new
VM. The connections, destinations and the rest are as in the full state. Admin. Capability
`state.lean`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `ids` | query | list | | job ids, separated by commas; an unknown id is left out |
| `slim` | query | `1` | | as [GET /api/state?slim=1](#get-apistateslim1) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/state?slim=1&ids=jweb01aaaa,jdb01bbbbb"
```
```json
{"jobs": [{"id": "jweb01aaaa", "state": "synced", "pass_count": 1, …}, {"id": "jdb01bbbbb", "state": "syncing", …}],
 "nodes": [{"id": "rweb010000", …}, {"id": "sweb010000", …}, …], "connections": […], "destinations": […], …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: `jobs=0` wins over `ids`.

### GET /api/events

A Server-Sent Events stream that says when what the console shows has changed. It carries no data:
on `changed`, read again what you show (one page of [GET /api/machines](#get-apimachines),
[GET /api/summary](#get-apisummary), a job). Any signed-in account (read-only included).

No parameters.

```sh
curl -skN -H "Authorization: Bearer $T" "$M/api/events"
```
```text
retry: 3000

event: changed
data: {"t":1797002716270}

event: changed
data: {"t":1797002716572}

event: heartbeat
data: {"t":1797002731270}
```

| Event | When |
|---|---|
| `changed` | once when the stream opens, then each time the state changed |
| `heartbeat` | every 15 s while nothing else is sent: the manager is alive |

`data` is `{"t": <milliseconds since 1970>}`, the moment it was sent; nothing else.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the stream opens (`text/event-stream`) | |
| 405 | not GET | `this call takes GET only` |
| 500 | the server cannot stream | `streaming is not supported here` |

Notes: the manager compares a fingerprint of the state once a second, and at once after any change
made through the API. It covers each job's state, detail, last log line, passes, progress, schedule
and new VM, each node's online state, addresses and job, the destinations and the connections. The
polls of a node that is online are no change. Several changes inside one second give one `changed`. A
client that is slow to read misses nothing: one pending `changed` stands for all. The stream ends at
the first heartbeat after the caller's sign-in ended (signed out, password changed, account
disabled). `retry: 3000` asks an `EventSource` to reconnect after 3 s.

### GET /api/summary

What the Today page shows, without the list: counts by group and turn, the problems grouped by
cause, planned cutovers, test VMs, connections that need their sign-in, destinations without room,
wave windows and held application groups. Any signed-in account; a named account that is not an
admin counts only the machines in its scope.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/summary"
```
```json
{"total": 3,
 "groups": {"done": 0, "moving": 1, "problem": 0, "ready": 1, "to-start": 1},
 "turns": {"auto": 1, "done": 0, "you": 2},
 "copying": 1,
 "problems": [],
 "plans": {"held": 0, "missed": 0, "planned": 0, "waiting": 0},
 "checks": {"checked": 0, "look": 0, "off": 0, "pending": 0},
 "test_vms": 0, "unseen_vms": 0,
 "connections_signin": {"count": 0, "names": []},
 "capacity": [], "licences": [], "waves": [], "app_groups_held": [], "record_missed": {}, "notices": [],
 "version": "2026.12.11.0900", "built_at": "2026-12-11T15:25:18Z", "took_ms": 0.092}
```

| Key | Meaning |
|---|---|
| `total` | machines the caller sees (jobs and sources without a job) |
| `groups`, `turns` | machines per group and per turn: see [Groups and problem causes of a machine](#groups-and-problem-causes-of-a-machine) |
| `copying` | machines with a copy that runs now (`status` `copying`, `copying-first` or `cutting-over`); the others of the group `moving` wait or go on by themselves |
| `problems` | every cause with machines, most first: `{"cause", "text", "words", "count", "sample", "why"}`; `why`, when the machines of the cause share one reason, that reason (`why` of their rows, with names and numbers that differ left out as `…`); `text` in English, `words` the text key and its parameters (as `cause_words` in the list), `sample` up to 5 machine names. A cause can be on a machine outside group `problem` (for example `connection-locked` on one that waits to start) |
| `plans` | planned cutovers, by machine: `planned`, `held` (they would be refused as the machine is now), `waiting` (past their time, or ordered for now, and not started yet), `missed` (did not start). A machine planned with its application group counts like one with a time of its own. The machines: `GET /api/machines?plan=missed` |
| `checks` | over the machines that are cut over: the check after the cutover `checked`, `pending`, `look` (needs a person), `off` (the new VM was left off with its source) |
| `test_vms` | machines with a test VM on the platform |
| `unseen_vms` | cut over and started, and the platform has not seen the system start for more than 20 minutes |
| `connections_signin` | connections (not Hyper-V) whose password is not in memory: `{"count", "names"}`. A connection whose password the platform refused is not here |
| `capacity` | destinations whose last capacity check fits fewer new VMs than wait to be created there: `[{"destination", "waiting", "fits", "note", "checked"}]` |
| `licences` | vSphere connections whose licence ends within 60 days, or has ended, where that matters to a machine the caller sees: `[{"connection", "name", "at", "hosts", "host_count", "left", "back"}]`. `hosts` (three names at most, of `host_count`): only when it is not for all of them; `left`: machines there that are not cut over yet; `back`: cut over in the last 30 days, and their source is off: it can be started again only until then |
| `waves` | waves with a cutover window still to come, soonest first: `[{"name", "window_start", "window_end", "state", "machines", "to_plan", "planned", "planned_at"}]` (`to_plan`: the machines not cut over yet; `planned`: those whose cutover is planned, the first at `planned_at`) |
| `app_groups_held` | application groups whose cutover is held and waits for a person (at most 20): `[{"name", "since", "why", "machine", "text"}]` |
| `record_missed` | per kind of source (`vmware`, `hyperv`, `nutanix`, `scp`, `linux`, `windows`, `image`): `{"machines", "blocks"}`, machines whose record of what changed was caught wrong and not repaired yet; `{}` when none |
| `notices` | what the console says on every page until it passes: `[{"id", "text", "text_th", "until"}]`; `legacy-install`: until when install commands copied before an upgrade still work (7 days); `state-not-written`: the manager cannot write to its data disk, and orders that change a machine for good wait; `data-disk-low`: less than 1 GiB is free on it, on a disk under 5 GiB less than a fifth of it, although the oldest logs were deleted; the text says how to make it larger; `clock-destination`: new VMs of one destination start with a clock that is more than a minute off (one for each destination, for accounts that see it); `clock-manager`: the clocks of the source machines agree with each other and not with the manager's |
| `version` | the manager's release |
| `built_at`, `took_ms` | when the rows these counts come from were built, and how long this answer took |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET | `this call takes GET only` |

Notes: a named account that is not an admin sees in `connections_signin` and `capacity` only its
connections and destinations, in `licences` only what its machines meet, and in `waves` only its waves.

### GET /api/machines

One page of machines (jobs, and sources without a job yet), filtered, sorted and counted by the
manager. Any signed-in account; a named account that is not an admin sees the machines in its scope
only. Each row is [the machine row](#the-machine-row).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `q` | query | string | | part of the name, source name, an IP address, connection, destination, `into`, VM ref, id or owner in the imported list (any case) |
| `group` | query | list | | `problem`, `ready`, `to-start`, `moving`, `done` |
| `site`, `platform`, `connection`, `cluster`, `host`, `destination`, `pool`, `tenant`, `wave`, `rule`, `plan`, `old`, `cause` | query | list | | the exact value of that field of the row; an empty value (`cluster=`) matches rows without one |
| `queued`, `paused`, `test`, `unseen`, `unchecked`, `left_off`, `attached`, `other_network`, `address_taken`, `to_decide`, `yours` | query | `yes` / `no` | | `yes` (also `1`, `true`): only rows that wait their turn / are paused / have a test VM / were started and not seen by the platform / are cut over and not checked yet / whose new VM is to be left off, or was, because their source is switched off / have something that does not come along and that a person has to see to / go into another network and have no new address yet / get an address that another machine has / are copied and wait for a decision before their cutover / wait for a person; any other value: only the others |
| `sort` | query | string | `name` | `name`, `activity`, `created`, `percent`, `left` (the time a running copy still takes; machines without one last), `size`, `status`, `last_pass`, or any filter name; `-` before it for descending |
| `page` | query | number | 1 | from 1 |
| `page_size` | query | number | 100 | 1 to 1000 |
| `facets` | query | `0` | | leave the facets out (`facets` is `null`) |
| `ref` | query | `1` | | see [GET /api/machines?ref=1](#get-apimachinesref1) |
| `slim` | query | `1` | | see [GET /api/machines?slim=1](#get-apimachinesslim1) |

Repeat a list parameter for several values (`site=a&site=b`): a row passes when it has one of them.
Different parameters must all match.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/machines?page_size=2"
```
```json
{"total": 3, "all": 3, "page": 1, "page_size": 2,
 "machines": [
   {"id": "japp01cccc", "kind": "job", "name": "app01_20261211-0900", "source": "app01", "source_id": "sapp010000",
    "state": "new", "status": "create-vm", "group": "to-start", "turn": "you", "site": "local", "platform": "vsphere",
    "connection": "vc-a", "datacenter": "DC1", "cluster": "cl-2", "host": "esx-03.example.com", "folder": "Apps",
    "destination": "hci-a", "os": "Ubuntu 22.04.5 LTS", "ips": ["192.0.2.23"], "disk_bytes": 64424509440,
    "source_online": true, "created": "2026-12-11T14:25:16Z", "step": "job.option",
    "short_cutover": {"short": true, "how": "VMware changed-block tracking", "proven": true, "record": "trusted", "record_from": "default", "why": "…"}},
   {"id": "jdb01bbbbb", "kind": "job", "name": "db01_20261211-0900", "state": "syncing", "status": "copying",
    "group": "moving", "turn": "auto", "percent": 33, "phase": "syncing", "last_pass": "2026-12-11T15:20:16Z", …}],
 "facets": {
   "group": [{"value": "moving", "count": 1}, {"value": "ready", "count": 1}, {"value": "to-start", "count": 1}],
   "cluster": [{"value": "cl-1", "count": 2}, {"value": "cl-2", "count": 1}],
   "cause": [{"value": "", "count": 3}], "paused": [{"value": "no", "count": 3}], …},
 "cause_text": {}, "cause_words": {},
 "built_at": "2026-12-11T15:25:18Z", "took_ms": 0.024}
```

| Key | Meaning |
|---|---|
| `total` | rows that match the filters |
| `all` | rows the caller sees, unfiltered |
| `page`, `page_size` | as asked (`page_size` 100 when not given) |
| `machines` | this page of [machine rows](#the-machine-row); `[]` past the end |
| `facets` | for every filter (`group`, `site`, …, `attached`): each value with the number of rows that pass all the *other* filters, most first; `""` counts rows without a value. `null` with `facets=0` |
| `cause_text` | each cause of the facets and of the page, in English: `{"failed:provision.create": "Stopped at the step \"Create the new VM\""}` |
| `cause_words` | the same as a text key and its parameters, for a page in another language: `{"failed:provision.create": {"key": "cause.failed", "args": {"step": "provision.create"}}}` |
| `built_at` | when the rows were built (they are kept for a moment, see Notes) |
| `took_ms` | how long the filtering, sorting and counting took |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always (also when nothing matches) | |
| 400 | `sort` unknown | `sort by one of: name, activity, created, percent, left, size, status, last_pass, group, site, platform, connection, cluster, host, destination, pool, tenant, wave, rule, plan, cause, queued, paused, test, unseen, unchecked, left_off, other_network, address_taken, to_decide, old, attached, yours` |
| 400 | `page` not a number from 1 | `page is a number from 1` |
| 400 | `page_size` out of range | `page_size is a number from 1 to 1000` |
| 405 | not GET | `this call takes GET only` |

Notes:
- `sort=activity` is the console's default: what needs a person first, then what runs now, what is
  ready, what waits to start, the finished ones last; the latest (created or last pass) first in each.
  Equal keys keep name order.
- The rows are built from the state and kept: built again when the state changed, but not more often
  than once a second unless a change was made through the API (then at once), and at least every 5 s.
  `built_at` says which build the page comes from. Filtering, sorting and counting work on the kept
  rows, so a page costs a pass over the rows, not an encode of the state. A parameter the handler
  does not know is ignored.
- Capabilities: `machines`; `machines.plan` (`plan`), `machines.to-decide` (`to_decide`), `machines.apply-rules` (`rule`),
  `machines.pipeline` (`queued`, `paused` and the pipeline fields of a row).

### GET /api/machines?ref=1

The same page, and each row also has `source_ref`: what the source platform calls the VM (`vm-101`, a
VM id), for a CMDB or a script to find it by. Absent for a machine read by an agent inside it. Any
signed-in account (scope as above).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `ref` | query | `1` | | add `source_ref` to each row |

Every other parameter is as in [GET /api/machines](#get-apimachines).

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/machines?q=web&ref=1&facets=0"
```
```json
{"total": 1, "all": 3, "page": 1, "page_size": 100, "facets": null,
 "machines": [{"id": "jweb01aaaa", "kind": "job", "name": "web01_20261211-0900", "status": "synced", "group": "ready",
   "turn": "you", "connection": "vc-a", "cluster": "cl-1", "destination": "hci-a", "source_ref": "vm-101", …}], …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: `hcimig ctl machines` asks for it; its `--csv` has `source_ref` as its last column.

### GET /api/machines?slim=1

The same page for a list that is read again at every change, as the console's own list is: no row says
anything twice, and what such a list does not show is left out. Any signed-in account (scope as above).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `slim` | query | `1` | | in each row `detail` is left out when `why` already says all of it, and `short_cutover` is there only when the cutover is not short, with `short`, `why` and `missed` |

Every other parameter is as in [GET /api/machines](#get-apimachines), `ref` too.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/machines?group=problem&slim=1&facets=0"
```
```json
{"total": 1, "all": 3, "page": 1, "page_size": 100, "facets": null,
 "machines": [{"id": "jdb01bbbbb", "kind": "job", "name": "db01_20261211-0900", "status": "failed", "group": "problem",
   "turn": "you", "cause": "failed:pass.done", "why": "read sda at 4096: input/output error",
   "short_cutover": {"short": false, "why": "…"}, …}], …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: to say how a machine's cutover stays short, read its row without `slim`. A manager that does not
know `slim` answers with whole rows.

### GET /api/options

The manager's settings: switches, ceilings and the floor on a source datastore. Admin. The same
object is `options` in [GET /api/state](#get-apistate).

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/options"
```
```json
{"collector_auto_update": true, "agent_auto_update": true, "skip_unused": false, "track_changes": true, "guest_tools": true,
 "remove_old_tools": true, "restore_ip": true, "address_check": true, "answer_look": true, "check_tell_minutes": 0,
 "copies_per_host": 0, "copies_per_host_max": 4, "copies_per_datastore_max": 16, "copies_per_site_max": 16,
 "copies_total_max": 100, "creates_per_destination_max": 8, "batch_parallel_max": 32, "handover_parallel_max": 8,
 "source_free_pct": 5, "source_free_gib": 10, "archive_after_days": 30, "time_zone": "",
 "keep_signins": true, "signins_kept": true, "persistent": true, "version": "2026.12.11.0900",
 "ceilings": [{"key": "copies_per_host_max", "value": 4, "default": 4, "max": 16, "set": false},
              {"key": "copies_total_max", "value": 100, "default": 100, "max": 10000, "set": false}, …],
 "change_record": {"vmware": {"mode": "trusted", "default": "trusted", "set": false, "mechs": [{"id": "write-tracking", "name": "…", "proven": true, "note": "…"}]}, …}}
```

| Key | Type | Meaning |
|---|---|---|
| `collector_auto_update` | bool | collectors are updated by themselves to the manager's release |
| `agent_auto_update` | bool | agents are updated by themselves |
| `skip_unused` | bool | unused areas of VMware disks are skipped (VMs added from now on) |
| `track_changes` | bool | changed-block tracking is switched on on VMware source VMs (VMs added from now on) |
| `guest_tools` | bool | the platform's guest tools are installed at the new VM's first start |
| `remove_old_tools` | bool | the old platform's guest tools (VMware Tools, open-vm-tools) are taken out of a migrated system; never of the source (a job's own param `remove_old_tools=off` keeps them) |
| `restore_ip` | bool | a migrated Windows gets its fixed IP settings back |
| `address_check` | bool | before a new VM is started, the manager looks whether its source's address answers on its network (a job's own param `address_check` wins) |
| `answer_look` | bool | after a cutover, the manager looks whether the new VM answers on its address, and its web sites as before |
| `check_tell_minutes` | number | minutes before a person is told that a migrated machine is not checked yet; 0: by how long the destination's new VMs take |
| `carry_tags` | bool | a source VM's tags are put on its new VM in SCP; only present when true |
| `windows_live_copies` | bool | ordinary copies of a Windows machine with the agent, whose record is trusted, are read while Windows runs, without shadow copies ([changes.md](changes.md), section 2.3); only present when true |
| `copies_per_host` | number | copies at the same time from one source host; 0: the manager finds it per host |
| `copies_per_host_max`, `copies_per_datastore_max`, `copies_per_site_max`, `copies_total_max`, `creates_per_destination_max`, `batch_parallel_max`, `handover_parallel_max` | number | the ceilings in use (the default when not set) |
| `source_free_pct`, `source_free_gib` | number | the floor kept free on a source datastore while a snapshot is held: the larger of this share and this amount |
| `ceilings` | list | each ceiling and the floor for a page: `{"key", "value", "default", "max", "set"}`; `set` says a person changed it. Capability `options.ceilings` |
| `archive_after_days` | number | days before a finished machine is archived |
| `time_zone` | string | the zone job names and times are shown in; `""`: the zone of whoever asks |
| `times` | object | how fast all copies go together, and when, as in [GET /api/times](#get-apitimes), where it is set; only present when it is |
| `site_times` | object | the same by the place that agents report from; only present when some are |
| `change_record` | object | per kind of source (`vmware`, `hyperv`, `nutanix`, `scp`, `linux`, `linux-old`: a running Linux with a kernel before 3.10, `windows`, `image`): `mode` in use (`off`, `checked`, `trusted`), `default`, `set`, and `mechs` (each record mechanism: `id`, `name`, `proven`: tested on a real system, `note`: one sentence, what it was tested with) |
| `keep_signins` | bool | platform sign-ins are kept on the data disk |
| `second_factor_required` | bool | admins, operators and the console password need a second factor, from their next sign-in; only present when true |
| `signins_kept` | bool | they really are (the switch is on and this manager's data survives a restart) |
| `persistent` | bool | the manager keeps its data on disk |
| `version` | string | the manager's release |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 403 | a named account that is not an admin | `your account viewer1 (read-only) may not GET /api/options` |

### POST /api/options

Changes settings: send only what changes. Answers the settings after the change, as
[GET /api/options](#get-apioptions). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `collector_auto_update`, `agent_auto_update`, `skip_unused`, `track_changes`, `guest_tools`, `remove_old_tools`, `restore_ip`, `address_check`, `answer_look`, `carry_tags`, `windows_live_copies`, `keep_signins`, `second_factor_required` | body | bool | | the switches of [GET /api/options](#get-apioptions) |
| `check_tell_minutes` | body | number | | 0 to 1440 |
| `copies_per_host` | body | number | | 1 to 16, or 0 to let the manager find it |
| `copies_per_host_max` | body | number | | 1 to 16, 0 for the default (4) |
| `copies_per_datastore_max`, `copies_per_site_max` | body | number | | 1 to 1000, 0 for the default (16) |
| `copies_total_max` | body | number | | 1 to 10000, 0 for the default (100) |
| `creates_per_destination_max` | body | number | | 1 to 100, 0 for the default (8) |
| `batch_parallel_max` | body | number | | readers a batch starts at once: 1 to 500, 0 for the default (32) |
| `handover_parallel_max` | body | number | | hand-overs to SCP at once in an operation: 1 to 100, 0 for the default (8) |
| `archive_after_days` | body | number | | 1 to 3650, 0 for the default (30) |
| `source_free_pct` | body | number | | 1 to 50, 0 for the default (5) |
| `source_free_gib` | body | number | | 1 to 100000, 0 for the default (10) |
| `time_zone` | body | string | | a zone name (`Asia/Bangkok`), an offset (`+07:00`), or `""` for the zone of whoever asks |
| `change_record` | body | object | | kind of source → `off`, `checked`, `trusted`, or `default` (or `""`) to go back to the default |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/options" -d '{"batch_parallel_max":16}'
```
```json
{"batch_parallel_max": 16, "ceilings": [… {"key": "batch_parallel_max", "value": 16, "default": 32, "max": 500, "set": true}, …], …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done | |
| 400 | body not JSON, or over 4 KiB | the decoder's message |
| 400 | a number out of range (the sentence names the setting) | `the most copies at once in all: a number from 1 to 10000, or 0 for the default` |
| 400 | `copies_per_host` out of range | `copies at the same time from one host: a number from 1 to 16, or 0 to let the manager find it` |
| 400 | `source_free_pct` out of range | `the per cent of a source datastore kept free while a snapshot is held: a number from 1 to 50, or 0 for the default` |
| 400 | `check_tell_minutes` out of range | `check_tell_minutes: 0 (by how long this destination's new VMs take) to 1440` |
| 400 | unknown zone | `time_zone: a zone name such as Asia/Bangkok, an offset such as +07:00, or empty for the zone of whoever asks (not "Mars/Olympus")` |
| 400 | unknown kind in `change_record` | `change_record: unknown kind of source "esx" (vmware, hyperv, nutanix, scp, linux, linux-old, windows, image)` |
| 400 | unknown mode in `change_record` | `change_record vmware: say off, checked, trusted or default` |
| 405 | not GET or POST | `this call takes GET or POST only` |
| 409 | `second_factor_required` on by somebody whose own sign-in has no second factor (the admin token as a Bearer token may) | `second_factor_required: set up the second factor of your own sign-in first, so that it is known to work before everybody needs one` |

Notes: every field is checked before any is applied: when one is refused, nothing of the request is
changed. A higher ceiling lets waiting copies start at once; the floor applies from the next copy that
starts. Every change is in the audit record (`settings.change`, with the values sent).

### GET /api/times

How fast copies go, and when ("Times and speed"): what is set for everything, for a source, a place, a
destination and a wave, and what it says now. What it does: [operations.md](operations.md), 8.6. A machine
has its own in its settings (`times` in [the job object](#the-job-object)). Admin. Capability `times`.

No parameters. The header `X-Hcimig-TZ` (a zone name or an offset) is the zone of whoever asks; `seen` is
given in it, unless `time_zone` is set in [the options](#get-apioptions).

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig-TZ: Asia/Bangkok' "$M/api/times"
```
```json
{"times": [
   {"for": "all", "now": "auto", "until": "2026-12-26T15:00:00Z", "copies": 3, "uses_mbps": 412.5,
    "times": {"rest": "auto", "rows": [{"from": "22:00", "to": "04:00", "do": "none"}], "zone": "Asia/Bangkok", "set": "2026-12-26T02:10:00Z"}},
   {"for": "source", "name": "vcenter-1", "now": "limit", "now_mbps": 50, "until": "2026-12-28T11:00:00Z", "copies": 2, "uses_mbps": 48.7,
    "times": {"rest": "auto", "rows": [{"days": ["mon", "tue", "wed", "thu", "fri"], "from": "08:00", "to": "18:00", "do": "limit", "mbps": 50}], "zone": "Asia/Bangkok", "set": "2026-12-26T02:12:00Z"}}],
 "machines": 1, "places": [{"name": "203.0.113.0", "machines": 4}], "zone": "Asia/Bangkok",
 "seen": [{"connection": "vcenter-2", "machines": 14, "days": 3, "from": "22:00", "to": "03:30"}]}
```

| Key | Type | Meaning |
|---|---|---|
| `times` | list | what is set: for everything, then sources, places, destinations and waves |
| `times[].for`, `name` | string | `all`; `source`: a connection; `site`: the machines with an agent that report from this place; `destination`; `wave` |
| `times[].times` | object | the setting, below |
| `times[].now`, `now_mbps`, `until` | string, int, time | what it says at the moment, and until when; no `until`: for ever |
| `times[].copies`, `uses_mbps` | int, number | the copies that run and that it holds for, final ones not counted, and what they send together, as far as they have said |
| `machines` | int | machines, not cut over, that have a setting of their own |
| `places` | list | the other sites from which agents report, and how many: the names for `site` |
| `zone` | string | the zone that rows set now would be in |
| `seen` | list | between `from` and `to` the copies of `machines` machines found another program at work on their source, on `days` different days; without `connection` where all machines come from one place. Empty where that was not seen on two days, where it is more than half of the day, and for sources for which somebody has set a time without copies |

The setting:

| Key | Type | Meaning |
|---|---|---|
| `rest` | string | what holds in the time that no row names: `auto` (the copies give way to the source's programs, its storage and what else goes over a line to another site: the default), `full` (they give way to nobody), `limit` (at most `mbps`), `none` (no copies) |
| `mbps` | int | with `limit`: 1 to 100000 Mbit/s, counted on the wire |
| `rows` | list | at most 20 rows, each `{"days", "from", "to", "do", "mbps"}` |
| `rows[].days` | list | `mon` to `sun`: the days on which the row begins; left out: every day |
| `rows[].from`, `to` | string | times of the clock in `zone`; an end that is not after the beginning is on the next day, and `24:00` is midnight |
| `rows[].do`, `mbps` | string, int | what holds then, as `rest` |
| `zone` | string | a zone name (`Asia/Bangkok`) or an offset (`+07:00`); left out without rows |
| `set` | time | when it was set. A copy that ran then is paused by a time without copies like one that runs when that begins |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 403 | a named account that is not an admin | `your account viewer1 (read-only) may not GET /api/times` |
| 405 | not GET or POST | `this call takes GET or POST only` |

All that say something for a copy hold together: nobody says `none`, it keeps to each limit, and whether it
gives way the nearest one says (machine, wave, source or place, destination, everything). The limit of a
machine or a wave is for each copy; any other is for all copies together, and they share it. A copy that runs
at a time without copies all the same (it has less than 10 minutes left, a person started it, a cutover needs
it) keeps to a limit that held until that time began.

The same with `hcimig ctl times`.

### POST /api/times

Sets how fast copies go, and when, for everything, a source, a place, a destination or a wave, or removes
it. It holds at once, also for copies that run (one whose program is older than the manager goes on as it
began: `speed_now.later` in [the job object](#the-job-object)). Answers like GET. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `for` | body | string | | `all`, `source`, `site`, `destination` or `wave` |
| `name` | body | string | | which one; none with `all` |
| `times` | body | object or null | null | the setting, as in [GET /api/times](#get-apitimes) (`zone`: that of whoever asks; `set` is not read); `null` removes it |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -H 'X-Hcimig-TZ: Asia/Bangkok' -X POST "$M/api/times" \
  -d '{"for":"source","name":"vcenter-1","times":{"rest":"auto","rows":[{"days":["mon","tue","wed","thu","fri"],"from":"08:00","to":"18:00","do":"limit","mbps":50}]}}'
```
```json
{"times": [{"for": "source", "name": "vcenter-1", "now": "limit", "now_mbps": 50, "until": "2026-12-28T11:00:00Z", "copies": 0, "uses_mbps": 0, "times": {…}}],
 "machines": 0, "places": [], "zone": "Asia/Bangkok", "seen": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set, or removed | |
| 400 | another `for` | `for: all, source, site, destination or wave (a machine has its own in its settings)` |
| 400 | no time in which copies may run | `this leaves no time for copies. To keep copies back until you want them, pause the machines` |
| 400 | two rows for one minute of the week | `rows 1 and 2 both say something for mon 17:59: end one of them where the other begins` |
| 400 | a row that is not right (the sentence names it) | `row 2: from: "25:00" is no time of the day: give it as 22:00` |
| 400 | unknown zone | `zone: a zone name such as Asia/Bangkok, an offset such as +07:00, or nothing for your own (not "Mars/Olympus")` |
| 403 | a named account that is not an admin | `your account viewer1 (read-only) may not POST /api/times` |
| 404 | no such connection, destination or wave | `there is no connection named "vcenter-9"` |
| 405 | not GET or POST | `this call takes GET or POST only` |

Notes: what is set goes with the connection, destination or wave that it is for: it stays when a destination or a
wave is renamed, and when a connection is signed in to again. Each change is in the audit record (`times.set`).

The same with `hcimig ctl times mon-fri 08:00-18:00 limit 50 --connection vcenter-1` and
`hcimig ctl times off --connection vcenter-1`.

### POST /api/times/ask

What a setting would come to, before it is set: when the first copy of a machine would be ready, or the
first copies of all machines of a source, a place, a destination, a wave or everything, and what others say
for the machine already. Nothing is changed. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `node` | body | string | | a machine that is about to be set up, with `destination`, `target`, `wave`, `disks` (the names of those that are copied; none: all), `empty_disks`, `raid_as_is` and `first_copy_at` as they would be in [POST /api/jobs](#post-apijobs) |
| `job` | body | string | | or a machine that is set up, with `empty_disks` where that would change |
| `for`, `name` | body | string | | or all machines of one of those in [POST /api/times](#post-apitimes) (admin) |
| `times` | body | object or null | null | the setting as it would be |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -H 'X-Hcimig-TZ: Asia/Bangkok' -X POST "$M/api/times/ask" \
  -d '{"node":"nweb01aaaa","times":{"rest":"none","rows":[{"from":"20:00","to":"06:00","do":"limit","mbps":100}]}}'
```
```json
{"first_copy": {"bytes": 1073741824000, "by": "limit", "start_at": "2026-12-26T13:00:00Z",
                "at": [{"mbps": 100, "at": "2026-12-28T18:07:00Z", "spells": 3, "nights": true}]},
 "holds": [{"for": "all", "now": "auto", "copies": 0, "uses_mbps": 0, "times": {"rest": "auto", "set": "2026-12-26T02:10:00Z"}}]}
```

| Key | Type | Meaning |
|---|---|---|
| `first_copy` | object or null | null: a copy has ended well already, or nothing holds the first one back and its source is near |
| `first_copy.bytes` | int | what it sends at the most |
| `first_copy.start_at` | time | when it begins, if not at once |
| `first_copy.at` | list | when it is ready, by what is left where it has begun: one entry, or two at two usual speeds of a line to another site, as long as no copy from there has shown one. Empty: that cannot be said |
| `first_copy.at[].mbps`, `least_mbps`, `at` | number, number, time | the speed that was counted with (for a part of the time no more than `least_mbps`), and when it is ready |
| `first_copy.at[].spells`, `nights` | int, bool | it runs in so many stretches of time, and each of them is a night |
| `first_copy.by` | string | where the speed is from: `limit`, `seen` (earlier copies from that site) or `usual` |
| `first_copy.never` | bool | what all say together leaves it no time |
| `machines` | int | with `for`: the machines that have no whole copy yet |
| `holds` | list | what others say for this machine, the nearest first, as `times` in [GET /api/times](#get-apitimes) |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 400 | a setting that is not right | as [POST /api/times](#post-apitimes) |
| 403 | `for` by a named account that is not an admin | `your account op1 may ask for one machine only` |
| 404 | no such machine | `no such machine`, `no such job` |
| 405 | not POST | `this call takes POST only` |

## Jobs

A job is one machine being migrated: its source, where its new VM goes, the
copies made so far and its cutover. These calls make a job, read it, and
change where it goes. Everything a job does later is a
[job action](#job-actions).

### POST /api/jobs

Makes a migration for one enrolled source. Nothing is copied and no VM is
made yet unless `auto_start` is true ("Save and start"): the new VM is then
made at once and the first copy starts when it reports in. Admin; operator
for a source, destination, wave and application group in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `source_node` | body | string | (required) | the id of an enrolled source (a node of kind `agent` with an inventory: an agent, a VM read through its platform, the boot image) |
| `destination` | body | string | see [How a destination is chosen](#how-a-destination-is-chosen-when-none-is-given) | a configured destination; `"manual"` for a VM a person makes by hand |
| `target` | body | object | none | where it goes when more than a destination is said: `destination`, `datastore`, `cards` (`[{"network", "ip"}]`, one per card in order), `networks` (source network → destination network, `"*"` for the rest; the networks of a source are in its `origin.networks`, for one read by its agent the subnets of its cards, `192.0.2.0/24`); for SCP `pool` (required for SCP), `tenant` (id or name; empty: nothing is handed over), `group` (id or name; empty: the default group), `create_group`, `storage_class` (taken from the tenant's quota when it has one class in the pool, else required), `scp` (only with several SCP connections); `ip` in `cards` only for a VPC subnet. See [A job's target after creation](#a-jobs-target-after-creation) |
| `name` | body | string | `mig_<source name>_<YYYYMMDD-HHMM>` | the new VM's name. The time is in the zone of Settings, else the zone in the header `X-Hcimig-TZ`, else UTC (capability `jobs.time-zone`) |
| `disks` | body | array of string | all disks but those on USB | the source disks to copy, by name: of `machine.disks`, and of `machine.usb_disks`, whose disks are copied only when they are named here |
| `cards` | body | array of string | the cards the source works with | the source's network cards that get a card on the new VM: names, or `<mac> <name>` where names repeat. Without it: those without a `left_out` in the source's `nics` |
| `empty_disks` | body | array of string | none | disks that the new VM gets **new and empty**: in their size and place, with the same partitions and file systems (letters, UUIDs, labels), without what is on them. A name that `disks` does not have is added to it. Refused, with the reason, for a disk that the system needs at its start or that hcimig cannot make again ([New and empty disks](#new-and-empty-disks)) |
| `raid_as_is` | body | bool | false | copy software RAID sets as they are; false turns them into plain disks where the reader can ([Software RAID as plain disks](#software-raid-as-plain-disks)) |
| `source_after` | body | string | `""` | what is done to the source at the cutover: `keep`, `disconnect` (its cards are disabled, it keeps running), `shutdown`; `""` = nothing chosen (nothing is done to it) |
| `shutdown_source` | body | bool | false | older form of `source_after: "shutdown"`, used only when `source_after` is empty |
| `start_destination` | body | bool | **false** | start the new VM at the end of the cutover. Left out, the new VM is left off after the cutover; the console and `hcimig ctl create` send `true` |
| `off_stays_off` | body | bool | false | with `start_destination`: when the source is switched off now, its new VM is left off too (`start_destination` of the job is then `false`, and `source_found_off` says why). It goes by the machine: once the source is seen running before its final copy is over, `start_destination` becomes `true` again. Counts for a VM read through its platform; not for a VM of an HCI, which has to be off to be read, a disk image, a destination that a person operates, or where the platform does not say whether the VM runs. The console and `hcimig ctl create` send `true` (`--start-if-off`: `false`) |
| `freeze` | body | bool | false | pause the source's writes for the final copy. Kept only for a Linux machine with the agent on its own system and a VMware VM; for any other source the job is made with `false` and its record says so (`hcimig ctl create` sends `true`) |
| `interval_min` | body | int | 0 | a copy every N minutes (0: no schedule) |
| `path` | body | string | `auto` | the data path: `auto`, `direct` or `relay` |
| `limit_mbps` | body | int | 0 | speed limit of the copies in Mbit/s (0: none) |
| `times` | body | object | | how fast its copies go, and when, as in [GET /api/times](#get-apitimes): it says the limit and the priority too, so it is given without `limit_mbps` and the param `copy_priority` |
| `first_copy_at` | body | time | at once | its first copy starts by itself then, not before, once its new VM is there; with `auto_start` that is made at once |
| `no_compress` | body | bool | false | send blocks uncompressed |
| `keep_mac` | body | bool | false | the new VM gets the source's MAC addresses |
| `keep_uuid` | body | bool | false | the new VM gets the source's hardware id (BIOS UUID): on HCI at the cutover, when the source is shut down or off by then; through SCP when the VM is made. Refused where hcimig does not make the VM, and where the id is not known |
| `keep_agent` | body | bool | false | leave the agent on the source after the cutover (by default it is removed) |
| `auto_start` | body | bool | false | "Save and start": make the new VM now and start the first copy when it reports in |
| `wave` | body | string | none | put the machine in this wave |
| `app_group` | body | string | none (or the group a matching mapping rule names) | put the machine in this application group; an admin's request makes the group when there is none of that name (a name of letters, digits, `. _ -`, at most 64) |
| `app_tier` | body | int | 1 | its place in the group's start order, 1 (first) to 20 |
| `params` | body | object of string | none | the job's own settings, below |

`params` takes only these keys (the same keys as `--set KEY=VALUE` of
`hcimig ctl create` and `ctl batch`, and `setup.params` of a batch):

| Key | Values | Meaning |
|---|---|---|
| `address_check` | `hold` (default), `warn`, `off` | before the new VM starts, its boot image looks whether an address of the source answers on its network. `hold`: the cutover then waits for a person; `warn`: recorded, started all the same; `off`: no look |
| `adapt` | `on`, `off` | `off`: the copied system is left as it is (no driver, ramdisk, name, network or tools change; software RAID is then copied as it is). `on`: adapted also on a destination that is a physical machine. Without it the system is adapted, except on a physical destination |
| `answer_look` | `on`, `off` | after the cutover the manager looks whether the new VM answers on its address (a few TCP connects), and its web sites as before; without it the setting in Settings counts |
| `catch_up` | `off` | no catch-up copies before the final copy of a cutover |
| `change_record` | `off`, `checked`, `trusted` | how far the source's record of what changed is trusted ([Trust in a source's record](#trust-in-a-sources-record-of-what-changed)). `trusted` is for an admin only |
| `copy_priority` | `low` (default), `normal` | `low`: the copies give way to other traffic on the link to the new VM (reference.md, "Reliability"), and those of an agent on a running machine, or of a Hyper-V host's, to that machine's own programs. `normal`: to neither. A final copy always runs at normal priority on the machine, and with `low` it keeps half of the link |
| `cpu` | a CPU model name | HCI: the CPU model of the new VM (default: the cluster's own) |
| `disk_bus` | e.g. `virtio`, `ide` | the new VM's disk type while it copies |
| `drop_dead_shadow_storage` | `on` (default), `off` | Windows: the unread stores of the source's shadow copies are deleted at the first start (`on`) or stay as files of zeros (`off`) |
| `firmware` | `bios`, `uefi` | only for a source that is a disk image file; refused for any other source |
| `guest_tools` | `off` | the platform's guest tools are not scheduled to install themselves |
| `net_shut` | `auto` (default), `on`, `off` | a Windows machine with the agent, with `shutdown` or `disconnect`: its network is shut for everything but hcimig from before the final copy until it is off (`on`), or it serves on until then (`off`). `auto`: as this release does it ([changes.md](changes.md), 2.5) |
| `network`, `networks`, `storage`, `storage_policy`, `preallocate` | as on the destination | the destination's placement settings for this machine (a [target](#a-jobs-target-after-creation) is the usual way) |
| `nic_model` | `virtio`, `e1000`, `rtl8139` | the model of the new VM's network cards while it copies and after the cutover. Without it: VirtIO while copying; after the cutover VirtIO when the system has the driver, else e1000 (RTL8139 for a Windows that knows only that card) |
| `nutanix_pd` | `auto` (default), `existing`, `off` | a Nutanix VM: how changes are tracked through a protection domain |
| `pair_wait` | `on` (default), `off` | `off`: the cutover does not wait while a machine that stands in for this one is off for its own, or not checked yet after it. It holds for both of the two ([Taking turns](#servers-that-stand-in-for-each-other)) |
| `pause_hold` | `on`, `off` | a Linux machine with the agent, with `freeze` and `shutdown` or `disconnect`: keep the writes paused from the final copy until its cards are down. Without it: on where a database was found or the machine is in an application group |
| `remove_old_tools` | `off`, `on` | `off`: the old platform's guest tools (VMware Tools, open-vm-tools) stay in the new VM as they were copied. Without it: the setting of [GET /api/options](#get-apioptions) |
| `restore_ip` | `off` | a Windows system's fixed IP settings are not put back on the new VM |
| `shadow_set` | `on` (default), `read-only`, `off` | a Windows agent reads all volumes from one shadow copy set (`on`) or one shadow copy per volume (`off`). `read-only`, for a test: one set of shadow copies that nobody writes into, not even the applications' writers ([changes.md](changes.md)) |
| `shutdown_order` | `after` | a VM read without an agent, with `shutdown` or `disconnect`: taken off after the cutover instead of before the final copy. A Windows machine with the agent, `net_shut` not chosen: its network stays open during the final copy |
| `start_by_hand` | `on` (default), `off` | the new VM starts the services that run on the source and are set to start by hand (a machine with the agent on its own system); `off`: it does not |
| `stop_services` | names | a machine with the agent on its own system only: services stopped for the final copy (Windows: right before it, but `NTDS` of a domain controller when it has ended if the network was shut for it; Linux: when little of it is left to read; the names `sc query` or `systemctl` shows; commas or semicolons between; at most 20). A Windows name can hold blanks and `( ) # + @` when the source's `knows` has `service-names`; of an agent that does not have it, and on Linux, a blank parts two names |
| `display` | `cirrus`, `std`, `qxl`, `vmware` | the new VM's display adapter after the cutover. Without it: Standard VGA for UEFI, for a Linux whose kernels that start have its driver (`bochs`) and for Windows 8, Server 2012 and later, else Cirrus. A UEFI VM never gets Cirrus |
| `tpm` | `on`, `off` | the new VM gets a TPM 2.0 (`on`) or none. Without it: a TPM 2.0 when the source has a TPM |
| `virtio` | `off` | keep the new VM on an IDE disk after the cutover (the same as the action [virtio](#post-apijobsidvirtio)) |
| `fix_linux`, `fix_windows`, `fix_names`, `fix_uefi`, `fix_rebuild_ramdisk`, `fix_linkdelay`, `fix_cloud_init`, `fix_disks_online` | `0`, `1` | switches of the adaptation: `0` leaves that part out. `fix_disks_online=0`: a migrated Windows keeps its new-disk policy and data disks may come up offline |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs" \
  -d '{"source_node":"smail010000","destination":"hci-a","source_after":"shutdown","start_destination":true,"off_stays_off":true,"freeze":true}'
```
```json
{"id": "jmail01dddd",
 "log": ["2026-12-11 15:20:46 +00:00 job created for source \"mail01\": 1 disk(s), firmware bios",
         "2026-12-11 15:20:46 +00:00 preflight: Windows: the Sangfor tools (vmTools) install themselves at the first start on HCI. The old platform's tools: VMware Tools, where the system has them, are then uninstalled from the new VM by hcimig (never from the source); …"]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | made; `log` holds what was said at creation (the pre-check's notes, "this source was migrated before") | |
| 400 | the body is not JSON | the decoder's message, e.g. `invalid character 'n' looking for beginning of object key string` |
| 400 | no such source, or not one that can be copied | `pick an enrolled source` |
| 400 | a `params` key of the destination | `a job may not set "url": it is a setting of the destination; change it on the destination (admin) or pick another destination` |
| 400 | a `params` key starting with `_` | `a job may not set "_x": keys starting with _ are the manager's own` |
| 400 | an unknown `params` key | `a job has no setting "colour"; the settings a job may have are adapt, address_check, …` |
| 400 | a `params` value out of its list | e.g. `a job's setting "address_check" is hold (…), warn (…) or off (…), not "maybe"` |
| 400 | `stop_services` on another kind of source | `stop_services: only for a machine with the hcimig agent on its own system (a VM read through its platform is shut down or disconnected before the final copy instead: source_after)` |
| 400 | `stop_services` on a Linux machine whose agent cannot | `stop_services: the hcimig agent on this machine is older than this setting for Linux: update it first (hcimig updates an installed agent by itself)` |
| 400 | `stop_services` with a name that the agent of this Windows does not take yet | `stop_services: the hcimig agent on this machine is too old for a service with the name "MSSQL$MICROSOFT##WID": update it first (hcimig updates an installed agent by itself)` |
| 400 | `firmware` on a source that is not an image file | `this source says how it starts (bios) and its new VM is made the same way; the setting firmware=uefi is for a source that is a disk image file only` |
| 400 | `source_after` not in its list | `the source at cutover: keep, disconnect or shutdown, not "reboot"` |
| 400 | `path` not in its list | `path: auto, direct or relay` |
| 400 | `limit_mbps` below 0 or over 100000 | `limit_mbps: a whole number of Mbit/s, 0 for no limit` |
| 400 | `interval_min` below 0 or over 43200 (30 days) | `interval_min: the minutes between scheduled copies, a whole number from 1 to 43200 (30 days), or 0 for no scheduled copies` |
| 400 | `disconnect` for a Nutanix VM whose reader is from an earlier release | `the reader of this Nutanix VM is from an earlier release and cannot take it off the network: update the collector that reads it, or choose to shut it down, or to leave it and disconnect its cards in Prism` |
| 400 | `disks` names no disk of the source | `none of the selected disks exist on the source: asked for "Hard disk 9"; the source has "Hard disk 1" (120.0 GiB). Give the disks by these names` |
| 400 | no destination given and several exist | `there are 2 destinations (hci-a, hci-b): say which one this machine goes to` |
| 400 | `destination` and `target.destination` differ | `destination "hci-a" and target destination "hci-b" differ: give one` |
| 400 | a tenant or VM group without a pool | `a tenant or a VM group is a place in SCP and needs the resource pool as well: name the pool, or leave tenant and group out to make the VM on the HCI itself` |
| 400 | unknown destination | `destination "hci-b" is not configured` |
| 400 | unknown wave | `there is no wave called "wave-9"` |
| 400 | an IDE new VM with more disks than IDE shows | `this machine has 5 disks and its new VM is asked for with IDE disks (disk_bus=ide): there its system sees only 3 of them (…)` |
| 400 | SCP's figures cannot be read | `reading SCP scp-a: <reason>` |
| 400 | a bad group name or tier, or the group cuts over | `an application group needs a name of letters, digits, . _ - (at most 64, no spaces)`, `a tier is a number from 1 to 20 (1 starts first)`, `application group shop is cutting over: nothing is added to it until that is over` |
| 403 | the account's scope (operator) | `your account operator1 may not add machines of vc-b`, `… may not migrate to destination hci-b`, `… may not migrate into SCP tenant t1`, `… may not use wave wave-2`, `your account operator1 may not set the change record to trusted: only an admin may` |
| 403 | an SCP target (given, or chosen by a rule, a wave or a default) whose tenant is outside an operator's scope; checked before anything SCP says about the pool or tenant is looked at, so the answer is the same whatever exists there | `your account operator1 may not migrate into that SCP resource pool and tenant: it is not in your account's scope` |
| 403 | `app_group` outside an operator's scope (also a group that does not exist) | `your account operator1 may not use application group nosuch` |
| 405 | any method but POST | `this call takes POST only` |
| 409 | the source has a job that is not done | `source "web01" already has job "web01_20261211-0900"` |

Notes: a source read through its platform is asked to look at its VM again
before the job is made (at most 15 s), unless its inventory is less than
30 s old; a reader that does not answer does not stop the job, and the
job's record says when its last look was (step `inventory`). The job's
`token` is never in an answer ([A job's token](#a-jobs-token)). Only the
keys above reach the destination's driver: a job stored earlier with
another key keeps it, but the destination's value is used. `GET
/api/jobs` is not a list: it answers 405; the list of machines is
[`GET /api/machines`](#get-apimachines).

The same with `hcimig ctl create --source mail01 --destination hci-a --source-after shutdown`.

### GET /api/jobs/{id}

One job, whole: the [job object](#the-job-object) with its whole log
(`log`, up to the last 200 lines), its passes, the cutover forecast, `pause_hold` and `net_shut` (as in
[GET /api/state](#get-apistate)), `vm_older` (the build of the boot image its new VM runs, only when
that is older than this manager) and its two nodes (source and new VM), so that a page about one
machine needs no other call. Any signed-in account for a job in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `handoff` | query | `1` | | add the hand-off record ([next entry](#get-apijobsidhandoff1)) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/jweb01aaaa"
```
```json
{"id": "jweb01aaaa", "name": "web01_20261211-0900", "state": "synced",
 "source_node": "sweb010000", "receiver": "rweb010000", "destination": "hci-a",
 "source_after": "keep", "start_destination": true, "freeze": true, "path": "auto",
 "vm": {"id": "4000001", "name": "web01_20261211-0900", "macs": ["fe:fc:fe:00:00:01"]},
 "cutover_forecast": {"reads": "all", "record": "trusted", "record_proven": true, "how": "VMware changed-block tracking", "last_copy_age_s": 4805, "why": "…"},
 "ok_copies": 1,
 "last_ok_pass": {"start": "2026-12-11T13:50:46Z", "seconds": 595, "ok": true, "final": false, "compared": 64424509440, "changed": 3221225472, "wire": 1073741824, …},
 "passes": [ … ], "pass_no": 1, "log_lines": 0,
 "nodes": [{"id": "sweb010000", "kind": "agent", "name": "web01", "online": true, "ips": ["192.0.2.21"], "machine": {…}, …},
           {"id": "rweb010000", "kind": "receiver", "name": "hcimig-web01", "online": true, "status": {"state": "waiting", …}, …}],
 …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the job | |
| 404 | no such job (an admin), or a job outside the account's scope | `no such job` / `not found` |

Notes: a removed job answers 404 here, but its trail and bundle stay
readable for an admin ([trail](#get-apijobsidtrail)). `failed_step` is
there only while the job is `failed`.

The same with `hcimig ctl job web01`.

### GET /api/jobs/{id}?handoff=1

The job as above, plus `handoff`: the hand-off record of the machine (what
was migrated, both machines' ids, cards and addresses, who cut over),
described under [the hand-off record](#the-hand-off-record). Only this call
carries it. Any signed-in account for a job in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/jweb01aaaa?handoff=1"
```
```json
{"id": "jweb01aaaa", "state": "synced", …,
 "handoff": {"job": "jweb01aaaa", "machine": "web01_20261211-0900", "firmware": "bios", "disks": [ … ], "source": { … }, "new_vm": { … }, …}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the job with `handoff` | |
| 404 | no such job, or outside the scope | `no such job` / `not found` |

### GET /api/jobs/{id}/cutover-check

What a cutover chosen now would do, worked out from the source's record
of what changed and the copies so far: whether it can start, the steps it
runs, how long it is expected to take, and what holds it. Nothing is
started. The answer is [the cutover check](#the-cutover-check). Any
signed-in account for a job in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/jweb01aaaa/cutover-check"
```
```json
{"job": "jweb01aaaa", "can": true, "steps": ["final"],
 "forecast": {"reads": "all", "record": "trusted", "record_proven": true, "last_copy_age_s": 4805, "why": "…"},
 "short_cutover": {"short": false, "how": "VMware changed-block tracking", "proven": true, "reads": "all", "record": "trusted", "record_from": "default", "why": "…"},
 "record": {"mode": "trusted", "from": "default", "proven": true, "kind": "vmware", "note": "…"},
 "roles": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the check | |
| 404 | no such job, or outside the scope | `no such job` / `not found` |

Notes: for a machine that goes into an SCP pool the manager asks SCP's
side as the start of a cutover does (tenant, group, networks, quota left);
`scp` then says why SCP would refuse it. See
[Why a cutover is refused](#why-a-cutover-is-refused).

### GET /api/jobs/{id}/cutover-time

What is known of a time for the cutover of this machine: in which hours around it least changes on the
source and in which most does, and whether the time itself is among the busiest. It comes from the copies
that ran: each says how much has changed since the one before it. And which jobs the source starts by itself about
then ([Scheduled jobs](#scheduled-jobs)). Nothing has to be set up, nothing is
started, and nothing waits for it. Any signed-in account for a job in its scope. Capability `cutover-time`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `at` | query | RFC 3339 time | now | the time that is asked about; one that is over counts as now |
| `X-Hcimig-TZ` | header | string | the manager's time zone | the zone whose hours and weekends count, such as `Asia/Bangkok` |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig-TZ: Asia/Bangkok' \
  "$M/api/jobs/jweb01aaaa/cutover-time?at=2026-12-22T21:30:00%2B07:00"
```
```json
{"at": "2026-12-22T14:30:00Z",
 "changes": {"days": 11, "machines": 1,
             "least": {"from": "2026-12-22T20:00:00Z", "to": "2026-12-22T22:00:00Z", "bytes": 80740352},
             "most": {"from": "2026-12-22T14:00:00Z", "to": "2026-12-22T16:00:00Z", "bytes": 7898923008},
             "busy": 1, "names": ["web01"], "bytes": 7898923008},
 "due": {"jobs": [{"name": "Day end", "at": "2026-12-22T15:00:00Z", "took_s": 2400}]},
 "take": "2026-12-22T20:00:00Z"}
```

| Field | Meaning |
|---|---|
| `at` | the time that the answer is about |
| `take` | a better time, a quarter of an hour within the quiet hours at which no job is due: the next one after `at`, else the last one before it. Where a job is due and no hours are known to be quiet, only one without a job. Absent: `at` is as good as any, or no better one is known within the day (of a wave: its window) |
| `due`, `own_times` | the jobs that a cutover at that time cuts into, and programs whose jobs do not show ([Scheduled jobs](#scheduled-jobs)) |
| `changes` | absent where the copies do not tell yet, or where it makes no difference: the busiest hours change less than 4 times as much as the quietest, or less than 50 MiB an hour more |
| `changes.days` | the copies of so many days say so, of the last 14 (of several machines: the fewest) |
| `changes.machines` | so many machines whose copies tell |
| `changes.unseen` | `weekend` or `workday`: no two such days are among them yet; they are taken to be like the others |
| `changes.least` | the quiet hours nearest to the time, at least two in a row: `from`, `to`, and `bytes`, what changes in an hour of them. They are looked for in the 24 hours that begin six hours before the time, not before now, and of a wave inside its window; of two that are as near, it is the later |
| `changes.least.busy` | machines that are near their own busiest then all the same, at most 3 names |
| `changes.most` | the hours in which most changes, in the same form |
| `changes.busy` | on so many machines at least half as much changes within an hour from the time as in their busiest hour; absent: on none |
| `changes.names`, `changes.bytes` | their names, at most 3, and what changes on them in an hour |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the answer | |
| 400 | `at` is no time | `at: "tonight" is not a time such as 2026-01-31T20:00:00+07:00` |
| 404 | no such job, or outside the scope | `no such job` / `not found` |

Notes: a copy tells in which hour something changed when the good copy before it began at most five hours
earlier. A verify, a copy that found the source's record wrong, and a source that is off do not count.
Of each hour of the day the middle of what was found on at least two days is taken, for working days and
weekends apart. Little change does not mean that nobody works on the machine.

### GET /api/jobs/{id}/trail

Every step of the job from every component (manager, source, new VM) as
events, oldest first. Without `since` it answers the last `limit` matching
events; with `since` the first `limit` after that time. Any signed-in
account for a job in its scope; an admin also for a removed job whose log
is still kept.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `level` | query | string | `info` | the lowest level shown: `debug` (also `all`, `trace`), `info`, `warn` (`warning`), `error` (`err`) |
| `step` | query | string | all | only this step and its sub-steps (`finalize` also gives `finalize.*`) |
| `since` | query | RFC 3339 time | | only events after it |
| `limit` | query | int | 2000 | at most this many events (at most 20000) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/japp01cccc/trail?limit=2"
```
```json
{"job": "japp01cccc", "more": true,
 "events": [
  {"t": "2026-12-11T15:20:46.956Z", "rt": "2026-12-11T15:20:46.956Z", "seq": 110, "level": "warn", "step": "api", "role": "manager", "nid": "manager", "node": "0baae24af29b", "job": "japp01cccc",
   "msg": "admin POST /api/jobs/japp01cccc/delete -> 400 (1ms) from 192.0.2.50:48466", "f": {"actor": "admin", "arg": "keep", "status": 400, …}},
  {"t": "2026-12-11T15:20:46.980Z", "seq": 119, "level": "info", "step": "api", "msg": "admin POST /api/jobs/japp01cccc/delete -> 200 (7ms) from 192.0.2.50:48466", …}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the events (`[]` when none match) | |
| 400 | `since` is not an RFC 3339 time | `since: an RFC 3339 time such as 2026-12-11T09:00:00Z (not "yesterday")` |
| 404 | no such job and no log of it | `no such job` (`not found` outside the scope) |

Notes: `more` is true when more events matched than were returned. Every
change made through the API on a job is in its trail too (step `api`).

The same with `hcimig ctl trail web01 [--level warn] [--step S] [--follow] [--json]`.

### GET /api/jobs/{id}/bundle

The diagnostics bundle of one job, a `.tar.gz` to attach to a support
request: `README.txt`, `steps.txt` (start reading here), `trail.txt`,
`trail.jsonl`, `job.json`, `nodes.json`, `manager-tail.jsonl`,
`nodes-tail.jsonl`, `versions.txt`, `os-results.jsonl`. Secrets are taken
out of the events. Any signed-in account for a job in its scope; an admin
also for a removed job whose log is still kept (its `job.json` then says
the job was removed).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -OJ "$M/api/jobs/jweb01aaaa/bundle"
```
```
HTTP 200
Content-Type: application/gzip
Content-Disposition: attachment; filename="hcimig-web01_20261211-0900-2026-12-11-1520.tar.gz"
Cache-Control: no-store
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the bundle | |
| 404 | no such job and no log of it | `no such job` (`not found` outside the scope) |
| 500 | the bundle could not be prepared | the reason |

Notes: the job's trail in the bundle is bounded (200 MiB before
compression, debug and progress lines past that left out); each tail file
keeps its newest 30 MiB.

The same with `hcimig ctl bundle web01 -o web01.tar.gz`.

### GET /api/jobs/{id}/vm-state

Whether the job's new VM runs, asked of its platform at this moment. Any
signed-in account for a job in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/japp01cccc/vm-state"
```
```json
{"power": "", "can_start": false}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the answer | |
| 404 | no such job, or outside the scope | `no such job` / `not found` |

Notes: `power` is the platform's word for the VM's power state; it is
`""` when hcimig cannot ask (no new VM yet, a destination a person
operates). `can_start`: hcimig can start this VM
([start-vm](#post-apijobsidstart-vm)). When the platform cannot be asked,
the answer is still 200 and carries `error` with the reason.

### GET /api/jobs/{id}/used-by

The machines that used the source and have not connected to the new VM yet,
all of them; the row `users` of the job's `check` names the first few. Any
signed-in account for a job in its scope. Capability `after-check.users`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/japp01cccc/used-by"
```
```json
{"of": 64, "back": 62, "missing": [
  {"addr": "192.0.2.140", "name": "print-01", "network": "192.0.2.0/24", "ports": [443, 445], "always": true},
  {"addr": "198.51.100.20", "network": "198.51.100.0/24", "ports": [443]}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the answer; `of` is 0 and `missing` empty where nothing is known of it (before the cutover, a source without the agent inside, a new system that has not reported) | |
| 404 | no such job, or outside the scope | `no such job` / `not found` |

Notes: `of` are the machines that used the source at the hours of the day and
the week in which the new VM has been up; `back`, how many of them have
connected to it. `over` is `true` when hcimig stopped looking (all are back,
or four days have passed). `name`: only of a machine that hcimig knows, and
of one that is new, or has a new address, after five minutes at the latest;
`network`: its /24, of IPv6 its /64; `ports`: those of the source it used and
has not connected to; `always`: it was connected day and night. An address is
kept as long as the migration is in the list.

### GET /api/jobs/{id}/calls

The machines that the source connects to itself by habit, and once it is cut
over which of them the new VM has reached; the row `calls` of the job's
`check` names the first few that it has not. Any signed-in account for a job
in its scope. Capability `after-check.calls`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/japp01cccc/calls"
```
```json
{"of": 2, "back": 1, "watched": 168, "calls": [
  {"addr": "192.0.2.21", "name": "shop-db", "network": "192.0.2.0/24", "port": 3306, "by": "php-fpm", "hours": 168, "reached": true},
  {"addr": "198.51.100.7", "network": "198.51.100.0/24", "port": 22, "by": "sftp", "hours": 63, "missing": true, "silent": true}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the answer; `calls` is empty where nothing is known of it (a source without the agent inside, or one that connects to nobody by habit) | |
| 404 | no such job, or outside the scope | `no such job` / `not found` |

Notes: by habit is a machine to which the source was connected in at least
half of the hours watched, or at one hour of the day on two days and more,
and on most of those watched. `watched`: so many hours of the last week the
source's agent has told of; `hours`: in so many of them it was connected.
`port` is absent for those that the other system hands out by itself (from
32768 on), which count as one; `by` is the program. `name`, `network`, `of`,
`back` and `over` as in [used-by](#get-apijobsidused-by); before the cutover
`of` is 0. `reached`: the new VM has connected to it. `missing`: it has not,
although it should have by now; `silent`: it has tried and got no answer.
`now`: the new VM still connects to this address of before a cutover, and
the machine has the one in `now` since. What goes by UDP is not seen, and a
connection that is refused at once only as not reached. hcimig connects to
none of them.

### PUT /api/jobs/{id}/target

Changes where a machine goes, until its cutover starts, with the checks of
creation (mapping order, the wave's target, tenant, networks, storage
class, SCP quota, the account's scope). Once the new VM exists its
destination, datastore and (outside SCP) networks stay; what the hand-over
to SCP does may still change. Admin; operator for a machine in its scope
(the new target must be in its scope too). Capability `jobs.target`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `remake` | query | `1` | | delete the new VM hcimig made, with its disks, and make it again with this target: the copies so far are lost, the job is `new` again and a planned cutover is dropped |
| body | body | object | | the target, as `target` in [POST /api/jobs](#post-apijobs): `destination`, `datastore`, `cards`, `networks`, or `pool`, `tenant`, `group`, `create_group`, `storage_class`, `scp`. A target without `datastore` keeps the VM's own |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X PUT "$M/api/jobs/japp01cccc/target" \
  -d '{"destination":"hci-a","datastore":"DS2"}'
```
```json
{"id": "japp01cccc", "destination": "hci-a",
 "target": {"destination": "hci-a", "datastore": "DS2", "cards": [{"source_network": "VM Network"}], "rule": "given"}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | changed | |
| 400 | an empty target | `give the target: a destination (with datastore and networks), or an SCP pool with tenant, group and networks` |
| 400 | the cutover has started (or its catch-up copy runs) | `the cutover has started or is over: the target cannot change any more` |
| 400 | the platform is being asked for the job | `the job is starting the new VM; try again in a moment` |
| 400 | the new VM exists and another destination is given | `the new VM already exists on hci-a: another destination needs a new VM. Make the new VM again with these settings (Change where it goes), which copies everything again` |
| 400 | the new VM exists and another datastore is given | `the new VM already exists on the datastore its destination chose, and hcimig does not move it: move it on the platform (storage migration), or make the new VM again with these settings (Change where it goes), which copies everything again` |
| 400 | the new VM exists and other networks are given (not SCP) | `the new VM already exists with its networks: change them on the destination, or make the new VM again with these settings (Change where it goes), which copies everything again` |
| 400 | `remake=1` while a copy runs | `a copy is running: stop it or wait for it, then make the new VM again` |
| 400 | `remake=1` on a destination a person operates | `hcimig does not operate this machine's destination: delete the VM you made on the platform, remove the machine and set it up again` |
| 400 | another destination while the machine has a test VM | `this machine has a test VM (erp-01-test): end the test first, so that it does not stay on the platform unnoticed` |
| 400 | the checks of creation | as in [POST /api/jobs](#post-apijobs) (unknown destination, tenant without a pool, SCP quota, …) |
| 403 | the new target is outside the account's scope (operator) | `your account operator1 may not migrate to destination hci-b` (as at creation) |
| 404 | no such job, or outside the scope | `no such job` |
| 405 | any method but PUT | `this call takes PUT only` |

Notes: the job's `made` says what the new VM was made with. The job's
record says what changed (step `job.target`).

The same with `hcimig ctl target web01 --destination hci-a --datastore DS2`
(for many machines: `hcimig ctl act set-target --ids … --yes`).

### POST /api/jobs/{id}/addresses

Gives the new VM another address than its source, for a machine that moves into
another network, until its cutover starts. hcimig writes it into the copied
system's own network settings at the cutover; the source is not changed. Admin;
operator for a machine in its scope. Capability `jobs.addresses`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `cards` | body | array | | the network cards to set. A card that is not named stays as it is |
| `cards[].card` | body | integer | | the card of the new VM, from 1; card *n* takes the place of card *n* of the source |
| `cards[].address` | body | string | `""` | an IPv4 address with the length of its network (`198.51.100.20/24`, or `198.51.100.20/255.255.255.0`). The length may be left out for an address in the network the card is on, or in the subnet of the SCP tenant it goes to. Empty: as on the source, and it is not asked about again |
| `cards[].gateway` | body | string | | empty: the router of the network the card is on, where the address is in that network; else none |
| `cards[].dns` | body | array of string | | empty: as on the source |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/japp01cccc/addresses" \
  -d '{"cards":[{"card":1,"address":"198.51.100.20/24","dns":["198.51.100.53"]}]}'
```
```json
{"id": "japp01cccc", "addresses": [
  {"card": 1, "source": ["192.0.2.31"], "source_gateway": "192.0.2.1", "network": "198.51.100.0/24", "router": "198.51.100.1",
   "address": "198.51.100.20/24", "gateway": "198.51.100.1", "dns": ["198.51.100.53"], "chosen": true}]}
```

The answer has every card, in the form of
[Another address on the new VM](#another-address-on-the-new-vm).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set | |
| 400 | the body is not JSON | the decoder's message |
| 400 | no card is given | `give the cards: {"cards": [{"card": 1, "address": "198.51.100.20/25", "gateway": "198.51.100.1"}]}. One without an address keeps the source's` |
| 400 | no such card, or one twice | `card 3: the new VM has 1 network card(s), counted from 1` / `card 1 is given twice` |
| 400 | not an address a machine can have | `card 1: "shop" is not an IPv4 address that a machine can have` / `card 1: 198.51.100.0 is the first or the last address of the network 198.51.100.0/24, which no machine can have` |
| 400 | the length of the network is needed and missing | `card 1: give 203.0.113.20 with the length of its network, for example 203.0.113.20/24` |
| 400 | the gateway does not fit | `card 1: the gateway 192.0.2.1 is not in the network 198.51.100.0/24 of the new address` |
| 400 | an SCP tenant: outside the subnet the card goes to, or another gateway than its own | `card 1: 192.0.2.9 is not in the subnet it goes to, 198.51.100.0/24` / `card 1: the gateway of the subnet 198.51.100.0/24 is 198.51.100.1` |
| 400 | another machine that is not cut over yet gets it on the same network | `card 1: 198.51.100.20 is the new address of web02_20261211-0900 as well, on the same network` |
| 400 | a cutover waits for a person after the new VM was switched to its own disk | `the cutover of this machine waits for a person, and the copied system has its addresses already. Give that cutover up first; then choose the address and cut over again` |
| 400 | a migration that leaves the copied system as it is | `this migration leaves the copied system as it is, so its address cannot be changed: change it on the new machine after the cutover` |
| 400 | the cutover has started or is over | `the cutover has started or is over: change the address on the new VM itself` |
| 400 | the platform is being asked for the job | as in [Job actions](#job-actions) |
| 404 | no such job, or outside the scope | `no such job` |
| 405 | any method but POST | `this call takes POST only` |

Notes: the job's record says what was set (step `job.addresses`) and, after the
final copy, that it stands in the copied system or why it does not (step
`address.new`). The audit record has it as `job.addresses`. The same with
`hcimig ctl address web01 198.51.100.20/24 --dns 198.51.100.53`; for many machines at once,
the columns `new_address`, `new_gateway` and `new_dns` of [a list](#the-plan-imported-list-object).

## Job actions

Everything done to an existing job is `POST /api/jobs/{id}/{action}`,
with one optional query parameter `arg`. A good order answers
`{"ok": true}`; what it started is then seen on the job
([GET /api/jobs/{id}](#get-apijobsid)) and in its trail. Admin; operator for
a machine in its scope; never a read-only account. The extra rules of
`takeover`, `change-record`, `set-wave`, `set-app-group` and `bind` are in
their entries.

| Purpose | Actions |
|---|---|
| copy | [sync](#post-apijobsidsync), [verify](#post-apijobsidverify), [start](#post-apijobsidstart), [stop](#post-apijobsidstop), [stop-retry](#post-apijobsidstop-retry), [pause](#post-apijobsidpause), [resume](#post-apijobsidresume), [provision](#post-apijobsidprovision), [bind](#post-apijobsidbind), [reimage](#post-apijobsidreimage), [remove-half-made](#post-apijobsidremove-half-made), [tidy-source](#post-apijobsidtidy-source), [accept-clock](#post-apijobsidaccept-clock), [source-take](#post-apijobsidsource-take), [claim-take / claim-keep / claim-recreate](#post-apijobsidclaim-take), [takeover](#post-apijobsidtakeover), [test-start](#post-apijobsidtest-start), [test-end](#post-apijobsidtest-end) |
| cutover | [cutover](#post-apijobsidcutover), [cutover-at](#post-apijobsidcutover-at), [accept-unreadable](#post-apijobsidaccept-unreadable), [accept-role](#post-apijobsidaccept-role), [accept-live](#post-apijobsidaccept-live), [accept-stay-behind](#post-apijobsidaccept-stay-behind), [accept-address](#post-apijobsidaccept-address), [start-from-copy](#post-apijobsidstart-from-copy), [boot](#post-apijobsidboot), [source-off](#post-apijobsidsource-off), [cut-power](#post-apijobsidcut-power) |
| after the cutover | [start-vm](#post-apijobsidstart-vm), [handover](#post-apijobsidhandover), [start-anyway](#post-apijobsidstart-anyway), [see-why](#post-apijobsidsee-why), [see-why-end](#post-apijobsidsee-why-end), [mark-checked](#post-apijobsidmark-checked), [old-off](#post-apijobsidold-off), [go-back](#post-apijobsidgo-back) |
| settings | [settings](#post-apijobsidsettings), [source-after](#post-apijobsidsource-after), [interval](#post-apijobsidinterval), [virtio](#post-apijobsidvirtio), [change-record](#post-apijobsidchange-record), [rename](#post-apijobsidrename), [set-wave](#post-apijobsidset-wave), [set-app-group](#post-apijobsidset-app-group) |
| housekeeping | [delete](#post-apijobsiddelete) |

Refusals that apply to every action:

| Status | When | The error a caller sees |
|---|---|---|
| 400 | the manager is asking the destination's platform for this job (10-20 s) | `hcimig is at work on this machine (starting the new VM): try again in a moment` |
| 400 | the machine is in the running cutover of its application group (allowed there: `rename`, `test-end`, `cut-power`, and `boot` / `source-off` for a new VM whose own start the group asked for and that is held or failed) | `the cutover of application group shop is running, and this machine is part of it. Use the group's page: try again, start the ones that are good, or give up` |
| 400 | hcimig looks why the new VM does not start ([see-why](#post-apijobsidsee-why); allowed there: `see-why-end`, `go-back`, `delete`, `rename`, `set-wave`, `set-app-group`, `cut-power`, `old-off`) | `hcimig is looking why the new VM does not start: wait until it is done, or end it on the machine's page` |
| 403 | a read-only account | `your account viewer1 (read-only) may not POST /api/jobs/japp01cccc/pause` |
| 404 | no such job (removed meanwhile) | `no such job` |
| 404 | a job outside an operator's scope | `not found` |
| 404 | an unknown action (also `ready`, `synced`, `failed`: these are states, not actions), or a path under a job that names nothing | `there is no call /api/jobs/japp01cccc/synced: a job has GET /api/jobs/{id}, its trail, bundle, vm-state, used-by, calls, cutover-check and cutover-time, PUT .../target, POST .../addresses and POST .../{action}` |
| 405 | an action with another method than POST; `/api/jobs/{id}` with another method than GET | `this call takes POST only` / `this call takes GET only` |

Every action is written to the audit record (`job.<action>`, with `arg`)
and to the job's trail. An action that is refused changes nothing: a pending
automatic retry stays, a paused machine stays paused, and a planned cutover
stays planned when `cutover` is refused. One that is done ends
a pending automatic retry when it starts something or stops it: `sync`, `start`,
`verify`, `reset-tracking`, `cutover`, `provision`, `bind`, `claim-recreate`,
`boot`, `source-off`, `start-vm`, `start-from-copy`, `go-back`, `stop`,
`stop-retry`, `pause` and `delete`. Every other action leaves it. `sync`,
`start`, `verify`, `reset-tracking`, `cutover`, `provision`, `resume`,
`accept-clock` and `start-from-copy` also end a pause.

### POST /api/jobs/{id}/sync

Starts a copy now. On a busy platform host the copy waits its turn and
starts by itself (the job then shows `queued_at`, `queued_behind`,
`queue_for`). Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `now`: this one copy does not wait its turn, nor for a time at which copies may run; also for a machine that waits already. A final copy from the same host or site still comes first |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/sync"
```
```json
{"ok": true}
```

When the copy waits its turn the answer says so, here and for `verify` and `start`:
`{"ok": true, "queued": true, "queue_for": "host esx-01.example.com", "queue_pos": 2, "queue_len": 5}`.
In a [time without copies](#get-apitimes), or before the time of a first copy, it says when the copy starts by itself, and there is no
place in a line: `{"ok": true, "queued": true, "queue_for": "a time for its copies", "queue_until": "2026-12-26T21:00:00Z"}`.

While the source, its reader or the new VM does not report in, the order is taken and the copy waits, however long
that takes. It starts by itself when that is back, and [stop](#post-apijobsidstop) takes it back. The answer says for
what it waits: `{"ok": true, "copy_waits": "the source is not reporting in"}`. Here and for `verify`, `start`,
`reset-tracking` and `accept-clock`; until 2026-12-27 such an order was refused.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started, or waiting its turn | |
| 400 | not `ready`, `synced` or `failed` | `no copy can start now: this machine is copying` |
| 400 | two machines claim to be its new VM | `Two machines say that they are the new VM of this migration: nothing is copied until you choose. Keep the first one, if you know the other (a clone, a test). If not, create the new VM again: then everything is copied again.` |
| 400 | the new VM is silent and another address claims to be it | `The new VM (192.0.2.5) is not reporting in since 14:05, and a machine with its network cards and boot image reports from another IP address, 192.0.2.77. ...` ([claim-take](#post-apijobsidclaim-take)) |
| 400 | no new VM is bound | `this machine has no new VM yet` |
| 400 | the new VM was made and has never reported in | `the new VM is not reporting in: check that it is on and was started from the hcimig boot image` |
| 400 | the new VM is still switched to its own disk after a given-up cutover | `the new VM is not reporting in: it is still switched to its own disk from the cutover that was given up. Restart the new VM from the hcimig image first (on the machine's page: Start it from the boot image again), then copy or cut over again` |
| 400 | the source's reader does not report, and a person has to do something first | a sentence that says what: the sign-in of its connection is missing, or the connection was removed |
| 400 | the source does not report while a cutover of this machine waits for a person | a sentence naming where its reader runs and what was asked of it |

Notes: an agent that is updating itself, or a collector being updated, is
waited for: the answer is 200 and `detail` says what the copy waits for.

The same with `hcimig ctl sync web01` (`hcimig ctl sync web01 now`).

### POST /api/jobs/{id}/verify

Starts the copy that compares everything: it re-reads the new VM's disks
instead of trusting its record of them and compares every block with the
source, repairing what differs. It takes as long as a first copy. Admin;
operator for a machine in its scope. See
[What a verify compares](#what-a-verify-compares).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/verify"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started | |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | as for [sync](#post-apijobsidsync) | `no copy can start now: this machine is copying`, … |

Notes: the job's `rehash_next` stays true until such a copy ends well; a
person who stops it ends the wish. A refused verify changes nothing: ask again when the job can copy. The same with `hcimig ctl verify web01`.

### POST /api/jobs/{id}/reset-tracking

For a VMware VM read through vSphere whose change tracking does not answer
(the job's `tracking_fail.dead`): starts a copy that first switches
changed-block tracking off and on again on the running source VM, then
compares every disk in full. The next backup that uses the tracking reads
the whole disks once. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/reset-tracking"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started | |
| 400 | not a VMware VM read through vSphere | `only the change tracking of a VMware VM that is read through vSphere can be reset` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | as for [sync](#post-apijobsidsync) | `no copy can start now: this machine is copying`, … |

The same with `hcimig ctl reset-tracking web01`.

### POST /api/jobs/{id}/update-agent

Updates the agent on the source to the manager's release now. An agent that
runs as the service updates itself; while the copies of its machine go by the
record of writes it holds in its memory, that waits until after the cutover
(the node's `updating.put_off`), because the record ends with its program and
the next copy then reads and compares every disk (about `updating.cost_s`
seconds). This call does not wait. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/update-agent"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the agent is asked at its next poll | |
| 400 | the source is not read by an agent that runs as the service | `this machine is not read by an hcimig agent that runs as its service: …` |
| 400 | the agent is not older than the manager | `the agent on web01 is not older than this manager (2026.12.24.0900)` |
| 400 | it does not report now | `the agent on web01 does not report now: it can be updated when it does` |
| 400 | a copy runs or is about to start, or a cutover runs or is near | `not now: a copy runs from this agent or is about to start, …` |

The same with `hcimig ctl update-agent web01`.

### POST /api/jobs/{id}/start

Starts the machine: a job without a new VM (state `new`, or `failed` with
no VM made) gets its new VM made first, in its line, as `auto_start` does,
and its first copy starts when the VM reports in; any other job starts a
copy as [sync](#post-apijobsidsync). Admin; operator for a machine in its
scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/japp01cccc/start"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the VM is being made, or a copy started | |
| 400 | no new VM and a destination a person operates | `create the new VM first (this destination is made by hand)` |
| 400 | as for [sync](#post-apijobsidsync) | |

### POST /api/jobs/{id}/stop

Stops the running copy: the source ends the pass and releases what it
holds, the new VM drops the session; blocks already copied are kept. The
cutover that was to follow that copy is taken back with it.

Where no copy runs, all that would start by itself on the machine is taken
back: a cutover that was ordered and waits before its first step (`cutover_waits`),
one whose planned time has come, a copy that waits its turn or for its source,
collector or reader, an automatic retry, the copy that was to go on after a
pause, and the first copy of a new VM that has not reported in (`auto_start`).
A cutover planned for a time to come and the schedule stay; a copy that was
stopped is not ordered again ahead of that cutover, which makes it itself.

A cutover that waits for a person (held by its source, an address or a hook,
or because the platform did not start the new VM) is given up instead:
nothing is started and the source is put back as it was before the
cutover. A platform that did not start the new VM is asked first whether the
VM runs after all, and has the VM ordered off, because that start may still be
to come (through SCP this can take a few minutes). Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jdb01bbbbb/stop"
```
```json
{"ok": true, "took_back": ["cutover"],
 "said": "the cutover ordered at 05:02 UTC is taken back. It waited: the new VM still reads its new disks through where nothing was copied (900.0 GiB left, about 102 min). Nothing was done to the source"}
```

| Key | Meaning |
|---|---|
| `took_back` | what was taken back besides a copy that ran, each where it applies: `cutover`, `copy` (one that waited), `first-copy`, `creation` (the new VM that a person ordered and that is not there yet), `retry` |
| `plan_stays` | the time of a planned cutover that stays; [cutover-at](#post-apijobsidcutover-at) with `off` takes it back |
| `plan_group` | that plan is the one of this application group |
| `said` | the same in words |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | asked (also when it was asked already), or a pending automatic retry was cancelled, or a copy that was given up because its source did not report is not taken up again | |
| 400 | nothing runs or waits | `no copy is running or waiting on this machine, and no cutover of it waits to begin` (and the planned cutover that stays, where there is one) |
| 400 | the new VM is adapting the copied system | `the copy cannot be stopped now: the copied system is being prepared to start on the new VM, and half of that would leave a system that does not start. It takes a few minutes; then the cutover goes on or can be given up` |
| 400 | the cutover waits for another reason after the switch (`hook_hold`, `source_hold`, a hand-over to SCP that failed), and somebody started the new VM on the platform: nothing was done | `nothing was given up: the new VM runs. Somebody started it on the platform, not hcimig, …` |
| 400 | `start_refused`, and the new VM runs after all: the job is `done` | `nothing was given up: the platform started the new VM after all, so the cutover is complete. …` |
| 400 | `start_refused`, and the platform does not answer, or does not take the order to keep the new VM off: nothing was done. The same call within 10 minutes is taken as the word of a person who looked there | `it is not certain that the new VM is off and stays off (<reason>), and the source must not be started beside it. Look on the platform: if the new VM is off, ask for this once more` |

Notes: the answer comes at once; the job shows `stopping` until the source
confirms or the manager closes the pass by itself. `hcimig ctl stop web01`
waits until the job is usable again.

### POST /api/jobs/{id}/stop-retry

Cancels a pending automatic retry after a lost connection (or a wait for
free space on the source datastore), also one that is due and waits for its
source, its collector, its reader or its turn. A copy that was given up because
its source did not report is not taken up again either, should it still run
there. Always answers 200. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/stop-retry"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | cancelled, or there was none | |

### POST /api/jobs/{id}/pause

Pauses one machine: nothing starts by itself (no scheduled copy, automatic
creation, retry or planned cutover) until it is resumed or a person starts
something on it. A copy under way is stopped, and the machine gives up its
place in a line; both go on with [resume](#post-apijobsidresume). A cutover
that was ordered and has not begun is taken back (`took_back` and `said` in
the answer, as for [stop](#post-apijobsidstop)). Admin; operator for a machine
in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/pause"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | paused (the job shows `paused: true`) | |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | the running copy cannot be stopped (adapting) | as for [stop](#post-apijobsidstop) |

### POST /api/jobs/{id}/resume

Ends a pause. The copy that the pause ended goes on, and so does one that
waited for its turn, for its source or for its next automatic try: once,
whoever had started it, and with what was asked of it (every block compared,
the change tracking reset). The cutover that was to follow it is not
started. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/resume"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | resumed (also when it was not paused) | |

### POST /api/jobs/{id}/provision

Makes the new VM on the destination and starts it from the hcimig boot
image; it reports in and is bound to the job (state `provisioned`, then
`ready`). On a destination a person operates nothing is made. Admin;
operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/japp01cccc/provision"
```
```json
{"ok": true}
```

An order that has to wait stands: the answer has `"creating": true` with the
reason in `detail`, and the new VM is made by itself later, also after a
restart of the manager ([stop](#post-apijobsidstop) takes it back). That is so
while the platform does not answer or has no room for it, while it is still
making the VM of an order before, and when the VM is being made already.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | made and started, or ordered (`creating`) | |
| 400 | not `new` or `failed` | `no new VM can be created now: this machine is copied and ready for its cutover` (in the words of its state) |
| 400 | it has one already (not on a destination a person operates) | `this machine has its new VM already (app01_20261211-0900, id 4000009). To have it report in again, start it from the boot image again. For another VM, remove the machine together with this one and set it up anew` |
| 400 | a failed creation may have left a VM | `the last try may have left a half-made VM (id 4000009, named "app01_20261211-0900") on HCI: delete it first (Delete the half-made VM on the machine's page; action remove-half-made), then create the VM again` |
| 400 | the destination's check or the platform refused | the reason; the job is then `failed` with `detail` `the new VM could not be created: …` |

Notes: a new VM that never reported in and that somebody deleted on the
platform is no reason against another one. The same with `hcimig ctl provision
app01`.

### POST /api/jobs/{id}/bind

Uses a VM that booted the hcimig image and reported in as this job's new
VM; its disks are overwritten by the copies. Admin; operator for a
machine in its scope, and only a new VM that is not another machine's
outside that scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | the node id of the new VM (a `receiver`) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/japp01cccc/bind?arg=rapp010000"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | bound | |
| 400 | no such receiver | `no such receiver` |
| 400 | a source started from the boot image | `that VM is a source VM started from hcimig's boot image: it is never used as a new VM` |
| 400 | a test copy | `that VM is the test copy of a new VM: it is never used as a new VM. End the test to remove it` |
| 400 | another job's new VM | `that new VM belongs to web01_20261211-0900: release it there first` |
| 400 | too small | `that VM's disks are too small or too few for this source` |
| 403 | an operator, and the VM is a machine's outside its scope | `your account operator1 may not use that new VM: it belongs to a machine outside your scope` |

The same with `hcimig ctl bind app01 <vm> --yes`, which says first what is known of that VM's disks
(`disk_data` in [GET /api/nodes](#get-apinodes)): the next copy writes over them.

### POST /api/jobs/{id}/reimage

Restarts the new VM from the manager's current boot image (after a manager
update, or to copy again after a given-up cutover). Admin; operator for a
machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/reimage"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | restarted | |
| 400 | no new VM | `this machine has no new VM yet` |
| 400 | not `provisioned`, `ready`, `synced` or `failed` | `the new VM cannot be restarted while the job is syncing` |
| 400 | the platform is working on it | `the new VM is busy: starting the new VM` |
| 400 | a destination a person operates | `hcimig does not operate this destination: download its boot image again on the machine's page and start the VM from it on the platform. What was copied stays, and the next copy compares everything once` |
| 400 | the platform refused | `the new VM could not be restarted from the current boot image: <reason>` |
| 400 | the cutover waits after the switch, and the new VM runs; `start_refused`, and the platform does not answer | as for [stop](#post-apijobsidstop); the new VM is left as it is |

Notes: the new VM loses its record of what is on its disks: the next copy
(or a cutover's compare first) compares everything. It is taken back when
it reports in, also from another address (`new_vm_addr`); a claim that
waited for a person while it was silent is settled by it. The same with
`hcimig ctl reimage web01`.

### POST /api/jobs/{id}/remove-half-made

Deletes the VM a failed creation may have left on the platform (only under
the name hcimig gave it), or, with `arg=gone`, clears the note on a
person's word that it was deleted by hand. Capability `machines.half-made`.
Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | `""`: delete it; `gone`: it is gone already, delete nothing |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/japp01cccc/remove-half-made"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | deleted (or gone already), the VM can be made again | |
| 400 | none on record | `this machine has no half-made VM on record` |
| 400 | hcimig cannot delete VMs there | `hcimig cannot delete a VM on this destination: delete VM 4000009 ("app01_20261211-0900") there by hand, then say it is gone (remove-half-made with gone)` |
| 400 | the platform refused | `the half-made VM was not deleted: <reason>` |
| 400 | another `arg` | `remove-half-made: no argument, or "gone" when it was deleted by hand` |

The same with `hcimig ctl remove-half-made app01 --yes [--gone]`.

### POST /api/jobs/{id}/tidy-source

Has the reader of the source try again now to remove what a copy could not remove from the source VM
(`source_left` on the job: a snapshot, a checkpoint, on Nutanix also an image or a volume group). Only
what the copy itself reported is removed, by its name or id. hcimig does this by itself as well: 5, 20 and
50 minutes after the copy, then less often, at least every six hours, and with the next copy. When the
reader finds nothing of it any more, `source_left` goes away. Operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | `""`: try again now; `gone`: it was removed by hand and the reader cannot look (it is gone too) |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the reader was told; the answer shows in `source_left` | |
| 400 | nothing is known to be left | `nothing of hcimig is known to be left on this source` |
| 400 | a copy or a cutover runs | `a copy or another step runs on this machine: ...` |
| 400 | the reader is silent, or older than this order | `the reader of this source is not reporting in: ...` |

The same with `hcimig ctl tidy-source app01 [--gone]`.

### POST /api/jobs/{id}/source-take

This job's source is silent, and a machine with its network card asks from
another network to go on as the source (`source_elsewhere`). Nothing it
says of itself shows that it is the same machine; where something does, it
is taken without a question. `source-take` is a person's word that it is,
after comparing the address with the one on the machine's own screen. It is
taken when it asks again, within about half a minute, with what was copied.
The word holds for that network (/24, /64) and ends when the machine does
not ask for ten minutes. While it is awaited, a claim from elsewhere
changes nothing. If it is another machine, there is nothing to do: it is
not let in. Admin; operator for a machine in its scope. Capability
`jobs.source-elsewhere`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/source-take"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | taken when it asks again | |
| 400 | nobody asks | `no machine asks from another network to go on as this migration's source any more` |
| 400 | the source reports: they are two | `the source reports in, so the machine at 198.51.100.7 is another one` |

The same with `hcimig ctl source-take web01 --yes`.

### POST /api/jobs/{id}/claim-take

Something other than hcimig restarted this job's new VM, and it came back
with another address: it is silent, a machine with its key and its network
cards reports from `claimed.from` without naming the hardware UUID it had
(with that it is taken without a question), and copying is paused. `claim-take` is a
person's word that this is the same VM, after comparing the address with
the one on the VM's console on the platform. It is bound with its next
report from that address, within about two minutes, with what was copied;
the next copy compares the disks once. A claim from yet another address is
asked about again. Admin; operator for a machine in its scope. Capability
`jobs.new-vm-address`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/claim-take"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | taken with its next report | |
| 400 | no claim | `no other machine claims this job's new VM` |
| 400 | the first one still reports: they are two | `the first new VM still reports in, so the machine at 192.0.2.77 is another one. ...` |

The same with `hcimig ctl claimed web01 take --yes` (`keep`, `recreate --yes` for
the two below).

### POST /api/jobs/{id}/claim-keep

Two machines claimed to be this job's new VM, and copying is paused.
`claim-keep` keeps the new VM that reported first and sets the other
claim aside. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/claim-keep"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | kept | |
| 400 | no claim | `no other machine claims this job's new VM` |
| 400 | the first one is silent | `there is no running new VM to keep. ...` ([claim-take](#post-apijobsidclaim-take), or [reimage](#post-apijobsidreimage)) |

### POST /api/jobs/{id}/claim-recreate

The other choice for a claimed new VM: the new VM hcimig made is deleted
on the destination and made again (with new addresses, so the other
machine no longer fits); the copies start again. Admin; operator for a
machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/claim-recreate"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | deleted and made again | |
| 400 | no claim | `no other machine claims this job's new VM` |
| 400 | not `provisioned`, `ready`, `synced` or `failed` | `the new VM cannot be recreated while the job is syncing` |
| 400 | the platform is working on it | `hcimig is at work on this machine (starting the new VM): try again in a moment` |
| 400 | a destination a person operates | `hcimig does not operate this destination: delete the new VM on the platform, create it again from a fresh boot image (the machine's page), then choose to keep it` |
| 400 | the platform refused | `the new VM could not be deleted: <reason>`, or a refusal of [provision](#post-apijobsidprovision) |

### POST /api/jobs/{id}/takeover

Another manager copied this machine and is gone for good: this manager's
next copy of this machine only removes that manager's snapshots of it. The
job lists the managers it took over from in `adopt`. Repeating it is
harmless. Admin only (it removes another manager's snapshots on the
source).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | the other manager's id: 8 hex digits, as the message names it |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/takeover?arg=aaaa1111"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded | |
| 400 | not 8 hex digits | `a manager id is 8 hex digits, as the message names it (got "xyz")` |
| 400 | this manager's own id | `that is this manager's own id` |
| 400 | a machine not read through VMware vSphere or Nutanix AHV (an agent, Hyper-V, HCI or SCP source) | `taking a machine over removes another manager's snapshots of a VM read through VMware vSphere or Nutanix AHV; this machine is not read that way, so there is nothing to take over` |
| 403 | an operator | `your account operator1 (operator) may not POST /api/jobs/jweb01aaaa/takeover` |

Notes: new VMs on HCI do not carry the manager's id; the job (destination,
`vm.id`) is the record of which manager made a VM. The same with
`hcimig ctl takeover web01 aaaa1111 --yes`; `hcimig ctl manager` prints
this manager's id.

### POST /api/jobs/{id}/test-start

A test start: the platform clones the new VM as it is after the last copy,
the clone is adapted and started with its network cards disconnected. The
source is not asked anything and the migration goes on. HCI only. Admin;
operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | `isolated`: your word that the test VM stays off every network production can reach; required for a machine found to be a domain controller |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/test-start"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the test VM is being made (the job's `test` shows it) | |
| 400 | another `arg` | `arg: empty, or "isolated" (the test VM's network cannot reach production: asked for a domain controller)` |
| 400 | a domain controller without `isolated` | `this machine is a domain controller: a test copy of it that reaches the other domain controllers, or their clients, damages the directory. hcimig starts the test VM without its network. Confirm that the test VM stays off every network that production can reach (test-start with arg isolated)` |
| 400 | a test VM exists | `this machine has a test VM already (web01-test): end that test first` |
| 400 | not `synced` | `a test start needs a finished copy and no copy running (the job is new): run a copy, then try again` |
| 400 | no new VM | `this machine has no new VM on a platform` |
| 400 | a destination that cannot clone | `a test start needs a destination hcimig can clone the new VM on (Sangfor HCI, signed in). On this destination: clone the new VM on the platform yourself while no copy runs, and note that the clone holds the copied system before its adaptation` |
| 400 | the new VM was restarted since the last copy | `the new VM does not hold the description of the copied machine (it was restarted since the last copy): run a copy, then try again` |
| 400 | no good copy yet | `no copy of this machine has ended well yet` |
| 400 | the last copy was stopped or paused | `the last copy was stopped before its end, and parts of it are on the new VM's disks: a test VM would have data of two different times. Run a copy, then try again` |
| 400 | the last copy of a Windows machine was read without shadow copies (`windows_live_copies`) | `the last copy was read while Windows was running, without shadow copies: files that were being written then may not fit together on the new VM. Choose "Copy changes now", and start the test when that copy is over` |

The same with `hcimig ctl test-start web01 [isolated]`.

### POST /api/jobs/{id}/test-end

Powers the test VM off and has the platform remove it (HCI: to its
Recycle Bin). Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/test-end"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 400 | no test VM | `this machine has no test VM` |
| 400 | the platform is working on it | `the platform is working on the test VM right now; try again in a moment` |
| 400 | a destination a person operates | `hcimig does not operate this destination: delete the test VM "web01-test" on the platform` |
| 400 | the platform refused | `the test VM web01-test could not be removed: <reason>` |

The same with `hcimig ctl test-end web01`.

### POST /api/jobs/{id}/cutover

Starts the cutover: a compare-everything copy or catch-up copies first
when needed (the source keeps running), then the final copy, the
adaptation of the copied system, the switch of the new VM to its own disk,
what was chosen for the source, and the start of the new VM. Read
[GET /api/jobs/{id}/cutover-check](#get-apijobsidcutover-check) first.
Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/cutover"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started, or ordered: it cannot begin yet and starts by itself as soon as it can. Then the answer has `cutover_waits` (what for: the new VM still reads its new disks, a collector or an agent updates itself, the source still ends another copy, a machine that stands in for it is off for its own cutover) and `until` (it is not started later than that); in the last case `cutover_waits_for` too (`job` and `name` of that machine, both `""` where it is not to be named) | |
| 400 | such a machine is away, and this one is not in sync | `the cutover was not started, and nothing was changed: web02, which stands in for web01, is being cut over. Ask for it again when that is over` |
| 400 | a copy runs | `a copy of this machine is running: a cutover can be ordered when it has ended (or stop the copy first); nothing was changed` |
| 400 | its catch-up copy runs already | `the cutover is already on its way: the copy before it is running, and the final copy follows by itself` |
| 400 | any other state but `ready`, `synced`, `failed` | `this machine is new: a cutover can start when it is ready, copied or failed` |
| 400 | the cutover hook before it did not agree | `<the hook's answer>. The cutover was not started; nothing was changed` |
| 400 | a domain controller whose source runs on, or volumes read without a shadow copy | the hold's `why` ([Machines with a role](#machines-with-a-role-domain-controllers-and-database-servers)) |
| 400 | SCP would not take the new VM | `SCP would not take the new VM: <reason>` |
| 400 | the copy cannot start | as for [sync](#post-apijobsidsync) |

Notes: a planned time is dropped. Nothing is changed when it is refused.
[Stop](#post-apijobsidstop) takes back a cutover that waits.
See [Why a cutover is refused](#why-a-cutover-is-refused). The same with
`hcimig ctl cutover web01 --yes`.

### POST /api/jobs/{id}/cutover-at

Plans the cutover for a time (a maintenance window), or drops the plan.
At that time it starts by itself if the machine is copied and its source
is online; if it cannot start within an hour of it, it is not started and
the job shows `plan_missed`. What comes up after this call and would refuse
the cutover until a person has settled it (volumes read live, a domain
controller, parts of the source that could not be read, …) is in the job's
`plan_held` as soon as it is known, and the machine is among those that need
somebody (cause `plan-held`). A cutover that broke off and is tried again by
itself is put off to that time. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | an RFC 3339 time within 60 days (`2026-12-13T15:00:00Z`), or `off` / empty to drop the plan (and the note of a missed one) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/cutover-at?arg=2026-12-13T15%3A00%3A00Z"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | planned (`cutover_plan`), or dropped | |
| 400 | not a time | `give the time as 2006-01-02T15:04:05+07:00` |
| 400 | a time, in or after the cutover | `the cutover has started or is over` |
| 400 | `off`, and the final copy has begun | `the cutover has begun: its page shows how to stop it (hcimig ctl stop web01)` |
| 400 | in the past | `that time is in the past` |
| 400 | too far | `that time is more than 60 days away` |
| 400 | a cutover then would be refused (a domain controller, volumes read live) | the hold's `why` |

Notes: with a record that is checked, the compare before the cutover
starts by itself so that it ends 15 minutes before the planned time
(`cutover_forecast.compare_at`), and otherwise a copy of what was written
since the last one when that will be more than an hour old by then
(`cutover_forecast.copy_at`). A final copy that could not start within an
hour of the planned time does not start by itself (`plan_missed`), nor does one
that would compare the whole disks when that was not known at this call
(`cutover_said`). `off` after the planned time takes the cutover back as long as only a copy before the
final one runs, waits or is tried again: that copy goes on, and no cutover follows it. The same with
`hcimig ctl plan web01 "2026-12-13 22:00"` (local time) or `off`.

### POST /api/jobs/{id}/accept-unreadable

The choice to cut over with zeros where the source could not be read
([Unreadable source ranges](#unreadable-source-ranges)). Admin; operator
for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `yes`: go on with zeros there; `no`: take it back |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/accept-unreadable?arg=yes"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded (`unreadable.accepted`, `accepted_at`) | |
| 400 | nothing was unreadable | `no copy of this machine found unreadable source ranges` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | another `arg` | `arg: "yes" (cut over with zeros where the source could not be read) or "no"` |

### POST /api/jobs/{id}/accept-role

A person's word to cut over a domain controller as the machine is set up
(its source running on the network until after the final copy). Admin;
operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `domain-controller`, or `off` to take it back |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/accept-role?arg=domain-controller"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded (`role_ack`) or taken back | |
| 400 | not found to be one | `this machine was not found to be a domain controller: there is nothing to confirm` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | another `arg` | `arg: "domain-controller" (go on with this domain controller as it is) or "off"` |

Notes: the word falls by itself when a later read no longer finds the
role. The same with `hcimig ctl accept-role web01 domain-controller|off`.

### POST /api/jobs/{id}/accept-live

A person's word to cut over a machine as it is although its copy may hold
data of more than one point in time: a Windows machine whose last copy read
volumes while Windows ran, without a shadow copy, and whose final copy cannot
read again at its end what is written there meanwhile (job field
`shadow_live`); a running Linux machine whose writes are not recorded and not
paused, or a machine, Linux or Windows, whose last final copy did not come to
one moment (job field `one_moment`). A Windows machine can have both: the
first `yes` is for `shadow_live`, another one for `one_moment`; `no` takes
back both.
`pause` is another word, for a Linux machine whose writes are not recorded
and are to be paused for its final copy, when all its copies after the first
took longer than its agent lets a pause last: the pause is tried all the
same. A final copy that is not through by then is not used.
Kept with who and when. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `yes`; `pause`; or `no` (also `off`) to take either back |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/accept-live?arg=yes"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded or taken back | |
| 400 | nothing to confirm | `the last copy of this machine read every volume from a shadow copy, or its writes are recorded: there is nothing to confirm` |
| 400 | `pause`, and the pause is not known to be too short | `nothing says that a pause of this machine's writes would end before its final copy does: there is nothing to confirm` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | another `arg` | `arg: "yes" (go on with the volumes read without a shadow copy) or "no"` |

Notes: a later copy that reads the same volumes so, or fewer of them, keeps
the word, one that reads others asks again, one that reads every volume from
a shadow copy ends the hold. For a Linux machine the word stands until a copy finds
the writes recorded again. `yes` does not stand for `pause`, nor the other
way; `pause` is used up by a final copy during which the pause ran out. The
same with `hcimig ctl accept-live web01 yes|no|pause`.

### POST /api/jobs/{id}/accept-stay-behind

A person's word that the disks a machine uses and no copy has stay behind
on purpose (`stay_behind` of the source's `machine`: a Nutanix VM's disks on
a volume group). Without it a cutover of such a machine is refused. Kept
with which disks, who and when (job field `stay_behind`). Admin; operator
for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `yes`, or `no` (also `off`) to take it back |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/accept-stay-behind?arg=yes"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded or taken back | |
| 400 | nothing to confirm | `every disk this machine uses is copied: there is nothing to confirm` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | another `arg` | `arg: "yes" (the disks that cannot be copied stay behind on purpose) or "no"` |

Notes: the word is for the disks the source has when it is given; one more
asks again. The same with `hcimig ctl accept-stay-behind web01 yes|no`.

### POST /api/jobs/{id}/accept-address

A person's word that a cutover does not wait although another machine on the
new VM's network has an IP address that the new VM is to get (`addr_ahead` of
the job). Without it a cutover waits before its first step until the address
is free. The look at the end of the final copy lets the new VM start beside
the same machine, and waits for any other. Admin; operator for a machine in
its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `yes`, or `no` (also `off`) to take it back |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/accept-address?arg=yes"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded or taken back | |
| 400 | nobody has the address | `no other machine is known to have an IP address that the new VM is to get: there is nothing to accept` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 400 | another `arg` | `arg: "yes" (cut over although another machine has an IP address that the new VM is to get) or "no"` |

Notes: the word is for the machines that have the addresses when it is given
(by their MAC addresses); another one asks again. A cutover that waits already
goes on within seconds. The same with `hcimig ctl accept-address web01 yes|no`.

### POST /api/jobs/{id}/accept-clock

A person's word to copy a running VMware VM although the clock of its ESXi
host differs from hcimig's; the copy starts, or waits for its turn. VMware Tools can set
the clock of a running VM to its host's time when a snapshot is taken and
again when it is removed, and a copy does both. So the first copy of such a
VM compares the two clocks before it does anything: more than a minute apart,
it ends as `failed` with `failed_step` `source.clock` and `host_clock` on the
job. Kept with who and when. Admin; operator for a machine in its scope.
Capability `jobs.host-clock`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/accept-clock"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded, and the copy starts | |
| 400 | the machine does not wait for it | `this machine's first copy does not wait for a word on the clock of its host` |
| 400 | the copy cannot start (as for [sync](#post-apijobsidsync)); nothing is recorded | `this machine has no new VM yet` |

Notes: asked once for a machine: later copies and the cutover write a line
in the record. After the clock was set right, [sync](#post-apijobsidsync)
(or `start` for many machines) looks again. Many machines at once:
[POST /api/machines/act](#post-apimachinesact) with `accept-clock` and the
filter `cause=failed:source.clock`. The same with
`hcimig ctl accept-clock web01`.

### POST /api/jobs/{id}/start-from-copy

Starts the new VM from the last copy that ended well, without a final one: for a source that is gone for good
before its cutover, or whose disks cannot be read any more. The copied system is adapted for the new VM, which
is then switched to its own disk and started as in any cutover. What was written on the source after that
copy is not on it. A source that does not report is sent nothing: it must stay off the network, as it has the
new VM's name and addresses. Taken only while the source does not report, or when its last copy failed and is
not tried again by itself, or only every hour; the job's `last_copy` says as of when the new VM would be. Admin; operator for a machine
in its scope. Capability `jobs.start-from-copy`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `yes`: you know what is lost, and the old machine stays off the network. `mixed`: that, and a later copy broke off after it had changed some of the new VM's disks. Without it the answer says what the order would do |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/start-from-copy?arg=yes"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the new VM prepares the copied system: `state` is `cutover` | |
| 400 | no `arg` | `this needs your word ("yes"): the new VM is started as the source was at 2026-12-11 13:50 UTC. What was written there after that is lost, and the old machine must stay off the network` |
| 400 | a later copy broke off after it had written | `a copy that began at 2026-12-11 21:00 UTC broke off after it had changed some of the new VM's disks: they hold parts from 2026-12-11 13:50 UTC and parts from then. The system may not start, and files and databases may be damaged. Make a snapshot of the new VM on its platform first; then order it with "mixed"` |
| 400 | the source can be copied | `the source reports in, and its last copy ended well: cut over instead. The final copy brings over what was written there since 2026-12-11 13:50 UTC` |
| 400 | nothing to start from | `no copy of this machine has ended well yet: there is nothing on the new VM to start from` |
| 400 | in or after a cutover, or while a copy runs | `a new VM is started from its last copy only before its cutover; this machine is cut over` |
| 400 | a cutover waits for a person. (One that was started this way itself, and waits before the switch for an address or because of its system, is taken: say with another address) | `the cutover of this machine waits for a person already, with all of its data on the new VM: start the new VM there, or give that cutover up first` |
| 400 | the new VM is silent | `the new VM is not reporting in. Start it from the hcimig boot image again (on this machine's page), and give this order when it reports: what was copied is kept on its disks` |
| 400 | unread areas | `4.0 MiB of the source could not be read in the last copy, and the new VM has zeros there: its data may be damaged. To start it all the same, say first that the zeros are accepted (on this machine's page)` |
| 400 | a domain controller | `this machine is a domain controller, and its last copy is an old state of the directory. When the domain has other domain controllers, do not start this one: remove it from the domain there and build a new one. When it was the only one, confirm that first (accept-role domain-controller)` |

Notes: when the source reports again before the new VM is started, the new VM is not started and the job is
`failed`; [cutover](#post-apijobsidcutover) then brings over what is new. When something answers at the source's
address, the job is `failed` with `failed_step` `address.look`, and [boot](#post-apijobsidboot) starts the
new VM. When the copied system could not be prepared, the first `boot` looks and is refused so. The hook before the start is asked, the one before the cutover is not. Many machines at once:
[POST /api/machines/act](#post-apimachinesact) with `start-from-copy` and the same `arg`. The same with
`hcimig ctl start-from-copy web01 --yes`.

### POST /api/jobs/{id}/mark-checked

A person's word that the new VM of a machine that is cut over is in order.
It is for what hcimig cannot find out by itself: IP settings typed in on
the console, a service that is meant to be gone, a network that the manager
cannot see. The [check after the cutover](#the-check-after-a-cutover-and-going-back)
becomes `checked`, whether it was `look` or `pending`, and the planned
cutovers of the machine's wave that waited because of it go on. The rows of
the check keep what they say. Kept in `check.person`: `by`, `at`, `note`,
and `was` and `why`, what the check said until then. The migration report
and its CSV (`checked_by`, `checked_at`, `checked_note`) name them. Nothing
changes on the source or on the new VM. Admin; operator for a machine in
its scope. Capability `jobs.mark-checked`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | a note: what was looked at or done. At most 500 characters |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/mark-checked?arg=address%20typed%20in"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | recorded | |
| 400 | the machine is not cut over | `only a machine that is cut over can be marked as checked; this one is copied and waiting for its cutover` |
| 400 | it is checked already | `this machine is checked: there is nothing to mark` / `this machine is marked as checked already` |
| 400 | a longer note | `the note has 612 characters: at most 500` |

Notes: the word is for what was found until then. When hcimig finds
something else later, the check is `look` again, and `person` stays.
A machine that was cut over by a release that made no check gets one with this word (`by_word`).
[go-back](#post-apijobsidgo-back) and a new cutover end the check and the
word with it. Many machines at once: [POST /api/machines/act](#post-apimachinesact)
with `mark-checked`, the note as `arg`. The same with
`hcimig ctl mark-checked web01 --arg "address typed in"`.

### POST /api/jobs/{id}/see-why

Has hcimig look why a new VM does not start. The VM is powered off and
started from the boot image, which only reads its disks; then it gets its
own disk back and is started again (docs/changes.md, 5.3). Answers at once;
`no_start` on the job says how far it is and what was found. When its system
does not come up afterwards either, the row `up` of the job's `check` is
`look` with what was found first. For a new machine on a platform that
hcimig does not operate a person does the switching (`no_start.hand`): its
boot image is `GET /dl/site.iso?job=<id>`. Admin; operator for a machine in
its scope. Capability `after-check.see-why`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/see-why"
```
```json
{"ok": true}
```

`no_start` on the job, some minutes later:

```json
{"state": "over", "at": "2026-12-26T09:20:11Z", "since": "2026-12-26T09:25:40Z",
 "started": "2026-12-26T08:31:02Z", "end": "looked",
 "detail": "the new VM has its own disk back and was started",
 "found": [{"code": "fstab",
   "text": "/etc/fstab wants UUID=5b0c6a7e-1f42-4c55-9d0e-2f6f1c1d7a90 at /export, and no disk of the new VM has it: Linux stops there in emergency mode",
   "do": "add that disk to the new VM. Or open its console, sign in as root, put # before that line of /etc/fstab and restart"}],
 "log_from": "journalctl", "log": "2026-12-26T08:33:10+0000 web01 systemd[1]: Timed out waiting for device ..."}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | begun | |
| 400 | the machine is not cut over | `only a new VM that is cut over can be looked at; this machine is copied and waiting for its cutover` |
| 400 | it is being looked at | `hcimig is looking at the new VM already` |
| 400 | its system is up | `the new VM's system is up: the new system itself reported to the manager at 2026-12-26 08:33 UTC (its first-start script)` |
| 400 | a person marked it as checked | `a person looked at the new VM and says that it is in order` |
| 400 | it was not started yet | `the new VM is not started yet: its hand-over to SCP has to end first` |
| 400 | its cards are disconnected | `the new VM's network cards are disconnected, and the boot image reports over the network: connect them first` |
| 400 | the source is on, and the new VM has its MAC addresses | `the source is on, and the new VM has its MAC addresses: from the boot image it would take the source's place on the network. Shut the source down first` |
| 400 | it was cut over by a release that made no check | `this machine was cut over by a version of hcimig that kept no record of its new VM's start` |

Notes: what is found later than the order is not an error of the call. A
platform that refuses, an image that never reports or cannot read the disks
end the look (`end`, `why`), and the new VM gets its own disk back as well.
The same with `hcimig ctl see-why web01 --yes`.

### POST /api/jobs/{id}/see-why-end

Ends a look of [see-why](#post-apijobsidsee-why) before it is done. The new
VM gets its own disk back and is started, as after a look that was done.
Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the new VM gets its own disk back (`no_start.state` `back`, then `over`) | |
| 400 | no look is under way | `hcimig is not looking at this machine's new VM` |
| 400 | it is over, and the VM is on its way back | `that is done: the new VM gets its own disk back and is started` |

### POST /api/jobs/{id}/boot

Starts the new VM of a cutover that stopped before the start: held because
the source was not confirmed off, because an address of the source
answered on the new VM's network, because its copied system may not start
there, because a cutover hook did not agree, because the platform did not
start the new VM (`start_refused`), because the platform did not switch it
to its own disk or nobody was signed in to it, or because the adaptation
failed after a complete final copy (then on the person's word that it may
not find its disks or network). In these last cases the cutover goes on
from there: the switch, the source as chosen, the start. A new VM that the platform says runs already, from its
own disk, is not switched or started again: the cutover is then finished.
Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | `""`: start it on your word. For a cutover held by an address: `look` (look again; the cutover goes on by itself when nobody answers). For one held by an address or by its source: `cards-off` (start it with its network cards disconnected, where `source_hold.cards_off` says that this destination can; [connect-cards](#post-apijobsidconnect-cards) connects them). `without-hook`: start it although the cutover hook before the start did not agree (otherwise the hook is asked again). `source-confirmed` and `address-clear` are the manager's own |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/boot"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started (or, with `look`, the look ordered) | |
| 400 | finished already | `the cutover is over: the new VM already starts from its own disk` |
| 400 | no stopped cutover | `the new VM can only be started by hand when a cutover stopped at that step; this machine is copied and waiting for its cutover. Use cutover` |
| 400 | nothing copied | `nothing was copied yet: the new VM has no system to start from. Run a copy, then cutover` |
| 400 | the last copy is not a finished final copy | `the last copy was not a finished final copy: the new VM's disks may be behind the source or half written. Run cutover again` |
| 400 | the person went back after the cutover | `a person went back after this machine's cutover, and its source went on working since: hcimig does not start the new VM from that copy again. Restart the new VM from the hcimig image and cut over again (the next copy compares everything and sends only what differs)` |
| 400 | the cutover was given up after its final copy | `the cutover of this machine was given up after its final copy (by a person, or with its application group), and its source went on working after that copy: the new VM is not started from it. Cut over again (the machine alone, or its group)` |
| 400 | other IP settings were chosen while the cutover waits for an address or because of its system (`source_hold.later`) | `other IP settings were chosen for the new VM since its system was prepared. Cut over again: that sets them` / `… Start it from its last copy again: that sets them` |
| 400 | `look` without an address hold, `cards-off` without any hold | `this machine's cutover does not wait because of an address that answered` |
| 400 | `cards-off` for one held by its source, where that is not possible | `this new VM cannot be started with its network cards disconnected through hcimig: start it when the source is off` |
| 400 | an address hold and another `arg` | `start the new VM of a cutover that waits for its address: look (…), cards-off (…) or nothing (start it), not "x"` |
| 400 | `look` while the boot image does not report | `the new VM's boot image is not reporting, so it cannot look again. …` |
| 400 | `look` while a look runs | `the new VM is already looking again: its answer comes within a minute` |
| 400 | `cards-off` where the destination cannot | `this destination cannot start a VM with its network cards disconnected through hcimig: …` |
| 400 | the services stopped for the final copy run again on the source; the same call once more starts the new VM from that copy | `the new VM was not started: the services stopped for the final copy run again on the source (…), and what they write is not on the new VM. … To start the new VM from this copy anyway, start it once more` |
| 400 | a domain controller whose source has not confirmed that its directory service stays stopped | `the new VM was not started: the source has not confirmed that the services stopped on it for the final copy stay stopped. It is a domain controller, … so the new VM cannot be started by hand here: it starts by itself as soon as the source has confirmed. …` |
| 400 | the platform did not switch the new VM, and the source worked on for more than 30 minutes after the final copy, or its writes or its network, held for that copy, were let go; the same call once more goes on from that copy | `the new VM was not started: the source was left running after the final copy, and it has worked on for 40 min since. What was written there since is not on the new VM. Cut over again: … To start the new VM from this copy anyway, start it once more` |
| 400 | the source ran again after the final copy | e.g. `the source was started again, not by hcimig (…) after the final copy, and it is not off now: the new VM is not started beside it. Shut the source down yourself, then start the new VM once more; or cut over again`; for a domain controller `the source, a domain controller, was started again … after the final copy: the new VM is not started from that copy. Cut over again, with the source off before the final copy` |
| 400 | the hook still does not agree | `<the hook's answer>. The new VM was not started` |

Notes: the job's record says that it was a person's word. The same with
`hcimig ctl boot web01 [--arg without-hook]` and
`hcimig ctl start-held web01 look | anyway --yes | cards-off --yes`. With
`cards-off` for a cutover held by its source the cutover goes on waiting
(`state` stays `failed`, `vm_cards_off.runs` is true): the cards are
connected, and the cutover ends, when the source is off or with
[connect-cards](#post-apijobsidconnect-cards).

### POST /api/jobs/{id}/connect-cards

Connects the network cards of a new VM that hcimig started with its cards
disconnected (`vm_cards_off`). A cutover that still waited for its source
ends with it, on your word. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/connect-cards"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the cards are connected | |
| 400 | hcimig did not disconnect them | `hcimig did not disconnect the network cards of this new VM` |
| 400 | a destination that cannot | `hcimig cannot connect network cards on this destination: connect them on the platform` |
| 400 | the platform refused | `the network cards of the new VM could not be connected: <reason>` (`vm_cards_off.error` keeps it) |

Notes: the same with `hcimig ctl start-held web01 connect --yes`.

### POST /api/jobs/{id}/source-off

For a cutover that waits because the source was not confirmed off: tells
the source again, waits for its word, then starts the new VM (or holds it
again). Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/source-off"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the source is off and the new VM started | |
| 400 | no such hold | `this machine does not wait for its source to go off` |
| 400 | the hold is for an address | `this machine's cutover waits because an address of the source answered on the new VM's network, before anything was ordered of the source: take the machine that answers off the network yourself, then choose Look again and start (or cut over again)` |
| 400 | the hold is for the services stopped on a source that is left at work | `this machine's cutover waits until its source has confirmed that the services stopped on it stay stopped, and goes on by itself then. The source is left at work, as chosen: there is nothing to tell it` |
| 400 | the source cannot be told | `the source cannot be told again from here (it is not reporting, or hcimig was removed from it): shut it down or disconnect it by hand, then start the new VM` |
| 400 | a destination a person operates | `hcimig does not operate this destination: start the VM on the platform` |
| 400 | still not confirmed | `the source is still not confirmed off: the new VM was not started. Check the source by hand, then start the new VM` |
| 400 | the platform refused the start | `the new VM is switched to its own disk but could not be started: <reason>. …`; the job is then `failed` with `start_refused` |

### POST /api/jobs/{id}/cut-power

Cuts the power of a source VM that was told to shut down and is still on (`source_shutting` on the job).
hcimig waits for one whose system still works, because it may be installing updates: this is a person's
order not to wait. What its system has not finished is lost, and a final copy made after that reads the disks
as after a power cut. Admin; operator for a machine in its scope. Capability `jobs.source-shutting`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/cut-power"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the source's reader is told (`source_shutting.cut_ordered`) | |
| 400 | the source is not at its shutdown | `the source is not being shut down now: hcimig does not cut its power` |
| 400 | nobody can carry it out | `the source cannot be switched off from here: its reader is not reporting in. Switch it off on its own platform` |

Notes: when it is off, `source_shutting` goes and `source_power_cut` says so with `why` `ordered`. When its platform
refused, `source_shutting.cut_failed` has its words, and hcimig goes on waiting. The same with
`hcimig ctl cut-power web01 --yes`.

### POST /api/jobs/{id}/old-off

Shuts the source of a machine that is cut over down: its own system is asked to, as at a cutover with
`source_after` `shutdown`. Nothing on it is deleted, and [go-back](#post-apijobsidgo-back) starts a VM again that is
read through its platform. Admin; operator for a machine in its scope. Capability `jobs.old-off`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/old-off"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | it is ordered (`old_vm.order` on the job); at most 20 VMs of a connection are shut down at a time, the others follow by themselves | |
| 400 | the machine is not cut over | `the source can be shut down here once this machine is cut over: until then it is the one at work` |
| 400 | its hand-over to SCP is open, so its new VM is off | `the new VM is not started yet (its hand-over to SCP failed): the source can be shut down here once it runs` |
| 400 | nothing to do | `the source is off already`, `the source is being shut down already`, `the source VM is no longer on its platform`, `the source is a disk image file: there is no machine to shut down` |
| 400 | hcimig has no way to it (`old_now.cannot_shut` says so beforehand) | `hcimig was removed from the source at the cutover: shut it down on the machine itself, or on its platform` |

Notes: how it goes on is in `old_now.state`: `going`, then `off`. When it did not work, the machine needs a look
(`source_unsure.found` `not-shut-down`), and the order can be given again. While the VM's system still works at its
shutdown, `source_shutting` is on the job with `then` `old`, and [cut-power](#post-apijobsidcut-power) ends that. For many machines:
[POST /api/machines/act](#post-apimachinesact) with `old-off`, where one with nothing to do is in `done` with
the note `unchanged`. The same with `hcimig ctl old-off web01 --yes`.

### POST /api/jobs/{id}/start-vm

Starts the new VM of a finished migration that is powered off (left off
by the job, or stopped since). From then on it is checked as after a
cutover: a `check` in the state `off`, or in `look` because the new VM was
found off, begins anew and is `pending`. For a job handed to
SCP it also asks SCP whether the VM runs and records it (`scp.verified`).
Admin; operator for a machine in its scope. The same with
`hcimig ctl start-vm web01 --yes`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/start-vm"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the platform took the order | |
| 400 | not finished | `the new VM can be started here once the migration is finished` |
| 400 | a destination a person operates | `hcimig does not operate this destination: start the VM on the platform` |
| 400 | the platform refused | `the new VM could not be started: <reason>` |

### POST /api/jobs/{id}/handover

SCP: hands the cut-over VM to its tenant, group and networks again (what
is done already is skipped; safe to repeat). After a hand-over that
failed, a successful one also starts the new VM when `start_destination`
is set. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/handover"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | handed over | |
| 400 | not through SCP | `this job is not handed to SCP` |
| 400 | not cut over yet | `the hand-over to SCP happens at the cutover: this job is not cut over yet` |
| 400 | the start is not possible | `the destination cannot start the new VM: start it on the platform` |
| 400 | SCP refused | SCP's reason |
| 400 | handed over, and the rest of the cutover stopped: the source runs again or is not confirmed off, a hook did not agree, the platform refused the start | the job's `detail`; it is then `failed` and waits as after any other cutover ([boot](#post-apijobsidboot), [stop](#post-apijobsidstop)) |

Notes: the new VM holds the source as it was at its final copy; when that
copy ended more than 10 minutes earlier and the source still reports in,
the job's record and `detail` say so. The same with
`hcimig ctl handover web01`.

### POST /api/jobs/{id}/start-anyway

After a hand-over to SCP that failed, starts the new VM without it (under
SCP's admin project, or in the tenant without its network). Admin;
operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/start-anyway"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started | |
| 400 | no failed hand-over waits | `only a cutover whose hand-over to SCP failed waits to be started` |
| 400 | the start is not possible | `the destination cannot start the new VM: start it on the platform` |
| 400 | the rest of the cutover stopped, as for [handover](#post-apijobsidhandover) | the job's `detail`; it is then `failed` and waits |

### POST /api/jobs/{id}/go-back

Goes back after a finished cutover: powers the new VM off through its
platform (not deleted, its disks untouched), then brings the source back
the way hcimig took it off. The job becomes `failed` with `failed_step`
`cutover.go-back` and the record `back`. Capability `after-check`. Admin;
operator for a machine in its scope. See
[The check after a cutover and going back](#the-check-after-a-cutover-and-going-back).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | (required) | the job's name, as confirmation |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/go-back?arg=web01_20261211-0900"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | gone back (read `back` on the job) | |
| 400 | no finished cutover | `there is no finished cutover to go back from` |
| 400 | the source was removed from hcimig | `hcimig no longer knows this machine's source (it was removed from hcimig): there is nothing it could bring back` |
| 400 | the source VM is gone from its platform | `the source VM is no longer on its platform: there is nothing to go back to` |
| 400 | without the name | `going back changes production machines: give the machine's name (web01_20261211-0900) as the argument to confirm` |
| 400 | a domain controller, with its name alone | the reason; `arg` is then the name, a space and `domain-controller` |
| 400 | the platform refused the power-off, or hcimig is not signed in there (nothing else was done). In the second case the same order within 10 minutes is taken as the word that you shut the new VM down there | `the new VM could not be powered off: <reason>. Nothing else was done and the source is left as it is. Shut the new VM down on the platform, then choose Go back again` |
| 400 | the job changed meanwhile | `the machine changed while its new VM was powered off: look at its page` |

The same with `hcimig ctl go-back web01 --arg web01_20261211-0900`.

### POST /api/jobs/{id}/settings

Changes a machine's settings after its set-up; a change holds from the
next copy (a copy that runs goes on as it started). Everything is checked
before anything is changed. Capability `jobs.settings` (`virtio`:
`settings.virtio`). Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | JSON object | | only what changes, from the keys below |

| Key | Type | Meaning |
|---|---|---|
| `times` | object or null | how fast its copies go, and when, as in [GET /api/times](#get-apitimes); null: nothing of its own. Not together with `limit_mbps` or `copy_priority` |
| `first_copy_at` | time or null | its first copy starts by itself then, not before: on a machine whose new VM is ready it is ordered with this; null: one that waits for such a time begins at once. Until that copy began |
| `limit_mbps` | int 0-100000 | speed limit (0: none); with rows in `times`: in the time that no row names |
| `path` | string | `auto`, `direct`, `relay` |
| `no_compress` | bool | send blocks uncompressed |
| `freeze` | bool | pause writes for the final copy (not set, and said, for a source hcimig cannot pause) |
| `empty_disks` | array of string | the whole list of disks that the new VM gets new and empty, of those that the migration has; `[]`: all are copied. Not while a copy runs. One that was new and empty until now is copied by the next copy; a cutover asked for before that makes this copy first |
| `start_destination`, `keep_agent` | bool | as in [POST /api/jobs](#post-apijobs). A `start_destination` given here stands, whatever the source does later (`source_found_off` goes) |
| `keep_mac` | bool | the new VM gets the source's MAC addresses (not for a VM a person made) |
| `keep_uuid` | bool | the new VM gets the source's hardware id, as in [POST /api/jobs](#post-apijobs) (through SCP only until the new VM is made) |
| `virtio` | bool | false keeps the new VM on an IDE disk after the cutover (as the action [virtio](#post-apijobsidvirtio)) |
| `pause_hold` | bool | the param `pause_hold` as `on`/`off`; only a Linux machine with the agent on its own system |
| `stop_services` | list of names, or one string | the param `stop_services`; `[]` for none |
| `shadow_set` | bool | the param `shadow_set` as `on`/`off` |
| `start_by_hand` | bool | the param `start_by_hand` as `on`/`off` |
| `nutanix_pd` | string | `auto`, `existing`, `off` (a Nutanix VM only) |
| `copy_priority` | string | `low`, `normal`: the param `copy_priority` (`times` with `rest` `auto`, `full`) |
| `net_shut` | string | `auto`, `on`, `off`: the param `net_shut`; `on` only for a Windows machine with the agent on its own system |
| `pair_wait` | bool | the param `pair_wait` as `on`/`off`. `true` also takes it back where it was switched off at a machine that stands in for this one |
| `cpus` | int 1-512 | the size the new VM is made with; until it is made |
| `memory_mb` | int | from 512; rounded up to a multiple of 512; until the VM is made |
| `display` | string | `auto`, `cirrus`, `std`, `qxl`, `vmware`: the display adapter after the cutover; until the cutover |
| `tpm` | string | `source`, `on`, `off`; until the VM is made |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST \
  "$M/api/jobs/jweb01aaaa/settings?arg=%7B%22limit_mbps%22%3A200%2C%22path%22%3A%22relay%22%7D"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | changed (the record says what: `settings changed, from the next copy: speed limit 200 Mbit/s; data path relay`) | |
| 400 | not a JSON object | `settings: give a JSON object with what changes, e.g. {"limit_mbps": 200, "path": "relay"}` |
| 400 | in or after the cutover | `the cutover has started or is over: these settings cannot change any more` |
| 400 | another key | `settings: "disks" cannot be changed here (these can: copy_priority, cpus, display, empty_disks, first_copy_at, freeze, keep_agent, keep_mac, keep_uuid, limit_mbps, memory_mb, net_shut, no_compress, nutanix_pd, pair_wait, path, pause_hold, shadow_set, start_by_hand, start_destination, stop_services, times, tpm, virtio)` |
| 400 | a size after the VM is made | `cpus: the new VM is already made with 2 CPU: change it on the platform after the cutover, or make the new VM again (Change where it goes)` |
| 400 | a value out of range | e.g. `limit_mbps: a whole number of Mbit/s, 0 for no limit`, `path: auto, direct or relay`, `keep_agent: true or false`, `cpus: a whole number from 1 to 512` |
| 400 | a key for another kind of source | e.g. `pause_hold: only for a Linux machine with the hcimig agent on its own system`, `nutanix_pd: only for a VM read from a Nutanix AHV cluster` |
| 400 | `keep_mac` cannot be done | e.g. `keep_mac: the new VM was made by hand with its cards: set their MAC addresses on the platform`; for a source on HCI `the new VM cannot keep the MAC addresses of <VM>: …` |
| 400 | `tpm` after the VM is made | `tpm: the new VM is already made: turn its TPM on or off on the platform (Sangfor HCI: Enable TPM 2.0, with the VM powered off), or make the new VM again (Change where it goes)` |

Notes: for many machines at once use `POST /api/machines/act` with action
`settings` and `arg` as an object.

### POST /api/jobs/{id}/source-after

What is done to the source at the cutover: a person's choice, never a
default. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | `keep`, `disconnect`, `shutdown`; `""` takes the choice back (in a wave, the wave's choice holds again) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/source-after?arg=shutdown"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | changed | |
| 400 | another value | `the source at cutover: keep, disconnect or shutdown, not "reboot"` |
| 400 | in or after the cutover | `the cutover has started or is over: what happens to the source can no longer be changed here` |
| 400 | `disconnect` for a Nutanix VM whose reader is from an earlier release | `the reader of this Nutanix VM is from an earlier release and cannot take it off the network: update the collector that reads it, or choose to shut it down, or to leave it and disconnect its cards in Prism` |

The same with `hcimig ctl source-after web01 shutdown`.

### POST /api/jobs/{id}/interval

A copy on a schedule. Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | int | | minutes between copies, at most 43200 (30 days); 0 turns the schedule off |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/interval?arg=60"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set (the next copy is due `arg` minutes from now) | |
| 400 | not a whole number from 0 to 43200 | `interval_min: the minutes between scheduled copies, a whole number from 1 to 43200 (30 days), or 0 for no scheduled copies` |

Notes: the interval is the
person's own choice for the machine: a wave's interval no longer changes
it, and a copy that stops its VM for long does not either (`daily` of [the job](#the-job-object)).
The next scheduled copy never comes sooner than the last copy took.
The same with `hcimig ctl interval web01 60`.

### POST /api/jobs/{id}/virtio

The new VM's disk type after the cutover. Admin; operator for a machine in
its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `off`: keep the new VM on an IDE disk whatever the adaptation finds; `on`: the normal rule (VirtIO when the system has the driver) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/virtio?arg=off"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set | |
| 400 | another value | `virtio: say on or off` |
| 400 | in or after the cutover | `the cutover has started or is over: change the disk type of the VM in HCI` |
| 400 | `off` with more disks than IDE shows | `this machine has 5 disks: on IDE disks the system of its new VM sees only 3 of them (IDE has four places and the CD drive takes one), so the new VM cannot be kept on IDE` |

The same with `hcimig ctl virtio web01 on|off`.

### POST /api/jobs/{id}/change-record

How far this machine's record of what changed is trusted
([Trust in a source's record](#trust-in-a-sources-record-of-what-changed)),
stored as `params.change_record`. Admin; operator for a machine in its
scope, except `trusted`, which is for an admin only.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | `off`, `checked`, `trusted`, or `default` (or empty) to go back to Settings |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/change-record?arg=checked"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set | |
| 400 | another value | `change-record: say off, checked, trusted or default` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 403 | `trusted` by an operator | `your account operator1 may not set the change record to trusted: only an admin may` |

### POST /api/jobs/{id}/rename

The new VM's name, until the VM is made. Admin; operator for a machine in
its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | | the new name (at most 80 characters) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/japp01cccc/rename?arg=app01-new"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | renamed (or the same name) | |
| 400 | empty | `give the new VM's name` |
| 400 | too long | `the name is longer than 80 characters` |
| 400 | `/`, `\` or a control character | `the name cannot contain / \ or control characters` |
| 400 | the VM is made | `the new VM exists already as web01_20261211-0900: rename it on the platform` |
| 400 | in or after the cutover | `the cutover has started or is over` |

### POST /api/jobs/{id}/set-wave

Puts the machine in a wave, moves it to another, or takes it out (`arg`
empty). A cutover planned while it was in a wave is cancelled when it leaves that wave, also straight
into another one; the machine's record says so.
Admin; operator for a machine in its scope, and only into a wave in its
scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | the wave's name; empty takes it out |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/set-wave?arg=wave-1"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set | |
| 400 | no such wave | `there is no wave called "wave-9"` |
| 400 | in or after the cutover | `the cutover has started or is over` |
| 403 | an operator, a wave outside its scope | `your account operator1 may not use wave wave-2` |

Notes: the machine takes the wave's settings it has no own choice for
(`wave_gave`).

### POST /api/jobs/{id}/set-app-group

Puts the machine in an application group (with its tier), or takes it out.
The group must exist. Capability `app-groups`. Admin; operator for a
machine in its scope, and only a group whose machines are all in its
scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | `shop` or `shop:2` (tier 1 to 20, 1 starts first; without a tier the machine keeps its own, else 1); empty takes it out |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/set-app-group?arg=shop:2"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set | |
| 400 | a malformed `arg` | `give the application group as "name" or "name:tier", the tier a number from 1` |
| 400 | a tier out of range | `a tier is a number from 1 to 20 (1 starts first)` |
| 400 | no such group | `there is no application group called "nosuch"` |
| 400 | the group cuts over | `application group shop is cutting over: nothing is added to it until that is over` / `… its machines stay as they are until that is over` |
| 400 | cut over already | `this machine is cut over already: a group orders cutovers that are still to come` |
| 400 | cutting over | `this machine is cutting over: put it into a group before or after` |
| 400 | in another group | `already in application group erp: a machine is in one group at most (take it out there first)` |
| 403 | an operator, a group outside its scope | `your account operator1 may not use application group nosuch` |

### POST /api/jobs/{id}/delete

Removes the machine from hcimig. Without `arg` its new VM stays on the
platform (the manager's log says where); with `with-vm` the new VM hcimig
made is deleted with its disks (never a finished migration's). A source
that was shut down or taken off the network for a cutover that did not
happen is put back first, and services stopped on it are started again.
Admin; operator for a machine in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the job id |
| `arg` | query | string | `""` | `with-vm`: delete the new VM hcimig made as well |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/japp01cccc/delete"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 400 | a copy or the cutover runs | `a copy of this machine is running: stop it first, or wait until it ends` |
| 400 | a test VM exists | `this machine has a test VM (web01-test): end the test first, so that it does not stay on the platform unnoticed` |
| 400 | the cutover waits after the switch, and the new VM runs; `start_refused`, and the platform does not answer | as for [stop](#post-apijobsidstop); nothing is removed |
| 400 | another `arg` | `delete: no argument, or "with-vm" to delete the new VM hcimig made as well` |
| 400 | `with-vm` on a finished migration | `this migration is finished: its new VM is the machine in use now, and hcimig does not delete it. Remove the machine from the list without it` |
| 400 | `with-vm` and the VM cannot be deleted | `the new VM was not deleted (<reason>): remove the machine without it, and delete the VM on the platform` |

Notes: the job's log and trail stay readable for an admin until they age
out ([trail](#get-apijobsidtrail)). The same with
`hcimig ctl delete app01 --yes [--with-vm]`.

## Actions on many machines

One action on many machines at once, chosen by id or by the filter of the list. Most actions are done
before the answer; a hand-over to SCP and a removal with the new VM run as an operation that the
caller follows.

### POST /api/machines/act

Does one action on each machine named by `ids`, or on each machine a filter of
[GET /api/machines](#get-apimachines) matches, and says machine by machine what was done and what was
refused. Admin; operator for the machines in its scope (a machine outside it is refused as `no such
machine`). Capability `machines.act`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `action` | body | string | | one of the actions below |
| `arg` | body | string or object | | the action's argument; for `set-target` and `settings` a JSON object (or a string holding one) |
| `ids` | body | list | | machine ids (job ids; a source without a job is refused) |
| `filter` | body | object | | the parameters of [GET /api/machines](#get-apimachines), each a list: `{"cluster": ["cl-1"], "group": ["to-start"]}` |
| `expect` | body | number | | with `filter`, required: the number of machines the caller saw it match |

Give either `ids` or `filter`, not both.

| `action` | `arg` | What it does on each machine | The same for one job |
|---|---|---|---|
| `start` | none | a machine whose new VM hcimig creates: created in its line, then its first copy; otherwise a copy now (or in its turn) | [POST /api/jobs/{id}/start](#post-apijobsidstart) |
| `plan-cutover` | an RFC 3339 time (within 60 days), or `off` (or `""`) to drop the plan and clear a "missed" note | the cutover starts by itself then; a machine of an application group is refused a time here (plan the group, or that machine alone by its own call) | [POST /api/jobs/{id}/cutover-at](#post-apijobsidcutover-at) |
| `source-after` | `keep`, `disconnect`, `shutdown`, or `""` to take the choice back | what is done to the source at the cutover | [POST /api/jobs/{id}/source-after](#post-apijobsidsource-after) |
| `pause` | none | stops a copy under way or waiting its turn; nothing starts by itself (schedule, creation, retry, planned cutover) until resumed | [POST /api/jobs/{id}/pause](#post-apijobsidpause) |
| `stop` | none | stops the copy that runs and takes back what waits and would start by itself; a planned cutover and the schedule stay (capability `act.stop`) | [POST /api/jobs/{id}/stop](#post-apijobsidstop) |
| `resume` | none | ends the pause, and the copy that it ended goes on (any start, copy or cutover a person orders ends the pause too) | [POST /api/jobs/{id}/resume](#post-apijobsidresume) |
| `remove` | none, or `with-vm` | removes the machine from hcimig; with `with-vm` also deletes the new VM hcimig made, and then runs as an operation (capability `act.remove-with-vm`). `with-vm` is refused for a machine that went back after its cutover: its new VM holds what was written in between, and goes with that machine alone | [POST /api/jobs/{id}/delete](#post-apijobsiddelete) |
| `set-wave` | the wave, or `""` to take the machine out | puts the machine in the wave | [POST /api/jobs/{id}/set-wave](#post-apijobsidset-wave) |
| `set-app-group` | `<group>` or `<group>:<tier>`, or `""` to take it out | puts the machine in the application group | [POST /api/jobs/{id}/set-app-group](#post-apijobsidset-app-group) |
| `handover` | none | SCP: hands the cut-over VM to its tenant, group and networks again; runs as an operation | [POST /api/jobs/{id}/handover](#post-apijobsidhandover) |
| `start-anyway` | none | SCP: starts a VM whose hand-over failed where it is | [POST /api/jobs/{id}/start-anyway](#post-apijobsidstart-anyway) |
| `accept-clock` | none | VMware: copies a machine whose first copy waits because its host's clock differs from hcimig's (capability `jobs.host-clock`) | [POST /api/jobs/{id}/accept-clock](#post-apijobsidaccept-clock) |
| `start-from-copy` | `yes` or `mixed` | the sources are gone: starts the new VMs from their last good copies, without a final one (capability `jobs.start-from-copy`) | [POST /api/jobs/{id}/start-from-copy](#post-apijobsidstart-from-copy) |
| `mark-checked` | none, or a note | a person's word that the new VMs are in order after their cutover (capability `jobs.mark-checked`) | [POST /api/jobs/{id}/mark-checked](#post-apijobsidmark-checked) |
| `old-off` | none | the sources of machines that are cut over are shut down, a few at a time; one with nothing to do has the note `unchanged` (capability `jobs.old-off`) | [POST /api/jobs/{id}/old-off](#post-apijobsidold-off) |
| `set-target` | the target as JSON, see [the target](#the-target) | changes where the machine goes, until its cutover starts (capability `act.target-object` for an object) | [PUT /api/jobs/{id}/target](#put-apijobsidtarget) |
| `verify` | none | a copy that reads and compares every block of the new VM's disks | [POST /api/jobs/{id}/verify](#post-apijobsidverify) |
| `settings` | a JSON object with what changes | the machine's settings from its next copy (capability `jobs.settings`) | [POST /api/jobs/{id}/settings](#post-apijobsidsettings) |
| `apply-rules` | none | places the machine again by the mapping rules as they are now; only a machine a rule placed and whose new VM is not made yet (capability `machines.apply-rules`) | |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/machines/act" \
  -d '{"action":"pause","ids":["japp01cccc","nosuchjob1"]}'
```
```json
{"action": "pause", "matched": 2,
 "done": [{"id": "japp01cccc", "name": "app01_20261211-0900"}],
 "refused": [{"id": "nosuchjob1", "name": "", "reason": "no such machine"}]}
```

With a filter:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/machines/act" \
  -d '{"action":"resume","filter":{"paused":["yes"]},"expect":1}'
```
```json
{"action": "resume", "matched": 1, "done": [{"id": "japp01cccc", "name": "app01_20261211-0900"}], "refused": []}
```

| Key | Meaning |
|---|---|
| `action` | as sent |
| `matched` | machines named or matched |
| `done` | `[{"id", "name"}]`; `note` `"unchanged"` for `apply-rules` when the rules place the machine where it is, and for `stop` when nothing of the machine was there to stop. For `stop` and `pause` else what was taken back, in words, with `took_back` and `plan_stays` as in the answer of [stop](#post-apijobsidstop) |
| `refused` | `[{"id", "name", "reason"}]`: the reason is the sentence the same action on one job gives |

For `handover`, and for `remove` with `with-vm`, the answer is `202` with
[the operation object](#the-operation-object): follow it with
[GET /api/machines/act/{id}](#get-apimachinesactid).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the request was valid (each machine is in `done` or `refused`) | |
| 202 | `handover`, or `remove` with `with-vm`: the operation started | |
| 400 | body not JSON | the decoder's message |
| 400 | unknown action | `action is one of: accept-clock, apply-rules, handover, mark-checked, old-off, pause, plan-cutover, remove, resume, set-app-group, set-target, set-wave, settings, source-after, start, start-anyway, start-from-copy, stop, verify` |
| 400 | both or neither of `ids` and `filter` | `give either ids or a filter` |
| 400 | `filter` without `expect` | `with a filter, say how many machines you expect it to match (expect)` |
| 400 | `set-target` whose `arg` is not a target | `set-target: arg is the target as JSON, e.g. {"pool": "...", "tenant": "...", "cards": [{"network": "vpc:..."}]}` |
| 403 | an operator names a wave outside its scope | `your account operator1 may not use wave wave-9` |
| 403 | an operator names an application group it may not use | `your account operator1 may not use application group shop` |
| 405 | not POST | `this call takes POST only` |
| 409 | the filter matches another number than `expect` now; nothing was done | `the filter matches 2 machines now, not 5: nothing was done; look at the list again` |

Notes:
- `expect` is the guard against acting on a list that changed: count with the same filter
  (`total` of [GET /api/machines](#get-apimachines)) and send that number. A filter key the list does
  not know is ignored, so a misspelt key matches more than meant: `expect` catches it.
- Refusals seen per machine: `no such machine` (unknown or outside the scope), `this source has no
  migration set up yet`, `hcimig is at work on this machine (cutover): try again in a moment`, `the cutover has started
  or is over`, `give the time as 2006-01-02T15:04:05+07:00`, `that time is in the past`, `that time is
  more than 60 days away`, `a copy of this machine is running: stop it first, or wait until it ends`, `limit_mbps: a whole number of
  Mbit/s, 0 for no limit`, `where this machine goes was chosen for it, not by a rule: change it on the
  machine's page (Change where it goes)`, `this machine does not go to an SCP tenant: there is nothing to hand over`, and the others of the
  one-job actions.
- Every machine acted on is in the audit record as `machines.<action>`, with `arg` and the machine's
  name; an operation's start is `machines.<action>.start`.

### GET /api/machines/act/{id}

The progress and result of an operation started by [POST /api/machines/act](#post-apimachinesact)
(`handover`, `remove` with `with-vm`). Admin sees every operation; an operator sees the operations
it started.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the operation's id from the 202 answer |
| `since` | query | cursor | | see [GET /api/machines/act/{id}?since={cursor}](#get-apimachinesactidsincecursor) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/machines/act/op5d1e0c9a"
```
```json
{"id": "op5d1e0c9a", "action": "handover", "state": "done", "created": "2026-12-11T15:25:18Z", "finished": "2026-12-11T15:25:18Z",
 "matched": 2, "parallel": 1, "running": [], "waiting": 0, "done": [],
 "refused": [{"id": "japp01cccc", "name": "app01_20261211-0900", "reason": "this machine does not go to an SCP tenant: there is nothing to hand over"},
             {"id": "jweb01aaaa", "name": "web01_20261211-0900", "reason": "this machine does not go to an SCP tenant: there is nothing to hand over"}],
 "done_count": 0, "refused_count": 2, "cursor": "0.2", "progress": "0 of 2 done, 2 refused"}
```

The answer is [the operation object](#the-operation-object).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 403 | a read-only account | `your account viewer1 (read-only) may not GET /api/machines/act/op5d1e0c9a` |
| 404 | unknown, forgotten, or another account's operation | `no operation "op5d1e0c9a" (the last 50 are kept)` |
| 405 | not GET | `this call takes GET only` |

Notes: the last 50 operations are kept in memory; a restart forgets them (the audit keeps each
machine's result). Ask every few seconds while `state` is `running`.

### GET /api/machines/act/{id}?since={cursor}

The operation with only the `done` and `refused` items added after the cursor of an earlier answer;
the counts and `running` are whole. Rights as [GET /api/machines/act/{id}](#get-apimachinesactid).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the operation's id |
| `since` | query | `"<done>.<refused>"` | | the `cursor` of the last answer read |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/machines/act/op5d1e0c9a?since=0.1"
```
```json
{"id": "op5d1e0c9a", "action": "handover", "state": "done", "changed_only": true, "cursor": "0.2",
 "done": [], "done_count": 0,
 "refused": [{"id": "jweb01aaaa", "name": "web01_20261211-0900", "reason": "this machine does not go to an SCP tenant: there is nothing to hand over"}], "refused_count": 2,
 "running": [], "progress": "0 of 2 done, 2 refused", …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | as above | `no operation "op5d1e0c9a" (the last 50 are kept)` |

Notes: a cursor that does not fit (bigger than the lists, or not of the form `n.n`) counts from the
start of that list.

## Batches

A batch adds many VMs of one connection as machines, in the background: a reader for each VM, then
its job with one set-up for all. The call answers at once; the caller follows the batch. Capability
`batch` (`batch.selects` for several scopes).

### POST /api/jobs/batch

Starts a batch. Admin; operator for a connection in its scope (and waves and application groups it
may use).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `connection` | body | string | | the connection whose VMs are added |
| `refs` | body | list | | the VMs by the platform's ref (`vm-101`) |
| `select` | body | object | | one scope of the connection's list: `datacenter`, `cluster`, `host`, `folder` (that folder and below), `q`, `power` (as [GET /api/connections/{name}/vms](#get-apiconnectionsnamevms) filters), or `all: true` for every VM of the connection; one that names nothing is refused |
| `selects` | body | list | | several such scopes (at most 500), each VM once |
| `setup` | body | object | | the set-up of every job: `destination`, `target`, `params`, `path`, `interval_min`, `keep_mac`, `keep_uuid`, `freeze`, `source_after`, `start_destination`, `off_stays_off`, `limit_mbps`, `no_compress`, `auto_start`, as in [POST /api/jobs](#post-apijobs); and `disk_may_move` (bool) for the VMs of an HCI: the word that [attach](#post-apiconnectionsnameattach) asks for, without which such a VM is refused |
| `use_mapping` | body | bool | false | the mapping rules decide per VM; then `setup` names no destination or target |
| `wave` | body | string | | a wave that exists; every VM joins it |
| `app_group`, `app_tier` | body | string, number | | the application group every VM goes into, and its tier |
| `key` | body | string | | the caller's name for this request: the same key again from the same account (the admin token counts as one) answers with the batch it started; a key another account used is not shared and starts a batch of the caller's own |

`refs`, `select` and `selects` may be given together: the batch takes the union, each VM once, refs
first in their order, then the list's order.

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/batch" \
  -d '{"key":"wave1-ops","connection":"vc-a","refs":["vm-101","vm-404"],"selects":[{"folder":"Ops"}],
       "setup":{"destination":"hci-a","interval_min":60,"freeze":true,"start_destination":true,"off_stays_off":true,"path":"auto"},"wave":"wave-1"}'
```
```json
{"id": "b7f3a9c01b", "key": "wave1-ops", "connection": "vc-a", "wave": "wave-1", "created": "2026-12-11T15:25:19Z",
 "state": "running", "total": 3, "added": 0, "skipped": 1, "refused": 1, "parallel": 4, "cursor": 3,
 "progress": "0 of 3 added (1 already there, 1 not added)",
 "items": [
   {"ref": "vm-101", "name": "web01", "state": "skipped", "job": "jweb01aaaa", "reason": "already added"},
   {"ref": "vm-404", "name": "", "state": "refused", "reason": "not in the list of vc-a: list its VMs again if the VM is new"},
   {"ref": "vm-104", "name": "mail01", "state": "enrolling"}]}
```

The answer is [the batch object](#the-batch-object) with its items.

| Status | When | The error a caller sees |
|---|---|---|
| 202 | the batch started | |
| 200 | `key` was used before by the same account: the batch it started, as it is now; nothing new is started | |
| 400 | body not JSON | the decoder's message |
| 400 | no such connection (also when `connection` is missing) | `no connection called "vc-z"` |
| 400 | the connection has no VMs to add (an HCI or SCP destination connection) | `a hci connection has no VMs to add` |
| 400 | nothing to add | `give refs (the VMs), select or selects (clusters, hosts, folders or q)` |
| 400 | too many scopes | `at most 500 scopes in one batch (501 given)` |
| 400 | an empty scope | `a scope in selects is empty: name a datacenter, cluster, host, folder, q or power` |
| 400 | `use_mapping` with a destination or target | `use_mapping lets the rules decide: give no destination or target in setup` |
| 400 | `use_mapping` without rules | `there are no mapping rules yet (PUT /api/mappings)` |
| 400 | no destination, no rules, no wave target and several destinations | `there are 2 destinations (hci-a, hci-b): say which one this machine goes to` |
| 400 | unknown destination | `destination "hci-z" is not configured` |
| 400 | unknown wave | `there is no wave called "wave-9"` |
| 400 | bad `source_after` | `the source at cutover: keep, disconnect or shutdown, not "off"` |
| 400 | no VM of the list matches | `no VM of the list matches` |
| 400 | the connection's list cannot be read | the platform's sentence |
| 403 | an operator outside its scope | `your account operator1 may not add machines of vc-b` |
| 403 | an operator and a wave outside its scope | `your account operator1 may not use wave wave-9` |
| 405 | another method than GET or POST on /api/jobs/batch | `this call takes GET or POST only` |

Notes:
- A VM already added is `skipped` with its job (never a second job); when its reader does not report
  in, the reader is started again where it runs, or the reason names that place.
- A VM that cannot be read is `refused` at once (`cannot be read: …`).
- Readers are started a few at a time: 4 at first, one more each time a reader reports in within a
  minute, half as many when one fails or takes over 3 minutes, never more than `batch_parallel_max`
  ([POST /api/options](#post-apioptions), default 32). `parallel` is the number now. A reader that
  does not report in within 10 minutes is refused.
- Batches live in the manager's memory; the 50 newest finished ones are kept. After a restart a
  running batch is gone: sending it again adds only what is missing.
- A refusal of the scope check answers 403, as [POST /api/jobs](#post-apijobs) does.
- An item that is `added` has a `reason` only where a list gave its new VM an address that cannot be used: `the new address in
  the list is not used: card 1: 198.51.100.20 is the new address of web02_20261211-0900 as well, on the same network`.
- The request is in the audit record as `jobs.batch`.

### POST /api/jobs/batch?rows=1

The same as [POST /api/jobs/batch](#post-apijobsbatch), and the answer also carries `job_ids` (the
jobs the batch has added so far) and `rows`, their [machine rows](#the-machine-row), so a page can
put them in its lists without reading them again. Rights as above.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `rows` | query | `1` | | add `job_ids` and `rows` |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/batch?rows=1" -d '{"key":"wave1-ops", …}'
```
```json
{"id": "b7f3a9c01b", "state": "running", "progress": "0 of 3 added (1 already there, 1 not added)", "items": […],
 "job_ids": [], "rows": [], …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 202 | as above | |

Notes: rows an account may not see are left out. Ask again with
[GET /api/jobs/batch/{id}?rows=1](#get-apijobsbatchidrows1) once `state` is not `running`.

### GET /api/jobs/batch

Every batch the manager keeps, newest first, without their items. Any signed-in account; a named
account that is not an admin sees the batches it started and those that are in its scope as a machine
of the batch would be: its connection, its set-up destination (or the SCP tenant of its set-up target)
and its wave. A batch whose place is decided per VM (mapping rules, a list, no destination or target in
its set-up) is seen only by the account that started it and by admins. A batch another account may not
see answers `404`, also for its cancel.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/batch"
```
```json
{"batches": [
  {"id": "b7f3a9c01b", "key": "wave1-ops", "connection": "vc-a", "wave": "wave-1", "state": "done", "total": 3, "added": 1, "skipped": 1, "refused": 1,
   "progress": "1 of 3 added (1 already there, 1 not added)", "parallel": 4, "cursor": 4, "created": "…", "finished": "…"},
  {"id": "b8469cca71", "connection": "vc-a", "state": "cancelled", "total": 1, "added": 0, "refused": 1, "progress": "0 of 1 added (cancelled)", …}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

### GET /api/jobs/batch/{id}

One batch, with every item. Rights as [GET /api/jobs/batch](#get-apijobsbatch).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the batch's id |
| `since` | query | number | | see [GET /api/jobs/batch/{id}?since={cursor}](#get-apijobsbatchidsincecursor) |
| `rows` | query | `1` | | see [GET /api/jobs/batch/{id}?rows=1](#get-apijobsbatchidrows1) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/batch/b7f3a9c01b"
```
```json
{"id": "b7f3a9c01b", "key": "wave1-ops", "connection": "vc-a", "wave": "wave-1", "state": "done",
 "created": "2026-12-11T15:25:19Z", "finished": "2026-12-11T15:25:19Z",
 "total": 3, "added": 1, "skipped": 1, "refused": 1, "parallel": 4, "cursor": 4,
 "progress": "1 of 3 added (1 already there, 1 not added)",
 "items": [
   {"ref": "vm-101", "name": "web01", "state": "skipped", "job": "jweb01aaaa", "reason": "already added"},
   {"ref": "vm-404", "name": "", "state": "refused", "reason": "not in the list of vc-a: list its VMs again if the VM is new"},
   {"ref": "vm-104", "name": "mail01", "state": "added", "job": "jmail01dddd", "node": "smail010000"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | unknown, forgotten, or not visible to the account | `no such batch` |
| 404 | a path under a batch that names nothing | `there is no call /api/jobs/batch/b1/dance: a batch has GET /api/jobs/batch/{id} and POST /api/jobs/batch/{id}/cancel` |
| 405 | another method | `this call takes GET only` |

### GET /api/jobs/batch/{id}?since={cursor}

The batch with its counts, and only the items that changed after the cursor of an earlier answer
(`changed_only: true`). Rights as [GET /api/jobs/batch](#get-apijobsbatch).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the batch's id |
| `since` | query | number | | the `cursor` of the last answer read |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/batch/b7f3a9c01b?since=2"
```
```json
{"id": "b7f3a9c01b", "state": "done", "changed_only": true, "cursor": 4, "added": 1, "skipped": 1, "refused": 1,
 "progress": "1 of 3 added (1 already there, 1 not added)",
 "items": [{"ref": "vm-104", "name": "mail01", "state": "added", "job": "jmail01dddd", "node": "smail010000"}], …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | as above | `no such batch` |

Notes: a `since` that is not a number counts as 0 (every item).

### GET /api/jobs/batch/{id}?rows=1

The batch, plus `job_ids` and `rows` (the [machine rows](#the-machine-row) of the jobs it added), as
[POST /api/jobs/batch?rows=1](#post-apijobsbatchrows1). Works with `since` too. Rights as
[GET /api/jobs/batch](#get-apijobsbatch).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the batch's id |
| `rows` | query | `1` | | add `job_ids` and `rows` |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/batch/b7f3a9c01b?rows=1"
```
```json
{"id": "b7f3a9c01b", "state": "done", "items": […],
 "job_ids": ["jmail01dddd"],
 "rows": [{"id": "jmail01dddd", "kind": "job", "name": "mig_mail01_20261211-1525", "state": "new", "status": "create-vm",
           "group": "to-start", "turn": "you", "connection": "vc-a", "cluster": "cl-2", "destination": "hci-a",
           "wave": "wave-1", "interval_min": 60, "os": "Windows Server 2016", …}], …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | as above | `no such batch` |

Notes: about 600 bytes a row; the rows are built for this answer.

### POST /api/jobs/batch/{id}/cancel

Cancels a running batch: the VMs not added yet are refused (`adding was stopped before this VM was added`), the batch
becomes `cancelled`. Readers already started keep running and show as sources without a job. Admin;
operator for a batch it may see (its own, or of a connection in its scope).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the batch's id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/batch/b8469cca71/cancel"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | cancelled, or the batch had ended already (nothing changes) | |
| 404 | unknown or not visible | `no such batch` |
| 405 | another method | `this call takes POST only` |

Notes: the batch shows `cancelled` within half a second. Audited as `jobs.batch.cancel`.

## Mappings

Mapping rules say where each machine goes when it is added without a destination or target: the
first rule that matches wins, then the default of its site, then the default for every site. The dry
run shows what the rules give before anything is added. Capability `mappings`.

### GET /api/mappings

The rules in order and the defaults per site, with their `version`. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/mappings"
```
```json
{"version": 1,
 "rules": [
   {"name": "web", "note": "web servers", "match": {"connection": "vc-a", "folder": "Apps/Web"},
    "target": {"destination": "hci-a", "datastore": "DS1", "networks": {"VM Network": "Edge/vlan20"}}},
   {"name": "ops", "match": {"name": "mail*"}, "target": {"destination": "hci-a", "datastore": "DS2"}, "app_group": "shop", "app_tier": 1}],
 "defaults": {"*": {"destination": "hci-a"}}}
```

The fields are in [the mapping rule](#the-mapping-rule). Without rules: `{"rules": [], "version": 0}`.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 403 | a named account that is not an admin | `your account operator1 (operator) may not GET /api/mappings` |
| 405 | not GET or PUT | `this call takes GET or PUT only` |

### PUT /api/mappings

Replaces all rules and defaults, and answers the stored form with the next `version`. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `version` | body | number | | the version you read; another one is refused |
| `rules` | body | list | | the rules in order: [the mapping rule](#the-mapping-rule) |
| `defaults` | body | object | | site → target; `"*"` for every site. An empty target is dropped |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X PUT "$M/api/mappings" \
  -d '{"version":0,"rules":[{"name":"web","note":"web servers","match":{"connection":"vc-a","folder":"Apps/Web"},
       "target":{"destination":"hci-a","datastore":"DS1","networks":{"VM Network":"Edge/vlan20"}}},
      {"name":"ops","match":{"name":"mail*"},"target":{"destination":"hci-a","datastore":"DS2"},"app_group":"shop","app_tier":1}],
      "defaults":{"*":{"destination":"hci-a"}}}'
```
```json
{"version": 1, "rules": [{"name": "web", …}, {"name": "ops", …}], "defaults": {"*": {"destination": "hci-a"}}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | stored | |
| 400 | body not JSON, or over 8 MiB | the decoder's message |
| 400 | a rule without a name | `rule 1 has no name` |
| 400 | two rules with one name (case ignored) | `there are two rules called "web"` |
| 400 | a rule that says nowhere to go | `rule x says nowhere to go: give a destination, datastore, pool or networks` |
| 400 | unknown destination | `rule x: destination "hci-z" is not configured` |
| 400 | unknown SCP connection | `rule x: there is no SCP connection called "scp-z"` |
| 400 | tenant or group without pool | `rule x: a tenant or group needs the SCP pool (pool)` |
| 400 | `cards` in a rule | `rule x: a rule gives networks per source network (networks), not cards` |
| 400 | a bad name pattern | `rule x: the name pattern "[a" is not valid` |
| 400 | a tag or attribute with an empty side | `rule x: the tag "env=" has an empty side: write it as name=value (* for any)` |
| 400 | a bad application group or tier | `rule x: an application group needs a name of letters, digits, . _ - (at most 64, no spaces) and a tier from 1 to 20` |
| 400 | several SCP connections and none named | `rule fin: there are 2 SCP connections (scp-a, scp-b): say which one this rule uses (scp)` |
| 400 | a pool, tenant, group or network SCP does not know | `rule fin: SCP scp-a has no resource pool "Pool-Z"` (the tenant, group and network sentences name the place) |
| 409 | `version` is not the stored one; nothing changes | `the rules were changed meanwhile (version 1, you sent 0): read them again` (the answer also has `"version": 1`) |

Notes:
- SCP targets are stored by SCP's ids: `pool`, `tenant`, `group` and each `networks` value may be
  given by id or by name (a tenant by its exact name, letter case included, and by its id when several
  tenants share the name; a network also by its label); the answer adds `pool_name`, `tenant_name`,
  `group_name` and `network_names`. Sending the answer back unchanged is accepted. A group not found
  with `create_group: true` is kept by name (made at the cutover). When SCP cannot be read, the rule
  is stored as written and resolved when used. With one SCP connection, `scp` is filled in.
- Machines already added keep their place: [POST /api/machines/act](#post-apimachinesact)
  `apply-rules` places them again (until their new VM is made).
- Audited as `mappings.set`.

### POST /api/mappings/networks

The networks of the machines that a rule takes, or of the VMs chosen for a batch, so that nobody types their names into
`networks` of a target. From the VM lists in memory (up to a day old); a connection without one is asked. Nothing is
changed. Admin; operator for the VMs of a connection in its scope. Capability `mappings.networks`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `match` | body | object | | a rule's `match`; empty: every machine |
| `connection` | body | string | | instead of `match`: the connection of a batch, with `refs` or `select` as in [POST /api/jobs/batch](#post-apijobsbatch) |
| `refs`, `select` | body | | | the VMs |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/mappings/networks" \
  -d '{"match":{"connection":"vc-a"}}'
```
```json
{"networks": [
   {"name": "Trunk-DC", "vms": 2, "carries": {"tagged": "all", "other_macs": true}},
   {"name": "VLAN110", "vms": 41, "carries": {"vlan": 110}},
   {"name": "VM Network", "vms": 7}],
 "unread": ["vc-b"]}
```

| Key | Meaning |
|---|---|
| `networks[]` | each network once: `name` as the platform calls it (for an agent's machine the subnet of its card), `vms` (how many of the machines have a card on it) and `carries`: [what it hands to a card](#what-a-network-hands-to-a-card); absent when that is not known, or when two networks have this name |
| `unread` | connections that gave no list: they wait for a sign-in, or did not answer |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | read | |
| 400 | body not JSON, or over 16 MiB | the decoder's message |
| 403 | an operator without `connection` | `your account operator1 may not see the networks of a mapping rule` |
| 404 | unknown connection (or outside the operator's scope) | `no connection called "vc-x"` |
| 405 | not POST | `this call takes POST only` |

### POST /api/mappings/resolve

A dry run: where the rules (stored, or given in the request) would send these VMs or sources, what
they need and whether it fits. Nothing is changed. Admin; operator for connections, sources and waves
in its scope, with the stored rules only. Capabilities `mappings.resolve`,
`mappings.resolve.networks`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `connection` | body | string | | the connection whose VMs are tried; then `refs`, `select` or `selects` as in [POST /api/jobs/batch](#post-apijobsbatch) |
| `refs`, `select`, `selects` | body | | | the VMs |
| `nodes` | body | list | | enrolled sources by node id (with or without `connection`) |
| `mappings` | body | object | | rules to try instead of the stored ones (the editor's preview; `version` is not looked at); admin only |
| `target` | body | object | | what a batch's `setup.target` would give: it wins over the rules |
| `wave` | body | string | | the wave's target applies after the rules, before the defaults |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/mappings/resolve" \
  -d '{"connection":"vc-a","refs":["vm-101","vm-104","vm-999"]}'
```
```json
{"items": [
   {"ref": "vm-101", "name": "web01", "rule": "rule web (1 of 2)",
    "origin": {"connection": "vc-a", "datacenter": "DC1", "cluster": "cl-1", "host": "esx-01.example.com", "folder": "Apps/Web", "networks": ["VM Network"], "site": "local", …},
    "target": {"destination": "hci-a", "datastore": "DS1", "networks": {"VM Network": "Edge/vlan20"},
               "cards": [{"source_network": "VM Network", "network": "Edge/vlan20"}], "rule": "rule web (1 of 2)"},
    "need": {"cpus": 2, "memory_mb": 4096, "disk_mb": 61440},
    "networks": [{"card": 1, "source_network": "VM Network", "network": "Edge/vlan20", "mapped": true}],
    "unmapped_cards": 0, "problems": []},
   {"ref": "vm-104", "name": "mail01", "rule": "rule ops (2 of 2)",
    "target": {"destination": "hci-a", "datastore": "DS2", "cards": [{"source_network": "VM Network"}], "rule": "rule ops (2 of 2)"},
    "networks": [{"card": 1, "source_network": "VM Network", "mapped": false, "text": "not mapped"}],
    "unmapped_cards": 1, "problems": [], …},
   {"ref": "vm-999", "name": "", "rule": "", "target": null, "need": {"cpus": 0, "memory_mb": 0, "disk_mb": 0},
    "networks": [], "unmapped_cards": 0, "problems": ["not in the list of vc-a"]}],
 "totals": [{"destination": "hci-a", "machines": 2, "cpus": 4, "memory_mb": 12288, "disk_mb": 184320,
             "capacity": {"known": false, "fits": false}, "quota": null}],
 "unmatched": 1, "off": 0}
```

| Key | Meaning |
|---|---|
| `items[]` | per VM or source: `ref` or `node`, `name`, `origin` (what the rules match on), `rule` (what chose the target: `rule web (1 of 2)`, `default for site …`, `default for every site`, `the wave's target`, `given`, `the only destination`), `target` (the resolved target, `null` when none), `need` (`cpus`, `memory_mb`, `disk_mb`), `networks` and `unmapped_cards`, `off` (it is switched off now: with `off_stays_off` its new VM is left off too), `problems` (sentences; empty when it can go) |
| `networks[]` | one per network card: `card` (from 1), `source_network`, `network` (where it goes; for an SCP pool its id or VPC subnet ref), `label` (SCP: name and kind), `mapped`, `text` `"not mapped"` when nothing says where that network goes. Given also when the target could not be resolved (then from the rule's network map, as written) |
| `totals[]` | per destination, pool, tenant and storage class: `machines`, `cpus`, `memory_mb`, `disk_mb`, `capacity` and `quota` |
| `capacity` | the destination's last known room minus what is planned there: `known`, `checked`, `memory_free_mb`, `disk_free_mb`, `fits`, `note`. `fits` means something only when `known` is true |
| `quota` | an SCP pool with a tenant: `{"fits", "text"}`, the tenant's quota left in the pool against this total and the jobs of that tenant and pool not handed over yet; `null` otherwise. When it does not fit, each item of that pool and tenant has the text in `problems` |
| `unmatched` | items with a problem |
| `off` | items that can be added and are switched off now |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done (problems are per item) | |
| 400 | body not JSON, or over 16 MiB | the decoder's message |
| 400 | `connection` without VMs | `give refs, select or selects with the connection` |
| 400 | an empty scope | `a scope in selects is empty: name a datacenter, cluster, host, folder, q or power` |
| 400 | unknown wave (or outside the operator's scope) | `there is no wave called "wave-9"` |
| 400 | the given `mappings` are not valid | the sentence of [PUT /api/mappings](#put-apimappings) |
| 400 | nothing to resolve | `nothing to resolve: give connection with refs or select, or nodes` |
| 403 | an operator sends `mappings` | `your account operator1 may not try other mapping rules` |
| 404 | unknown connection (or outside the operator's scope) | `no connection called "vc-x"` |
| 405 | not POST | `this call takes POST only` |

Notes: an unknown node id, or one outside the operator's scope, is an item with the problem `no such
source`. For an operator, a target outside its destinations or tenants is a problem of that item; an
SCP target whose tenant is outside its scope has one problem, `your account operator1 may not migrate
into that SCP resource pool and tenant: it is not in your account's scope`, whatever exists there (no
network, group or destination of that pool is named). SCP's figures are read first when needed (kept
10 minutes).

## Waves

A wave is a named set of machines that copy and cut over together: its own copy interval, cutover
window, limits within the global ones, a default for the sources and an optional target. A machine is
in one wave at most. Capabilities `waves`, `waves.follow` (what a machine has from its wave follows a
change of the wave), `waves.rename`, `after-check` (the hold of a wave).

The actions of a wave (add, remove, start-copies, plan-cutover, pause, resume) keep to the caller's
scope: for an operator, a job id outside its scope is refused as `no such job`, as if it did not exist,
and an action on the whole wave leaves the wave's machines outside its scope alone (they are not in
`done` or `refused`). For an admin, an unknown action answers 404 `there is no call /api/waves/wave-1/dance: a wave's actions
are rename, add, remove, start-copies, plan-cutover, pause, resume and release-hold`, also on a wave
with no machines; an action with another method than POST answers 405 `this call takes POST only`. For
an operator, an unknown action or another method than POST is refused 403 by the route policy (`your
account operator1 (operator) may not GET /api/waves/wave-1/add`), and anything that makes, changes,
renames or removes a wave answers 403 (`your account operator1 (operator) may not change waves: an
admin does`).

### GET /api/waves

Lists the waves with their state and counts, by name. Any signed-in account; an account that is not an
admin sees only the waves named in its scope (an account with no wave in its scope sees none). For such
an account `state` and `counts` cover only the wave's machines in its scope, and a hold raised by a
machine outside it has empty `job`, `name` and `why` (only `at`).

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/waves"
```
```json
{"waves": [
  {"name": "wave-1", "note": "shop, first weekend", "interval_min": 60,
   "window_start": "2027-01-16T15:00:00Z", "window_end": "2027-01-16T21:00:00Z",
   "max_copies": 4, "limit_mbps": 500, "source_after": "keep", "created": "2026-12-11T15:20:07Z",
   "state": "copying",
   "counts": {"machines": 2, "new": 0, "copying": 1, "ready": 1, "cutting_over": 0, "done": 0,
              "problems": 0, "paused": 0, "to_start": 0, "planned": 0, "plan_held": 0, "plan_waiting": 0, "plan_missed": 0, "old_on": 0}}
]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: each item is a [wave](#the-wave-object) with `state` and `counts`. `to_start`: the machines
[start-copies](#post-apiwaveswavestart-copies) is for. `planned`: the machines whose cutover is planned,
by themselves or with their application group; `planned_at`: the first of those times. `plan_held`, `plan_waiting` and `plan_missed` need capability
`machines.plan`.

### POST /api/waves

Creates a wave. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | body | string | | the wave's name; no `/ ? #` |
| `note` | body | string | | free text |
| `interval_min` | body | integer | 0 | copy interval of its machines in minutes; 0: each machine keeps its own |
| `window_start`, `window_end` | body | RFC 3339 time | | the cutover window; the end must be after the start |
| `max_copies` | body | integer | 0 | copies of this wave at a time, within the global limits; 0: no own limit |
| `limit_mbps` | body | integer | 0 | Mbit/s per copy, a ceiling over each machine's own limit; 0: none |
| `times` | body | object or null | | how fast its copies go, and when, as in [GET /api/times](#get-apitimes); its limits are for each copy. Left out: what is set stays, and `limit_mbps` is what holds in the time that no row names |
| `target` | body | object | | where its machines go unless a mapping rule says otherwise: a target as in a mapping rule's default (`destination`, `datastore`, `networks`, or `pool`, `tenant`, `cards` for SCP) |
| `source_after` | body | string | `keep` | what is done to its sources at cutover: `keep`, `disconnect`, `shutdown` |
| `no_check_hold` | body | boolean | false | true: the wave's planned cutovers do not wait when one of its machines needs a look after its cutover |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves" \
  -d '{"name":"wave-1","note":"shop, first weekend","interval_min":60,"window_start":"2027-01-16T15:00:00Z","window_end":"2027-01-16T21:00:00Z","max_copies":4,"limit_mbps":500,"source_after":"keep"}'
```
```json
{"name": "wave-1", "note": "shop, first weekend", "interval_min": 60,
 "window_start": "2027-01-16T15:00:00Z", "window_end": "2027-01-16T21:00:00Z",
 "max_copies": 4, "limit_mbps": 500, "source_after": "keep", "created": "2026-12-11T15:20:07Z",
 "applied": {"source_after": 0, "interval": 0, "own_source_after": 0, "own_interval": 0}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | created | |
| 400 | body is not JSON | the decoder's message |
| 400 | bad name | `a wave needs a name without / ? #` |
| 400 | window end not after its start | `the cutover window ends before it starts` |
| 400 | unknown `source_after` | `source_after: keep, disconnect or shutdown` |
| 400 | the target is not usable | the mapping check's sentence, naming "the wave's target" |
| 409 | the name exists | `there is already a wave called "wave-1"` |

Notes: `hold` in the body is ignored (the manager sets it). Audit `wave.create`. Machines join with
[POST /api/waves/{wave}/add](#post-apiwaveswaveadd) or with `wave` on `POST /api/jobs`, a batch, or the
`set-wave` action of `/api/machines/act`.

### GET /api/waves/{wave}

One wave with its state, counts, machines and what will be done to their sources. Any signed-in
account for a wave named in its scope; an admin for every wave.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/waves/wave-1"
```
```json
{"wave": {"name": "wave-1", "note": "shop, first weekend", "interval_min": 30, "window_start": "2027-01-16T15:00:00Z",
          "window_end": "2027-01-16T21:00:00Z", "max_copies": 4, "limit_mbps": 500, "source_after": "shutdown",
          "hold": {"job": "jweb01aaaa", "name": "web01_20261211-0900", "why": "the service check on port 443 failed",
                   "at": "2026-12-11T15:20:07Z"},
          "created": "2026-12-11T15:20:07Z"},
 "state": "copying",
 "counts": {"machines": 2, "new": 0, "copying": 1, "ready": 1, "cutting_over": 0, "done": 0, "problems": 0,
            "paused": 0, "to_start": 0, "planned": 0, "plan_held": 0, "plan_waiting": 0, "plan_missed": 0, "old_on": 0},
 "jobs": ["jdb01bbbbb", "jweb01aaaa"],
 "own": {"source_after": 0, "interval": 0, "own_source_after": 2, "own_interval": 0},
 "sources": {"keep": 2, "disconnect": 0, "shutdown": 0},
 "split_networks": [{"host": "esx-02.example.com", "networks": ["shop-inside"], "here": ["web01_20261211-0900"],
                     "away": [{"name": "report01_20261211-0900", "id": "jreport01a", "wave": "wave-2"}, {"name": "cache01"}]}],
 "restart_waits": {"count": 1, "names": ["db01_20261211-0900"]}, "shutdown_needs": null, "attached": null, "other_start": null, "same_name": null,
 "dhcp": {"count": 1, "names": ["files01_20261211-0900"], "ids": ["jfiles01aa"]}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | no such wave | `no such wave` |
| 404 | the wave is not in the account's scope | `not found` |

Notes: `wave` is the [wave](#the-wave-object). `jobs`: the ids of its machines, sorted. `own`
(capability `waves.follow`): `own_source_after` and `own_interval` count the machines not cut over
that keep a choice of their own differing from the wave's (the other two fields are 0 here).
`sources`: what will be done to the sources of its machines whose cutover has not begun (`keep` also where nothing
is chosen), and with `off` how many of those that are left as they are do not run anyway.
`finish` (capability `cutover-finish`): [when its cutovers are finished](#when-several-cutovers-are-finished), while
some are planned or run.
`split_networks`: networks that do not leave their host (`carries.inside` of an [origin](#origin)) and of whose running
machines the wave has only some (`here`); null for none. `away`: the others, with the `id` of the migration and its
`wave` where there is one; without an `id` nobody has added it, which only an admin is told. From the platforms' last
lists: one that has none yet is asked, and the next answer has it.
`restart_waits` and `shutdown_needs` (capability `jobs.restart-wait`): the machines a person
can still put right before their cutover, as `count` and the first ten `names`, or null for none: those
whose Windows waits for a restart, and those that are to be shut down and cannot be asked to. `attached`
(capability `jobs.attached`): in the same form those with a device or a licence that does not come along.
`other_start` (capability `jobs.other-start`): those whose new VM starts with BIOS and their system with UEFI, or
the other way round. `same_name` (capability `jobs.same-name`): those that have the computer name of another
machine and come into the same network. `dhcp`:
those that others use and whose address comes from DHCP, so that their new VMs may get other ones; with the `ids` of all
of them, for the act `settings` with `{"keep_mac": true}` ([POST /api/machines/act](#post-apimachinesact)), which
prevents it. For an account that is not an admin, `state`, `counts`, `jobs`, `own`, `sources` and these six cover
only the wave's machines in its scope, and a hold raised by a machine outside it has empty `job`,
`name` and `why` (only `at`).

### PUT /api/waves/{wave}

Replaces a wave's settings (or creates it when it does not exist). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name (a `name` in the body is ignored) |
| body | body | object | | the fields of [POST /api/waves](#post-apiwaves) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X PUT "$M/api/waves/wave-1" \
  -d '{"note":"shop, first weekend","interval_min":30,"window_start":"2027-01-16T15:00:00Z","window_end":"2027-01-16T21:00:00Z","max_copies":4,"limit_mbps":500,"source_after":"shutdown"}'
```
```json
{"name": "wave-1", "note": "shop, first weekend", "interval_min": 30, "window_start": "2027-01-16T15:00:00Z",
 "window_end": "2027-01-16T21:00:00Z", "max_copies": 4, "limit_mbps": 500, "source_after": "shutdown",
 "created": "2026-12-11T15:20:07Z",
 "applied": {"source_after": 0, "interval": 2, "own_source_after": 2, "own_interval": 0}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | as for [POST /api/waves](#post-apiwaves) | the same sentences |

Notes: the body replaces the wave whole: a field left out is cleared (send the window again to keep
it). `created`, `hold_released` and, unless `no_check_hold` is now true, the wave's hold are kept. A changed
`interval_min` and `source_after` are carried to the machines that have them from the wave (not to
one whose cutover started); `applied` says how many changed and how many keep a choice of their own.
Planned cutovers of its machines that lay in the old window and fall outside the new one are
cancelled, each machine's record says so, and the answer has `plans_cancelled` (left out when 0).
Audit `wave.change`.

### DELETE /api/waves/{wave}

Removes a wave. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/waves/wave-2"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 400 | a machine of it is not cut over | `the wave still has machines that are not cut over: take them out first` |
| 404 | no such wave | `no such wave` |

Notes: the wave's cutover hooks go with it. Audit `wave.remove`.

### GET /api/waves/{wave}/together

Names machines that may be missing in the wave: those that are connected to machines of it and are in no
wave yet. Any signed-in account with the wave in its scope. Capability `app-groups.together`. The answer is
that of [GET /api/app-groups/{group}/together](#get-apiapp-groupsgrouptogether).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/waves/wave-1/together"
```
```json
{"machines": [{"id": "jweb01aaaa", "name": "shop-web01", "peer": "shop-db", "port": 3306, "with": 1, "others": 0, "suggested": true}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the list; empty: nothing is known of any | |
| 404 | no such wave | `no such wave` |

### GET /api/waves/{wave}/cutover-time

What is known of a time for the cutover of the wave's machines, for those that are still to be cut over and
that the account sees. Any signed-in account with the wave in its scope. Capability `cutover-time`. The
answer is that of [GET /api/jobs/{id}/cutover-time](#get-apijobsidcutover-time); each machine counts by its own
busiest hour, `least`, `most` and `take` lie inside the wave's window, and a job in `due` names its `machine`.
[`finish`](#when-several-cutovers-are-finished) says when they are finished if all that have not begun are planned
for `at`; `take` is then a time that leaves them enough of the window, where there is one.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |
| `at` | query | RFC 3339 time | now | the time that is asked about |
| `only_ready` | query | `1` | | only for the machines that are ready now, as `only_ready` of the plan takes them |
| `X-Hcimig-TZ` | header | string | the manager's time zone | the zone whose hours and weekends count |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/waves/wave-1/cutover-time?at=2026-12-22T22:00:00%2B07:00"
```
```json
{"at": "2026-12-22T15:00:00Z",
 "finish": {"at": "2026-12-22T16:40:00Z", "seconds": 6000, "window_end": "2026-12-22T21:00:00Z", "wave": "wave-1"},
 "changes": {"days": 12, "machines": 26,
             "least": {"from": "2026-12-22T20:00:00Z", "to": "2026-12-22T22:00:00Z", "bytes": 1288490188, "busy": ["shop-db"]},
             "most": {"from": "2026-12-22T15:00:00Z", "to": "2026-12-22T17:00:00Z", "bytes": 32212254720},
             "busy": 9, "names": ["app01", "app02", "erp-db"], "bytes": 28991029248}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the answer | |
| 400 | `at` is no time | `at: "tonight" is not a time such as 2026-01-31T20:00:00+07:00` |
| 404 | no such wave | `no such wave` |

### POST /api/waves/{wave}/add

Puts machines into the wave. Admin; operator for a wave in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |
| `ids` | body | array of string | | job ids |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/add" \
  -d '{"ids":["jweb01aaaa","jdb01bbbbb","jnosuch000"]}'
```
```json
{"action": "add", "wave": "wave-1", "done": ["jdb01bbbbb", "jweb01aaaa"],
 "refused": [{"id": "jnosuch000", "reason": "no such job"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item in `refused[].reason`: `no such job`, `already in wave wave-2: a machine is in one wave at most (take it out there first)`, `the cutover has started or is over` |
| 404 | no such wave | `no such wave` |

Notes: the wave's interval and source choice are given to each machine that has none of its own, and
its `limit_mbps` caps the machine's copies (see [The wave object](#the-wave-object)). Audit `wave.add`.

### POST /api/waves/{wave}/remove

Takes machines out of the wave. Admin; operator for a wave in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |
| `ids` | body | array of string | | job ids |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/remove" -d '{"ids":["japp01cccc"]}'
```
```json
{"action": "remove", "wave": "wave-1", "done": ["japp01cccc"], "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item: `no such job`, `not in this wave` |
| 404 | no such wave | `no such wave` |

Notes: a machine that leaves its wave keeps its copy interval as its own; a source choice it had
from the wave ends ("nothing chosen"); a cutover planned while it was in the wave is cancelled and its
record says so. Audit `wave.remove-machines` (`wave.remove` until 2026-12-26, as for a wave that is removed).

### POST /api/waves/{wave}/start-copies

Starts the copies of the machines of the wave that have something to start: one not copied yet, one
with a problem, one paused. Admin; operator for a wave in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/start-copies"
```
```json
{"action": "start-copies", "wave": "wave-1", "done": ["jdb01bbbbb"],
 "refused": [{"id": "jweb01aaaa", "reason": "the cutover of application group shop is running, and this machine is part of it. Use the group's page: try again, start the ones that are good, or give up"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item: the sentence of the job action `start` |
| 404 | no such wave | `no such wave` |

Notes: each of them gets the job action `start`, with its checks; copies wait their turn at the
manager's gates and at the wave's `max_copies`. A machine in sync, one whose copy runs, waits its turn
or is tried again by itself, and one cut over are left alone: they are in neither `done` nor `refused`.
`counts.to_start` of the wave is the number of machines this call is for. Audit `wave.start-copies`.

### POST /api/waves/{wave}/plan-cutover

Plans the cutover of every machine of the wave that is not cut over, at the window's start or at a
time inside the window: also of a machine that is not in sync yet. Admin; operator for a wave in its
scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |
| `at` | body | RFC 3339 time | the window's start | when the cutovers start; not after the window's end |
| `only_ready` | body | bool | false | plan only the machines that are ready now, those in `counts.ready`; the others are left as they are |
| `cancel` | body | bool | false | take the planned cutovers of the wave back instead, also those of its application groups; machines without one are in neither `done` nor `refused` |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/plan-cutover" -d '{}'
```
```json
{"action": "plan-cutover", "wave": "wave-1", "done": ["jdb01bbbbb", "jweb01aaaa"], "refused": [],
 "compares": {"count": 0, "late": [], "unknown": []}, "pairs": {"count": 0, "names": []}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item: the sentence of the job action `cutover-at`, or of the group (below) |
| 400 | no window and no `at` | `the wave has no cutover window: give one, or a time (at)` |
| 400 | `at` after the window | `that time is after the wave's cutover window` |
| 404 | no such wave | `no such wave` |

Notes: a machine already cut over, or whose cutover runs, is skipped, and with `only_ready` one that is
not in sync: they are in neither `done` nor `refused`. A machine of an [application group](#application-groups)
is not planned alone: the group's cutover is planned for that time, once, when every machine of the
group still to cut over is in this wave; otherwise the machine is refused with `it is in application
group shop, and db01_20261211-0900 of that group is not in this wave: plan the group's cutover on the
group's page`. When one of them would be refused by `cutover-at` until a person has decided (a volume
read without a shadow copy, for example), they are refused with `it is in application group shop, whose
machines cut over together, and db01_20261211-0900 waits for a person: …`. With `only_ready`, the machines of a group that has one not in sync are refused with `it
is in application group shop, whose machines cut over together, and db01_20261211-0900 is not in sync
yet: plan the whole wave, or the group on its page` (or `… has a source or a new VM that is not reporting in: …`). For an account that is not an admin, a machine of a group that has machines outside its
scope is refused with `it is in application group shop, which has machines outside your scope: an
admin plans that group's cutover`, and neither the group's plan nor its machines' own plans change.
`compares`: machines whose record is not proven compare everything before the cutover;
`count` of them, `from` (when the first compare starts), `late` (ids whose compare cannot end before
the window opens: it starts at once), `unknown` (ids with no copy that read everything, so the time is
a guess of an hour). `pairs`: machines that start later than planned, by themselves, because another one of the wave
stands in for them ([Taking turns](#servers-that-stand-in-for-each-other)): `count`, and `names` of at most ten. The person who planned is recorded for the hand-off record's `cutover_by`. A
planned cutover that cannot start within an hour of its time is not started (`plan_missed` on the
job). Audit `wave.plan-cutover`.

### POST /api/waves/{wave}/pause

Pauses every machine of the wave: nothing starts by itself until it is resumed. Admin; operator for a
wave in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/pause"
```
```json
{"action": "pause", "wave": "wave-1", "done": ["jdb01bbbbb", "jweb01aaaa"], "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item: the sentence of the job action `pause` |
| 404 | no such wave | `no such wave` |

Notes: as the job action `pause`, a copy that runs is stopped. Audit `wave.pause`.

### POST /api/waves/{wave}/resume

Resumes every machine of the wave. Admin; operator for a wave in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/resume"
```
```json
{"action": "resume", "wave": "wave-1", "done": ["jdb01bbbbb", "jweb01aaaa"], "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item: the sentence of the job action `resume` |
| 404 | no such wave | `no such wave` |

Notes: audit `wave.resume`.

### POST /api/waves/{wave}/release-hold

Lets the wave's planned cutovers go on although one of its machines needs a look after its cutover.
Admin; an operator for a wave in its scope when it sees the machine that holds the wave, every other one
of it that needs a look, and every machine of the wave still to cut over. A wave shared with machines
outside the operator's scope is released by an admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/release-hold"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | released | |
| 403 | an operator, and the machine that holds the wave, another one that needs a look or a machine of the wave still to cut over is outside its scope | `wave wave-1 has machines outside the scope of your account operator1: an admin releases its hold` |
| 404 | no such wave | `no such wave` |
| 409 | the wave is not held | `the wave is not held` |

Notes: the machines of the wave that need a look stay as they are and do not hold it again; something new that
is found on one of them does. See [The hold of a wave](#the-hold-of-a-wave). Capability `after-check`. Audit `wave.release-hold`.

### POST /api/waves/{wave}/rename

Gives the wave another name; its machines, the accounts limited to it and its cutover hooks follow.
Admin only: a new name is a change of the wave itself (an operator gets `403`).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `wave` | path | string | | the wave's name |
| `to` | body | string | | the new name; no `/ ? #` |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/rename" -d '{"to":"wave-1b"}'
```
```json
{"name": "wave-1b", "was": "wave-1", "machines": 2}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | renamed (the same name: nothing changes, `machines` 0) | |
| 400 | bad name | `a wave needs a name without / ? #` |
| 400 | a batch still adds machines to it | `machines are still being added to wave wave-1: rename it when that has finished` |
| 404 | no such wave | `there is no wave called "nosuch"` |
| 409 | the new name exists | `there is already a wave called "wave-2"` |

Notes: machines already archived keep the old name in their record. A mapping rule is not changed.
Capability `waves.rename`. Audit `wave.rename`.

## Application groups

An application group is the machines of one business service (a database, its application servers,
its web servers) that cut over together, in an order, or not at all. Each machine has a tier, its place
in the start order (1 starts first); a machine is in one group at most. Capability `app-groups`.
Every call here: admins see every group; an operator or a read-only account sees a group only when
every machine of it is in its scope, or an empty group it made, and gets `404` for any other.
Read-only accounts may only `GET`. An unknown action answers 404 `there is no call
/api/app-groups/shop/dance: an application group's actions are rename, add, remove, set-tier, cutover,
plan, start-good, retry, give-up and go-back`; a wrong method 405 `this call takes POST only` (`GET, PUT or
DELETE` on /api/app-groups/{group}, `GET or POST` on /api/app-groups, `GET` on
/api/app-groups/{group}/together).

### GET /api/app-groups

Lists the groups with their state, counts and running or last cutover. Any signed-in account (see
the scope rule above).

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/app-groups"
```
```json
{"groups": [
  {"name": "shop", "note": "web shop: database, then web", "account": "", "tier_wait_seconds": 0,
   "hold_after_minutes": 45, "cutover_plan": null, "plan_wait": "", "plan_by": "", "cutover_by": "", "plan_until": null, "plan_missed": null,
   "created": "2026-12-11T15:20:07Z", "state": "copying",
   "counts": {"machines": 2, "tiers": 2, "ready": 1, "copying": 1, "done": 0, "problems": 0, "went_back": 0},
   "cutover": null}
]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: each item is an [application group](#the-application-group-object); `cutover` is the
[group cutover](#the-group-cutover-object) or `null`.

### POST /api/app-groups

Creates a group. Admin, operator.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | body | string | | letters, digits, `. _ -`, at most 64, no spaces |
| `note` | body | string | | free text |
| `tier_wait_seconds` | body | integer | 0 | how long a tier is given to come up where nothing can say a system has started, 0 to 3600; 0: 120 s |
| `hold_after_minutes` | body | integer | 0 | how long ready machines wait for the rest before the cutover is held, 0 to 1440; 0: 30 min |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups" \
  -d '{"name":"shop","note":"web shop: database, then web"}'
```
```json
{"name": "shop", "note": "web shop: database, then web", "tier_wait_seconds": 0, "hold_after_minutes": 0,
 "cutover_plan": null, "plan_wait": "", "plan_missed": null, "created": "2026-12-11T15:20:07Z"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | created | |
| 400 | body is not JSON | the decoder's message |
| 400 | bad name | `an application group needs a name of letters, digits, . _ - (at most 64, no spaces)` |
| 400 | a time out of range | `tier_wait_seconds: 0 to 3600; hold_after_minutes: 0 to 1440 (0 is the usual value)` |
| 409 | the name exists | `there is already an application group called "shop"` |

Notes: the group belongs to the account that made it (`account`, empty for an admin), which sees it
while it is empty. A group is also made by `app_group` on `POST /api/jobs` or a batch, by the job
action `set-app-group`, by a mapping rule's `app_group`, and by a list's `group` column. Audit
`app-group.create`.

### GET /api/app-groups/{group}

One group with its machines by tier, what will be done to their sources, what a cutover asked now
would be refused for, and its cutover. Any signed-in account (see the scope rule above).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/app-groups/shop"
```
```json
{"group": {"name": "shop", "note": "web shop: database, then web", "tier_wait_seconds": 0, "hold_after_minutes": 0,
           "cutover_plan": null, "plan_wait": "", "plan_missed": null, "created": "2026-12-11T15:20:07Z"},
 "state": "copying",
 "counts": {"machines": 2, "tiers": 2, "ready": 1, "copying": 1, "done": 0, "problems": 0, "went_back": 0},
 "members": [
   {"id": "jdb01bbbbb", "name": "db01_20261211-0900", "tier": 1, "state": "syncing", "status": "", "note": "",
    "up_how": "", "skipped": false, "source_after": "keep", "source_first": false, "wave": "wave-1",
    "detail": "stopping: waiting for the source to confirm"},
   {"id": "jweb01aaaa", "name": "web01_20261211-0900", "tier": 2, "state": "synced", "status": "", "…": "…"}],
 "sources": {"keep": 2, "disconnect": 0, "shutdown": 0},
 "not_ready": [{"id": "jdb01bbbbb", "name": "db01_20261211-0900", "reason": "a copy is being stopped"}],
 "restart_waits": {"count": 1, "names": ["db01_20261211-0900"]}, "shutdown_needs": null, "attached": null, "other_start": null, "same_name": null, "dhcp": null,
 "go_back": null, "bring_back": null, "cutover": null}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | no such group, or not seen by the account | `no such application group` |

Notes: `group` is the [application group](#the-application-group-object) without its cutover record;
`members` are [members](#the-application-group-object) by tier, then name; `cutover` is the
[group cutover](#the-group-cutover-object) or `null`. `not_ready`: what a cutover asked for now would
be refused for, machine by machine (empty while one runs, or when it can start); a refusal without
`id` speaks of the whole group (`the group has no machines`, `every machine of the group is cut over
already`). `sources`: how many sources of the machines not cut over are left as they are, disconnected,
shut down (`off` as for a wave). `parts`: machines of the group stand in for each other, so that a cutover ordered now
is made in parts ([Taking turns](#servers-that-stand-in-for-each-other)): the names of `first` and `later`, and `at_once`
where that was switched off; absent when there are none, and while a cutover runs. `finish` (capability `cutover-finish`):
[when its cutover is finished](#when-several-cutovers-are-finished), while it is planned or runs. `go_back`: what [going back](#post-apiapp-groupsgroupgo-back)
with the whole group would take back now, in the form of `give_up` of the [group cutover](#the-group-cutover-object); `null` while a
cutover runs and when none of its machines is on its new VM. `bring_back`: the machines (`count`, `names`, `ids`; ten at most by name) whose source did
not come back by itself after a cutover that was taken back: a person sees to it, and `detail` of the machine says how. After going
back it is there for a day, because nothing tells hcimig when a machine without its agent is started. `restart_waits`, `shutdown_needs`, `attached`, `other_start`, `same_name` and `dhcp` are as in [GET /api/waves/{wave}](#get-apiwaveswave).

### PUT /api/app-groups/{group}

Changes a group's note and times. Admin; operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `note`, `tier_wait_seconds`, `hold_after_minutes` | body | | | as for [POST /api/app-groups](#post-apiapp-groups); each is replaced (a field left out becomes empty or 0) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X PUT "$M/api/app-groups/shop" \
  -d '{"note":"web shop: database, then web","hold_after_minutes":45}'
```
```json
{"name": "shop", "note": "web shop: database, then web", "tier_wait_seconds": 0, "hold_after_minutes": 45,
 "cutover_plan": null, "plan_wait": "", "plan_missed": null, "created": "2026-12-11T15:20:07Z"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | as for [POST /api/app-groups](#post-apiapp-groups) | the same sentences |
| 404 | no such group, or not seen | `no such application group` |

Notes: audit `app-group.change`.

### DELETE /api/app-groups/{group}

Removes a group; its machines stay and are cut over on their own from then on. Admin; operator for a
group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/app-groups/shop"
```
```json
{"ok": true, "machines": 2}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 400 | it is cutting over | `the group is cutting over: remove it when that is over` |
| 404 | no such group, or not seen | `no such application group` |

Notes: audit `app-group.remove`.

### GET /api/app-groups/{group}/together

Names machines that may be missing in the group: those that are connected to machines of it and are in
no group yet. Any signed-in account that sees the group. Capability `app-groups.together`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/app-groups/shop/together"
```
```json
{"machines": [
  {"id": "jweb01aaaa", "name": "shop-web01", "peer": "shop-db", "port": 3306, "with": 1, "others": 0, "suggested": true},
  {"id": "jcache0001", "name": "srv-17", "peer": "shop-app1", "port": 6379, "called": true, "with": 2, "others": 0, "suggested": true},
  {"id": "jmon000001", "name": "monitor", "peer": "shop-app1", "port": 10050, "with": 3, "others": 41, "suggested": false}]}
```

| Field | Meaning |
|---|---|
| `id`, `name` | a machine with a migration that is neither cut over nor cutting over, in the caller's scope |
| `peer`, `port` | a machine of the group that it is connected to, and the port of the one that is called; no `port`: one that a system hands out (32768 and up) |
| `called` | `true`: `peer` connects to it; otherwise it connects to `peer` |
| `with` | so many machines of the group it is connected to |
| `others` | and so many machines outside the group in the same way: at the same port, and called or calling |
| `suggested` | `others` is at most 5 or at most `with`, and not more than half of the other machines whose connections are known. The console names only these unasked, and none when there are more than 20 of them |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the list, at most 20, the suggested ones first; empty: nothing is known of any | |
| 404 | no such group, or not seen | `no such application group` |

Notes: from what the agents inside the sources note (`used_by` and `calls` on a job): connections that a
machine has by habit. Domain controllers and PCs are left out. The first call after a start of the manager
reads what is known of all machines and can take a few seconds with thousands of them.

### GET /api/app-groups/{group}/cutover-time

What is known of a time for the cutover of the group's machines. Any signed-in account that sees the group.
Capability `cutover-time`. The answer is that of
[GET /api/jobs/{id}/cutover-time](#get-apijobsidcutover-time); each machine counts by its own busiest hour, and a
job in `due` names its `machine`. [`finish`](#when-several-cutovers-are-finished) says when the group is finished if
its cutover is planned for `at`.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `at` | query | RFC 3339 time | now | the time that is asked about |
| `X-Hcimig-TZ` | header | string | the manager's time zone | the zone whose hours and weekends count |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/app-groups/shop/cutover-time?at=2026-12-22T22:00:00%2B07:00"
```
```json
{"at": "2026-12-22T15:00:00Z",
 "finish": {"at": "2026-12-22T15:35:00Z", "seconds": 1980},
 "changes": {"days": 12, "machines": 3,
             "least": {"from": "2026-12-22T20:00:00Z", "to": "2026-12-22T22:00:00Z", "bytes": 141557760},
             "most": {"from": "2026-12-22T11:00:00Z", "to": "2026-12-22T13:00:00Z", "bytes": 5368709120}}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the answer | |
| 400 | `at` is no time | `at: "tonight" is not a time such as 2026-01-31T20:00:00+07:00` |
| 404 | no such group, or not seen | `no such application group` |

### POST /api/app-groups/{group}/add

Puts machines into the group at a tier. Admin; operator for a group it sees, with machines in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `ids` | body | array of string | | job ids |
| `tier` | body | integer | 0 | 1 to 20, 1 starts first; 0: the tier the machine has, or 1 |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/add" \
  -d '{"ids":["jweb01aaaa","jnosuch000"],"tier":2}'
```
```json
{"action": "add", "group": "shop", "done": ["jweb01aaaa"],
 "refused": [{"id": "jnosuch000", "reason": "no such job"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item in `refused[]` (`id`, `name`, `reason`): `no such job`, `already in application group shop2: a machine is in one group at most (take it out there first)`, `this machine is cut over already: a group orders cutovers that are still to come`, `this machine is cutting over: put it into a group before or after`, `application group shop is cutting over: nothing is added to it until that is over`, `a tier is a number from 1 to 20 (1 starts first)` |
| 404 | no such group, or not seen | `no such application group` |

Notes: a job outside an operator's scope is refused as `no such job`. While the group cuts over,
answers of every action also carry `cutover` (the [group cutover](#the-group-cutover-object)). Audit
`app-group.add`.

### POST /api/app-groups/{group}/remove

Takes machines out of the group. Admin; operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `ids` | body | array of string | | job ids |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/remove" -d '{"ids":["jdb01bbbbb"]}'
```
```json
{"action": "remove", "group": "shop", "done": ["jdb01bbbbb"], "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item: `no such job`, `not in this group`, `application group shop is cutting over: its machines stay as they are until that is over` |
| 404 | no such group, or not seen | `no such application group` |

Notes: audit `app-group.remove-machines` (`app-group.remove` until 2026-12-26, as for a group that is removed).

### POST /api/app-groups/{group}/set-tier

Gives machines of the group another tier. Admin; operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `ids` | body | array of string | | job ids |
| `tier` | body | integer | | 1 to 20 |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/set-tier" -d '{"ids":["jweb01aaaa"],"tier":2}'
```
```json
{"action": "set-tier", "group": "shop", "done": ["jweb01aaaa"], "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done, item by item | per item: `no such job`, `not in this group`, `a tier is a number from 1 to 20 (1 starts first)`, `application group shop is cutting over: nothing is added to it until that is over` |
| 404 | no such group, or not seen | `no such application group` |

Notes: audit `app-group.set-tier`.

### POST /api/app-groups/{group}/rename

Gives the group another name; its machines follow. Admin; operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `to` | body | string | | the new name (the rule of `name`) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/rename" -d '{"to":"shop-b"}'
```
```json
{"action": "rename", "group": "shop", "name": "shop-b", "was": "shop", "machines": 2, "done": [], "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | renamed | |
| 400 | bad name | `an application group needs a name of letters, digits, . _ - (at most 64, no spaces)` |
| 400 | it is cutting over | `application group shop is cutting over: rename it when that is over` |
| 404 | no such group, or not seen | `no such application group` |
| 409 | the new name exists (as when a group is made with it) | `there is already an application group called "shop-b"` |

Notes: an error answer here and for every action below is `{"error", "refused", "action", "group"}`.
A mapping rule that names the old group is not changed. Audit `app-group.rename`.

### POST /api/app-groups/{group}/cutover

Starts the group's cutover now, as one order: nothing is changed unless every machine is ready. Admin;
operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `at_once` | body | bool | as it is set | machines of the group that stand in for each other are cut over together (`true`) or one after the other (`false`). It is kept as `pair_wait` of these machines |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/cutover"
```
```json
{"action": "cutover", "group": "shop", "done": [], "refused": [],
 "cutover": {"id": "shop-1797002407843378266", "asked": "2026-12-11T15:20:07Z", "by": "an admin", "phase": "final-copies",
             "active": true, "tier": 2, "tiers": 2, "hold": null, "ended": null, "why": "", "decisions": [],
             "machines": 1, "ready": 0, "started": 0, "up": 0, "failed": 0, "left_out": 0, "went_back": 0, "notes": []}}
```

A group with a machine that is not ready:

```json
{"error": "the cutover of application group shop was not started: 1 of its machines is not ready. Nothing was changed",
 "action": "cutover", "group": "shop",
 "refused": [{"id": "jdb01bbbbb", "name": "db01_20261211-0900", "reason": "a copy is being stopped"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | started, or ordered: a machine that stands in for one of the first part is away. Then the answer has `cutover_waits` (why) and `until` in the place of `cutover`, and the group `cutover_plan`, `plan_by` and `plan_wait` | |
| 400 | it is cutting over already | `this group is cutting over already` |
| 400 | the group has no machines / every machine is cut over | `the group has no machines` / `every machine of the group is cut over already` |
| 404 | no such group, or not seen | `no such application group` |
| 409 | machines are not ready | `the cutover of application group shop was not started: 1 of its machines is not ready. Nothing was changed`, with `refused` naming each machine and why |

Notes: a planned time is dropped (a person chose now), and so are cutovers planned for single machines
of the group. The reasons in `refused` are those of a single cutover (paused, no good copy yet, last
copy failed, unreadable parts not decided, a test VM, a copy running or being stopped, ...). How it goes
on: [How an application group cuts over](#how-an-application-group-cuts-over). Audit
`app-group.cutover`.

### POST /api/app-groups/{group}/plan

Plans the group's cutover for a time, or takes the plan back. Admin; operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `at` | body | RFC 3339 time | | the time; left out: the plan is taken back |
| `at_once` | body | bool | as it is set | as in [cutover](#post-apiapp-groupsgroupcutover) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/plan" -d '{"at":"2027-01-16T16:00:00Z"}'
```
```json
{"action": "plan", "group": "shop", "at": "2027-01-16T16:00:00Z", "own_plans_dropped": 2, "done": [],
 "refused": [{"id": "jdb01bbbbb", "name": "db01_20261211-0900", "reason": "a copy is being stopped"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | planned (or the plan taken back) | |
| 400 | it is cutting over, also when the plan is to be taken back | `this group is cutting over already` |
| 400 | the time is past | `that time is in the past` |
| 400 | more than 60 days ahead | `that time is more than 60 days away` |
| 404 | no such group, or not seen | `no such application group` |

Notes: `own_plans_dropped`: cutovers planned for single machines of the group that were cancelled.
`refused` says now what would refuse the cutover if its time were now; nothing is refused yet. At its
time the cutover starts as [cutover](#post-apiapp-groupsgroupcutover) does; while machines are not
ready it waits (`plan_wait` says why) and is dropped an hour after its time (`plan_missed`; `plan_until` where it waits
for a machine that stands in for one of its own). Audit `app-group.plan`.

### POST /api/app-groups/{group}/retry

A held cutover: try again what failed, or wait longer. Admin; operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/retry"
```
```json
{"action": "retry", "group": "shop", "done": [], "refused": [],
 "cutover": {"phase": "final-copies", "active": true, "hold": null,
             "decisions": ["2026-12-11 15:20:37Z an admin: wait longer (another 45m0s for the machines that are not ready)"],
             "holds": [{"at": "2026-12-11T15:20:37Z", "until": "2026-12-11T15:20:37Z", "why": "copy-failed",
                        "name": "web01_20261211-0900", "text": "its copy before the cutover failed: the source did not answer"}],
             "…": "…"}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done | |
| 400 | not held | `the group's cutover is not held: there is nothing to try again` |
| 400 | the start of a new VM still fails | `the new VM of web01_20261211-0900 could still not be started: …` |
| 400 | held for a source not confirmed off | `its new VM starts by itself when its source is confirmed off: check the source, or start the new VM on the machine's page` |
| 400 | held for a source that has not confirmed that its stopped services stay stopped | `its new VM starts by itself when its source has confirmed that the services stopped on it stay stopped: check the source, or start the new VM on the machine's page` |
| 400 | nothing can be tried at this point | `nothing can be tried again at this point of the cutover` |
| 404 | no such group, or not seen | `no such application group` |

Notes: what is tried again depends on the phase; see [How an application group cuts
over](#how-an-application-group-cuts-over). Recorded in the cutover's `decisions`. Audit `app-group.retry`.

### POST /api/app-groups/{group}/start-good

A held cutover: go on without the machines that are not ready (before any new VM is started), or
without waiting for the machine the start is held for. A recorded decision. Admin; operator for a group
it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/start-good"
```
```json
{"error": "the group's cutover is not held: there is nothing to decide", "action": "start-good", "group": "shop", "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done | |
| 400 | not held | `the group's cutover is not held: there is nothing to decide` |
| 400 | no copy before the cutover failed | `no machine's copy has failed: the cutover goes on by itself` |
| 400 | no machine is behind | `no machine is behind: the cutover goes on by itself` |
| 400 | wrong phase | `nothing can be left out at this point of the cutover` |
| 404 | no such group, or not seen | `no such application group` |

Notes: the machines left out are cut over on their own later; their records say so. Audit
`app-group.start-good`.

### POST /api/app-groups/{group}/give-up

Gives the group's cutover up, in every phase before its end: what was done is taken back, the sources
that were shut down or disconnected come back in start order. New VMs that were started are powered off
first; that takes a confirmation. A copy that was asked for this cutover and has not begun does not begin. With no cutover running, the group's planned cutover is taken back when
its time has come and it waits for its machines; for a time to come, use `plan`. Admin; operator for a
group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `confirm` | body | string | | only when new VMs were started: `cutover.give_up.confirm` of the group, typed by a person: the group's name, with ` domain-controller` behind it when one of them is a domain controller |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/give-up" -d '{"confirm": "shop"}'
```
```json
{"action": "give-up", "group": "shop", "done": [], "refused": [],
 "cutover": {"phase": "giving-up", "active": true, "why": "given up by an admin", "tier": 1, "tiers": 2,
             "decisions": ["… an admin: wait longer (…)", "2026-12-11 15:20:37Z an admin: give up"], "…": "…"}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | given up (or already being given up) | |
| 400 | no cutover runs, and none whose planned time has come waits | `this group has no cutover to give up` |
| 400 | new VMs were started, and `confirm` is missing or another | `new VMs of this group were started: db01. Giving up powers them off, and what was written on them since stays on their disks only. To confirm, type: shop` |
| 400 | the platform had refused a start, and the new VM runs after all | `nothing was given up: the platform started the new VM of db01 after all, so the cutover of the group goes on. To return to the sources, give it up again` |
| 400 | somebody started new VMs of the group on the platform while they waited for it: nothing was done. A platform that does not answer is not waited for | `the platform says that these new VMs run, from their own disks, and hcimig did not start them: web01. Somebody started them there. …` |
| 404 | no such group, or not seen | `no such application group` |

Notes: allowed whether or not the cutover is held. In phase `copies-before` the cutover simply ends
(`not-started`); in every later phase it goes through `giving-up` to `given-up`. Machines whose new VM was
powered off have `status` `went-back` and a `back` object on their job, as after `go-back`. A new VM that
cannot be powered off holds the group (`not-off`), and no source comes back before it is off. Audit
`app-group.give-up`.

### POST /api/app-groups/{group}/go-back

Sends the whole group back to its sources after its cutover (since 2026-12-27, capability `app-groups.go-back`): every new VM of
it that runs is powered off, then the sources that were shut down or disconnected come back in start order. Also for a group whose
machines were cut over one by one, or in parts. The machines that are not on their new VM, and those whose source is gone, stay as they are.
Admin; operator for a group it sees.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `group` | path | string | | the group's name |
| `confirm` | body | string | | `go_back.confirm` of the [group](#get-apiapp-groupsgroup), typed by a person: its name, with ` domain-controller` behind it when one of the machines is a domain controller |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/go-back" -d '{"confirm": "shop"}'
```
```json
{"action": "go-back", "group": "shop", "done": [], "refused": [],
 "cutover": {"phase": "going-back", "active": true, "back_asked": "2026-12-27T03:10:12Z", "back_by": "an admin", "tier": 1, "tiers": 2,
             "decisions": ["2026-12-27 03:10:12Z an admin: go back with the whole group"], "…": "…"}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | it goes back (or does so already) | |
| 400 | `confirm` is missing or another | `new VMs of this group were started: db01, web01. Going back powers them off, and what was written on them since stays on their disks only. To confirm, type: shop` |
| 400 | its cutover still runs | `the cutover of this group is still running: to return to the sources, give it up` |
| 400 | one of its machines is at a cutover of its own | `web01 is being cut over on its own now: wait until that is through, or stop it on its page, then go back with the group` |
| 400 | none of its machines is on its new VM | `no machine of this group runs on its new VM: there is nothing to go back from` |
| 400 | the sources of all that are on their new VM are gone | `there is nothing to go back to: the sources of db01 are gone` |
| 404 | no such group, or not seen | `no such application group` |

Notes: the phases are `going-back` and, at the end, `went-back`; each machine ends as after [go-back](#post-apijobsidgo-back) of its own
(`failed`, with a `back` object). A new VM that cannot be powered off holds the group (`not-off`), and no source comes back before it is
off. The group's planned cutover is taken back. The record of the cutover before it stays, with this order in its `decisions`. Audit `app-group.go-back`.

## Plans from a list

A list a customer already has (an RVTools export, a CSV) is imported, assessed before any platform is
connected, matched to the VMs of a connection and applied. The file itself is not kept, only its
cleaned rows, in `plans/` on the data disk; lists are not part of the backup. A list is seen by admins
and by the account that imported it (others get `404`). At most 20 lists. Capability `plans`.

### GET /api/plans

The lists this account sees, newest first. Any signed-in account (a read-only account imports none,
so it sees none).

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/plans"
```
```json
{"plans": [{"id": "k3v9x2m1qa", "name": "estate.csv", "kind": "csv", "created": "2026-12-11T15:20:37Z", "version": 1,
            "bytes": 414, "sha256": "972f39e6…", "rows": 5, "sheets": ["machines"], "unknown_columns": [],
            "missing_columns": [], "notes": []}],
 "max": 20, "max_bytes": 67108864}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: each item is a [list](#the-plan-imported-list-object) without `assessment` and `changes`.

### POST /api/plans

Imports a file as a new list, or as a newer version of a list. Admin, operator.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | query | string | | the file's name: a label, cleaned; its extension helps to tell the kind |
| `replace` | query | string | | the id of a list this file is a newer export of |
| body | body | bytes | | the file itself, 64 MiB at most (any `Content-Type`) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/plans?name=estate.csv" \
  -H 'Content-Type: text/csv' --data-binary @estate.csv
```
```json
{"id": "k3v9x2m1qa", "name": "estate.csv", "kind": "csv", "created": "2026-12-11T15:20:37Z", "version": 1,
 "bytes": 414, "sha256": "972f39e6…", "rows": 5, "sheets": ["machines"], "unknown_columns": [], "missing_columns": [], "notes": [],
 "assessment": {"machines": 5, "templates": 0, "placeholders": 0, "no_disks": 0, "powered_on": 0, "powered_off": 0,
                "suspended": 0, "power_unknown": 5, "cpus": 0, "memory_mb": 0, "provisioned_mb": 0, "provisioned_known": 0,
                "used_mb": 0, "used_known": 0, "guest_used_mb": 0, "guest_used_known": 0,
                "verdicts": {"tested": 0, "untested": 0, "as-is": 0, "not-known": 5},
                "routes": {"agentless": 5, "agent": 0, "off": 0},
                "systems": [{"system": "Not said in the list", "verdict": "not-known", "machines": 5, "provisioned_mb": 0,
                             "note": "the list does not say which system runs in it"}],
                "flags": [], "planned": 4, "problems": 0,
                "basis": "From the list only: nothing was asked of any platform or machine. Every machine is checked again, against the machine itself, when it is added.",
                "unknown": ["whether the machine still exists and looks as the list says (the list is as old as its export)", "…"]}}
```

With `replace=k3v9x2m1qa` the answer keeps the id, has `"version": 2`, `updated`, and:

```json
"changes": {"added": 0, "removed": 1, "changed": 1, "same": 3,
            "added_names": [], "removed_names": ["ghost01"], "changed_names": ["web01"]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | imported | |
| 400 | the file is empty | `the file is empty` |
| 400 | an old Excel file | `this is an old Excel file (.xls): save it as .xlsx or as CSV and give that` |
| 400 | larger than 64 MiB | `the file is larger than 64 MiB: a list may be 64 MiB at most. Split it by datacenter or cluster, or save only the vInfo, vDisk, vNetwork and vPartition sheets` |
| 400 | 20 lists are kept | `20 lists are kept already: remove one that is no longer needed first` |
| 400 | `replace` names no list this account sees | `there is no list "nosuch0000" to import a newer one over` |
| 400 | the file cannot be read, or a limit is reached | one sentence saying what to do, e.g. `a row of the list is longer than 4 MiB, which no list of machines has: save the sheet again as CSV or .xlsx and give that`, `the list holds more than 256 MiB of text in the columns hcimig keeps: split it by datacenter or cluster and import the parts` |

Notes: what files are read and which columns: [The plan (imported list) object](#the-plan-imported-list-object).
Times in a list without a zone are read in the zone of the request header `X-Hcimig-TZ`, else UTC.
Nothing is kept when the import fails. Audit `plan.import` with the file's name, size and SHA-256.

### GET /api/plans/{id}

One list with its assessment. Admin; operator for a list it imported.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the list's id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/plans/k3v9x2m1qa"
```
```json
{"id": "k3v9x2m1qa", "name": "estate.csv", "kind": "csv", "version": 1, "rows": 5, "…": "…",
 "assessment": {"machines": 5, "planned": 4, "…": "…"}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 404 | no such list, or not this account's | `no such list` |

Notes: the [list](#the-plan-imported-list-object) as `POST /api/plans` answered it.

### GET /api/plans/{id}?rows=1

One list with one page of its rows, filtered. Admin; operator for a list it imported.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the list's id |
| `rows` | query | `1` | | ask for rows |
| `page` | query | integer | 1 | from 1 |
| `page_size` | query | integer | 100 | 1 to 500 |
| `q` | query | string | | a part of the name, the system text or the cluster |
| `verdict` | query | string | | `tested`, `untested`, `as-is`, `not-known` |
| `route` | query | string | | `agentless`, `agent`, `off`, `skip` |
| `flag` | query | string | | one flag (`rdm`, `independent`, `shared-disk`, `vsan`, `vvol`, `no-disks`, `secure-boot`, `template`, `placeholder`, `fault-tolerant`) |
| `wave` | query | string | | the list's wave column |
| `planned` | query | string | | `yes`: rows with a plan column filled in; `no`: without |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/plans/k3v9x2m1qa?rows=1&page_size=2&wave=wave-1"
```
```json
{"id": "k3v9x2m1qa", "…": "…", "total": 3, "page": 1, "page_size": 2,
 "list": [
   {"key": "n:dc1/cl-1/apps/web/web01", "name": "web01", "datacenter": "DC1", "cluster": "cl-1", "folder": "Apps/Web",
    "provisioned_mb": -1, "used_mb": -1, "guest_used_mb": -1,
    "wave": "wave-1", "group": "shop", "order": 2, "owner": "web team", "note": "front end",
    "window_start": "2027-01-16T22:00:00Z", "window_end": "2027-01-17T04:00:00Z",
    "verdict": "not-known", "route": "agentless", "why": ["the list does not say which system runs in it"]},
   {"key": "n:dc1/cl-1/apps/db/db01", "name": "db01", "…": "…"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | found | |
| 400 | bad page | `page is a number from 1` / `page_size is a number from 1 to 500` |
| 400 | the rows cannot be read from the data disk | `the rows of this list cannot be read from the data disk: …. Import the list again` |
| 404 | no such list, or not this account's | `no such list` |

Notes: `total` counts the rows after the filter. A row is described under
[The plan (imported list) object](#the-plan-imported-list-object).

### DELETE /api/plans/{id}

Removes a list. Machines added from it stay as they are. Admin; operator for a list it imported.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the list's id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/plans/k3v9x2m1qa"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 404 | no such list, or not this account's | `no such list` |

Notes: audit `plan.remove`.

### GET /api/plans/{id}/csv

Every row of the list in hcimig's own columns, with hcimig's verdict, to fill in the plan columns and
import again with `replace`. Admin; operator for a list it imported.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the list's id |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/plans/k3v9x2m1qa/csv" -o plan.csv
```
```
name,ref,uuid,bios_uuid,platform,datacenter,cluster,host,folder,power,os,cpus,memory_mb,disks,provisioned_mb,used_mb,guest_used_mb,networks,firmware,flags,system,verdict,route,why,wave,group,order,destination,datastore,network_map,window_start,window_end,owner,note,problems
web01,,,,,DC1,cl-1,,Apps/Web,,,,,,,,,,,,,not-known,agentless,the list does not say which system runs in it,wave-1,shop,2,,,,2027-01-16T22:00:00Z,2027-01-17T04:00:00Z,web team,front end,
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the file (`text/csv`, `attachment; filename="hcimig-list-k3v9x2m1qa-v1.csv"`) | |
| 404 | no such list, or not this account's | `no such list` |
| 500 | the CSV cannot be written | the writer's message |

Notes: times are written in the zone of `X-Hcimig-TZ`. A cell a spreadsheet would run as a formula
gets a leading `'`.

### GET /api/plans/{id}/preview

What applying the list to a connection would do. Nothing changes and no audit line is written. Admin;
operator for a list it imported (worked out within its scope).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the list's id |
| `connection` | query | string | | the connection whose VMs the rows are matched with |
| `wave` | query | string, repeatable | | only the rows of these waves (`wave=a&wave=b`; `wave=` alone: the rows without a wave) |
| `state` | query | string | | only the items of one state: `add`, `update`, `same`, `not-planned`, `skip`, `ambiguous`, `unmatched`, `refused` |
| `q` | query | string | | a part of the row's or the VM's name |
| `page` | query | integer | 1 | from 1 |
| `page_size` | query | integer | 100 | 1 to 500 |
| `refresh` | query | `1` | | list the connection's VMs again first |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/plans/k3v9x2m1qa/preview?connection=vc-a"
```
```json
{"list": "k3v9x2m1qa", "version": 1, "connection": "vc-a", "listed_at": "2026-12-11T15:20:37Z",
 "counts": {"add": 1, "update": 2, "same": 1, "not-planned": 0, "skip": 0, "ambiguous": 0, "unmatched": 1, "refused": 0},
 "waves": [{"name": "wave-1", "exists": false, "make": true, "machines": 2,
            "window_start": "2027-01-16T22:00:00Z", "window_end": "2027-01-17T04:00:00Z"},
           {"name": "wave-3", "exists": false, "make": true, "machines": 1}],
 "destinations": [{"destination": "hci-a", "machines": 1, "cpus": 2, "memory_mb": 8192, "disk_mb": 122880}],
 "total": 5, "page": 1, "page_size": 100, "off": 0,
 "items": [
   {"key": "n:dc1/cl-9/old/ghost01", "name": "ghost01", "state": "unmatched", "wave": "wave-1", "verdict": "not-known",
    "reason": "no VM of this name (or UUID) in the connection's list: list them again if the VM is new, or choose the connection that has it"},
   {"key": "n:dc1/cl-2/ops/mail01", "name": "mail01", "state": "add", "by": "name+place", "ref": "vm-104", "wave": "wave-3",
    "destination": "hci-a", "decided": "the list", "verdict": "not-known"},
   {"key": "n:dc1/cl-1/apps/web/web01", "name": "web01", "state": "update", "by": "name+place", "ref": "vm-101", "job": "jweb01aaaa",
    "wave": "wave-1", "destination": "hci-a", "group": "shop", "order": 2, "verdict": "not-known",
    "changes": ["wave: none -> wave-1", "group: none -> shop", "order: none -> 2", "owner: none -> web team", "note: none -> front end"]},
   {"key": "n:dc1/cl-2/apps/app01", "name": "app01", "state": "same", "by": "name+place", "ref": "vm-103", "job": "japp01cccc",
    "destination": "hci-a", "verdict": "not-known"}],
 "applied": false}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | worked out | |
| 400 | unknown `state` | `state is one of add, update, same, not-planned, skip, ambiguous, unmatched, refused` |
| 400 | bad page | `page is a number from 1` / `page_size is a number from 1 to 500` |
| 400 | no such connection, or not in the operator's scope | `no connection called "vc-x"` |
| 400 | the connection's VMs cannot be listed | the listing's error |
| 404 | no such list, or not this account's | `no such list` |
| 501 | the connection's kind is not in this build | `not available in this build of hcimig yet` (with `"code": "not_available"`) |

Notes: the outcome is described under [The plan (imported list) object](#the-plan-imported-list-object);
how rows are matched and where a machine to add goes: [What a plan matches and never
guesses](#what-a-plan-matches-and-never-guesses). The counts cover every state (after `wave`), `total`
the items after `state` and `q`. Without `state` the items come in this order: refused, ambiguous,
unmatched, add, update, not-planned, same, skip.

### POST /api/plans/{id}/apply

Does what the preview says, worked out again at this moment for the account that asks: makes the
waves the list names that are missing (admin only), moves and updates machines already added, and
adds the others as one batch. Admin; operator for a list it imported (scope checks as for a batch).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the list's id |
| `connection` | body | string | | the connection |
| `waves` | body | array of string | all rows | only the rows of these waves (`""`: the rows without a wave) |
| `key` | body | string | | idempotency key of the batch: the same key again returns the batch it started |
| `setup` | body | object | added, not started | the set-up of the machines added, as `setup` of `POST /api/jobs/batch` (its `destination` and `target` are not read) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/plans/k3v9x2m1qa/apply" \
  -d '{"connection":"vc-a","waves":["wave-1"],"key":"shop-2027-01"}'
```
```json
{"list": "k3v9x2m1qa", "version": 1, "connection": "vc-a", "listed_at": "2026-12-11T15:20:37Z",
 "counts": {"add": 0, "update": 2, "same": 0, "not-planned": 0, "skip": 0, "ambiguous": 0, "unmatched": 1, "refused": 0},
 "waves": [{"name": "wave-1", "exists": false, "make": true, "machines": 2, "window_start": "2027-01-16T22:00:00Z", "window_end": "2027-01-17T04:00:00Z"}],
 "destinations": [], "total": 3, "page": 1, "page_size": 100,
 "items": [{"name": "ghost01", "state": "unmatched", "…": "…"},
           {"name": "web01", "state": "update", "job": "jweb01aaaa", "changes": ["wave: none -> wave-1", "group: none -> shop", "…"], "…": "…"},
           {"name": "db01", "state": "update", "job": "jdb01bbbbb", "…": "…"}],
 "applied": true, "waves_made": ["wave-1"], "updated": 2}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | applied | |
| 400 | body is not JSON | the decoder's message |
| 400 | nothing to add or change | `nothing to do: the list adds no machine to this connection and changes none (see the preview for why)` |
| 400 | the batch could not start | `the machines could not be added: …` |
| 400 | as for the preview | the same sentences |
| 404 | no such list, or not this account's | `no such list` |

Notes: the answer is the outcome (first page, every state) with `applied: true`, `waves_made`,
`updated` and, when machines were added, `batch`: follow it with `GET /api/jobs/batch/{id}`; a VM the
batch refuses is refused there with the reason. Without `setup` the machines are added and not
started: quiesce on, the new VM started at cutover (left off for a machine that is switched off now),
nothing done to the source, no schedule. An apply
never removes a machine, never changes a source, and never adds a VM twice (a VM already added is
`same` or `update`). A machine updated from a list with a `group` is put into that application group
(tier `order`); a group it cannot join is a note on the item, not a refusal. For an account that is
not an admin, a group it may not use (one with machines outside its scope) is not joined: the machine
is added without it, and the preview and the apply say so on the item (`the list says application
group shop, but …: the machine is not put into it`); a group that does not exist yet is made as that
account's own. Audit `plan.apply` (and
`wave.create` for each wave made).

## SCP

An SCP connection is read through these calls: its resource pools and
whether hcimig can migrate into each, its tenants with their quota, what a
tenant has in a pool, and the SCP destination of a pool. All are admin
only. A connection that is not SCP answers 400 `vc-a is not an SCP
connection`. SCP data is read at most every 10 minutes unless
`refresh=1` asks again.

### GET /api/connections/{name}/scp

The resource pools, their clusters and whether hcimig can migrate into
each. Tenants are counted here, not listed. The first read after an admin
added the connection, and every one with `refresh=1`, may make SCP
destinations by themselves (see [The SCP route](#the-scp-route)). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `name` | path | string | | an SCP connection |
| `refresh` | query | `1` | | read SCP again now |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/scp-a/scp"
```
```json
{"connection": "scp-a", "version": "6.12.0", "at": "2026-12-11T09:00:00Z", "age_s": 0, "took_ms": 2, "error": "", "tenants": 3,
 "pools": [
   {"id": "az-0000-a", "name": "Pool-A", "type": "hci", "status": "normal", "version": "6.12.0", "target": false, "state": "needs-sign-in",
    "text": "sign in to HCI 192.0.2.11 to migrate into this pool, or add an SCP destination for this pool: VMs are then made through SCP",
    "cluster": {"id": "cl-a", "name": "cluster-a", "ip": "192.0.2.11", "cpu_total_mhz": 100000, "cpu_used_mhz": 25000.5,
                "memory_total_mb": 262144, "memory_used_mb": 131072, "storage_total_mb": 4000000, "storage_used_mb": 1000000.5},
    "hci": {"address": "192.0.2.11", "unlocked": false}, "tenants": 2},
   {"id": "az-0000-b", "name": "Pool-B", "type": "hci", "target": true, "state": "ready", "route": "hci",
    "text": "VMs are made on HCI 192.0.2.10 (connection hci-a, destination hci-a) and handed over at the cutover",
    "hci": {"address": "192.0.2.10", "connection": "hci-a", "linked_by": "override", "unlocked": true, "destinations": ["hci-a"]}, …},
   {"id": "az-0000-v", "name": "Pool-V", "type": "vmware", "target": false, "state": "not-a-target", "text": "a vmware pool: not a target", …}]}
```

- `state`: `ready`; `needs-sign-in` (no HCI connection at the cluster's
  address); `locked` (the HCI connection has no password in memory);
  `needs-destination` (signed in, but no destination uses that HCI
  connection); `not-a-target` (a VMware pool). Only `ready` pools take
  machines.
- `route`: `hci` (made on the pool's HCI, the default when both routes
  work) or `scp` (made through SCP alone); `scp_destinations` lists the
  pool's SCP destinations; `route_removed: true` when a person removed one.
- `hci.linked_by`: `address` (an HCI connection at the cluster's `ip`) or
  `override` (linked by hand,
  [`PUT …/scp/pools/{az}`](#put-apiconnectionsnamescppoolsaz)).
- `error`: what SCP said when the last read failed (the cached list is
  still given).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | read (or the cached list) | |
| 400 | not an SCP connection | `vc-a is not an SCP connection` |
| 404 | no such connection | `no such connection` |
| 404 | a path under .../scp that names nothing | `there is no call /api/connections/scp-a/scp/dance: an SCP connection has GET .../scp, .../scp/tenants and .../scp/place, and PUT .../scp/pools/{az}` |
| 405 | another method | `this call takes GET only` (`this call takes PUT only` on .../scp/pools/{az}) |
| 502 | SCP could not be read and nothing is cached | SCP's reason |

### GET /api/connections/{name}/scp/tenants

The tenant picker: searched and paged in the cached list (a page never
reads SCP's tenants again). "No tenant" is not in the list: it is the
empty tenant (the VM stays under SCP's admin project). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `q` | query | string | | part of the name or id (any case) |
| `pool` | query | string | | only tenants linked to this pool |
| `offset` | query | number | 0 | skip this many |
| `limit` | query | number | 50 | at most 500 |
| `refresh` | query | `1` | | read SCP again now |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/scp-a/scp/tenants?q=one&pool=az-0000-a"
```
```json
{"total": 1,
 "items": [{"id": "proj000000000000000000000tenant1", "name": "tenant-one", "enabled": true, "pools": ["az-0000-a", "az-0000-b"]}]}
```

A row also has the tenant's quota left per pool when the manager read it in
the last 10 minutes (a `place`, a check or a dry run of that tenant reads
it); the list never reads quotas by itself (capability
`scp.tenants.quota`). `-1` is no limit; with `pool` only that pool's entry:

```json
{"id": "proj…", "name": "tenant-one", "enabled": true, "pools": ["az-0000-a"], "quota_at": "…",
 "quota": [{"pool": "az-0000-a", "pool_name": "Pool-A", "cores_left": 8, "memory_mb_left": 16384,
            "storage": [{"storage_class": "1111…", "name": "Fast storage", "mb_left": 204800}]}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | read | |
| 502 | SCP could not be read and nothing is cached | SCP's reason |

### GET /api/connections/{name}/scp/place

Everything the pickers need for one tenant in one pool: VM groups,
networks and quota, read on demand and kept 10 minutes per tenant and
pool. Without `tenant`: the admin project's groups and networks, no quota.
Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `pool` | query | string | | the pool's id or name (required) |
| `tenant` | query | string | | the tenant's id or exact name (letter case included); empty: no tenant |
| `refresh` | query | `1` | | read SCP again now |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/scp-a/scp/place?pool=az-0000-a&tenant=tenant-one"
```
```json
{"pool": "az-0000-a", "pool_name": "Pool-A", "tenant": "proj000000000000000000000tenant1", "tenant_name": "tenant-one",
 "linked": true, "error": "", "at": "2026-12-11T09:00:00Z", "age_s": 0,
 "groups": [{"id": "grp-one-default", "name": "Default group"}],
 "networks": [{"ref": "vpc:sub-1", "kind": "vpc", "label": "one-vpc / one-subnet (192.0.2.128/25)", "vpc": "one-vpc", "subnet": "one-subnet",
               "cidr": "192.0.2.128/25", "gateway": "192.0.2.129", "dhcp": true},
              {"ref": "classic:dvs-one", "kind": "classic", "label": "one-switch (classic)", "switch": "one-switch"}],
 "no_network_text": "",
 "quota": {"cores": {"limit": 8, "in_use": 0, "left": 8, "waiting": 0},
           "memory_mb": {"limit": 16384, "in_use": 0, "left": 16384, "waiting": 0},
           "storage": [{"tag": "1111…", "name": "Fast storage", "limit": 204800, "in_use": 0, "left": 204800, "waiting": 0}]},
 "waiting_jobs": 0}
```

- `left` = limit − in use; `-1` is unlimited. `waiting`: what the jobs of
  this tenant and pool not yet handed over will take; show `left − waiting`.
- `networks[].kind`: `vpc`, `classic` or `edge` (an edge has `switch`,
  `port_group`, `vlan`); `ref` is what a target's card names. `carries`:
  [what it hands to a card](#what-a-network-hands-to-a-card); SCP does not say it of a classic switch.
- `quota` is null without a tenant.
- A tenant not linked to the pool: `{"linked": false, "error": "tenant tenant-two is not linked to resource pool Pool-A", …}` (200).
- `no_network_text`: SCP's sentence when the tenant has no network in the
  pool; hcimig never makes networks.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | read | |
| 400 | no pool | `pool is required` |
| 404 | unknown pool | `SCP scp-a has no resource pool "az-nope"` |
| 404 | unknown tenant | `SCP scp-a has no tenant "tenant-nine"` |
| 404 | the tenant's name in another letter case | `SCP scp-a has no tenant named exactly "TENANT-ONE" (tenant names are matched with their letter case; SCP has "tenant-one"): write the name as SCP shows it, or the tenant's id` |
| 404 | a name several tenants share | `SCP scp-a has 2 tenants named "tenant-one" (ids …): name the tenant by its id` |
| 502 | SCP could not be read | SCP's reason |

### PUT /api/connections/{name}/scp/pools/{az}

Links a pool to an HCI connection by hand, for when SCP knows the cluster
by another address than the HCI connection's. `""` takes the link back.
Audited as `scp.link`. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `az` | path | string | | the pool's id |
| `hci_connection` | body | string | | an HCI connection's name, or `""` |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X PUT "$M/api/connections/scp-a/scp/pools/az-0000-b" -d '{"hci_connection":"hci-a"}'
```
```json
{"pool": "az-0000-b", "hci_connection": "hci-a"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | not an HCI connection | `there is no HCI connection called "nope"` |
| 400 | body not JSON | the decoder's message |

### GET /api/connections/{name}/scp/pools/{az}/route

What an SCP destination of the pool can be given, read from SCP: the
pool's datastores (with their storage policies), the admin project's
classic networks and edge port groups and VM groups in the pool, the ISO
images SCP has for it, and the SCP destinations it has. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `az` | path | string | | the pool's id or name |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/scp-a/scp/pools/az-0000-a/route"
```
```json
{"pool": "az-0000-a", "pool_name": "Pool-A",
 "datastores": [{"id": "ds00000a_vs_vol_rep2", "name": "VirtualDatastore1", "free_mb": 3000000, "type": "vs", "virtual": true,
                 "policies": [{"id": "0a0a0a01", "name": "2_replica", "replica": "rep2", "default": true},
                              {"id": "0a0a0a02", "name": "2_replica_high_performance", "replica": "rep2"}]},
                {"id": "san-lun-a", "name": "SAN-LUN", "free_mb": 9000000, "type": "iscsi", "virtual": false}],
 "networks": [{"id": "dvs-admin", "name": "copy-net"}],
 "groups": [{"id": "grp-admin-default", "name": "Default group"}, {"id": "grp-admin-mig", "name": "migrated"}],
 "images": [], "destinations": []}
```

- `virtual`: the datastore an automatic choice may take (SCP type `vs`,
  aSAN); any other kind is used only when named.
- `policies`: none on an SCP older than 6.9.0, or for external datastores
  (capability `scp.route-policy-image`).
- `images`: ISO images SCP has for the pool that no manager uploaded;
  `image_now`: the name the manager's own boot image has in SCP.
- `networks`: classic networks first, then edges as `Edge/port group`.
- `destinations` is `[]` when the pool has none (an older manager answers null).

| Status | When | The error a caller sees |
|---|---|---|
| 200 | read | |
| 400 | unknown pool | `SCP scp-a has no resource pool "az-nope"` |
| 400 | a VMware pool | `resource pool Pool-V is a vmware pool: VMs are made only in HCI pools` |
| 400 | SCP refused a read | SCP's reason |
| 405 | another method | `this call takes GET or POST only` |

### POST /api/connections/{name}/scp/pools/{az}/route

Saves the SCP destination of the pool (driver `scp`): new VMs are made,
copied, switched and started through SCP, under the admin project, and
handed to their tenant at the cutover. It is then checked in the
background (`checking: true`). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `az` | path | string | | the pool's id or name |
| `network` | body | string | | required: id or name of a classic network or edge port group of the admin project in the pool; the new VMs reach the manager from it while they copy |
| `storage` | body | string | automatic | a datastore's id or name; empty: the virtual datastore with most room |
| `storage_policy` | body | string | SCP's default | a policy of that datastore (id or name); only with `storage` |
| `group` | body | string | | a VM group of the admin project (id or name) |
| `image` | body | string | the manager uploads its own | an ISO image already in SCP for the pool (id or name): the new VMs boot from it |
| `name` | body | string | `scp-<pool name>` | the destination's name |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/scp-a/scp/pools/az-0000-a/route" \
  -d '{"network":"copy-net","group":"migrated"}'
```
```json
{"ok": true, "name": "scp-pool-a", "checking": true}
```

The destination keeps ids with the names beside them (`network_name`,
`storage_name`, `storage_policy_name`, `group_name`, `image_name`,
`pool_name`). Saving again replaces every choice: one left out is cleared.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | no network | `choose the network the new VMs use while they copy (network): a classic network or an edge port group of the admin project in this pool that reaches this manager` |
| 400 | unknown network or group | `the admin project has no classic network or edge port group "x" in resource pool Pool-A` |
| 400 | unknown datastore | `resource pool Pool-A has no datastore "x"` |
| 400 | a policy without a datastore | `a storage policy is chosen together with its datastore: choose the datastore too (storage), or leave the policy empty for SCP's default` |
| 400 | unknown policy | `datastore VirtualDatastore1 has no storage policy "x" (SCP lists: 2_replica, 2_replica_high_performance)` |
| 400 | unknown image | `SCP has no ISO image "x" for resource pool Pool-A: upload this manager's boot image in SCP as an ISO image for the pool first, or leave the image empty and the manager uploads it` |
| 400 | the image is a manager installer | the reason |
| 400 | as for the GET | |
| 409 | the name is another destination's (as a rename to it) | `there is a destination called hci-a already: give this one another name` |

## Hooks

A cutover hook is an HTTPS POST from the manager to your automation at three points of a cutover:
`before-cutover` and `before-start` are gates (only a 2xx answer lets the cutover go on),
`after-cutover` is told. Hooks are set for all machines, for a wave or for a machine; the narrowest
one wins. Admin only (an operator or read-only account gets `403`). Capability `hooks`. Addresses and
secrets are never returned. What the body holds and what a gate decides: [What a cutover hook may
hold](#what-a-cutover-hook-may-hold).

### GET /api/hooks

Every hook, by level. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/hooks"
```
```json
{"global": {"before-cutover": null, "after-cutover": null,
            "before-start": {"where": "https://automation.example.com/…itch", "fingerprint": "5e8c0a7d…c8e0b1",
                             "timeout_seconds": 30, "on_silent": "stop", "has_secret": true, "address_kept": true,
                             "set": "2026-12-11T15:20:37Z", "by": "admin"}},
 "waves": {"wave-1": {"before-cutover": null, "before-start": null,
                      "after-cutover": {"where": "https://automation.example.com/…lose", "timeout_seconds": 10, "on_silent": "",
                                        "has_secret": false, "address_kept": true, "…": "…"}}},
 "machines": {"jdb01bbbbb": {"name": "db01_20261211-0900", "before-cutover": null, "after-cutover": null,
                             "before-start": {"off": true, "set": "2026-12-11T15:20:37Z", "by": "admin"}}},
 "points": ["before-cutover", "before-start", "after-cutover"],
 "limits": {"gate_default_seconds": 30, "after_default_seconds": 10, "max_seconds": 120},
 "signins_kept": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: every level has the three points; `null`: none set at that level. Each hook is a
[hook](#the-hook-object). `signins_kept: false`: addresses and secrets are kept in memory only and are
gone after a restart (`address_kept: false`).

### GET /api/hooks?job={id}

Every hook, and which one applies to one machine at each point. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `job` | query | string | | a job id (an unknown id gives the plain answer) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/hooks?job=jdb01bbbbb"
```
```json
{"global": {"…": "…"}, "waves": {"…": "…"}, "machines": {"…": "…"}, "points": ["…"], "limits": {"…": "…"}, "signins_kept": true,
 "job": "jdb01bbbbb", "wave": "wave-1",
 "effective": {"after-cutover": {"from": "wave", "where": "https://automation.example.com/…lose", "timeout_seconds": 10, "…": "…"},
               "before-start": {"off": true, "from": "machine"}}}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: `effective` has, per point, the hook that applies with `from` (`machine`, `wave`, `global`), or
`{"off": true, "from": ...}` where a level says "none here"; a point with no hook is left out.

### POST /api/hooks

Sets one hook (or "none here" for a wave or a machine), and answers like
[GET /api/hooks](#get-apihooks). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `scope` | body | string | | `global`, `wave` or `machine` |
| `name` | body | string | | the wave's name, or the job id; not read for `global` |
| `point` | body | string | | `before-cutover`, `before-start`, `after-cutover` |
| `url` | body | string | kept | `https://...`, one line, 2000 characters at most, no user or password in it |
| `secret` | body | string | kept | shared secret, 256 characters at most; `""` removes it |
| `fingerprint` | body | string | kept | SHA-256 of the server's certificate, 64 hex digits (colons allowed); `""`: the system's authorities |
| `timeout_seconds` | body | integer | kept; 0 | 0 to 120; 0: 30 for a gate, 10 for each try after the cutover |
| `on_silent` | body | string | kept; `stop` | gates only: `stop` or `go` when there is no answer at all |
| `off` | body | boolean | false | true: "none here" (a wave or a machine only); the rest is not read |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/hooks" \
  -d '{"scope":"global","point":"before-start","url":"https://automation.example.com/hooks/dns-switch","secret":"s3cret-shared","timeout_seconds":30,"on_silent":"stop"}'
```
```json
{"global": {"before-cutover": null, "after-cutover": null,
            "before-start": {"where": "https://automation.example.com/…itch", "fingerprint": "", "timeout_seconds": 30,
                             "on_silent": "stop", "has_secret": true, "address_kept": true,
                             "set": "2026-12-11T15:20:37Z", "by": "admin"}},
 "waves": {}, "machines": {}, "…": "…"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | set | |
| 400 | body is not JSON | the decoder's message |
| 400 | unknown point | `point: one of before-cutover, before-start, after-cutover` |
| 400 | unknown scope | `scope: global, wave or machine` |
| 400 | no such wave / job | `there is no wave called "nosuch"` / `no such job` |
| 400 | "none here" for global | `"none here" is for a wave or a machine: remove the manager's own hook instead` |
| 400 | not https | `the address must start with https:// (hcimig sends nothing over a connection it cannot check)` |
| 400 | no address and none kept | `a hook needs its address (https://...)` |
| 400 | bad address | `the address must look like https://host/path` / `the address must be one line without spaces, 2000 characters at most` / `do not put a user name or password into the address: use the shared secret` |
| 400 | bad fingerprint | `the certificate fingerprint must be its SHA-256: 64 hex digits (colons are fine)` |
| 400 | bad time limit | `timeout_seconds: 1 to 120 (0: the default, 30 for a gate and 10 after the cutover)` |
| 400 | `on_silent` on after-cutover | `on_silent is for the two gates: nothing waits for the hook after the cutover` |
| 400 | bad `on_silent` | `on_silent: stop or go` |
| 400 | secret too long | `the shared secret is too long (256 characters at most)` |

Notes: changing a hook, a field left out stays as it is (the address and the secret too). The address
and secret are kept with the platform sign-ins. A wave's hooks follow a rename of the wave and go when
the wave is removed; a machine's go with its job. Audit `hooks.set` (never the address or secret).

### DELETE /api/hooks

Removes one hook; the wider level applies again. Answers like [GET /api/hooks](#get-apihooks). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `scope` | query | string | | `global`, `wave`, `machine` |
| `name` | query | string | | the wave's name or the job id |
| `point` | query | string | | the point |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/hooks?scope=machine&name=jdb01bbbbb&point=before-start"
```
```json
{"global": {"…": "…"}, "waves": {"…": "…"}, "machines": {}, "…": "…"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 400 | unknown scope, no such wave or job | `scope: global, wave or machine` / `there is no wave called "nosuch"` / `no such job` |
| 404 | no hook there | `there is no such hook` |

Notes: audit `hooks.remove`.

### POST /api/hooks/test

Calls one hook now with `"test": true` in the body and waits for the answer. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `scope`, `name`, `point` | body | string | | which hook, as for [POST /api/hooks](#post-apihooks) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/hooks/test" -d '{"scope":"global","point":"before-start"}'
```
```json
{"ok": true, "status": 200, "answer": "{\"ok\":true,\"ticket\":\"***\"}", "error": "", "took_ms": 2,
 "where": "https://automation.example.com/…itch", "delivery": "b9532f4e1a901202"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the call was made (also when the hook refused or did not answer: see `ok`, `status`, `error`) | |
| 400 | body is not JSON, unknown scope, no such wave or job | as for POST /api/hooks |
| 404 | no hook set there, or "none here" | `there is no such hook` |

Notes: `status` 0 and `error` when there was no answer. `answer`: the first line of the answer, 300
characters at most, with values that look like secrets masked. A test of a global or wave hook
describes a machine called `test-machine`; of a machine hook, that machine. A test is never retried.
Audit `hooks.test`.

## Notifications

People are told when hcimig needs them, by webhook, LINE or email. An admin sets destinations, each with
the categories it wants. Admin only (an operator or read-only account gets `403`). Capability
`notifications`. When messages are sent: [When notifications are sent and how retries
work](#when-notifications-are-sent-and-how-retries-work).

### GET /api/notifications

The settings and every destination, with how its last message went. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/notifications"
```
```json
{"destinations": [
   {"id": "nd3f9a2b7c1e", "name": "ops chat", "kind": "webhook", "off": false, "events": ["problem", "offline", "cutover-done"], "zone": "Asia/Bangkok",
    "where": "https://automation.example.com/…Xy9Z", "fingerprint": "", "has_secret": true, "address_kept": true,
    "last": {"at": "2026-12-11T15:20:37Z", "ok": true, "kind": "test", "error": ""},
    "sent_last_hour": 0, "held_back": 0, "created": "2026-12-11T15:20:37Z", "by": "admin"},
   {"id": "nd71c2e8a04f", "name": "ops mail", "kind": "email", "off": false, "events": ["problem"], "zone": "",
    "host": "relay.example.com", "port": 587, "tls": "starttls", "user": "hcimig", "from": "hcimig@example.com",
    "to": ["ops@example.com"], "fingerprint": "", "has_secret": true,
    "last": null, "sent_last_hour": 0, "held_back": 0, "created": "2026-12-11T15:20:37Z", "by": "admin"}],
 "settings": {"gather_seconds": 60, "per_hour": 20, "offline_minutes": 10,
              "defaults": {"gather_seconds": 30, "per_hour": 30, "offline_minutes": 10}},
 "categories": ["problem", "offline", "platform", "cutover-start", "cutover-done", "wave-done"],
 "signins_kept": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |

Notes: each destination is a [notification destination](#the-notification-destination-object).

### POST /api/notifications

Changes the settings, adds a destination or changes one; answers like
[GET /api/notifications](#get-apinotifications). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `settings.gather_seconds` | body | integer | 30 | 5 to 600; 0: the default. Events within this time become one message per kind and cause |
| `settings.per_hour` | body | integer | 30 | 1 to 1000; 0: the default. Messages one destination gets in an hour |
| `settings.offline_minutes` | body | integer | 10 | 1 to 1440; 0: the default. Silence before an offline event is told |
| `destination.id` | body | string | | left out: add a destination; given: change that one (a field left out stays) |
| `destination.kind` | body | string | | `webhook`, `line` or `email` (when adding; cannot be changed) |
| `destination.name` | body | string | | one line, 64 characters at most, no `"` or `\`, unique |
| `destination.off` | body | boolean | false | switched off |
| `destination.events` | body | array of string | all (a new `line`: `problem`, `platform`) | of `problem`, `offline`, `platform`, `cutover-start`, `cutover-done`, `wave-done`; empty: all |
| `destination.fingerprint` | body | string | | SHA-256 of the server's certificate (webhook) or of the relay's (email) |
| `destination.url` | body | string | | webhook: `https://...` |
| `destination.secret` | body | string | | webhook: shared secret, 256 characters at most; `""` removes it |
| `destination.token` | body | string | | line: the channel access token of the account that sends; `""` keeps the one it has |
| `destination.host`, `destination.port` | body | string, integer | port 587 (`tls`: 465, `none`: 25) | email: the SMTP relay |
| `destination.tls` | body | string | `starttls` | email: `starttls`, `tls`, `none` |
| `destination.user`, `destination.password` | body | string | | email: sign-in at the relay (not with `tls: "none"`) |
| `destination.from`, `destination.to` | body | string, array | | email: one sender, 1 to 20 recipients. line: `to` only, 1 to 20 ids of people (`U` and 32 hex digits) or groups (`C...`) |
| `X-Hcimig-TZ` | header | string | what it has | the zone in which its messages about planned cutovers give their times, such as `Asia/Bangkok`; a zone set in Settings comes first |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/notifications" \
  -d '{"destination":{"kind":"webhook","name":"ops chat","url":"https://automation.example.com/notify/ops-chat-Xy9Z","secret":"chat-shared","events":["problem","offline","cutover-done"]}}'
```
```json
{"destinations": [{"id": "nd3f9a2b7c1e", "name": "ops chat", "kind": "webhook", "off": false,
                   "events": ["problem", "offline", "cutover-done"], "zone": "", "where": "https://automation.example.com/…Xy9Z",
                   "has_secret": true, "address_kept": true, "last": null, "sent_last_hour": 0, "held_back": 0, "…": "…"}],
 "settings": {"gather_seconds": 30, "per_hour": 30, "offline_minutes": 10, "defaults": {"…": "…"}},
 "categories": ["problem", "offline", "platform", "cutover-start", "cutover-done", "wave-done"], "signins_kept": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | body is not JSON | the decoder's message |
| 400 | a setting out of range | `gather_seconds: 5 to 600 (0: the default)` (likewise `per_hour: 1 to 1000`, `offline_minutes: 1 to 1440`) |
| 400 | 20 destinations exist | `there are 20 notification destinations already: remove one first` |
| 400 | unknown kind | `kind: webhook, email or line` |
| 400 | changing the kind | `the kind of a destination cannot be changed: add a new one` |
| 400 | bad name | `a destination needs a name: 64 characters at most, one line, without quotes or backslashes` |
| 400 | unknown event | `events: "sms" is not one of problem, offline, platform, cutover-start, cutover-done, wave-done` |
| 400 | webhook without address | `a webhook needs its address (https://...)` (and the address sentences of POST /api/hooks) |
| 400 | LINE without a token, or not a token | `LINE needs the channel access token of the account that sends (LINE Developers console, the channel, tab "Messaging API")` / `this is the channel secret. The channel access token is on the tab "Messaging API" of the same channel` / `the channel access token must be one line without spaces` |
| 400 | LINE without an id, or not an id | `to: 1 to 20 ids of people or groups ("Your user ID" on the tab "Basic settings" of the channel is your own)` / `to: "somchai.k" is not an id that LINE sends to. It is U (a group: C) and 32 characters: "Your user ID" on the tab "Basic settings" of the channel. A LINE ID or a phone number does not work` |
| 400 | bad email settings | `tls: starttls, tls or none` / `email needs the SMTP relay's host name (no port in it) and a port from 1 to 65535` / `from: one email address` / `to: 1 to 20 email addresses` / `to: "x" is not an email address` |
| 400 | a password without TLS | `a user name and password are not sent over a connection without TLS: choose starttls or tls, or leave the user empty (a relay inside your network that takes mail without a sign-in)` |
| 404 | changing an id the manager does not have | `no such notification destination` |
| 405 | another method | `this call takes GET or POST only` |
| 409 | the name is another destination's, when one is added or renamed | `there is already a notification destination called "ops chat"` |

Notes: `settings` and `destination` may come in one call; each setting is optional. When one part is
refused, nothing of the call is changed (with both, the record is the destination's entry). Adding the first
destination that is switched on starts the notifier; what is wrong at that moment is not sent. Audit
`notifications.settings`, `notifications.add`, `notifications.change` (never the address, secret, token or
password).

### DELETE /api/notifications/{id}

Removes a destination, with its kept address and secret. Answers like
[GET /api/notifications](#get-apinotifications). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the destination's id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/notifications/nd71c2e8a04f"
```
```json
{"destinations": [{"id": "nd3f9a2b7c1e", "name": "ops chat", "…": "…"}], "settings": {"…": "…"}, "…": "…"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | removed | |
| 404 | no such destination (with any method: an id it does not have is 404 first) | `no such notification destination` |
| 404 | a path under a destination that names nothing | `there is no call /api/notifications/nd71c2e8a04f/dance: a notification destination has DELETE /api/notifications/{id} and POST .../test` |
| 405 | another method, also `POST /api/notifications/{id}` (a destination is changed with POST /api/notifications and its id) | `this call takes DELETE only` |

Notes: audit `notifications.remove`.

### POST /api/notifications/{id}/test

Sends a test message to one destination now and waits for the result. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the destination's id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/notifications/nd3f9a2b7c1e/test"
```
```json
{"at": "2026-12-11T15:20:37Z", "ok": true, "kind": "test", "error": ""}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the message was tried (`ok: false` with `error` when it did not arrive) | |
| 404 | no such destination | `no such notification destination` |
| 405 | another method | `this call takes POST only` |

Notes: one try, no retry. The result becomes the destination's `last`. The message has `"kind":
"test"`, `"category": "test"`, `"test": true` and the text `This is a test message from the hcimig
manager. Nothing needs you.` For `line`, `ok` means that LINE took it: a message for a person who has not added the
account as a friend is taken too, and arrives nowhere. Audit `notifications.test`.

## Reports

The migration report (one HTML page, one Excel file, or CSV for scripts), what is still open in it and
the ticks on that, the hand-off record that the teams who keep the CMDB, firewall rules, backup and
monitoring need, and what stands on every report (customer, logo, project, signatures). The report and
its open points are for every signed-in account, held to its scope; ticks need an operator or the
admin, the settings the admin. Every CSV cell that starts with `=`, `+`, `-`, `@`, a tab or a carriage
return gets a leading `'`; in the Excel file such a text is text.

### GET /api/migration-report

The migration report as one HTML page with no outside resource (it opens offline and prints on A4).
Admin; a named account gets the machines in its scope (an archived one of an agent source
only when it was archived by a build that kept its account), and an application group's part only when it sees every
machine of the group.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `job` | query | string | | one machine (a job id) |
| `wave` | query | string | | the machines of a wave |
| `app_group` | query | string | | the machines of an application group (the report has a section per group, tier by tier) |
| `q`, `group`, `site`, `platform`, `destination`, … | query | string | | the filters of [GET /api/machines](#get-apimachines), with the same meaning: the report is of the machines that list shows. Its head names them |
| `list` | query | `1` | | an empty `wave=` is the list's filter "without a wave" (else it means every machine) |
| `done` | query | `1` | | only machines that are cut over; the report says so |
| `format` | query | `xlsx`, `csv`, `plan` | the page | [one Excel file](#get-apimigration-reportformatxlsx), [CSV](#get-apimigration-reportformatcsv), or [the plan](#get-apimigration-reportformatplan) of what is still to be cut over |
| `lang` | query | string | `en` | `en` or `th` |
| `tz` | query | integer | the manager's zone | the reader's offset from UTC in minutes, east positive (-720 to 840) |
| `customer` | query | string | the report settings | the name on the first page, 120 characters |
| `tests` | query | `1`, `0` | the report settings | with or without the sheet for the test by the people who use the machines |
| `full` | query | `1` | | every machine gets a page of its own (default: only those that need a look or are not finished) |
| `view` | query | `1` | | `Content-Disposition: inline` (show in the browser) instead of `attachment` |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?wave=wave-1&lang=th&tz=420" -o report.html
```
```
200 text/html; charset=utf-8
Content-Disposition: attachment; filename="hcimig-report-2026-12-11-1520.html"
<!DOCTYPE html>
<html lang="th"><head><meta charset="utf-8">…
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the page | |
| 400 | another `format` | `format=pdf is not known: xlsx, csv, plan, or none for the page` |
| 404 | `job` names no job | `no such job` |
| 405 | not GET | `this call takes GET only` |
| 500 | the page could not be made | the error |

Notes: without `job`, `wave`, `app_group` or a filter: every machine. A report of several machines is a
first page (counts, what needs a person, figures, what is good to know, sign lines), one line per
machine, then a block for each machine that needs a look or is not finished, at most 200; `full=1`
gives every machine its page, and a full report of more than 200 machines is written to the response
page by page. `job` with `full=1` or alone gives one machine's report, named
`hcimig-report-<machine>-<time>.html`. `wave` and `app_group` together keep the machines in both. What
is still open, and marking it as done: [below](#get-apimigration-reportopen). The page holds no script
and loads nothing; the answer's Content-Security-Policy allows neither.

### GET /api/migration-report?format=plan

The plan of the cutovers that are still to come, as one HTML page to print and to have approved: when each
machine moves, how long it takes, what was found beforehand, what becomes of the old machine, the steps of
a cutover and the way back, with the lines to sign of the report. Same access and the same choice of
machines as the report.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `format` | query | `plan` | | the plan |
| `job`, `wave`, `app_group`, the list's filters, `list` | query | string | | as for [the report](#get-apimigration-report) |
| `lang`, `tz`, `customer`, `view` | query | | | as for the report |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?format=plan&wave=wave-1&lang=th&tz=420" -o plan.html
```
```
200 text/html; charset=utf-8
Content-Disposition: attachment; filename="hcimig-plan-2026-12-11-1520.html"
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the page | |
| 404 | `job` names no job | `no such job` |
| 500 | the page could not be made | the error |

Notes: a start is the time set for the machine or its application group, else the window of its wave. How
long a cutover takes comes from the copies so far (`cutover_forecast` of [the job](#get-apijobsid)); before
the second copy it is not known. Machines that are cut over, or whose cutover has begun, are only counted.
The times and durations as data are `planned_at` and `expected_seconds` in the CSV.

### GET /api/migration-report?format=xlsx

The same report as one Excel workbook, for whoever works on with the numbers. Same access and the same
choice of machines as the HTML report.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `format` | query | `xlsx` | | the workbook |
| `job`, `wave`, `app_group`, the list's filters, `list`, `done` | query | string | | as for [the report](#get-apimigration-report) |
| `lang`, `tz` | query | | | as for the report: headings, states and times are in that language and zone |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?format=xlsx&wave=wave-1&lang=en&tz=420" -o report.xlsx
```
```
200 application/vnd.openxmlformats-officedocument.spreadsheetml.sheet
Content-Disposition: attachment; filename="hcimig-report-2026-12-11-1520.xlsx"
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the file | |
| 404 | `job` names no job | `no such job` |
| 500 | the file could not be made | the error |

Notes: its sheets are **Machines** (one line each, with the result and what is open), **Left to do**
(one line per machine and point, with who marked it as done, when, and the note), **Network cards**,
**For the firewall** (one line per connection of a machine whose new VM has, or gets, another IP address:
from, to, ports, the other machine, program, old address; only when there are any), **Disks**,
**For the CMDB** (the platforms' ids, tags, attributes and notes; maker, model, serial and asset number) and **About this file**.
Times are real dates and sizes are numbers in GiB, so both can be sorted and added up. A script that
needs columns that never move takes the CSV.

### GET /api/migration-report/open

What the report of these machines leaves to a person, point by point: what the check after the cutover
found, what nothing has confirmed yet, and what is to be done on the machine. With what somebody
already marked as done. General advice is no point: it stands once in the report under "Good to know".
Any signed-in account, for the machines in its scope.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `job`, `wave`, `app_group`, the list's filters, `list`, `done` | query | string | | as for [the report](#get-apimigration-report) |
| `lang`, `tz` | query | | | as for the report |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report/open?wave=wave-1"
```
```json
{"machines": 12, "cut_over": 10, "not_finished": 2, "checked": 7, "look": 1, "pending": 1, "left_off": 1, "open": 3, "done": 1,
 "points": [
  {"id": "look.addr", "kind": "look", "text": "Make sure that no other machine has the source's IP address", "open": 1, "done": 0,
   "machines": [{"id": "jweb01aaaa", "name": "web01", "why": "A person started the new VM although 192.0.2.21 answered on its network. Make sure that machine is off the network now, or two machines have one IP address."}]},
  {"id": "up", "kind": "check", "text": "Check that the new system is up", "open": 1, "done": 0,
   "machines": [{"id": "jdb01bbbbb", "name": "db01", "why": "The new VM was started, and nothing has confirmed yet that its system is up. Open its console, and check its IP address."}]},
  {"id": "bitlocker", "kind": "todo", "text": "Turn BitLocker on again", "sub": "…", "open": 1, "done": 1,
   "machines": [{"id": "jfs01ccccc", "name": "fs01", "why": "…"},
                {"id": "jfs02ddddd", "name": "fs02", "why": "…", "done": "2026-12-11T15:02:11Z", "by": "somchai", "note": "key kept in the safe"}]}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the points, `[]` for none | |
| 404 | `job` names no job | `no such job` |
| 405 | not GET | `this call takes GET only` |

Notes: `open` and `done` count each point on every machine that has it. `kind`: `look` (a check found
it; it decides the machine's result), `check` (nothing has confirmed that the new system is up), `todo`
(a follow-up; it changes no result). `left_off` counts the machines whose new VM was left off because the
source was: they need no check. `id` is the same in every language and on every machine, so one
order can tick a point on all of them. `why` is what was found on that machine; `word` is `true` where
the point is done by the person's word on the whole machine ([mark-checked](#post-apijobsidmark-checked)).
At most 200 machines are named for a point, those it is open on first; `more` says how many are not. With
`job` the answer has the machine's `name`. Machines that are not cut over are counted and have no points.
A point goes away by itself when hcimig sees that it is settled: for a new VM that nothing has confirmed,
or whose guest tools were not seen, the manager asks its platform again once a day, and soon after this
call (read only; about more than 50 machines one after the other).

### POST /api/migration-report/marks

Marks points as done, or takes that back. The report, the Excel file and the console then show who said
so, when, and the note. Admin; operator (own scope).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `job`, `wave`, `app_group`, the list's filters, `list` | query | string | | the machines, as for [the report](#get-apimigration-report) |
| `points` | body | strings | | the ids of [GET /api/migration-report/open](#get-apimigration-reportopen); `["*"]`: every point |
| `ids` | body | strings | | only these machines of them |
| `expect` | body | integer | | how many points the order is about, as the caller saw it; needed without `ids` |
| `note` | body | string | `""` | 500 characters at most |
| `undo` | body | boolean | `false` | mark them as open again |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/migration-report/marks?wave=wave-1" -d '{"points":["*"],"expect":3,"note":"looked at on site"}'
```
```json
{"points": 3, "machines": 3, "refused": []}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done; `refused` names the machines it was not done on, and why | |
| 400 | no `points` | `say which points (points): the ids of GET /api/migration-report/open` |
| 400 | neither `ids` nor `expect` | `give the machines (ids), or say how many points you expect this to change (expect)` |
| 400 | the note is too long | `the note has 612 characters: at most 500` |
| 403 | a read-only account | `your account viewer1 (read-only) may not POST /api/migration-report/marks` |
| 409 | the number is another one now | `this is about 4 points now, not 3: nothing was done; look at the list again` |

Notes: a tick covers what was found then: when it is put right and found wrong again later, the point is
open again; a new cutover begins anew. `up` is the word on the whole machine, the same as
[mark-checked](#post-apijobsidmark-checked); so are `up.off` (hcimig did not start the new VM, as chosen), `up.hand` (a
person operates the destination) and `up.gone` (the platform no longer has the new VM). Where such a new VM has another
point that needs a look, a tick of `up.off` or `up.hand` alone says that it was started, and the other point stays open.
A `todo` changes no result. Works on archived machines too.
Each machine is one line of the audit record (`report.mark`, `report.unmark`) and one of its own record.

### GET /api/migration-report?format=csv

For scripts and imports: one line per machine with columns that never move, sizes in bytes and times in
UTC. The report's figures, then the [hand-off record](#the-hand-off-record)'s columns, then `result`.
Same access as the HTML report. To read it yourself, take [the Excel file](#get-apimigration-reportformatxlsx).

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `format` | query | `csv` | | CSV |
| `job`, `wave`, `app_group`, the list's filters, `list`, `done` | query | string | | as for [the report](#get-apimigration-report) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?format=csv&wave=wave-1" -o machines.csv
```
```
machine,source,platform,system,state,new_vm,vm_id,destination,disk_bytes,copies,copy_seconds,changed_bytes,sent_bytes,first_copy,cutover_at,cutover_seconds,disk_after_cutover,hci_tools,warnings,verified_at,verify_compared_bytes,verify_repaired_bytes,unreadable_bytes,unreadable_accepted,scp_pool,scp_tenant,scp_group,scp_handover,scp_handover_at,network,datastore,nic_after_cutover,roles,role_accepted,app_group,app_tier,job_id,wave,source_site,source_connection,source_server_id,source_ref,source_vm_uuid,source_bios_uuid,source_datacenter,source_cluster,source_host,source_folder,source_macs,source_networks,source_ips,new_macs,new_networks,new_ips,new_ips_from,mac_kept,firmware,disks,cutover_by,source_after,source_before_final,source_notes,source_attributes,source_tags,carried_to_new_vm,disks_left_out,result,old_tools,checked_by,checked_at,checked_note,from_copy_of,windows_licence,source_maker,source_model,source_serial_number,source_asset_number,planned_at,expected_seconds,disk_data_encrypted,left_copies,source_limits,owner
db01_20261211-0900,db01,vmware,Ubuntu 22.04.5 LTS,synced,db01_20261211-0900,4000002,hci-a,64424509440,2,925,4294967296,1610612736,2026-12-11T13:50:07Z,,0,,,0,,,,,,,,,,,Edge/vlan10,DS1,,,,,,jdb01bbbbb,wave-1,local,vc-a,,vm-102,,,DC1,cl-1,esx-02.example.com,Apps/DB,00:50:56:00:00:02,VM Network,192.0.2.22/24,fe:fc:fe:00:00:02,,,,no,bios,Hard disk 1 64424509440,,keep,,,,,,,synced,,,,,,,,,,,2026-12-12T15:00:00Z,985,yes,,"CPU at most 2,000 MHz",Acme Co.
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the file (`text/csv`, UTF-8 with a byte-order mark, `hcimig-report-<time>.csv`) | |
| 404 | `job` names no job | `no such job` |

Notes: the columns before `job_id` stay where they are; new columns are only ever added at the end.
`result`: `checked`, `not-checked-yet`, `needs-a-look` or `left-off` for a machine that is cut over, `went-back`
for one a person took back to its source, the machine's state for any other. `old_tools`: what became of the old
platform's tools. `checked_by`, `checked_at`, `checked_note`: who [marked it as checked](#post-apijobsidmark-checked).
`from_copy_of`: the new VM was [started from its last copy](#post-apijobsidstart-from-copy) and holds the source as it was then.
`windows_licence`: `oem` for a Windows that was sold with its old machine; empty for any other, and where its disks were not looked at.
`source_maker`, `source_model`, `source_serial_number`, `source_asset_number`: the old machine as a list of equipment names it (`source.maker` and on of the hand-off record).
`planned_at`: when the cutover is set to start. `expected_seconds`: how long it takes by the copies so far, until the new system is up, or
until the new VM starts where nothing says how long that system needs. Both are empty for a machine that is cut over.
`disk_data_encrypted`: `yes`, `no` where a copy came from the platform without encryption, empty where the record does not say.
`left_copies`: `copies` of the hand-off record, each as `erp-01-test (test, hci-a, exists)` or `erp-01 (earlier, hci-a, deleted <time>)`.
`source_limits`: limits and guarantees of the source on its platform that the new VM does not have, in words ("CPU at most 2,000 MHz · Hard disk 1 at most 500 IOPS"). `owner`: as the
imported list names it. The other hand-off columns are
listed under [The hand-off record](#the-hand-off-record).

### GET /api/migration-report?format=csv&rows=cards

One line per network card, for scripts that set firewall rules, DHCP reservations or an IP address
management. Same access as the HTML report. (The Excel file has the same as a sheet.)

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `format`, `rows` | query | `csv`, `cards` | | this form |
| `job`, `wave`, `app_group`, the list's filters, `list`, `done` | query | string | | as for [the report](#get-apimigration-report) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?format=csv&rows=cards&job=jweb01aaaa"
```
```
machine,job_id,wave,state,card,source_card,source_mac,source_network,source_ips,new_vm,new_vm_id,destination,new_mac,new_network,new_ips,new_ips_from,mac_kept,nic_model,cutover_at
web01_20261211-0900,jweb01aaaa,wave-1,cutover,1,Network adapter 1,00:50:56:00:00:01,VM Network,192.0.2.21/24,web01_20261211-0900,4000001,hci-a,fe:fc:fe:00:00:01,,,,no,,
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the file (`hcimig-cards-<time>.csv`) | |
| 404 | `job` names no job | `no such job` |

Notes: card *n* of the source and card *n* of the new VM stand in one line. `card` is 1, 2, ... or
`other` for addresses the new system reported on something that is not one of its cards (then
`new_ips_from` is `guest`), or that were set for its first start on a card the record does not name
(`adaptation`). `mac_kept`: `yes` or `no`. `cutover_at`: RFC 3339, UTC. A machine without a
hand-off record has no lines.

### GET /api/report-settings

What stands on every report: the customer's name and logo, the project, who prepared it, a remark, who
signs, and whether a test sheet comes with it. All of it is optional. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/report-settings"
```
```json
{"customer": "Example Co.", "logo": "", "project": "Server move 2026, contract 12/2569", "prepared_by": "Example Integrator", "remark": "", "sign": [], "tests": false}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET or POST | `this call takes GET or POST only` |

Notes: `logo` is a data URL (`data:image/png;base64,...` or `data:image/jpeg;base64,...`), `""` for none.
`sign`: `[]` for the two usual lines (who ran the migration, and the owner of the machines).

### POST /api/report-settings

Sets any of them; what is not in the body stays as it is. Answers like GET. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `customer` | body | string | kept | one line, 120 characters at most |
| `logo` | body | string | kept | a PNG or JPEG as a data URL, 200 KB at most; `""` removes it |
| `project` | body | string | kept | the project, the contract, the instalment: one line, 200 characters at most |
| `prepared_by` | body | string | kept | the company or team that did the work: one line, 120 characters at most |
| `remark` | body | string | kept | some sentences for the first page: 1,500 characters and 20 lines at most |
| `sign` | body | strings | kept | who signs, one line each (`"Chair of the committee"`): 7 at most, 120 characters each; `[]` for the two usual lines |
| `tests` | body | boolean | kept | add a sheet on which the people who use the machines write down their test |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/report-settings" -d '{"customer":"Example Co.","project":"Server move 2026, contract 12/2569"}'
```
```json
{"customer": "Example Co.", "logo": "", "project": "Server move 2026, contract 12/2569", "prepared_by": "Example Integrator", "remark": "", "sign": [], "tests": false}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved | |
| 400 | body cannot be read | `the request could not be read (a picture larger than allowed?)` |
| 400 | a text too long or on two lines | `the name is too long (120 characters at most, one line)`, `the project is too long (200 characters at most, one line)`, `the name of who prepared it is too long (…)`, `the name of a signature line is too long (…)` |
| 400 | remark too long | `the remark has 1733 characters: at most 1500`, `the remark has 24 lines: at most 20` |
| 400 | too many who sign | `9 signature lines: at most 7` |
| 400 | not PNG or JPEG | `the picture must be a PNG or a JPEG file` / `the picture is not a PNG or a JPEG file` |
| 400 | picture too large | `the picture is too large (150 KB at most): use a smaller one` |

Notes: `customer=` and `tests=` on the report itself override these for one report.

## Audit

Every change made through the API, every sign-in and every refusal is one line of the audit record.
Admins read it here.

### GET /api/audit

Entries of the audit record, newest first, filtered and paged. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `limit` | query | int | 200 | entries per page, 1 to 5000 (another number: 200) |
| `actor` | query | string | | exactly this actor: an account's name, `admin`, `node`, `manager` or `anonymous` |
| `action` | query | string | | exactly this action (`job.cutover`) |
| `action_prefix` | query | string | | actions that start with it (`account.`, `machines.`) |
| `target` | query | string | | exactly this target (a job id, an account, a path) |
| `q` | query | string | | matches the target or what the machine is called (any part, any case) |
| `since` | query | time | | at or after (RFC 3339) |
| `until` | query | time | | at or before (RFC 3339) |
| `before` | query | time | | strictly before (RFC 3339): the next page, from `next_before` |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/audit?action_prefix=account.&limit=2"
```
```json
{"entries": [
  {"at": "2026-12-11T15:18:41.956Z", "actor": "operator1", "action": "account.login", "target": "operator1", "remote": "192.0.2.50:51234"},
  {"at": "2026-12-11T15:18:41.903Z", "actor": "anonymous", "action": "account.login", "target": "operator1", "remote": "192.0.2.50:51234",
   "result": "wrong name or password", "f": {"remote": "192.0.2.50:51234"}}],
 "next_before": "2026-12-11T15:18:41.903Z"}
```

| Field | Meaning |
|---|---|
| `at` | when (UTC) |
| `actor` | who: the account's name; `admin` for the admin token and the console password; `node` for a machine; `manager` for what the manager did by itself; `anonymous` for a sign-in by name that failed or a wrong setup code |
| `action` | what (below) |
| `target` | on what: a job id, an account, a destination, a path; absent when none |
| `name` | what the machine of `target` is called now, or was called when it was removed; absent when the target is no machine |
| `remote` | the caller's address and port |
| `result` | absent or `""` when it was done; otherwise why it was refused (the answer's own words, or `HTTP <code>`) |
| `f` | details of the action (never a password, token or key) |
| `next_before` | the `at` of the last entry when the page is full; `""` when there is no more |

Action names: `job.<action>` (`job.sync`, `job.cutover`, `job.takeover`, …), `job.create`, `jobs.batch`,
`machines.<action>` (and, for an order that is carried out in the background, `machines.<action>.start`,
and `.stop` when it ended before all machines had their turn), `wave.<action>`, `app-group.<action>`,
`plan.<action>`, `mappings.set`, `mappings.preview`, `scp.link`, `scp.handover`, `destination.add|change|remove|check|…`,
`connection.add|signin|remove|check|attach|detach|certificate-accepted|certificate-renewed|encrypted-only|…`, `settings.change`,
`node.remove`, `node.uninstall`, `node.reclaimed`, `node.refused`, `node.rekeyed`, `code.created`,
`account.create|change|remove|login|password|signout`, `console.login`, `console.setup`, `archive.run`,
`manager.backup`, `manager.restore`, `manager.rename`, `manager.change`,
`manager.network.set|confirm|rollback`, `manager.wan`, `wan.code.add`, `wan.code.remove`,
`manager.certificate.set`, `manager.certificate.remove`, `report.settings`, `report.mark`, `report.unmark`, `hooks.*`, `notifications.*`,
`collector.*`, `enroll.renew`, and `refused` for a call a
named account may not make. A change with no name of its own is `api.<method>` with the path as
`target`.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always (an empty `entries` when nothing matches) | |
| 400 | a time that does not parse | `since: an RFC 3339 time (not "yesterday")` |
| 405 | not GET | `this call takes GET only` |

Notes: capabilities `audit` and `audit.filters`. Filters combine. To page, ask again with
`before=<next_before>` and the same filters. A page can hold a few more than `limit` entries: the
entries that share the time of its oldest one come with it, so the next page misses none. The record is `<data>/logs/audit.jsonl`, rotated at
20 MB with 10 files kept: what is older is gone. A failed sign-in by name is recorded with actor
`anonymous` (nobody was signed in) and the name tried as `target`. There is no `hcimig ctl` command for the audit.

## Housekeeping

Finished machines leave the working lists after a while (the archive); the whole manager is saved and
put back as one file (backup and restore); and the manager's own diagnostics are one download.

### GET /api/archive

Searches the archived machines: those whose cutover finished more than `archive_after_days` ago
(Settings, default 30). Newest first. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `q` | query | string | | matches name, source, id, destination or source ref (any part, any case) |
| `wave` | query | string | | exactly this wave |
| `offset` | query | int | 0 | skip this many |
| `limit` | query | int | 100 | at most this many, 1 to 1000 (another number: 100) |

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/archive?q=mail&limit=10"
```
```json
{"total": 1, "items": [
  {"id": "jmail01dddd", "name": "mail01_20261101-0900", "source": "", "origin": null, "destination": "hci-a", "target": null,
   "wave": "", "state": "done", "detail": "", "created": "2026-11-01T13:18:14Z", "done_at": "2026-11-01T15:28:14Z", "archived_at": "2026-12-11T15:18:15Z"}]}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | another method | `this call takes GET only` |

Notes: archived machines are out of `/api/state`, `/api/machines` and `/api/summary`, and still in
`GET /api/migration-report`. The manager archives once an hour by itself. A machine with a test VM
still on its platform, or an SCP hand-over not done, is not archived.

### POST /api/archive/run

Archives now what is due, instead of waiting for the hourly round. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/archive/run"
```
```json
{"archived": 1}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | done; `archived`: machines archived now | |
| 405 | another method | `this call takes POST only` |

Notes: audited as `archive.run`.

### GET /api/backup

The whole manager as one JSON file: its id, its certificate with the private key, state (jobs, nodes,
destinations, connections, waves, settings, accounts), the archive and every job's log. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" -o hcimig-backup.json "$M/api/backup"
```
```json
{"format": "hcimig-backup/1", "manager_id": "3f9c0a12", "created": "2026-12-11T15:18:15Z", "version": "2026.12.11.0900",
 "notice": "This file holds the manager's certificate with its private key and every job's token (with them a copy can stand in for this manager), the connections' names, addresses and users, the accounts' password hashes, the keys of their second factors and the archive of finished machines. Keep it like a password; only an admin may download it. It also holds the kept sign-ins (passwords of the connections) and the key that opens them.",
 "state": {…}, "archive": […], "signins": {…}, "job_logs": {"jweb01aaaa": ["…"]},
 "certificate": {"cert": "-----BEGIN CERTIFICATE-----…", "key": "…"}}
```

| Field | Meaning |
|---|---|
| `format` | `hcimig-backup/1` |
| `notice` | what the file holds, in one paragraph: show it before a person downloads it |
| `manager_id`, `created`, `version` | whose backup, when, from which release |
| `state` | the manager's state. It never holds the admin token |
| `archive` | the archived machines (absent when none) |
| `signins` | the kept platform passwords (encrypted) and their key; only when the manager keeps sign-ins (Settings, `keep_signins`) |
| `second_factor_key` | opens the app keys of the second factors in `state` (absent when there never was one) |
| `job_logs` | each job's whole log by job id (absent when none) |
| `certificate` | `cert`, `key`: the manager's own certificate and private key as PEM text, the only one its agents and boot images accept (absent in a file of an earlier release) |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the file, `Content-Disposition: attachment; filename="hcimig-backup-2026-12-11-1518.json"`, `Cache-Control: no-store` | |
| 405 | not GET | `this call takes GET only` |

Notes: the file always holds every job's token (without them no source reconnects): keep it like a
password. Audited as `manager.backup`. The same with `hcimig ctl backup <file>` (written mode 600).

### POST /api/restore

Checks a backup file and stages it: it is put in place at the **next start** of the manager (a running
manager is not swapped under its copies). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| (body) | body | JSON | | the file from [GET /api/backup](#get-apibackup), as it is (at most 1 GiB) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/restore" --data-binary @hcimig-backup.json
```
```json
{"ok": true, "manager_id": "3f9c0a12", "jobs": 3, "archived": 1, "signins": true, "certificate": true,
 "applies": "at the next start of the manager: restart it now"}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | staged | |
| 400 | not a backup | `this is not an hcimig backup file` |
| 400 | its state is another manager's | `the backup's state does not belong to its manager id` |
| 400 | a job, machine record or job log whose id is not a plain name (letters, digits, `-`, `_`) or is not the id its record holds | `the backup names a job "…" whose id is not usable (only letters, digits, - and _, as hcimig makes them): the file was changed or damaged and is refused as a whole` (also `a machine record "…"`, `the log of a job "…"`); nothing is staged |
| 400 | its certificate and key do not belong together | `the backup's certificate cannot be used (…): the file was changed or damaged and is refused as a whole`; nothing is staged |
| 405 | not POST | `this call takes POST only` |
| 500 | it cannot be written | the system's message |

Notes: `note` is there when the file is another manager's and does not hold its certificate (a file of an
earlier release): that manager's agents refuse this one, and the note says what to do. At the next start
the replaced `state.json`, `state/` folder, `archive.json`, job logs and certificate are
kept as `*.before-restore-<time>`. The manager keeps its own admin token: a backup an earlier release
made with a token in it does not bring that token back. A restore staged by an earlier release whose
ids are not usable (as in the 400 above) is not applied at the start: it is kept as
`restore-refused-<time>.json` and the manager's record says why. The restored manager has the backup's id: to the platforms it is the same manager.
Audited as `manager.restore`. The same with `hcimig ctl restore <file> --yes`.

### GET /api/bundle

The manager's own diagnostics of the last 24 hours as one `tar.gz`: its log, each node's log, the copy
log of the machines that wrote last, the last checks, versions and one line per cut-over machine for
comparing sites. Passwords, tokens, secrets and codes are masked. Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" -o hcimig-manager.tar.gz "$M/api/bundle"
```

The answer is the file: `Content-Type: application/gzip`,
`Content-Disposition: attachment; filename="hcimig-manager-2026-12-11-1518.tar.gz"`. Its `README.txt`
lists the files; `records.json` holds every source record that missed blocks (`record_wrong`) and the change-record modes.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the file | |
| 405 | not GET | `this call takes GET only` |
| 500 | it could not be built | the system's message |

Notes: limits keep it sendable: at most 20,000 manager events, the 200 nodes and 50 machines that
wrote last (the others are named in `nodes-omitted.txt` and `machines-omitted.txt`). One machine's
whole history is `GET /api/jobs/{id}/bundle`. The same with `hcimig ctl bundle [-o FILE]` (no job).

## Other sites

Machines at other sites reach the manager through a second, public listener on one forwarded port
and enrol with a one-time join code. These calls switch it on and make and revoke the codes. The
operating guide is in docs/reference.md, *Machines at other sites (WAN)*.

### GET /api/wan

The settings for other sites, whether the public listener runs, the firewall rule to make, the remote
nodes and the join codes (never a code itself). Admin.

No parameters.

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/wan"
```
```json
{"enabled": true, "public_address": "mgr.example.com:443", "listen": ":8444", "allow": ["192.0.2.128/25"], "new_vms": false,
 "running": true, "error": "", "public_url": "https://mgr.example.com:443#sha256=9c41d07f3a…", "own_address": "192.0.2.5:8444", "refused": 0,
 "rule": {"external_host": "mgr.example.com", "external_port": 443, "internal_host": "192.0.2.5", "internal_port": 8444,
          "text": "Forward TCP port 443 of mgr.example.com to 192.0.2.5 port 8444"},
 "connected": false, "last_remote": null, "remote_nodes": [],
 "codes": [{"id": "f88f5cf9", "for": "linux", "note": "web tier at the branch", "created": "2026-12-11T15:18:15Z", "expires": "2026-12-13T15:18:15Z",
            "max_uses": 3, "uses": 0, "state": "active", "rejoin": false, "used_by": []}]}
```

| Field | Meaning |
|---|---|
| `enabled`, `public_address`, `listen`, `allow`, `new_vms` | the settings (see [POST /api/wan](#post-apiwan)) |
| `running` | the public listener is open; `error`: why not (`""` when fine) |
| `public_url` | the manager URL remote nodes are given, with the pinned fingerprint (`""` while off) |
| `own_address` | this manager's own address with the port of the public listener: the public address where nothing on the way changes addresses |
| `rule` | the port forwarding to make on the firewall (`null` without a public address), in words in `text`. `own`: the public address is this manager's own, so the port is only let through; when `external_port` is not `internal_port` then, nothing listens there, and `text` says so |
| `refused` | connections and requests the public listener refused since the start |
| `connected`, `last_remote` | a remote node has talked to the public listener, and when last |
| `moved` | only after the public address changed, while machines at other sites do not know the new one: as in [GET /api/manager/address](#get-apimanageraddress) |
| `remote_nodes` | nodes enrolled through it: `id`, `name`, `kind`, `online`, `last_seen`, `remote` |
| `codes` | join codes, newest first: `state` is `active`, `used`, `expired` or `revoked`; `used_by` lists each enrolment (`node`, `name`, `kind`, `remote`, `at`) |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | always | |
| 405 | not GET or POST | `this call takes GET or POST only` |

Notes: the same with `hcimig ctl wan status`.

### POST /api/wan

Saves the settings for other sites and applies them at once (the public listener opens or closes).
Answers like [GET /api/wan](#get-apiwan). Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `enabled` | body | bool | false | machines at other sites on or off |
| `public_address` | body | string | `""` | host or address and port, as the machines there see this manager (`mgr.example.com:443`; port 443 when none, for this manager's own address the one of `listen`) |
| `listen` | body | string | unchanged (`:8444` when never set) | the local port of the public listener, `:8444` |
| `allow` | body | list or string | none (everyone) | addresses or networks allowed to reach the public listener |
| `new_vms` | body | bool | unchanged | new VMs the manager made may report in through the public address (for destinations whose networks cannot reach the manager's own address) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/wan" \
  -d '{"enabled":true,"public_address":"mgr.example.com:443","allow":["192.0.2.128/25"]}'
```
```json
{"enabled": true, "public_address": "mgr.example.com:443", "listen": ":8444", "allow": ["192.0.2.128/25"], "running": true, …}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | saved and applied | |
| 400 | on without an address | `give the public address (host or IP, and the port the firewall forwards, like mgr.example.com:443)` |
| 400 | bad address | `"x y" is not a host name or address`, `"mgr.example.com:0": the port must be a number from 1 to 65535` |
| 400 | bad listen | `":x": the listen address must be like :8444` |
| 400 | bad allow | `"x" is not an address or network (like 203.0.113.7 or 203.0.113.0/24)`, `allow: a list of addresses or networks` |

Notes: `enabled`, `public_address` and `allow` are replaced by what is sent: a body without them
switches other sites off or empties the allow-list. Send the whole set (read it first with
[GET /api/wan](#get-apiwan)), as `hcimig ctl wan enable|disable [--address A] [--listen L] [--allow LIST] [--new-vms on|off]`
does. Audited as `manager.wan`.

### POST /api/wan/codes

Makes a join code for a machine at another site, with the ready-made commands that carry it. The code
is shown once; only its hash is kept. Admin. Other sites must be on.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `for` | body | string | `other` | `linux`, `windows`, `hyperv`, `vmware`, `nutanix`, `collector`, `agent`, `source-iso`, `receiver`, `hci-source` or `other` |
| `note` | body | string | | a note shown in the list (at most 200 characters; longer is cut) |
| `hours` | body | int | 24 | how long it works, at most 720 (30 days) |
| `max_uses` | body | int | 1 | how many machines may enrol with it, at most 100 (no limit for `agent` and `source-iso`) |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/wan/codes" \
  -d '{"for":"linux","note":"web tier at the branch","hours":48,"max_uses":3}'
```
```json
{"id": "f88f5cf9", "code": "hj1-2u6rw-…", "expires": "2026-12-13T15:18:15Z", "max_uses": 3,
 "public_url": "https://mgr.example.com:443#sha256=9c41d07f3a…",
 "linux": "case \"$(uname -r)\" in … ./hcimig agent --manager 'https://mgr.example.com:443#sha256=9c41d07f3a…'; } …",
 "windows": "[Net.ServicePointManager]::SecurityProtocol=3072; …", "hyperv": "…", "vmware": "…", "nutanix": "…",
 "run": {"linux": "chmod +x hcimig && …", "windows": "$env:HCIMIG_ENROLL='hj1-2u6rw-…'; .\\hcimig.exe agent --manager '…'"},
 "downloads": [{"id": "linux-amd64", "os": "linux", "label": "Linux 64-bit (x86_64) (kernel 3.2 or newer)", "url": "https://mgr.example.com:443/dl/hcimig-linux-amd64"}, …]}
```

| Field | Meaning |
|---|---|
| `id` | the code's id (for the list and for revoking) |
| `code` | the join code itself; never shown again |
| `linux`, `windows`, `hyperv`, `vmware`, `nutanix` | one command per kind of machine: download (pinned to this manager) and enrol |
| `run` | the second halves only, for a program downloaded by hand |
| `downloads` | the builds this manager serves, at the public address |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | made | |
| 400 | other sites are off (`"code": "wan_off"`) | `machines at other sites are not switched on: open Settings > Other sites and closed networks, switch it on and give the public address` |
| 400 | unknown `for` | `unknown kind of machine "printer"` |

Notes: audited as `wan.code.add` (never the code). The same with
`hcimig ctl wan join-code [--for linux] [--hours N] [--uses N]`.

### DELETE /api/wan/codes/{id}

Revokes a join code: it enrols no further machine. Machines already enrolled with it stay. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `id` | path | string | | the code's id |

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X DELETE "$M/api/wan/codes/f88f5cf9"
```
```json
{"ok": true}
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | revoked (also when it was revoked already) | |
| 404 | no such code | `no such join code` |
| 405 | another method (also `GET /api/wan/codes`: the codes are in `GET /api/wan`) | `this call takes DELETE only` (`this call takes POST only` on /api/wan/codes) |

Notes: audited as `wan.code.remove`. The same with `hcimig ctl wan revoke <id>`.

## Calls hcimig's own programs use

These calls serve hcimig's agents, readers, collectors, Hyper-V host agents
and boot images. Scripts do not need them; they are listed so that a
firewall or proxy rule can be written, and so that nobody mistakes them for
an open door. They take no bearer token: each checks its own credential
(the node's `X-Hcimig-Node: <id>:<secret>`, an install or join code in
`X-Hcimig-Enroll`, or the job's tools report code). The public listener
(Settings > Other sites and closed networks) serves only `/api/node/register`, `poll`,
`report`, `install`, `logs`, `child-code`, `role`, `relay`,
`/api/tools-report`, `/dl/auto` and the agent programs under `/dl/`;
everything else there answers 404. Refused credentials there count toward
a lockout of the address (429 with `Retry-After`).

### GET /dl/auto

The agent build that fits the machine asking: the install commands call it,
so a command never needs editing. Old Linux kernels and old Windows get the
legacy build. No sign-in; on both listeners.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `os` | query | string | | `linux` or `windows` |
| `arch` | query | string | | as the system says it (`x86_64`, `AMD64`, `i686`, `aarch64`, …) |
| `kernel` | query | string | | Linux: `uname -r` |
| `ver` | query | string | | Windows: the version (`10.0.17763`) |

```sh
curl -fk -o hcimig "$M/dl/auto?os=linux&arch=x86_64&kernel=5.15.0"
```

The answer is the program, with headers `X-Hcimig-File` (its name) and
`X-Hcimig-Sha256` (its checksum). A refusal is one plain-text line with 404,
so `curl -f` fails instead of saving a page as the program:

```
hcimig: Linux 2.6.18: this system is older than the agent can run on (it needs Linux 2.6.32 or newer). A VM: in the console choose Add a machine and its platform, and it stays on while it is copied. Any other machine: Add a machine, Powered-off machine, and start it from the boot image
```

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the program | |
| 404 | no build for that system, kernel older than 2.6.32, or the file is not in the manager's files | `hcimig: …` (text) |

### GET /dl/{file}

A file from the manager's distribution folder by its plain name: the agent
programs `hcimig-linux-amd64`, `hcimig-linux-amd64-legacy`,
`hcimig-linux-386-legacy`, `hcimig-linux-arm64`,
`hcimig-windows-amd64.exe`, `hcimig-windows-amd64-legacy.exe`,
`hcimig-windows-386-legacy.exe` (the `downloads` of
[`GET /api/enroll`](#get-apienroll)), and the unconfigured boot image. No
sign-in. On the public listener only the agent programs are served. A
missing file, a name with `/` or `\`, or one starting with `.` answers 404.

### GET /dl/site.iso

The boot image for powered-off source machines, with a source code valid
30 days written into it: a machine started from it reports in as a source
by itself. With `job`, the image for the VM a person made by hand for a job
of a `manual` destination, with a code that admits one machine, for 7 days, as
that job's new VM only ([what it admits](#install-codes-and-the-new-vms-key)).
The image a destination boots new VMs from is never downloadable. Admin.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `job` | query | string | | a job of a manual destination |
| `ip` | query | string | DHCP | the image's address (`address/prefix`) |
| `gw`, `dns` | query | string | | gateway and DNS server |
| `nic` | query | string | | the card to use: name, pattern or MAC |
| `vlan` | query | number | | 1 to 4094 |
| `bond` | query | string | | two or more card names, or a pattern |
| `bond_mode` | query | string | | `lacp` or `backup`, only with `bond` |

```sh
curl -sk -H "Authorization: Bearer $T" -OJ "$M/dl/site.iso?ip=192.0.2.60/24&gw=192.0.2.1"
```

The answer is the image (`hcimig-source.iso`, or
`hcimig-newvm-<job name>.iso`), with headers `X-Hcimig-Code-Id` and
`X-Hcimig-Code-Expires`.

| Status | When | The error a caller sees |
|---|---|---|
| 200 | the image | |
| 400 | a network setting the image would not use | the reason (no code is made) |
| 404 | no such job | `no such job` |
| 500 | the base image is not in the manager's files | `the manager has no base boot image (hcimig-boot.iso) to prepare the download from; the manager's log says where it looked` |

### POST /api/tools-report

How the first-start script in a migrated VM reports the install of the
platform's guest tools: one small JSON object per event. Only hcimig's own
script holds the code (made per job at the cutover); it is listed for
firewall rules. No sign-in: `Authorization: HcimigTools <code>`. On both
listeners.

| Name | In | Type | Default | Meaning |
|---|---|---|---|---|
| `job` | body | string | | the job's id |
| `event` | body | string | | the tools install: `start`, `try`, `ok`, `failed` or `gave-up`; a system without one: `up`; the uninstall of the old platform's tools (Windows): `old-start`, `old-ok`, `old-left`, `old-failed`; what the new system has open to other machines: `look`; the ramdisks of the kernels that a Linux does not start by itself: `ramdisks` |
| `open` | body | object | | with `look`: `tcp` and `udp`, each a list of `port` and `by`, the program, where known |
| `talks` | body | object | | with `look`, when the answer to the one before had `talks`: who has connected since then. `users`, a list of `port` and `from`, the addresses; `calls`, whom the system connected to itself: `to`, `by` the program, `silent` when nobody there has answered |
| `desk` | body | object | | with `look`, when the answer to the one before named programs in `desk`: `people`, how many are signed in, and `runs`, which of those programs run |
| `firewall` | body | object | | with `look`, when the answer to the one before named ports in `firewall`: `closed`, those of them that Windows' firewall keeps closed because it takes the network for a public one; `domain`, `card` and `old` as in `new_look` of a job |
| `activation` | body | object | | with `look`, from a Windows since 7 / Server 2008 R2: `state` (`activated`, `not-activated`, or `asked`: its licence service has not answered yet), `why`, Windows' own reason (`0xC004F00F`), and `key`, the kind of its product key (`Volume:MAK`) |
| `services` | body | object | | with `look`, where the source's agent named services: which of them do not run. `all` (how many there are), `down` (each `name`; `by_hand`: it is set to start by hand; `waits`: it is starting, or its turn has not come; `error`: what the system says went wrong), `more` (so many beside those named), `for_s` (seconds since this system was started), `started` (those set to start by hand that hcimig started) |
| `drives` | body | object | | with `look`: `disks`, how many the system sees, without CDs, disks on USB and of a network storage (`asked` alone: they have not answered yet); `pooled`, one of them was made of others in a storage pool of Windows, which does not show those; `offline` (each `disk`, its number in Disk Management, and `size`); `here`, the volumes on them that can be used (`at`, the letter or folder, empty without one; `label` and `size` from Windows), and `more`, so many were not named; `locked`, those that BitLocker keeps locked; `not_mounted`, lines of `/etc/fstab` that are not mounted (`at`, `dev`; `gone`: nothing has this name; `on_demand`: `noauto`, or, without `dev`, the place of an automounter) |
| `name` | body | string | | with `look`: the computer name of the new system |
| `X-Hcimig-Time` | header | string | | what the clock of the new system shows, in UTC (RFC 3339) |
| `try`, `exit`, `seconds` | body | number | | the try, the vendor installer's status, how long it took; with `ramdisks`: of how many kernels, how many of them failed, how long it took |
| `stage`, `wrapper`, `tls`, `tool`, `installer`, `text` | body | string | | where it was, what the script did next, how the call was secured, the installer, its output's end; with `ramdisks`, `wrapper` is `tool=dracut;made=2;kept=1;left=room:KERNEL,`: what became of them, and those without one with why (`room`, or `tool`: it failed) |
| `env` | body | object | | the system it ran on: Linux `system`, `os_id`, `os_version`, `os_name`, `kernel`, `arch`, `init`, `packages`, `selinux`, `apparmor`, `firmware`, `root_bus`, `initramfs`; Windows `caption`, `build`, `edition`, `arch`, `ps_version`; both `network` (whether the cards got their fixed settings) and `addrs` (`mac=address/prefix;…`, at most 600 characters). Other keys are dropped; every value is capped, cleaned and masked |

| Status | When | The error a caller sees |
|---|---|---|
| 200 | taken | `{"ok": true}`; to a `look` also `"look": {"again_s": 60}` while the manager wants to hear it again after so many seconds, with `"talks": true` when it wants to know who is connected, `"desk": ["control"]` with the programs that it wants to know of whether they run, and `"firewall": [445]` with the ports that answer nobody |
| 400 | not JSON | `the report is not JSON` |
| 401 | no code, a wrong code, or a job that no longer exists | `not a valid report code for this job` |
| 405 | not POST | `this call takes POST only` |
| 410 | the code expired (7 days) or was used 40 times (for `look` 6,000 times, counted apart) | `this report code is no longer good (expired)` |
| 413 | over 16 KiB | `a report is at most 16384 bytes` |
| 429 | repeated refusals from one address | |

The report lands in the job (`tools_report`; the addresses as `vm_addrs`)
and its trail (`tools.install`, `tools.install-failed`, `tools.gave-up`; `ramdisks`: `check.kernels`).
An `old-*` event changes only the product's entry in the job's
`old_tools` (see below) and writes `oldtools.start`, `oldtools.removed`,
`oldtools.left` or `oldtools.failed` to the trail; it is taken only for a
product whose uninstall the job's own adaptation scheduled, with `exit`
(the vendor uninstaller's status), `seconds` and, in `stage`, words of a
fixed list (`edited`, `plain`, `restart`, `net-changed`, `on-vmware`,
`in-use`, `already-gone`, `after-restart`, `restarted`, `folder`,
`timeout`, `msi`); any other word is dropped.

`old_tools` of a job: a list, one entry per product of the OLD platform
found in the copied system at the cutover (absent when none was found).
Each has `name`, `version`, `state` (`scheduled`: uninstalled at the first
start; `removing`; `removed`; `kept`: left on purpose; `manual`: hcimig
does not uninstall it; `failed`; `off`: removal switched off;
`not-reported`: scheduled, and no report came within 30 minutes of the new
VM's start), `why` (one sentence), `at`, and from the first start's report
`exit`, `seconds`, `method` (`edited`: the cached installer was changed
first; `plain`), `restart` (complete at the next restart of Windows),
`net_changed` (an address was no longer on its card afterwards) and `ps`
(the PowerShell version the uninstall ran under).
Refusals are logged at most once a minute per address and reason, never
with the body or the code.

### The rest (no detail)

`POST /api/node/register` (enrol with a code or the node's own
credential), `POST /api/node/poll` (long poll for commands, 20 s),
`POST /api/node/report` (how far a command is, and its end), `POST /api/node/install`
(what an agent's install command did), `POST /api/node/logs` (a batch of
the node's log), `POST /api/node/child-code` (a collector or Hyper-V host
asks a code for one reader), `POST /api/node/role` (a boot image asks what
it is), `POST /api/node/look` (a boot image that was told to look at the
disks of a new VM says what it found), `GET /api/node/relay` (public listener: `Upgrade: hcimig-relay/1`,
the copy's data through the manager), `GET /` and `GET /ui/{file}` (the
web console). A register that answers 429 with `Retry-After` is not a
refusal: the one that ran on that machine before may still run, and the
machine asks again by itself then. A wrong node credential answers 401
`unknown node: enroll again` (poll, report, install, public listener) or
`unknown node` (child-code, relay).

The answer to a report about a running copy can carry `disks_at_once`: the
copy may read so many disks at once from then on (at first: one).

A poll sends `status` (what the node says of itself), `order` (the mark of
the order it took last, `""` for none) and, from a source's reader, `runs`
(`{"job", "pass"}` of the copy it runs, an empty `job` for none). An agent
inside its machine also says `record`, there and when it registers: the
session of the record of writes it holds in its memory, `""` for none; when
it is not the one the last copy went by, the job's `record_lost` is set. The answer is
`{"commands": [...]}`; each command has its mark in `order`. A new VM bound
to a job also gets `over` (`{"job", "pass"}`): every copy of that job up to
this number is over, and it takes no session of one. An agent inside a
source that is not cut over (and of one that fetches files, mail or messages
from others, while it goes on running, for about four days after its cutover)
also gets `"talks": true`: it then notes who is
connected to its machine and says it in a poll, in `talks`, for each hour
once: `ago_s` (so long ago the hour began), `users` (each `port` with
`from`, the addresses, and `steady`: the first so many of them were
connected nearly all the time; port 0 stands for all those that the system
hands out by itself) and `calls` (`to`, `by` the program, `silent` when
nobody there has answered). The agent of a PC (a Windows that is no server) gets
`"awake": true` while a copy of it is to begin by itself, or to go on, and keeps the PC
from going to sleep by itself until then. A reader of a VM through its platform gets
`look_every`: after a look at the VM's description it leaves the platform alone for so many
seconds, unless the manager orders a look. At least 300, and so long that all readers of one
connection together look at most once in 10 seconds. Commands after
the one the node names are given again with the next answer. Without
`order` each command is given once. The end of a copy that a reader could
not begin (`the source is still busy ...`) carries the `order` it answers.

`/api/node/role` answers only the new VMs' key or the live code of a
manual destination's image; an install code or another join code is
refused (401). The role is `receiver`, `source`, `look` or `hold` (do
nothing, and ask again): also the new VM of a finished migration gets
`hold`, when it comes up from the image once more. `look` is given only to an image that says it knows
that (`"knows": ["look"]`), with what to look for in `look` and a code of
its own; `/api/node/look` takes that code (`Authorization: HcimigLook
<code>`) for one report, while that look is under way. After each copy of a source machine ends, an agent that
runs inside that machine and says in its register that it knows `rekey`
(`knows`) is sent the command `rekey` with a new node secret (`secret`).
The agent writes it to its node file before it uses it; the manager takes
the present secret until the new one is used for the first time, and only
the new one from then on (audited as `node.rekeyed`). The secret the copy
carried onto the new VM then no longer works. The pending secret is not
in any API answer or diagnostics bundle.

The relay takes a job's token only while the job is not done and, for the
new VM's side, while a new VM is bound to the job. The token is renewed
whenever that new VM is replaced (deleted, made again, restarted from a
fresh boot image, another machine bound in its place, or the migration
taken back after its cutover), and when a copy that nobody ordered wrote to
it (`record_lost` with `stray`). A connection that waits with the old
token is closed; a copy already joined goes on. A source's session is
handed on only when its first message names the copy that is under way (one
that names none, of an older agent: while any is): else the source is told
why, and the job's record too. Before a connection has
proved the token, a frame may be at most 4 KiB, and the relay port holds
at most 1024 such unfinished connections (128 from one address); a further
one is closed and tries again.

## Objects

The fields of what the calls return, each described once. Fields may be added at any time; a field that does not apply is left out of the answer unless the table says otherwise.

- [The job object](#the-job-object)
- [The pass object](#the-pass-object)
- [The cutover check](#the-cutover-check)
- [The machine row](#the-machine-row)
- [The batch object](#the-batch-object)
- [The operation object](#the-operation-object)
- [The mapping rule](#the-mapping-rule)
- [The target](#the-target)
- [The connection object](#the-connection-object)
- [The destination object](#the-destination-object)
- [The node object](#the-node-object)
- [Origin](#origin)
- [The VM row of a connection](#the-vm-row-of-a-connection)
- [The wave object](#the-wave-object)
- [The application group object](#the-application-group-object)
- [The group cutover object](#the-group-cutover-object)
- [The plan (imported list) object](#the-plan-imported-list-object)
- [Another address on the new VM](#another-address-on-the-new-vm)
- [The hand-off record](#the-hand-off-record)
- [The notification destination object](#the-notification-destination-object)
- [The hook object](#the-hook-object)
- [The account object](#the-account-object)
- [The manager object](#the-manager-object)

### The job object

The answer of [GET /api/jobs/{id}](#get-apijobsid). Fields that are empty
or false are left out unless the table says otherwise. The job's `token` is
never in it. A job goes through these states (`state`):

| State | Meaning | What moves it on |
|---|---|---|
| `new` | made; no new VM yet | [provision](#post-apijobsidprovision), [start](#post-apijobsidstart), `auto_start`, or [bind](#post-apijobsidbind) a VM a person made |
| `provisioned` | the new VM was made and started from the hcimig boot image; it has not reported in yet | the new VM reports in and is bound |
| `ready` | the new VM reported in and is bound; nothing copied yet | [sync](#post-apijobsidsync) (or the first copy starts by itself after `auto_start`) |
| `syncing` | a copy runs (`progress`) | the copy ends |
| `synced` | at least one copy ended well; copies go on by schedule or by hand | [cutover](#post-apijobsidcutover), [cutover-at](#post-apijobsidcutover-at) |
| `cutover` | the cutover runs (catch-up or compare copy, final copy, adaptation, switch, start) | it ends `done`, or `failed` |
| `done` | the new VM runs from its own disk (or was left off as chosen) | [go-back](#post-apijobsidgo-back) |
| `failed` | a step failed or a cutover waits for a person; `failed_step` and `detail` say which and what to do. A copy or a cutover can start again from here | the action the detail names |

| Field | Type | Meaning |
|---|---|---|
| `id` | string | the job id |
| `name` | string | the new VM's name |
| `account` | string | the named account that made it; absent for an admin |
| `state` | string | the state, above |
| `detail` | string | one sentence: what it does or waits for now |
| `failed_step` | string | only while `failed`: the step that stopped it (see the trail), e.g. `provision.create`, `power.source-off`, `cutover.go-back` |
| `created` | time | when it was made |
| `source_node`, `receiver` | string | the node ids of the source and of the new VM |
| `nodes` | array | the source and the new VM as [`GET /api/nodes`](#get-apinodes) lists them, with `ips`, `macs`, `machine` (the inventory), `status` (the new VM's last report) and what hcimig knows of the program on them (`service`, `knows`, `agent_files`, `updating`, `removal`, `uninstall_command`, …): see [the node object](#the-node-object) |
| `origin`, `source_ref` | object, string | where the source comes from (connection, datacenter, cluster, host, folder, networks, datastores; `gone` when it left its platform) and its VM on that connection |
| `destination`, `target` | string, object | where it goes; `target` as in [PUT /api/jobs/{id}/target](#put-apijobsidtarget), with `rule` (`given`, a rule's name, `the wave's target`, …) |
| `spec` | object | the new VM's description: `name`, `cpus`, `memory_mb`, `disk_mb`, `firmware`, `os`, `disk_bus`, `nics` (`network`, `model`, `mac`, `connect`), `tpm`, `cpu_level` (the x86-64 level, 2 or 3, that the system is known to need of its CPU model; missing: none known), `storage`, `iso` |
| `vm` | object | the new VM on its platform: `id`, `name`, `macs`, `cores` (of each processor) and `sockets` it was made with while it copies, `no_tools` (the platform's tools image is not in it), `own_disk` (switched to its own disk, and not restarted from the boot image since), `given_uuid` (the hardware id of the source, which it was given and has), `own_uuid` (its own before that), `uuid_note` (what the platform said when it did not take the source's), `disk_serials` (by disk: the serial number of the source's disk that it was given; "" for one that has the platform's), `copy_mac` (the network card that it has only for the copy; `macs` are those of its system), `copy_note` (what a person has to do about that card, where HCI left it in the VM at the cutover); absent until it is made |
| `made` | object | what the new VM was made with: `at`, `storage` (empty: the destination chose), `networks` (one per card) |
| `net_said` | array of strings | what the check before starting says of the networks that are chosen now: cards of several networks that all get one, a network that lets fewer VLANs through than the old one, or a trunk for a card of one VLAN where a network with that VLAN is there. In `log` stands what was said of the ones before; absent: nothing was ever said |
| `params` | object | the job's own settings ([POST /api/jobs](#post-apijobs)) |
| `cards`, `cards_left` | array | the network cards chosen at set-up (absent: those the source works with); those without a card on the new VM, each `<mac> <name>` |
| `disks`, `raid_as_is` | array, bool | the disks chosen at set-up (absent: all but those on USB); RAID copied as it is |
| `empty_disks`, `empty_needed`, `disks_to_come` | array | which of them the new VM gets new and empty; those of these that the copied system turned out to need (`disk`, and `why`, `on`, `who` as in `not_empty`), which hold the cutover (`empty_hold`); and disks that no copy has yet, because they were new and empty until now: the next copy brings them |
| `empty_hold` | object | in the answers about jobs, until the cutover starts: as in the [cutover check](#the-cutover-check) |
| `written_over` | array | disks that are nearly full and are written over again and again, as recordings are: `disk`, `day` (bytes in a day), `copies` (how many copies in a row showed it; the console names a disk from 2 on) |
| `empty_as` | array | the new and empty disks as the last good copy found them: `name`, `size`, `new` (`table`: pieces of the partition table, `fs`: each file system with its kind, place, size, id and label, and the owner and rights of its first folder: `mode`, `uid`, `gid`; of NTFS `rights`, a security descriptor in base64, or `no_rights`, why it could not be read) |
| `plain_disks`, `plain_changes`, `plain_dropped`, `plain_ids` | | software RAID turned into plain disks ([Software RAID as plain disks](#software-raid-as-plain-disks)) |
| `disk_places` | object | what stays with each disk of a source read by its agent when a restart gives its name to another disk (Linux: the disk's own id, a VirtIO disk's serial number, else its controller and its address there; Windows: the id in its partition table), by the name it had at set-up; `""` for one of which that is not known (the disks are then read by name), absent when it is known of none |
| `left_places` | object | the same of the disks that the migration leaves out: none of them is ever read under the name of a chosen one |
| `disks_left`, `disks_later`, `disks_gone`, `disks_at_cutover`, `unused_disks`, `src_disks` | | source disks this migration does not copy (left out, or added since), the disks of the last final copy, new-VM disks no copy writes, the disks the first good copy read |
| `source_after`, `shutdown_source` | string, bool | what is done to the source at the cutover (`keep`, `disconnect`, `shutdown`; empty: nothing chosen) |
| `start_destination`, `keep_mac`, `keep_uuid`, `keep_agent`, `freeze`, `path`, `limit_mbps`, `no_compress`, `interval_min`, `auto_start` | | the set-up choices ([POST /api/jobs](#post-apijobs)) |
| `source_found_off` | object | the new VM is left off because the source was switched off when it was added (`at`: when that was seen). It goes once the source is seen running before its final copy is over, or when a person sets `start_destination` |
| `source_off` | bool | whether the source is switched off now, as far as is known, until the cutover is over. Absent where that is not known or says nothing (a machine with the agent, a VM of an HCI) |
| `wave`, `wave_gave` | string, array | its wave; the settings it has from the wave (`interval`, `source_after`) |
| `app_group`, `app_tier`, `group_wait` | | its application group, tier, and (during the group's cutover) that its new VM waits for the rest of the group |
| `paused` | bool | a person paused it |
| `paused_copy` | bool | the pause ended a copy, or kept one from beginning: it goes on when the machine is resumed |
| `queued_at`, `queued_behind`, `queue_for`, `queue_pos`, `queue_len`, `wait_from` | | a copy waits its turn: since when, behind which machine, for what (a host, a datastore, its wave, …), its place |
| `queue_until` | time | the copy waits for a [time in which it may run](#get-apitimes), or for that of its first copy: when it starts by itself, which is before the end of a time without copies where a planned cutover needs it (`speed_now.ahead`); absent otherwise |
| `times` | object | how fast its copies go, and when, as in [GET /api/times](#get-apitimes), also where `limit_mbps` or `copy_priority` says it; absent: nothing of its own |
| `first_copy_at` | time | its first copy starts by itself then, not before; absent once it began, and once a person took that copy back |
| `fastest_mbps` | number | the most that one of its copies sent in a minute, Mbit/s on the wire; absent when none ran for so long. `cutover_forecast` goes by it |
| `speed_now` | object | how fast its copies may go now; absent where nobody has said anything. `do` (`auto`, `full`, `limit`, `none`), `mbps`, `for` and `name` (who says so), `until` (when that one says something else; with `none`: when copies of it may run again; absent for a limit that goes on in a time without copies), `by` (with `none`, where they are several: all who keep it back until then, each with `for` and `name`), `ahead` (with `none`: before `until`, when the last copy before its planned cutover starts or goes on all the same). While its copy runs: `with` and `part_mbps` (so many copies share the limit, and its part), `later` (its program is older than this: it goes on as it began), `stands` (with `none`: it all but stands still until then, or until `ahead`, because a pause would have it read too much again) |
| `source_wait` | time | since when an ordered copy waits for its source to be free (`detail` says for what: it still ends a stopped copy, its agent updates itself, or the hcimig that reads it was ended or lost its connection); absent otherwise |
| `collector_wait`, `reader_wait` | time | the same for a copy that waits for the update of its collector (or Hyper-V host service), and for one that waits for its reader, which was started again; kept over a restart of the manager |
| `next_sync` | time | the next scheduled copy; absent when none, also where its cutover is planned for a time before such a copy would be over |
| `daily` | object | `interval_min` was set to 1440 by hcimig, because a copy stopped the VM for long (2 s, or 1 s where another server stands in for it): `since`, `stood` (the last long stop, as on a pass), `was` (the minutes before), `at` (when the copies start: the minute of the day in UTC), `off` (a person has set the interval since, and hcimig does not change it again) |
| `progress` | object | the running copy: `phase`, `opening` (in that phase: what the opening of the source waits for, in words; the numbers are 0), `disk` (the disk that is read, or the first of those that are), `at_once` (so many disks are read at this moment), `disks_done`, `disks`, `longest_left` (bytes still to be read of the disk with the most, when several are copied together), `scanned`, `total_done`, `total_size`, `sent_bytes`, `wire_bytes` (these four: all disks), `mode`, `secure`, `link` (only when the copy is held back on its way out: `held_ms`, so much of `send_ms` it waited for its turn because of others or of `limit_mbps`; `gives`: true while it gives way to other traffic on the link to the new VM, with `rate`, the bytes per second it sends meanwhile at the most, and `best`, what it had reached), …. A reader from before 2026-12-26 sends no `at_once`: it copies one disk after another, by their numbers |
| `left_s` | number | the seconds the running copy still takes: what is left to read (without what is free or was never written), at the speed of the last two minutes. Rounded up to 1 minute under ten, 5 minutes under two hours, 15 minutes above. Absent for the first half minute of a copy, and when no report came for a minute |
| `stopping` | object | a stop was asked: `at`, `pass`; `paced` when the manager paused the copy itself |
| `image_up` | object | the new VM waits until hcimig's boot image is uploaded to the destination: `since`, `percent` (how much of it is sent; left out at 0, also while another machine's new VM has it sent; 100: the platform is making it ready). `detail` says the same in words |
| `room_wait` | | why the new VM is not created yet, while `detail` begins with "waits for room": `kind` (`disk`, `memory`, `cpu`), `datastore`, `need`, `free`, `reserved` by `reserved_vms` new VMs whose first copy has not finished, `ahead` for `ahead_vms` machines before it (bytes, or vCPUs) |
| `heard`, `link_trouble`, `cpu_bound`, `moved_at` | | a running copy that stands still (what was last heard), cannot reach the new VM, is held back by the sender's CPU; when it last moved data. `heard.line_down` and `heard.line_to` (since 2026-12-27): since when its source does not get through, and to which address; it goes on trying, and `detail` of its row in the list says the same. `link_trouble.long`: that has lasted for an hour (10 minutes where a cutover waits for it), and somebody was told |
| `passes` | array of [pass](#the-pass-object) | the last 50 copies. Of more than that, one that did not end well leaves the list first (since 2026-12-27; never the last two), so a gap in `no` is no fault |
| `pass_no` | int | copies ever started |
| `ok_copies` | int | copies that ended well before the cutover |
| `last_ok_pass` | [pass](#the-pass-object) | the latest copy that ended well, without its `finalize_log` |
| `cutover_forecast` | object | what a cutover started now reads and how long it takes; absent while nothing can be said ([the cutover check](#the-cutover-check), `forecast`) |
| `last_copy` | object | the source does not report, or cannot be read any more: as of when a new VM that is [started from its last copy](#post-apijobsidstart-from-copy) would be. `data_at`; `data_to`: that copy, or some volumes of it, was read while the machine worked, so what it holds is from between the two; `mixed`: when a later copy began that broke off after it had changed some of the disks. Absent when that order is not to be given |
| `from_copy` | object | the new VM was started so: `at`, `by`, the three times of `last_copy`, `gone` (the source did not report, and nothing was ordered from it), `back` (when it reported again all the same), `answers` (what answered at its address before the start) |
| `adapting` | bool | the cutover's adaptation runs: it cannot be stopped |
| `log` | array of string | the job's log, up to its last 200 lines (other answers carry the last 20) |
| `log_lines` | int | lines logged in all (changes when a line is added) |
| `retry_no`, `retry_max`, `retry_at`, `retry_final`, `retry_why` | | an automatic retry after a lost connection (`retry_why` `space`: the source datastore is short of free space; `held`: another program, a backup as a rule, is at work on the source; `gone`: the snapshot or shadow copy it was read from went away, or its disk did not answer for a minute: the source is opened anew; `silent`: the SCP the source is read through did not answer, for which an ordinary copy is tried again without an end, and has no `retry_max`; no `retry_why`: the connection was lost, and an ordinary copy whose first five tries broke off is tried every hour and has no `retry_max` either (since 2026-12-27, cause `not-through`); `record`: a running Linux machine's record of its writes failed during a final copy: it is started anew; `moved`: the VM is on another Hyper-V host now; `away`: a Windows that is no server does not report in: the copy goes on when it does, and `retry_at` is not a time at which it is tried) |
| `final_tries`, `final_why` | int, string | the automatic tries this cutover's final copy had had when a copy came before it once more (the source's record was lost, or the cutover waited long for another program), and what they waited for (`retry_why`): its next try of that kind counts on from there |
| `cutover_plan`, `plan_wait`, `plan_held`, `plan_held_card`, `plan_missed`, `cutover_plan_by` | | a planned cutover, why it waits, why it (or that of its application group) would not start as the machine is now, said as soon as it is known and until a person has settled it (`plan_held_card`: the connection on whose card that is, for a new sign-in or a new certificate; without it, on the machine's page), a cutover that did not start (`at`, `why`, `when`; `asked` true: not planned, a person started it at `at` and the copy before its final copy took too long; `group`: it was planned with this application group), who planned it |
| `group_plan` | time | when its application group is to cut over, and it with the group; absent where it has a time of its own (`cutover_plan`) and from the start of its cutover on |
| `cutover_waits`, `cutover_ordered` | string, time | a cutover that was ordered, or whose planned time has come, and that has not begun: what it waits for; and since when, where it was ordered for now (`cutover_plan` is the same time then, not one that a person chose). Absent otherwise |
| `cutover_waits_for` | object | with `cutover_waits`: the machine it waits for, `job` and `name`, where it is one that [stands in for this one](#servers-that-stand-in-for-each-other); both `""` where somebody sees this job and not that one |
| `pair_jobs`, `same_node` | array, object | from the start of the cutover on: the jobs of the machines that this one took turns with; and, when its new VM runs on one node of the platform with that of one of these, `job`, `name`, `node` and `at` (since when that is known) |
| `not_ahead` | time | a person stopped the copy ahead of the cutover planned for this time: it is not ordered again before the cutover itself makes it |
| `then_cutover`, `cutover_asked`, `cutover_by` | | the running copy is the one before a cutover; when and by whom the cutover was ordered |
| `cutover_for`, `cutover_until` | time | how long its final copy may still start by itself: the planned time it belongs to (one hour of grace, and the wave's window), or, for one a person started, the latest moment |
| `final_id`, `final_moment`, `final_let_go`, `writes_paused_since`, `source_ran_on` | | the last final copy: its id, when its view of the source was taken, when writes went on, how long the source ran after it (`pause_kept`: it did not, its writes stayed paused; with `net_shut`: its network was shut, and with `net_open_at_end` not in the last seconds while Windows went down; `end_said`: nothing saw it off, `to` is the last that is known of it, and it ran on for longer) |
| `net_shut` | bool | what the machine's setting `net_shut` comes to, `auto` as this release does it. It counts for a Windows source whose agent can shut its network, when the source goes off at the cutover |
| `source_net_shut_since`, `source_net_shut_until_off`, `source_net_stays_shut` | | a Windows source: since when its network is shut for everything but hcimig, whether it was told to go off with it shut, and whether it said that the network stays shut until Windows is down |
| `source_hold` | object | the cutover did not start the new VM because its source is not known to be off (`why` `failed`: the order failed; `silent`: no word in time; `answers`: it said that it goes off and is still on; `ran`: it ran after the final copy it had been switched off for) or because an address of the source answered on the new VM's network (`why` `address`, with `look` and `addrs`: `ip`, `mac`, `card`, `source`: a card of the source itself answered, `lease` `same`: the source has it from DHCP and the new VM would be given the same one, `taken`: a server that stands in for the source has taken over there, `by`: its name), or because its copied system may not start there (`why` `adapt`, with `starts`: `no`, `unknown`, or `disks`, when it would start and see only some of its disks, or `empty`, when it needs what was on a disk that is new and empty; and `reason`; nothing was switched), or because the source, which is left at work, has not confirmed that the services stopped on it stay stopped (`why` `services`; `reason`: what it said). `services`, `services_back`: these services, and when the source's agent starts them again unless it hears the manager before (also with the other reasons). `after`: what was ordered; `again`: the source can be told again; `cards_off`: the new VM can be started with its cards disconnected; `final`: the new VM holds the source as it was then; `chosen` (with `address` and `adapt`): the IP settings that the copied system has, `later`: others were chosen since, so only another try goes on; `untaken`: the order never reached the source and was taken back; `lost`: the order went out, and nothing says that the source got it (the way to it may have broken at that moment: its silence does not count as off); `taken`: it had fetched it; `same_network`: the source's own card was seen on the new VM's network; `watched`: the manager keeps asking the source's address, `answers` (`addr`, `port`, `how`, `at`): its last answer, `quiet_since`: silent since, `starts_at`: the cutover then goes on by itself if it stays silent; `seen_on`: its platform last said then that it runs; `too_late` (`off`, `seconds`): it is off now but worked on that long after the final copy, so a person decides: see [boot](#post-apijobsidboot), [source-off](#post-apijobsidsource-off) |
| `hook_hold` | object | the cutover hook before the start did not agree: `at`, `point`, `why`, `answer`, … |
| `start_refused` | string | the platform did not start the new VM at the end of the cutover, in its words; or the manager was stopped while the new VM was being started, and the platform says that it is off; or its services ran again on the source (`source_services_again`), which had taken its order to go off before that was known. The new VM boots from its own disk and is off, the source is as the cutover left it: see [boot](#post-apijobsidboot), [stop](#post-apijobsidstop) |
| `start_back` | bool | with `start_refused`: the source was started outside hcimig since (`source_started_outside`), and the platform has taken the order to keep the new VM off, so that the start it did not answer for does not come late, or it says that the new VM runs already, which is left as it is |
| `image_again`, `image_tries` | time, number | with `given_up_switched`: when the restart of the new VM from the boot image, which failed after the cutover was given up, is tried again by itself, and how often it was |
| `source_off_first`, `source_net_off_first`, `source_net_cards`, `source_before_final`, `source_off_for_final`, `source_on_for_final`, `source_was_off`, `source_after_at_cutover`, `source_by_cutover`, `source_off_said`, `source_started_outside`, `source_back_asked`, `source_down`, `source_off_order`, `source_paused`, `given_up_switched`, `agent_removal_later`, `addr_source_seen`, `net_apart`, `source_wait_since`, `started_anyway`, `source_addrs_at_cutover`, `source_machine_id` | | what the cutover did to the source and found (shut down or taken off the network before the final copy, put back, started outside hcimig, …). `net_apart`: the source's network and the new VM's do not meet (`look`: nobody answered for the source's addresses on the new VM's network while the source was on its own; `tenant`: the tenant's subnet does not contain them; `address`: a person gave the new VM another address, which is in its settings), so nothing is held back for the source. `source_wait_since`: the cutover waits for the source to go off since then. `source_by_cutover`: `off`, `net-off` (as chosen), `was-off` (it was switched off already, whatever was chosen for it), or absent when nothing was done to it |
| `source_unsure` | object | the new VM was started although nothing had confirmed that the source is off: `at`, `text`, `on` (something said that it was still on), `person` (on a person's word), `off` (since when it is known to be off), `found` (what was found of it after the cutover: `on-again`, it was off and runs; `not-shut-down`, it was ordered to shut down and did not) |
| `old_now` | object | the source of a machine that is cut over, as it is now: `state` (as `old` in [the machine row](#the-machine-row)), `since` (off since then), `can_shut` ([old-off](#post-apijobsidold-off) can be ordered) or `cannot_shut` (why not). Absent where there is no such machine any more |
| `old_vm` | object | what became of that source after the cutover: `seen_off` (a list of its platform first had it as off) and `stays_off` (a later one too), `order` (it is to be shut down: `at`, `by`, `turn`, `told`, `tries`), `shut_at` and `shut_by` (it was), `failed` (why it was not), `starts_with` (the host that starts it by itself, which hcimig could not change) |
| `vm_cards_off` | object | hcimig disconnected the new VM's network cards for its start and they are not connected yet: `at`, `cards` (as the platform names them), `runs` (the platform took the start), `error` (what it said when it did not connect them): see [connect-cards](#post-apijobsidconnect-cards) |
| `source_down` | object | the source is still off (`net`: off the network) after a cutover that did not happen, and a person should know: `at`, `net`, `wait` (its reader does not report; hcimig puts the source back when it does), `unsure` (nobody knows whether it went off), `said` (the sentence in `detail`). It goes when the source runs again |
| `source_shutting` | object | the source VM was told to shut down and is still on: `since`, `heard` (when its reader said so last), `works` (its platform shows that its system still works: it is waited for, and its power is not cut), `then` (`final-copy`: the final copy begins when it is off; `new-vm`: it goes off after its final copy; `source`: the cutover did not happen, and it is started again when it is off), `until` (the final copy does not begin after that; absent: no limit), `said` (the record has it that this takes long), `told` (the notification `source.shutting-down` was given), `cut_ordered` (a person ordered its power to be cut), `cut_failed` (why it was not cut). See [cut-power](#post-apijobsidcut-power) |
| `other_start` | object | the new VM starts with `vm` (`bios` or `uefi`) and the system that is copied to it with `needs`, the other one: it does not come up there. `physical`: it is a computer, whose setup may offer both. Said before the first copy when the new VM reports in; it goes when the new VM comes back with the right one |
| `same_name` | object | other machines have the computer name of this one and come into the network of its new VM, or are there: `name`, `with` (the others, by their names in hcimig), `network`. Until the cutover begins ([after-migration.md](after-migration.md), section 13.12) |
| `source_power_cut` | object | the source did not shut down for this cutover, its power was cut: `why` (`late`: its system did not end by itself and did nothing any more; `unasked`: its system could not be asked to shut down; `ordered`: a person ordered it) and `after_s` (so many seconds after it was told). Absent when it shut down |
| `pause_hold_by`, `pause_hold_at` | | who set `pause_hold`, and when |
| `source_services`, `source_services_stopped`, `source_services_heard`, `services_down_at`, `services_left_stopped`, `services_final_heard` | | services stopped on a source for the final copy, by its own agent; `services_down_at`: when it began to stop them |
| `source_services_again` | string | why they run again on the source since that copy, before the new VM was started: it is not started from that copy |
| `plan_needs` | object | only while the cutover of the machine, or of its application group, is planned and would not begin at its time as things are now. `side`: `source` or `new-vm`, which does not report in; `copy`, which runs beyond that time, with `ends`, about when it is over; or `good-copy`: the last one failed, and one that ends well is needed first. The cutover begins once that is over, but not by itself after `until`: with `ends` later than that, another time has to be planned |
| `source_went_on` | string | only of a cutover with a good final copy whose new VM was not switched to its own disk: why too much may be missing on it by now (`it has worked on for 45 min since`). The first `boot` is refused then: cut over again |
| `source_services_stay` | string | whether the source leaves them stopped also when it does not hear the manager any more: `asked`, `said` (confirmed); absent: not asked since the final copy |
| `services_unsure` | object | the new VM was started without that confirmation: `at`, `services`, `back` (when the source's agent starts them again unless it hears the manager before), `said` (when it confirmed later), `ran` (why they run there again instead) |
| `shadow`, `shadow_live` | object | how a Windows agent held the volumes (`later`: those of `live` that the final copy reads from a shadow copy, and `settles`: those that its end brings to one moment; neither holds a cutover; `left_out`: writers kept out of the set on purpose, Oracle's); volumes read without a shadow copy ([accept-live](#post-apijobsidaccept-live)) |
| `versions` | object | the earlier states of its files that this Windows keeps for its users ("Previous Versions"), as its agent found them at the last ordinary copy: `states`, `since` (the oldest). They stay on the source. Absent: none, or not known (capability `jobs.versions`) |
| `shadow_at`, `shadow_asked` | time | where `windows_live_copies` is on: when the last good copy from shadow copies began (absent: one is due), and when a person last ordered a copy (it and those of the next 24 hours are from shadow copies) |
| `open_ms` | number | how long the source took to be opened for its last ordinary copy (its shadow copies or snapshot made, its disks looked at): a final copy is expected to take no less |
| `one_moment` | object | a running Linux machine whose final copy would not show one moment, or a machine, Linux or Windows, whose last one did not: `why`, `disks` (Linux: those whose writes are not recorded, each as `sda` or `sda (why)`; missing: the last final copy ended on it), `of` (Windows: the volumes that was about), `off` (because that is switched off for a Linux with a kernel before 3.10), `at`, `pass`, `paused` (that copy had the writes paused), `accepted_at`, `accepted_by` ([accept-live](#post-apijobsidaccept-live)), `used` (the word served for a final copy that ended well, and is asked for again), `pause_max` (after so many minutes its agent ends a pause of the writes), `pause_at`, `pause_by` (accept-live `pause`) |
| `addr_ahead` | object | the new VM's look on its network before any cutover: `at`, `of` (what it was asked for), `taken` (other machines that have an address the new VM is to get: `ip`, `mac`, `card`), `accepted_at`, `accepted_by` ([accept-address](#post-apijobsidaccept-address)). Absent: it has not looked, or there is no address to look for |
| `stay_behind` | object | a person's word that disks no copy has stay behind: `disks` (names), `accepted_at`, `accepted_by` ([accept-stay-behind](#post-apijobsidaccept-stay-behind)) |
| `host_clock` | object | a running VMware VM whose first copy found the clock of its host wrong: `host`, `host_time` and `our_time` (the clocks of the host and of the reader at the same moment), `accepted_at`, `accepted_by` ([accept-clock](#post-apijobsidaccept-clock)) |
| `unreadable` | object | source ranges a copy could not read: `bytes`, `at`, `final`, `detail`, `accepted`, `accepted_at` ([Unreadable source ranges](#unreadable-source-ranges)) |
| `looked_at`, `look_said` | | when the new VM last looked at the copied disks, and what of it is in the check before starting ([Machines with a role](#machines-with-a-role-domain-controllers-and-database-servers)) |
| `stand_ins` | array | who takes over from the source while it is off ([Servers that stand in for each other](#servers-that-stand-in-for-each-other)) |
| `guest_roles`, `role_ack`, `roles_said`, `roles_blind`, `no_system` | | what the machine is used for (`at`, `from`, `roles`), a person's word for a domain controller (`kind`, `at`), roles already said, why roles could not be read, whether a look at the copied disks recognised no Linux or Windows ([Machines with a role](#machines-with-a-role-domain-controllers-and-database-servers)) |
| `addresses`, `new_addrs`, `other_net` | array | the address of each card on the new VM, what of it a person chose, and the cards that go into another network than the source's while nobody has chosen ([Another address on the new VM](#another-address-on-the-new-vm)) |
| `new_addrs_told` | array of arrays | for each card the addresses that a start from the last copy was told to set, the newest first: another one that is chosen before the next such start takes their place in the copied system |
| `attached`, `see_to`, `keep_mac_for`, `named_mac` | array, string, object, object | what hangs on the source and does not come along, in names what of it a person sees to before the cutover, and why the new VM needs the MAC addresses of the source ([What does not come along](#what-does-not-come-along-devices-cards-and-licences)) |
| `licence_ends` | object | the VMware licence of the source's host ends within 30 days, or has ended: `name`, `at`. From then on a source that is off cannot be started |
| `keep_uuid_for`, `gets_uuid`, `uuid_left` | object, object, string | the hardware id of the source on the new VM: why it needs it, that it gets it or has it, and why it has another one although `keep_uuid` is set (`refused` by the platform, `source-runs`: the source was not shut down at the cutover, `unknown`: the id of the source is not known) ([What does not come along](#what-does-not-come-along-devices-cards-and-licences)) |
| `apart_said` | boolean | the check before starting says how long a ping from the source's site to the new VM takes (kind `far` of `roles` in the cutover check) |
| `calls_said` | string | for which new address of the machine (`new-address 192.0.2.60`), or that it comes to another site (`new-site`), the check before starting names those that it connects to |
| `old_fetches` | boolean | the source fetches files, mail or messages from others by habit. Left running with its agent on it, it is looked at for about four days after the cutover (the row `old-works` of `check`) |
| `record_wrong` | object | the source's record of what changed was caught missing blocks: `at`, `pass`, `kind`, `mech`, `how`, `mode`, `audit` (found by a compare-everything copy, else by the sample), `repaired` (a copy ended well since: a fact, nothing left to do), `missed`, `writers`, `platform`, `agent`, `version`, `disks` (`disk`, `size`, `missed`, `missed_at` (first byte offsets), `areas` (-1: it said nothing changed), `sampled`, `zeros` (how many of `missed` read as zeros), `where`) |
| `no_memo`, `no_alloc`, `audit_next`, `rehash_next`, `rehash_asked`, `record_lost`, `final_left_no_record`, `memo` | | the record is no longer relied on, the platform's list of unused areas is no longer asked, the next copy compares everything, the next copy re-reads the new VM's disks (`rehash_asked`: a person's verify), the record the next copy would have gone by is lost (`at`; `source` true: the one of what was written on the source, with `moved` because the VM is on another Hyper-V host now, else because its agent does not hold it any more; `stray` true: a copy that this manager did not order wrote to the new VM, so nothing is started from it before the next copy has ended well; neither: the new VM's of its disks), the record the last copy left ([Trust](#trust-in-a-sources-record-of-what-changed), [verify](#post-apijobsidverify)) |
| `no_record` | number | so many good copies in a row left no record of what is written from then on, although the source keeps one: after the first, a cutover makes one more copy before its final copy; absent: the last copy left one |
| `cutover_said` | string | what was known of the final copy when a person ordered or planned the cutover: `short` (it reads what was written since the copy before) or `whole` (it compares the whole disks). A final copy that became `whole` and takes longer than a cutover should does not start by itself (`plan_missed`) |
| `tracking_fail` | object | the source platform's record of writes gave the last copy no answer: `at`, `pass`, `count` (copies in a row), `dead` (the next copy will have none either, so the final copy compares whole disks), `error`; `doubt`: the record answers and is not trusted, because it is known to leave writes out after `resized` (a disk), `reverted` (the VM, to a snapshot), `beside` (it was switched on while the VM had a snapshot), or on this `host` (an early ESXi 6.0; `host-was`: until it was updated) |
| `reset_tracking` | bool | the next copy resets the source VM's change tracking ([reset-tracking](#post-apijobsidreset-tracking)) |
| `check`, `answer_before`, `answer_between`, `serves_udp`, `web_look`, `users`, `calls`, `new_look`, `new_clock`, `desk`, `activation`, `kernels_left`, `new_services`, `new_drives`, `back` | object | the check after the cutover, the looks at the source's address before it and right before the new VM was started, what the source had open by UDP and what of it the new VM has, its web sites and what they answered before and after, how many of the machines that used the source have come back, how many of those that the source connected to the new VM has reached, whether the new system says such things itself (`placed`, `first_at`, `said_at`, `told`: nothing more is wanted; `firewall`, of a Windows: `closed`, the ports that its firewall keeps closed because it takes its network for a public one, `domain`: it belongs to a domain and does not find it, `card`: the number of its one card, `old`: before Windows 8, and `at`; `name`: its computer name), how far the new system's clock is behind the manager's (`off_ms`, negative: ahead; `at`, `first_at`, and `first_ms` when it was wrong at first), the programs that ran on the source at the desktop of somebody who was signed in (`programs`; of them `runs`: seen running in the new system; `people`: so many were signed in there at `said_at`), what its Windows said last of its licence (`state`, `why` and `key` as in [POST /api/tools-report](#post-apitools-report), at `said_at`), which kernels that a Linux does not start by itself have no ramdisk for the new VM (`kernels`, and `more` that were not named; `tool`, what makes a ramdisk there; `no_room`: `/boot` is too full for it; `at`), which services of the source do not run on the new VM (as in `services` of [POST /api/tools-report](#post-apitools-report), with `placed`, `first_at` and `at`), which drives of the source it has (`had`: the volumes of the source on disks of the new VM when the cutover started, each `at`, `label` and `size`, from its agent only; `by_hand`: of them those that somebody had mounted by hand; `of`: so many disks the new VM has; `pooled`; `now`: what the new system said last, as in `drives` of [POST /api/tools-report](#post-apitools-report), at `said_at`), a person's going back ([The check after a cutover](#the-check-after-a-cutover-and-going-back)); capability `after-check` |
| `no_start` | object | hcimig looks, or looked last, why the new VM does not start ([see-why](#post-apijobsidsee-why)): `state` (`asks` whether its system is up; `off`: it is started from the boot image; `waits` for the image; `looks`; `back`: it gets its own disk back; `over`), `at`, `since` (in that state), `started` (its own system, before), `detail`, `end` (`looked`, `up`, `refused`, `silent`, `late`, `old-image`, `failed`, `ended`, `stopped`, `gone`) with `why`, `found` (each `code`, `text` and `do`; the most telling first), `log` and `log_from` (the last lines of its system's log), `hand` (a person starts the machine from the image), `stays_off` (a person went back meanwhile), `tries` (so often its disk could not be given back). Kept until the next cutover; capability `after-check.see-why` |
| `scp` | object | the hand-over to SCP at the cutover: `connection`, `state` (`waiting`, `running`, `done`, `failed`), `server_id`, `pending` (failed and waiting: [handover](#post-apijobsidhandover), [start-anyway](#post-apijobsidstart-anyway)), `verified`, `error`, … |
| `test` | object | a test start: `vm`, `state`, `detail`, `started`, `data_as_of`, … |
| `left_copies` | array | deleted VMs with a copy of this machine that may still be in the platform's recycle bin, the latest last, 30 at most; as `copies[]` of [the hand-off record](#the-hand-off-record) |
| `source_elsewhere` | object | the source is silent, and a machine with its network card asks from another network to go on as it: `at` (when it asked last), `from` (its address), `was` (the source's before), `name`, `ips` (its own addresses; behind NAT not `from`), `taken` (when a person said that it is the source: it is let in when it asks again; [source-take](#post-apijobsidsource-take)). Ends when the source reports or nobody has asked for ten minutes |
| `claimed` | object | another machine claimed to be the new VM: `at`, `from`, `name`, `macs`, `ips` (its own addresses; behind NAT not `from`). While the new VM reports they are two ([claim-keep](#post-apijobsidclaim-keep)); while it is silent it is probably that VM ([claim-take](#post-apijobsidclaim-take)) |
| `new_vm_back` | object | the new VM was restarted and has not reported since: `at`, and `from` when a person said that the machine at this address is it |
| `new_vm_addr` | object | the new VM's address changed when it was restarted, the last time it did: `at`, `from`, `to` |
| `new_vm_refused` | object | a machine started from this job's own boot image asks to be its new VM and is not taken: `at` (its last try), `from`, `text` (why, and what to do; also in `detail`). Absent once a machine is taken, or 10 minutes after the last try |
| `adopt` | array | managers this one took the machine over from ([takeover](#post-apijobsidtakeover)) |
| `half_made_vm` | string | the platform id of a VM a failed creation may have left |
| `source_left` | object | what a copy could not remove from the source VM: `names`, `left` (`[{"kind", "name", "id", "in"}]`), `why` (on VMware first the other VM that uses the disk, if there is one), `since`, `tries`, `next` (when it is tried again); absent when nothing is ([tidy-source](#post-apijobsidtidy-source)) |
| `left_again` | object | a snapshot of the last copy that the platform (SCP) does not show, without saying that it is gone: the reader looks for it once more. Or, with `going` true, what the final copy made on the source and its reader still removes: the cutover does not wait for that. `left` as in `source_left`, `looks` (how often it did), `next`. Nothing to do; absent otherwise |
| `asked_vm` | object | a new VM that was asked for and whose creation nobody saw end (the platform did not answer, or the manager ended meanwhile): `name`, `id` when the platform said one, `macs` or `mark` to find it by, `at`, `destination`, `spec`, `made` (the datastore and networks it was asked for with), `task` (HCI's task that makes it, asked how far it is), `denied` (true: the platform answered with an error of its own; the VM is looked for once more). It is looked for before one is asked for again; absent otherwise |
| `creating` | time | since when the new VM of a job without `auto_start` is being made on a person's order; gone once it is there or its creation has failed |
| `provisioned_at`, `report_in_seconds`, `adapt_seconds` | | when the new VM was made, how long it took to report in, how long the adaptation took |
| `copy_net` | string | the destination's network for the copies, with its addresses, as the new VM was last started with it; absent for none |
| `tools`, `tools_since`, `tools_seen`, `tools_restart`, `tools_report`, `tools_log`, `guest_cleanup` | | after the cutover: the platform's tools (`waiting`, `running`, `not-known`, `vm-gone`), whether this Windows needs one restart after them (Vista, Server 2008), the install's last report, what the adaptation removed of the agent |
| `old_tools` | | after the cutover: the old platform's guest tools found in the copied system and what became of each ([POST /api/tools-report](#post-apitools-report)) |
| `not_adapted`, `ide_hidden`, `nic_after`, `nic_why`, `bitlocker_agent`, `enc_said` | | what the cutover could not adapt (`bitlocker`, `luks`, `unknown`), disks an IDE system cannot see, the cards' model after the cutover and why, BitLocker volumes read decrypted, the source's last word on encryption |
| `vm_addrs`, `carried` | array | for the hand-off record: the new VM's addresses, what of the source's tags was carried over |
| `marks` | array | follow-ups of the migration report that a person marked as done: `key`, `by`, `at`, `note` ([POST /api/migration-report/marks](#post-apimigration-reportmarks)) |
| `plan` | object | what an imported list says of this machine |
| `handoff` | object | only with `?handoff=1`: [the hand-off record](#the-hand-off-record) |
| internal: `image_gen`, `boot_image`, `lost_pass` | | the boot image's key generation and name, a pass given up after the source stopped reporting: not for callers |

No answer carries a job's `token` (it lets a copy connect to the relay) or the hash of its tools report code.

### The pass object

One copy of a job (`passes[]`, `last_ok_pass`). Bytes unless named.

| Field | Type | Meaning |
|---|---|---|
| `no` | number | its number among all copies of the machine (since 2026-12-27; none on older ones) |
| `start` | time | when it started |
| `seconds` | number | how long it ran |
| `slowed_s` | number | of these, how long it waited for a limit, or all but stood still in hours without copies. A final copy waits for neither, so `cutover_forecast` does not count them. |
| `slowed_sent` | number | the bytes on the wire that it sent in that time. The line needs its time for them in a final copy too, so `cutover_forecast` counts that, at the most that any copy of the machine went (`fastest_mbps` of the job) |
| `ok` | bool | it ended well |
| `final` | bool | the final copy of a cutover |
| `source_off` | bool | final copy: the source was switched off already, not by hcimig, when it was read |
| `way` | object | a VM of a Nutanix cluster or an SCP: how its disks came from the platform: `how` (`iSCSI`, `HTTPS`, `NBD`), `clear` (it was not encrypted), `from` (the platform's address), `to` (the reader's). Absent for any other source (always encrypted) and for a copy of an earlier release |
| `finalized` | bool | the adaptation of the copied system after a final copy ended well |
| `finalize_log` | string | the adaptation's log (not in `last_ok_pass`) |
| `error` | string | why it failed |
| `compared` | int | bytes compared with the new VM; of a copy that was paused, stopped or broke off, as far as it had come (`changed` and `wire` likewise) |
| `changed` | int | bytes that differed and were sent |
| `wire` | int | bytes on the wire after compression |
| `read_errors` | int | source ranges that could not be read (zeros on the new VM) |
| `compare_all` | bool | every block was read and compared |
| `unchanged` | bool | the source had not changed since the last copy and was only checked |
| `written`, `named`, `written_read`, `not_read`, `checked` | int | what the source's record named as written (whole blocks, and the bytes it named), what was read for it (less than the whole blocks where only a little of them was written), what was not read because of it, and the sample read outside it |
| `whole`, `whole_disks` | int | of a copy that went by the record: bytes and number of disks compared in full all the same |
| `unused`, `unused_read` | int | bytes the platform calls unused (zeros on its word), and of those the sample read all the same |
| `fs_free`, `fs_files` | int | bytes a Windows agent did not read because the file system calls them free, or because they hold the page or hibernation file (zeros on the new VM) |
| `audit`, `record_missed` | bool, int | a compare-everything copy that also asked the source's record; blocks the record did not report that differed |
| `report_wrong` | bool | a check caught the source's record wrong; the copy then compared everything |
| `written_during` | int | blocks of a running source that differed outside the record but were written while the copy ran |
| `unnamed_zeros` | int | blocks of a Hyper-V VM that the record left out and that all read as zeros on the source: sent, the record stays in use |
| `rehash` | bool | a copy that re-read the new VM's disks ([verify](#post-apijobsidverify)) |
| `no_record` | string | why it had no record of the last good copy and compared everything |
| `shadow` | string | how a Windows agent held the volumes: `writers`, `set`, `volumes`; `live`: they were read while Windows ran, as `windows_live_copies` has it (no state to start a VM from) |
| `stood` | object | how long a running VMware VM stood still for this copy, from its own log: `made_ms` when the snapshot was made, `gone_ms` when it was removed; 0 or absent: not known. Not on a final copy |
| `moment` | object | the one moment the final copy of a running machine shows: `of` (a Windows machine: the volumes this is about, those without a shadow copy; the others are of an earlier moment, their shadow copies'), `at`, `exact` (every block is as it was then), else `span_ms` (parts are up to this much later) and `why`; `rounds` and `again_bytes` (how often, and how much of what was written meanwhile was read again), `paused_ms` (how long its writes were paused); `unwritten` (the source had not yet written out all that the services stopped for this copy had left in its memory) |
| `virtio`, `virtio_net`, `tools`, `network` | | what the adaptation found or did: the system starts from a VirtIO disk, has the VirtIO network driver, the platform's tools are scheduled, what was done about a Windows system's fixed IP settings |
| `cutover_seconds` | number | final copy: from the start of the cutover to the new VM on its own disk |
| `held_seconds` | number | final copy: time the cutover waited for a person (not in `cutover_seconds`) |
| `away_seconds` | number | final copy: how long the users were without the machine: from when the source stopped serving for the cutover (its services, its writes or the machine) to the first word that the new VM's system is up, waits included. Left out when the source was left running or was off before |
| `ended` | time | final copy: when its cutover ended |
| `given_up` | bool | a final copy whose cutover was given up (or gone back from): the new VM is not started from it |
| `retry` | int | automatic try number after a lost connection |
| `from_copy` | bool | no copy: the system was adapted as it had been copied last ([start-from-copy](#post-apijobsidstart-from-copy)) |
| `stopped`, `person_paused`, `paused` | bool | stopped by a person; that stop was a person's pause; paused by the manager |
| `at_once` | bool | a person had it start at once, or the copy that it tries again: the time without copies in which it began does not hold it |

### The cutover check

The answer of [GET /api/jobs/{id}/cutover-check](#get-apijobsidcutover-check).

| Field | Type | Meaning |
|---|---|---|
| `job` | string | the job id |
| `can` | bool | a cutover can be chosen now. It does not include `role_hold`, `live_hold`, `moment_hold`, `stay_hold` or `unreadable`: those refuse it when it starts |
| `not_now` | string | why not: `the cutover has started or is over`, `a copy is running`, `the machine is not copied and ready (new)`, `the source is not reporting in`, `the new VM is not reporting in`, `busy: <what>`, `SCP would not take the new VM: <reason>` |
| `steps` | array | what runs, in order: `first` (no copy has ended well yet: the first one; the source keeps running), `compare` (a compare-everything copy, the source keeps running), `catch-up` (a copy of what was written since the last copy, repeated while that makes the final copy clearly shorter; the source keeps running), `final` (always last) |
| `forecast` | object | as the job's `cutover_forecast`: `reads` (`written`, `unchanged`, `all`), `seconds` (expected time from Cut over to the new VM on its own disk), `up_seconds` (how much longer until its system is up, as the last new VMs of this destination took; left out until three are known, and for a new VM that stays off with its source), `over_target`, `how`, `why`, `last_copy_at`, `last_copy_age_s`, `record`, `record_proven`, `compare_first`, `compare_seconds` (as long as the last such copy took, or longer where the copies beside it are slower now), `compare_at` (a planned cutover: when its compare starts), `copy_at` (a planned cutover whose last copy will have begun more than an hour before it: when the copy ahead of it starts) |
| `short_cutover` | object | whether the final copy reads only what changed: `short`, `how`, `why`, `proven`, `reads`, `record`, `record_from`, `missed` |
| `record` | object | the rule for this machine's record of what changed: `mode` (`off`, `checked`, `trusted`), `from` (`job`, `settings`, `default`), `proven`, `kind` (the kind of source), `note` |
| `record_wrong` | object | the record was caught wrong: what it missed and where |
| `unreadable` | object | as the job's `unreadable` |
| `roles` | array | always there (`[]` for most): `kind`, `name` (SQL Server instance, or which `database`), `label`, `evidence`, `stop` (services or units to stop for a clean final copy), `partners`, `link`, `state`, `old_tables` (see [below](#machines-with-a-role-domain-controllers-and-database-servers)), `copied` (`iscsi`: the disks on that storage are copied as well, and the new VM opens the originals too), `note` (what it means for a cutover now). One entry of kind `by-hand` stands for what the source runs now and does not start by itself, and the new VM does not start either (`label`: each thing with what to do about it), one of kind `attached` for each kind of device, port or card that does not come along (`name`: which kind, as in a job's `attached`; `label`: their names), one of kind `orders` while the destination's platform takes orders and does not begin them, `silent` while it gives no answer (`label`: the destination), `sign-in` or `certificate` while a person first has to sign in to it again or accept its new certificate (`label`: the connection; a cutover that is ordered waits for it), one of kind `far` for a database or shared folders whose new VM is at another site (`label`: how long a ping from the source's site takes, `21 ms`). Three kinds come from what the machine connects to by habit, and there `label` names the first five and `all` every one, where there are more: `new-address`, those that may have to allow the new VM's address, which is another one (`name`); `new-site`, those on the internet, when the new VM is at another site; `works-with`, the databases, shared folders, file servers, mailboxes and queues that a source left running goes on working with. A `licence` of which that is known has `bound`: `card` (to the MAC address `mac` of the source's network card `card`), `mac` (to an address `mac` that none of the copied cards has), `place` (to the source itself or to its platform) or `key` (to a licence key that is plugged in; where one was seen, it stands under `attached` instead). A licence that needs nothing done has no entry. Who takes over while the source is off: `with`, `addrs`, `shared_disks`, `takes_over` ([below](#servers-that-stand-in-for-each-other)) |
| `addresses` | array | the cards that get another address than on the source, or that go into another network and have none yet; absent when there are none ([Another address on the new VM](#another-address-on-the-new-vm)) |
| `new_address` | boolean | the new VM gets none of the source's addresses: none of them is looked for before its start, and the cutover does not wait for the source to leave the network |
| `keep_mac_for` | object | why the new VM needs the MAC addresses of the source, as on the job ([What does not come along](#what-does-not-come-along-devices-cards-and-licences)) |
| `keep_uuid_for`, `gets_uuid` | object | why the new VM needs the hardware id of the source, and that it gets it or has it, as on the job ([What does not come along](#what-does-not-come-along-devices-cards-and-licences)) |
| `role_hold` | object | a domain controller whose source is running: `kind`, `holds` (a cutover now is refused), `why`, `safe_after` (the choices for the source with which hcimig takes it off before the final copy), `safe_stop` (the services that, stopped for the final copy (`params.stop_services`) with `shutdown` or `disconnect` chosen, make it safe as well; left out when there are none), `accepted`, `accepted_at` |
| `live_hold` | object | a Windows machine whose last copy read volumes without a shadow copy, which the end of the final copy cannot bring to one moment: `holds`, `why`, `volumes`, `at`, `accepted`, `accepted_at`, `accepted_by`; `no_shadow`: no shadow copy can be made of any of them (FAT32, exFAT), so another copy helps only while nothing writes to them |
| `moment_hold` | object | a running Linux machine whose final copy would not show one moment, its writes not paused for it, or paused for too short a time; or a machine, Linux or Windows, whose last one did not: `holds` (a cutover now is refused), `tried` (the last final copy ended on it; the next one may do better, so it is not refused), `paused` (that copy had the writes paused already, and something wrote all the same), `why`, `at`, `accepted`, `accepted_at`, `accepted_by`; `pause_needs_s` (its shortest copy after the first, when its agent ends a pause of the writes sooner: with the pause chosen a cutover is refused too), `pause_max` (that limit, in minutes), `pause_accepted` |
| `not_adapted` | string | the system is copied and will not be adapted at the cutover: its name as the source's platform says it (FreeBSD, Solaris and others that are neither Linux nor Windows), or `?` when a look at the copied disks recognised no system |
| `pair` | object | a machine that stands in for this one ([Taking turns](#servers-that-stand-in-for-each-other)) is away now: its `job` and `name` (both `""` where it is not to be named) and `waits` (why, as in `cutover_waits`): a cutover chosen now waits for it, or does not, where `off` is true. `planned`: those whose own cutover is planned, each with `job`, `name`, `at`, `own_network` (known only by their own network and their names) and `off`. Absent when there is neither |
| `start_by_hand` | object | services that run on the source and are set to start by hand, which the new VM starts: `services`, their names, and `off` when the [setting](#post-apijobsidsettings) `start_by_hand` is `off`. Absent where there are none, or where they are not started: another machine shares the source's address, or the new VM runs an older boot image |
| `vm_older`, `agent_older` | string | the build of the boot image that the new VM runs, which adapts the copied system, and of the program that reads the source; each only when it is older than the manager. The cutover goes on with them ([reimage](#post-apijobsidreimage)) |
| `due`, `scheduled`, `own_times` | object | what the source starts by itself: the jobs that a cutover now cuts into, all of them by name, and programs whose jobs do not show ([Scheduled jobs](#scheduled-jobs)). No cutover waits for them |
| `restart_wait_since` | time | the source's Windows has been waiting for a restart since then, to finish updates or a changed role or feature. Without a restart before the cutover this is done during it. Absent: nothing waits, or it is too late for a restart. No cutover waits for it |
| `shutdown_needs` | string | the source is to be shut down, and its platform cannot ask its system to: what does not run in it, `VMware Tools` or `integration service "Operating system shutdown"`. A VMware VM is switched off without asking then; a Hyper-V VM is read while it runs. Absent: nothing is known to be in the way |
| `empty_hold` | object | disks that are to be new and empty, and that the copied system needs: a cutover now is refused with `why`. `disks` (`disk`, and `why`, `on`, `who` as in `not_empty`), `size` (bytes) and `seconds` (about how long their copy takes; absent when that is not known). Copied after all with [settings](#post-apijobsidsettings) `{"empty_disks": []}`: the cutover then brings them over first, while the source works |
| `address_taken` | object | another machine has an IP address that the new VM is to get: the job's `addr_ahead`. A cutover ordered now waits for it, unless `accepted_at` is set. Absent: nobody is known to have one |
| `stay_hold` | object | disks the machine uses and no copy has: `holds` (a cutover now is refused), `why`, `disks` (`name`, `size`, `on`), `accepted`, `accepted_at`, `accepted_by` |
| `disks_added` | array | disks that the source got after the set-up: this migration copies the disks chosen then, and not these (`name`, `bytes`, `added_later`). Told, nothing waits for it. Absent: none |
| `scp_asked`, `scp` | bool, string | the machine goes into an SCP pool and SCP's side was looked at; `scp`: why SCP would refuse it now (empty: it would take it) |

### The machine row

One row of [GET /api/machines](#get-apimachines): a job, or a source without a job yet. Also the
`rows` of a batch with `?rows=1`. Fields that are empty, zero or false are left out unless said.

| Field | Type | Meaning |
|---|---|---|
| `id` | string | the job id; for a source without a job, the node id |
| `kind` | string | `job`, or `source` (no job yet) |
| `name` | string | the job's name (the new VM's name); a source's name |
| `source`, `source_id` | string | the source node's name and id |
| `state` | string | the job's state (`new`, `provisioned`, `ready`, `syncing`, `synced`, `cutover`, `done`, `failed`); absent on a source row |
| `status` | string | the state as the console names it, always present: see below |
| `group` | string | `problem`, `ready`, `to-start`, `moving`, `done`; always present: see [Groups and problem causes of a machine](#groups-and-problem-causes-of-a-machine) |
| `turn` | string | `you` (a person acts next), `auto` (the manager does), `done`; always present |
| `cause` | string | what holds the machine up, a stable key `kind` or `kind:value`: see the cause table below |
| `note` | string | a quiet remark on a finished machine (`started without the hand-over to SCP: not yet in tenant finance`), or why the check after the cutover needs a look |
| `actions` | list | the [POST /api/machines/act](#post-apimachinesact) actions that fix this row's problem: `["handover", "start-anyway"]` after a failed hand-over, `["handover"]` after a start outside the tenant, `["accept-clock"]` while a first copy waits for a word on its host's clock |
| `detail` | string | the job's detail line, at most 300 characters; with the cause `plan-held` the planned time and the job's `plan_held` |
| `why` | string | with a cause `failed:<step>` that does not wait for a person: what stopped the machine, the first sentence of its detail line (160 characters at most); with `plan-held` what keeps the planned cutover from starting; with `retrying:source.held` only while Hyper-V merges a checkpoint of the VM, which it then says |
| `site` | string | the source's site; `local` when it has none. Always present |
| `platform`, `connection`, `datacenter`, `cluster`, `host`, `folder` | string | where the source is, as its connection says |
| `destination` | string | where it goes; for an SCP pool, the HCI behind the pool |
| `into` | string | for a machine going into an SCP pool: pool and tenant in names, `Pool-A · finance` |
| `pool`, `tenant` | string | the SCP resource pool and tenant by name; empty when not through SCP |
| `in_scp` | bool | cut over and handed over: the new VM is in its tenant (or its SCP group) |
| `not_adapted` | string | cut over, and nothing in the copied system was adapted: `bitlocker`, `luks`, `bitlocker,luks` or `unknown`; `asked` when it was left as it is by choice. Empty for every other machine |
| `rule` | string | the mapping rule that placed it, by its name, or `default for site …`, `default for every site`, `the wave's target`; empty when a person chose the place |
| `wave` | string | its wave |
| `os` | string | the source's system |
| `ips` | list | the source's addresses |
| `disk_bytes` | number | the source's disks in all |
| `percent` | number | of the copy under way (while copying or cutting over) |
| `left_s` | number | the seconds that copy still takes, as in the job; absent while it is not known |
| `phase` | string | of the copy under way: `opening` (its source is being opened, told when that takes longer than 30 seconds), `hashing`, `syncing`, `finalizing` |
| `source_online` | bool | the source (its agent or reader) reports in; always present |
| `created` | time | when the job was made |
| `last_pass` | time | when its latest pass started |
| `cutover_plan` | time | the planned cutover, its own or that of its application group |
| `plan` | string | where that planned cutover stands: `planned`, `held` (it, or that of its application group, would be refused as the machine is now: a person settles that, cause `plan-held`), `waiting` (it was ordered, or its time has come, and it could not start yet), `missed` (it did not start; until it is planned again, cut over or the plan is set `off`, for a machine or for its group) |
| `cutover_waits`, `cutover_waits_for`, `cutover_ordered` | string, object, time | as on the job: what such a cutover waits for, the machine where it is one, and since when, where it was ordered for now |
| `retry_at` | time | when a failed copy is tried again by itself |
| `interval_min` | number | minutes between scheduled copies |
| `next_sync` | time | when the next scheduled copy starts (only with an interval) |
| `step` | string | the latest step logged, a step key (`copy.disk`, `cutover.final`, …); empty after a restart until the next step |
| `doing` | string | a slow call to the platform under way, in words (`creating the VM`) |
| `paused` | bool | a person paused it |
| `queue_for`, `queue_pos`, `queue_len`, `queued_behind` | string, number | it waits its turn: for what (a host, datastore, site, its wave, all copies, creation on a destination), its place (1 first) of how many, and the machine it waits for |
| `queue_until` | time | it waits for a [time in which it may run](#get-apitimes): when it starts by itself; absent otherwise |
| `speed_now` | object | while its copy runs: as in [the job object](#the-job-object) |
| `test` | string | the state of its test VM; empty: none |
| `unseen` | bool | cut over and started, and the platform has not seen its system start for more than 20 minutes |
| `check` | string | the check after the cutover of a finished machine: `checked`, `pending`, `look`, `off` (its new VM was left off with its source) |
| `left_off` | bool | its new VM is to be left off at the cutover because its source is switched off, or it was, and nothing says that it was started since |
| `other_network` | bool | its new VM is in another network than its source, and nobody has said yet whether it keeps the source's address ([Another address on the new VM](#another-address-on-the-new-vm)) |
| `address_taken` | bool | another machine has an IP address that its new VM is to get, and a cutover waits for that ([accept-address](#post-apijobsidaccept-address)) |
| `to_decide` | bool | copied, no cutover planned, and one ordered now would be refused until a person has decided something on its page: parts of the source that could not be read, disks that no copy has, volumes read while they were in use and the like. With a planned cutover the cause `plan-held` says it instead |
| `old` | string | what the source of a machine that is cut over does: `on`, `net-off` (it runs without its network), `going` (it is being shut down, as a person ordered), `off`; empty where that is not known |
| `old_off` | bool | it can be shut down from here ([old-off](#post-apijobsidold-off)) |
| `attached` | list | what of it does not come along and asks a person for something before its cutover: `licence-key`, `usb`, `port`, `card`, `tape`, `printer`, `licence`, `mac` (a router that needs the source's MAC addresses and is not to get them) ([What does not come along](#what-does-not-come-along-devices-cards-and-licences)) |
| `origin_gone` | bool | the source VM is no longer listed by its connection |
| `short_cutover` | object | whether the cutover stays short whatever the disk size: `short`, `how` (the mechanism in words), `why` (one sentence, with what to do), `proven` (the mechanism has run on a real system of this kind), `reads` (after a good copy: `written`, `unchanged`, `all`), `record` (`off`, `checked`, `trusted`), `record_from` (`default`, `settings`, `job`), `missed` (blocks the record missed). Absent on a finished machine and when the source's kind is not known yet |
| `source_ref` | string | only with `?ref=1`: what the source platform calls the VM |

`status` values:

| `status` | Meaning |
|---|---|
| `setup` | a source without a job |
| `src-offline-idle` | a source without a job that does not report in (group `problem`) |
| `create-vm` | the job's new VM is not made yet |
| `vm-starting` | the new VM is being made or started (or will be, by itself) |
| `waiting-vm` | a hand-made destination: waits for the person's new VM to report in |
| `ready` | the new VM reports in; no copy yet and none planned |
| `queued` | ready, its first copy waits its turn |
| `scheduled-first` | ready, its first copy starts by itself (saved with start, or a schedule) |
| `copying-first`, `copying` | the first copy, or a later one, runs |
| `synced` | copied; ready for the cutover |
| `cutting-over` | the cutover runs |
| `paused` | paused, and nothing runs now |
| `failed` | failed (or a cutover that waits for a person) |
| `src-offline` | the source does not report in |
| `src-put-back` | its source is a VM of an HCI that was put back between two copies: nothing starts until the VM is added again |
| `rcv-offline` | the new VM does not report in (and nothing runs) |
| `handover-failed` | cut over, but the hand-over to SCP failed: not in its tenant and not started |
| `done` | migrated |
| `unknown` | none of the above |

`cause` keys (the value after `:` names the thing):

| `cause` | Meaning |
|---|---|
| `other-manager:<id>` | another manager (its 8-character id) is copying this VM |
| `handover:<tenant>` | cut over, not yet in that tenant (`handover:admin`: not yet in its SCP group and networks) |
| `collector-offline:<name>` | the collector or Hyper-V host that reads it is not reporting in |
| `manager-moved:<ip>` | silent since this manager's own IP, `<ip>` before, changed: it knows no other address |
| `sites-offline:<n>` | machines of `<n>` other sites (three or more) fell silent together: the reason is probably at the manager's end. Ends ten minutes after the first is back |
| `source-offline:<site>` | the source itself is not reporting in (`source-offline:local` for one without a site) |
| `source-set-back` | the source is offline, and a machine asks to sign in with a secret that the source has replaced since: it was set back to a snapshot or restored, or a copy of it was started |
| `source-put-back` | its source VM on an HCI was put back: add it again to go on (group `to-start`) |
| `receiver-offline:<destination>` | the new VM does not report in |
| `connection-locked:<connection>` | that connection (source or destination) needs its sign-in. Also on a machine whose planned cutover waits for that (`plan_held_card`) |
| `destination-blocked:<destination>` | its check says VMs cannot be created there (a machine whose VM is not made yet) |
| `destination-full:<destination>` | no room there now (a machine whose VM is not made yet) |
| `vm-late:<destination>` | the new VM was started from the boot image and has not reported in for longer than allowed (twice the longest seen, at least 5 minutes): look at its console |
| `went-back` | a person went back after the cutover: decide what is next |
| `plan-held` | its planned cutover, or that of its application group, would not start as the machine is now (`plan_held`): a person settles it before its time |
| `source-off` | a cutover that did not happen left the source off, or off the network (`source_down`): before what the cutover failed at |
| `retrying:<step>` | failed at that step; the manager tries again by itself |
| `failed:<step>` | failed at that step (`unknown` when not known); `failed:finalize.starts`, `failed:address.look`, `failed:hook.before-start` and `failed:power.source-off` are cutovers that wait for a person, `failed:source.services-stay` one that waits for its source's word on the stopped services, or for a person, `failed:source.clock` a first copy that does |
| `pass-session-ended` | the new VM's session ended while the copy was thought to run; it is ended and tried again by itself |
| `not-through` | the copy broke off in all of its first five tries, or got nothing through for an hour (10 minutes where a cutover waits for it), and is tried on by itself, every hour at the latest, until data gets through; also while such a try waits its turn or runs (`turn` is `auto`) |
| `source-elsewhere:<from>` | the source is silent, and a machine with its network card asks from that address, in another network, to go on as it: a person says whether it is the same machine ([source-take](#post-apijobsidsource-take)) |
| `vm-claimed:<from>` | another machine (at that address) claimed to be its new VM; refused |
| `vm-new-address:<from>` | the new VM is silent, and a machine at that address claims to be it: probably the same VM with another address ([claim-take](#post-apijobsidclaim-take)) |
| `agent-service` | a source installed by the install command whose service never reached the manager |
| `check-look` | a finished machine whose check after the cutover needs a person |

`cause_text` and `cause_words` of the list (and `text`, `words` in the summary) say each key in
words; `cause_words` keys are `cause.<kind>` with the value as a named argument (`{"key": "cause.failed",
"args": {"step": "provision.create"}}`), plus `cause.failed.copy` and `cause.retrying.copy` (step `pass.done`: the
copy stopped and no step of its own is known), `cause.source-offline.local`, `cause.handover.admin` and
`cause.held.adapt`, `cause.held.address`, `cause.held.hook`, `cause.held.source` for the held cutovers,
`cause.held.clock` for a first copy that waits.

### The batch object

[POST /api/jobs/batch](#post-apijobsbatch) and [GET /api/jobs/batch/{id}](#get-apijobsbatchid)
answer it; [GET /api/jobs/batch](#get-apijobsbatch) lists it without `items`.

| Field | Type | Meaning |
|---|---|---|
| `id` | string | the batch's id |
| `key` | string | the caller's key, when given |
| `connection` | string | the connection whose VMs are added |
| `wave` | string | the wave every VM joins |
| `app_group`, `app_tier` | string, number | the application group every VM goes into, and its tier |
| `account` | string | the named account that started it (absent for admin) |
| `created`, `finished` | time | when it started and ended (`finished` absent while running) |
| `state` | string | `running`, `done`, `cancelled` |
| `total` | number | VMs in the batch |
| `added`, `skipped`, `refused` | number | VMs added, already there, refused |
| `left_off` | number | of those added: switched off, so that their new VMs are left off too (`off_stays_off`); absent when none |
| `progress` | string | in words: `1 of 3 added (1 already there, 1 not added)` |
| `parallel` | number | readers being started at once now |
| `items` | list | one per VM (see below); absent in the list of batches |
| `cursor` | number | give it as `since` to get only the items changed after this answer |
| `changed_only` | bool | true when `items` holds only what changed after `since` |
| `job_ids`, `rows` | list | only with `?rows=1`: the jobs added so far and their [machine rows](#the-machine-row) |

An item:

| Field | Type | Meaning |
|---|---|---|
| `ref` | string | the platform's ref of the VM |
| `name` | string | its name (empty for a ref not in the list) |
| `state` | string | `waiting`, `attaching` (its reader is being started), `enrolling` (waiting for the reader to report in), `added`, `skipped` (already added), `refused` |
| `job` | string | the job (added, or the job that was there already) |
| `node` | string | the source node |
| `reason` | string | why it was skipped or refused |

### The operation object

[POST /api/machines/act](#post-apimachinesact) answers it with 202 for `handover` and for `remove`
with `with-vm`; [GET /api/machines/act/{id}](#get-apimachinesactid) follows it.

| Field | Type | Meaning |
|---|---|---|
| `id` | string | the operation's id |
| `action` | string | `handover` or `remove` |
| `account` | string | the named account that started it (absent for admin) |
| `state` | string | `running`, `done` |
| `created`, `finished` | time | when it started and ended (`finished` absent while running) |
| `matched` | number | machines named or matched |
| `parallel` | number | machines worked on at once now: starts at 2, one more after each that took under 10 s, half after one that failed or took over 60 s, never above `handover_parallel_max` (default 8) |
| `running` | list | `[{"id", "name"}]` under way now; always whole |
| `waiting` | number | machines not started yet |
| `done` | list | `[{"id", "name"}]` |
| `refused` | list | `[{"id", "name", "reason"}]` |
| `done_count`, `refused_count` | number | the lengths of the whole lists |
| `cursor` | string | `"<done>.<refused>"`: give it as `since` to get only what was added after this answer |
| `changed_only` | bool | true when `done` and `refused` hold only what was added after `since` |
| `progress` | string | in words: `0 of 2 done, 2 refused` (while running also how many are under way and at once) |
| `stopped` | string | only when the account that started it was disabled, made read-only or removed while it ran: why no more machines were started (`the account operator1 that started the operation was disabled`); the machines not yet started are in `refused` with that reason |

### The mapping rule

One entry of `rules` in [GET /api/mappings](#get-apimappings). The first rule that matches a machine
wins.

| Field | Type | Meaning |
|---|---|---|
| `name` | string | required, unique (case ignored); the rows' `rule` and the resolved target's `rule` name it |
| `note` | string | a remark |
| `match` | object | what the machine must be: below. Every field given must match; empty ones match anything |
| `target` | object | where it goes: [the target](#the-target); a rule gives `networks`, not `cards` |
| `app_group`, `app_tier` | string, number | the application group (letters, digits, `. _ -`, at most 64) and its tier (1 to 20) a machine this rule matches goes into when it is added without a group of its own. For a machine added by an account that is not an admin, only a group that account may use (or one that does not exist yet); otherwise the machine is added without it and its record says why |

`match`:

| Field | Matches |
|---|---|
| `site`, `connection`, `cluster`, `host` | equal, case ignored |
| `folder` | that folder or one below it (`Apps` matches `Apps/Web`), case ignored |
| `network` | one of the source's networks, case ignored |
| `name` | the source VM's name, a pattern with `*` and `?`, case ignored |
| `tag` | one of the VM's tags: `category=name`, or `name` alone (any category); `*` and `?` in either part (`*` also passes `/`), case ignored |
| `attribute` | one of the VM's custom attributes: `name=value`, or `name` alone (any value); patterns as for `tag` |

A machine whose platform gave no tags or attributes matches no rule with `tag` or `attribute`.

`defaults` of [GET /api/mappings](#get-apimappings) maps a site name to a target; `"*"` is for every
site. `version` goes up by one with each [PUT /api/mappings](#put-apimappings).

### The target

Where a machine goes. Rules, site defaults, [POST /api/jobs](#post-apijobs) (`target`), a batch's
`setup.target`, `set-target` and the job's own `target` use this shape.

| Field | Type | Meaning |
|---|---|---|
| `destination` | string | a configured destination; empty: the one real destination, or with `pool` the HCI behind the pool |
| `datastore` | string | the HCI datastore the new VM is made on; empty: the destination's |
| `networks` | object | source network name → where a card on it goes; `"*"` for every other card. Without `pool`: an HCI network (`Switch` or `Switch/port group`); cards with no entry get the destination's network. With `pool`: an SCP network ref, applied at the cutover |
| `cards` | list | instead of `networks`, one entry per card in order: `{"network", "ip"}` (`ip`: a fixed address in a VPC subnet). Not in rules |
| `pool`, `tenant`, `group`, `create_group`, `storage_class`, `scp` | | the SCP route: resource pool, tenant, VM group (made at the cutover with `create_group`), storage class, SCP connection. Empty `pool`: not through SCP; a tenant or group needs the pool |
| `rule` | string | set when resolved: what chose it (`rule web (1 of 2)`, `default for site …`, `default for every site`, `the wave's target`, `given`, `the only destination`) |
| `pool_name`, `tenant_name`, `group_name`, `network_names` | | set for SCP targets: the names of what is stored by id |

In a resolved target, `cards` has one entry per card of the new VM:
`{"source_network", "network", "ip", "label"}`.

### The connection object

As [`GET /api/connections`](#get-apiconnections) and
[`GET /api/connections/{name}`](#get-apiconnectionsname) give it. Never a
password or secret key.

| Field | Type | Meaning |
|---|---|---|
| `name` | string | the connection's name |
| `kind` | string | `vsphere`, `nutanix`, `hci`, `scp` or `hyperv` |
| `url` | string | the address (vSphere: ends in `/sdk`) |
| `user` | string | the user name; for an SCP with keys the first four characters of the access key and `…` |
| `about` | string | what the platform said about itself at sign-in (`VMware vCenter Server 8.0.2 …`, `Sangfor SCP 6.12.0`, `Hyper-V on Windows Server 2022 …`) |
| `unlocked` | boolean | the manager has the password in memory (always true for Hyper-V); false: sign in again before anything that needs the platform |
| `checking` | boolean | a check runs now |
| `check` | object or null | the last check's report: `kind`, `target`, `about`, `product`, `version`, `tested`, `when`, `deep`, `verdict` (`ok`, `limited`, `blocked`), `checks` (each `id`, `title`, `status` `ok`/`warn`/`fail`/`running`/`skip`, `detail`, `core`, `dur_ms`; on a failure `blocks`, `fix`, `needs`), `leftover` (Hyper-V: reference points left over) |
| `sources` | array or null | the VMs of this connection read now: `vm` (ref), `name`, `running`, `error`, `last_error`, `restarts`, `via` (the collector or host agent, empty when the manager reads it), `added`; null when none |
| `collector` | object | only when it has one: `name`, `state` (`uploading`, `creating`, `starting`, `waiting`, `ready`, `failed`, `removing`), `detail`, `progress` (0-100), `late`, `step` (while removing: `stopping-readers`, `deleting-vm`), `vm_ref`, `place`, `datastore`, `network`, `iso`, `address` (`ip`, `gw`, `dns` when fixed), `remote`, `online`, `node_id`, `ips`, `last_seen`, `version`, `manager_version`, `vms` (how many it reads), `started`, `pending` (`action` `update`/`remove`, `asked`, `why`: what waits for copies to end), `update` (`state` `running`/`failed`/`available`/`waiting-signin`/`waiting-copy`, `step`, `progress`, `late`, `detail`, `from`, `to`, `auto`, `started`, `job`) |
| `hyperv` | object | only for `hyperv`: `node_id`, `online`, `removing`, `host` (`name`, `online`, `last_seen`, `ips`, `version`, `listed_at`, `list_error`, `vms`, `update`) |
| `certificate` | object | the pinned certificate: `sha256`, `by` (`first-use`, `given`, `accepted`, `renewed`), `at`, `ca` (signed by a CA), `subject`, `issuer`, `not_after` |
| `certificate_changed` | object | only when the server showed another certificate, or (with `certificate_unpinned`) the certificate a check read from a server with none pinned yet: `sha256`, `at` (when seen), `ca`, `subject`, `issuer`, `not_after` |
| `certificate_unpinned` | boolean | only when no certificate is pinned for a vSphere, Nutanix, HCI or SCP connection at an `https://` address: its sign-in is sent nowhere until an admin accepts a certificate ([POST /api/connections/{name}/certificate](#post-apiconnectionsnamecertificate)) or the connection is signed in to again |
| `encrypted_only` | bool | only for `nutanix` and `scp`: their disks are read over encrypted connections or not at all ([POST /api/connections/{name}/encrypted-only](#post-apiconnectionsnameencrypted-only)) |
| `licence_ends` | array | only for `vsphere`, when a licence of its hosts ends on a day: `name`, `at`, `hosts` (absent: every host of it), the next one first. As read at the last check, or by the manager itself (once a week, once a day from 60 days before) |
| `sign_in_refused` | object | only when the platform refused the stored sign-in: `at` (first refusal), `last`, `retry_at` (the manager does not try by itself before), `n`, `text` (the platform's words), `via` |

### The destination object

As [`GET /api/destinations`](#get-apidestinations) gives it.

| Field | Type | Meaning |
|---|---|---|
| `name` | string | the destination's name |
| `driver` | string | `hci`, `scp` or `manual` |
| `params` | object | `hci`: `connection`, `storage`, `storage_policy`, `network`, `networks`, `copy_network`, `copy_range`, `copy_gateway`; `scp`: `connection`, `pool`, `network`, `storage`, `storage_policy`, `group`, `image`, each with its `*_name`, and `pool_name` |
| `checking` | boolean | only when a check runs |
| `check` | object | the last check's report (fields as in the connection's `check`); `kind` `hci-destination` or `scp-destination` |
| `image` | object | the boot image on the destination: `state` (`uploading`, `ready`, `failed`), `name`, `datastore`, `result` (`uploaded`, `already there`, …), `detail`, `progress`, `when` |
| `capacity` | object | only after the planner looked: `checked`, `known`, `note`, the cluster's and datastore's room, what the planned machines take, `fits` |

### The node object

As [`GET /api/nodes`](#get-apinodes) gives it, and as a job's `nodes` list
gives it (there with the fields marked so as well).
[`GET /api/nodes/{id}`](#get-apinodesid) gives every field.

| Field | Type | Meaning |
|---|---|---|
| `id` | string | the node's id |
| `kind` | string | `agent` (a source), `receiver` (a new VM), `collector`, `hyperv-host` |
| `name` | string | the machine's name (a receiver: `hcimig-<name>`) |
| `online` | boolean | it reported in the last 90 seconds |
| `remote` | string | the address it reports from |
| `version` | string | its build |
| `last_seen` | time | its last report |
| `reader_ended` | time | only for a VM read through its platform whose migration is finished: when hcimig ended its reader (`online` is false since). It is started again by itself when it is needed. Of a VM of an HCI: when it was put back; it is read again only when it is added again |
| `records` | object | only in `GET /api/nodes/{id}`: hcimig's own notes on the source platform's records of writes (VMware's change tracking), by the record's name, for the next copy. Their form can change |
| `job_id` | string | the job it belongs to; empty when free |
| `off` | boolean | a VM read through its platform that is switched off, as far as is known |
| `via` | string | the collector or host agent that runs it; empty when it runs on its own |
| `connection`, `vm_ref` | string | a VM read through its platform: the connection and the VM's ref |
| `platform` | string | the platform the machine runs on (`vmware`, `nutanix`, `hyperv`, `hci`, `physical`, …) |
| `os` | string | the system it runs |
| `disk_mb` | array of numbers | a receiver's disks, in MiB |
| `origin` | object | where the machine comes from: [origin](#origin) |
| `hardware` | object | what a machine with an agent (an older one on Windows does not say it) or a new VM on the boot image runs on: `physical`, `vendor`, `model`, of a physical machine `serial` and `asset` (the serial and the asset number in its firmware), `hypervisor`, `cpu_level` (what its processor offers: 1 to 4 for x86-64-v1 to v4), `firmware` (what it was started with: `bios` or `uefi`; absent from an older boot image) |
| `physical` | boolean | only when it is a physical machine |
| `ips`, `macs` | arrays | its addresses and cards (a job's `nodes` list, and the whole node; `ips` of a new VM and `macs` of a source also in the list) |
| `migrated` | boolean | a source whose migration is finished |
| `seen_name` | string | the whole node: the computer name of a source read through its platform, as its copied disks say it |
| `disk_data` | array of booleans | a receiver's disks: whether something is written on each. Missing: its boot image is too old to say |
| `hardware_uuid` | string | the whole node: the hardware UUID of a machine on the boot image or of a collector, as its firmware or its platform gives it. After a restart it shows that the machine is the same one, also at another address |
| `usb_disks` | array | a receiver's disks on USB that are not among `disk_mb`: `name`, `size`. Nothing is written to them; a person can choose one on that machine's own screen |
| `machine` | object | its inventory: `hostname`, `platform`, `host`, `os`, `firmware`, `cpus`, `memory_mb`, `dynamic_memory` (as in the list of VMs), `limits` (VMware, Hyper-V, read through the platform: what somebody set for it there and hcimig does not carry over: a list of `of` (`cpu`, `memory`, `disk`, `card`), `name` of the disk or card, `max` (at most), `min` (kept for it), `unit` (`MHz`, `%`, `MB`, `IOPS`, `Mbit/s`), `shares` (`high`, `low` or a number); absent when nothing is set), `disks` (each with `name`, `size` and, from an agent in the running system, `free`: about so many bytes of it are free space that a first copy leaves out; absent when none are, or when it is not known; `holds`: the volumes on it, `at` (`D:`, `/srv/rec`), `label`, `size`, `used` (about); `not_empty`: why it cannot be new and empty on the new VM, `why`, `on`, `who`, absent when it can ([New and empty disks](#new-and-empty-disks)); `shares`: the shared folders on it), `usb_disks` (disks on USB, which are copied only when a migration names them: as in `disks`, `index`: how many of `disks` come before it on the new VM, `shares`: the shared folders on it), `nics` (`name`, `mac`, `addrs`, `network`, `carries` ([what that network hands to it](#what-a-network-hands-to-a-card)), `left_out`: why the new VM gets no card for it unless chosen; read through its platform also `seat`: where a system inside the VM finds the card, `slot:192 15ad:07b0`, `vmbus:{id}` or `pci:0000:00:12.0 1af4:`, and `seen`: addresses the platform saw on it, which may be old; read in the running system `gateway`: the router its default route goes through; of a Linux `within`: [the VLANs that it has on it](#vlans-of-a-linux-on-a-card)), `domain` (a Windows with an agent: the short name of the domain it is a member of, `none` when it is in none), `no_shadow_copies` (`true`: a Windows whose agent was installed with `--no-snapshot`), `by_hand` (what runs now and does not start by itself: `what`, `fix`, and `desk`, the name of a program that runs at the desktop of somebody who is signed in), `not_mounted` (a Linux with an agent: the folders at which `/etc/fstab` mounts something at every start and where nothing is mounted now), … (job list, and the whole node). `off_first` is `true` on a Nutanix VM whose reader can shut it down, or take it off the network, before the final copy (a reader of an earlier release cannot). A machine with the agent on its own system, or whose VMware Tools say it, also has `dhcp` on a card (which of its addresses a DHCP server gave it) `used_mac` on a card in a bond (the bond's address, which it answers with) and `above_macs` on a card below a bridge or a macvlan with a MAC address of its own (it answers with that for the addresses there), `stop_candidates` (services that `stop_services` may name), `listens` and `listens_udp` (the TCP and the UDP ports it serves to other machines: `port`, `by` the program, `unit` the service or session it runs in, where known), `web_sites` (the sites its web server serves on those ports: `name`, `port`, `tls`, `addr` when a site is bound to one address), `scheduled` (what it starts by itself at certain times: [Scheduled jobs](#scheduled-jobs); of a source read through its platform from a look at the copied disks), `by_hand` (what runs now and does not start again by itself after a restart: `what`, `fix`, what its administrator does about it, and `service`, its name where it is a service that the new VM can start), `iscsi` (storage it is signed in to: `target`, not there where a Windows did not say it, `luns`, and `auto`: it signs in to it by itself at every start) and `writers`: what writes most now, each `program`, `service` (when a service runs it) and `per_sec` (bytes, as a step: 1K, 10K, 100K, …; of a Windows since 2026-12-26). A Windows that waits for a restart to finish updates, or a changed role or feature, has `restart_wait_since` (its agent says it at every inventory; of a VM read through its platform it comes from a look at the copied disks, which is repeated after every copy while it stands). A VM that its platform cannot ask to shut down has `shutdown_needs`: what does not run in it. `attached`: what hangs on it and does not come along; `desktop`: a PC with Windows, and whether Remote Desktop lets anybody in (`remote`, `off`, `none`: this edition has none); `second_copy`: what keeps a second copy of the VM elsewhere, as its platform says (`Hyper-V Replica`). A machine started from the boot image has `pci` on each card: its place and kind, `0000:02:05.0 8086:100f` |
| `used_by` | number | a source with the agent inside: how many machines were connected to it in the last week. Absent: none, or its agent has not said it |
| `calls` | number | a source with the agent inside: how many machines it connects to itself by habit. Absent: none, or its agent has not said it |
| `bound_to_id` | string | the licence service of the source whose licence is bound to its hardware id. Absent: none is known |
| `see_to` | string | a source without a job: in names what of it does not come along and a person sees to before a cutover |
| `round_ms` | number | the shortest round trip between its program and the manager in the last day, in milliseconds. Absent: not known |
| `far` | object | only for a source at another site: one that reports over the public port, or from whose site or network no machine has a `round_ms` below 5. `rate`: the bytes a second that the fastest copy from that site sent in the last 30 days, absent while none has sent 64 MiB. In the state and the whole node |
| `seen_stand_ins` | array | the whole node: who takes over from a source read through its platform while it is off, as its copied disks say it (in the form of [`stand_ins`](#servers-that-stand-in-for-each-other)) |
| `seen_scheduled` | object | the whole node: what a source read through its platform starts by itself at certain times, as its copied disks say it (in the form of [`scheduled`](#scheduled-jobs)) |
| `seen_attached` | array | the whole node: what hung on a source read through its platform when it last ran, as its copied disks say it (in the form of `attached`); of a Windows with an agent only its `card-choice` |
| `status` | object | its last status report (a job's `nodes` list, and the whole node) |
| `uninstall_command` | string | a job's `nodes` list, and the whole node, for an agent installed on its machine: what removes it there |
| `install` | object | the whole node, for an agent installed by its command: `at`, `how` (`systemd`, `rc.local`, `windows-task`), `state` (`waiting`, `installed`, `not-seen`, `failed`, `unconfirmed`, `installed-late`), `ok`, `seconds` (until the service was seen), `text` (reason and evidence on a failure), `program`, `replaced`, `env`, `service_seen`, `done`. A failed install, or a service not seen 15 minutes after the install began, makes the machine a problem with cause `agent-service` |
| `service` | boolean | a job's `nodes` list, and the whole node: the agent runs as the installed service |
| `set_back` | object | a job's `nodes` list, and the whole node, for a source with the agent while it does not report: a machine asked to sign in as it with a secret that was replaced since. `at` (when it asked last), `from` (its address), `before` (when the first copy ended after the state that machine is in; absent: not known) |
| `signed_in` | object | a job's `nodes` list, and the whole node, for an agent inside a Windows while people are signed in there: `people` (how many) and `active_at` (when the last of them did something; absent when Windows does not say). No names |
| `open_files` | object | the same, while others have files open in its shared folders that they may write to: `files` (how many, each once) and `computers` (from how many; absent: not known). Counted about once a minute. No names |
| `updating` | object | a job's `nodes` list, and the whole node, while or after an agent updates itself: `at`, `from`, `to`, `tries`, `error`; `put_off` why the update waits, `cost_s` about how long the copy after it takes, which reads everything (0: not known): see [update-agent](#post-apijobsidupdate-agent) |
| `account` | string | the whole node: the account whose install code enrolled it |
| `test_of` | string | the whole node: this machine is the test copy of that job's new VM |
| `migrated_from` | string | the whole node: an agent enrolling on a cut-over new VM that was admitted (a later install command): the earlier job's id |
| internal | | a job's `nodes` list also carries `clock_off_ms`, `clock_at`, `wan`, `agent_files`, `removal`, `knows` and `power`, the whole node also `run`, `join_code`, `seen_os`, `inventory_at`, `power_at` and `booted` (when an agent's machine was started, by its own word): the manager's own bookkeeping |

### Origin

Where a machine comes from, read from its platform when it is listed and
kept with the machine. Fields a platform does not give are left out.

| Field | Type | Meaning |
|---|---|---|
| `site` | string | `local`, or the collector or host agent it is read through |
| `connection` | string | the connection |
| `platform` | string | `vsphere`, `nutanix`, `hyperv`, `hci`, `scp` or `agent` |
| `datacenter` | string | vSphere only |
| `cluster` | string | vSphere and Nutanix: the cluster; SCP: the resource pool's name |
| `host` | string | the host it runs on |
| `folder` | string | vSphere: the VM folder (`Apps/Web`); HCI and SCP: the VM group |
| `networks` | array | the networks of its cards (SCP: the switch names) |
| `carries` | array | vSphere and Nutanix: for each entry of `networks` [what it hands to a card](#what-a-network-hands-to-a-card), `null` where that is not known |
| `datastores` | array | where its disks are (HCI: the storage) |
| `reports` | array | only for an agent: what the agent itself reported (hostname, addresses) |
| `server_id`, `vm_uuid`, `bios_uuid` | string | vSphere: the VM's ids |
| `notes` | string | the VM's notes (at most 2,000 characters): vSphere, Nutanix, SCP |
| `attributes` | object | vSphere: custom attributes, name to value |
| `tags` | array | vSphere: tags as `category=name` |
| `at` | time | when it was read |
| `gone` | boolean | only when the platform's last listing no longer has the VM |

### What a network hands to a card

`carries` of an origin, of a card of a source read through its platform, and of a network of SCP or HCI. Absent or
`null`: the platform does not say.

| Field | Type | Meaning |
|---|---|---|
| `vlan` | number | the VLAN of what comes without a tag; absent: none |
| `tagged` | string | the VLANs that pass with their tags: `all`, a list such as `10,100-319`, or `some` when the platform does not say which; absent: none |
| `other_macs` | boolean | what the system sends and gets under another MAC address than the card's passes too |
| `inside` | boolean | the network ends on its host: no other machine is reached over it |

### VLANs of a Linux on a card

`within` of a card, from an agent in the running Linux. Of a Linux read from outside it comes from the settings on its
disk, when a copy was looked at (`seen_within` of the whole node); on a machine with several cards it is then given to the
one that gets tagged VLANs from its platform, where there is just one. Absent: not known.

| Field | Type | Meaning |
|---|---|---|
| `tagged` | string | the VLANs whose frames the system sends and takes with their number, a list such as `10,100-319`; absent: none |
| `on` | object | from an agent: the VLAN of each of the card's `addrs` (here without its length) that is in one; `0`: its frames carry two numbers |
| `others` | boolean | a bridge for VMs or containers is on the card, and which VLANs those use is not known |

### The VM row of a connection

One row of [`GET /api/connections/{name}/vms`](#get-apiconnectionsnamevms).

| Field | Type | Meaning |
|---|---|---|
| `ref` | string | the VM's id on the platform (vSphere `vm-101`, Hyper-V and Nutanix a UUID); what `attach?vm=` and a batch take |
| `name` | string | the VM's name |
| `power` | string | `poweredOn` or `poweredOff` |
| `guest` | string | the guest OS the platform names; Hyper-V: the system as its running guest names it, else `Generation 1` or `Generation 2` |
| `cpus`, `memory_mb` | number | its size (Hyper-V with dynamic memory: the most memory the VM was seen with) |
| `dynamic_memory` | object | Hyper-V, only for a VM with dynamic memory: `startup_mb`, `maximum_mb` and `most_mb`, the most it was seen with (missing: never seen running) |
| `disk_bytes`, `disks` | number | its disks: total size and how many |
| `snapshots` | boolean | it has snapshots |
| `notes` | array of strings | only when there is something to say about copying it (vSphere, Hyper-V, HCI): for example `has a pass-through (physical) disk, which is not copied`. The VM's own notes are in `origin.notes` |
| `managed_by` | string | vSphere, only for a VM that another product made and looks after: the key that product has in vCenter (`notes` says what it means) |
| `blocked` | string | only when it cannot be read this way: why |
| `error` | string | only when reading its details failed |
| `origin` | object | [origin](#origin) |
| `added` | string | only when already added: the job (or node) it belongs to |

### The wave object

What `POST`/`PUT /api/waves` answer and `GET /api/waves/{wave}` has as `wave`. In the list of
`GET /api/waves` each wave also has `state` and `counts`.

| Field | Type | Meaning |
|---|---|---|
| `name` | string | the wave's name (no `/ ? #`) |
| `note` | string | free text; left out when empty |
| `interval_min` | integer | copy interval of its machines in minutes; left out (0): each machine keeps its own |
| `window_start`, `window_end` | RFC 3339 time | the cutover window; left out when not set |
| `max_copies` | integer | copies of the wave at a time, within the global limits; left out (0): no own limit |
| `limit_mbps` | integer | Mbit/s per copy: a ceiling, the lower of the machine's own limit and this one; with rows in `times`: in the time that no row names; left out (0): none |
| `times` | object | how fast its copies go, and when, as in [GET /api/times](#get-apitimes), also where `limit_mbps` says it; left out: nothing |
| `target` | object | where its machines go when a job names no destination or target: after the mapping rules (a rule still wins), before the site defaults; a target as in a mapping rule (`destination`, `datastore`, `networks`, or `pool`, `tenant`, `cards`, ... for SCP). Left out when none |
| `source_after` | string | what is done to its sources at cutover: `keep` (leave them running), `disconnect`, `shutdown`; given to each machine that joins and has no choice of its own. A source that cannot be taken off the network (a Nutanix VM whose reader is from an earlier release) is left as it is with `disconnect`, and its record says why |
| `no_check_hold` | boolean | true: the wave is not held when one of its machines needs a look after its cutover; left out when false |
| `hold` | object | only while the wave is held: `job` (id), `name` (machine), `why` (what still needs a look there, 300 characters at most), `at`. Set by the manager only; see [The hold of a wave](#the-hold-of-a-wave) |
| `hold_released` | RFC 3339 time | when a person last let the others go on; what needed a look until then holds the wave no more. Left out when nobody did. Set by the manager only |
| `created` | RFC 3339 time | when it was made |
| `state` | string | lists only: `planned` (no machine, or none started), `copying`, `stopped` (nothing is copying and a machine failed or is paused), `ready` (every machine copied, or done), `cutting-over` (one is cutting over, or cut over and not yet handed to its SCP tenant), `done` (all cut over) |
| `counts` | object | lists and `GET /api/waves/{wave}`: `machines`, `new`, `copying` (a copy runs, ran, or was started and waits its turn), `ready`, `cutting_over`, `done`, `problems` (failed, in sync but its source or its new VM does not report in, or the hand-over to SCP failed), `paused`, `to_start`, `planned` and `planned_at`, `plan_held`, `plan_waiting` and `plan_missed` (planned cutovers that would be refused as the machine is now, waiting past their time or since they were ordered, and not started; capability `machines.plan`), `old_on` (machines that are cut over and whose source still runs; capability `jobs.old-off`), `leave_off` (machines not cut over yet whose new VM is to be left off because their source is switched off; capability `jobs.off-stays-off`), `other_network` (machines whose new VM goes into another network and has no new address yet; capability `jobs.addresses`), `address_taken` (machines whose cutover waits because another machine has an IP address that the new VM is to get; capability `jobs.address-ahead`), `to_decide` (machines that are copied, have no cutover planned, and whose cutover would be refused until a person has decided something; capability `machines.to-decide`) |

What a machine has from its wave (capability `waves.follow`): its job carries `wave` and
`wave_gave`, the settings it has from the wave and not from a choice for the machine itself
(`interval`, `source_after`). A change of the wave reaches those machines (not one whose cutover
started); a person who chooses for the machine takes the mark away.

### The application group object

What `POST`/`PUT /api/app-groups` answer and `GET /api/app-groups/{group}` has as `group`. In the list
of `GET /api/app-groups` each group also has `state`, `counts` and `cutover`.

| Field | Type | Meaning |
|---|---|---|
| `name` | string | letters, digits, `. _ -`, at most 64 |
| `note` | string | free text |
| `account` | string | the named account that made it; `""` for an admin. It sees the group while it is empty. Left out of single-group answers when empty |
| `tier_wait_seconds` | integer | how long a tier is given to come up where nothing can say a system has started; 0: 120 s |
| `hold_after_minutes` | integer | how long machines that are ready wait for the rest before the cutover is held; 0: 30 min |
| `cutover_plan` | RFC 3339 time or null | the planned time of the group's cutover |
| `plan_wait` | string | why the planned cutover could not start yet (it waits up to an hour, or until `plan_until`) |
| `plan_wait_for` | object | the `job` and `name` of the machine it waits for, where that is one that stands in for a machine of the group; left out otherwise, and in the list |
| `plan_by` | string | who ordered it: a cutover for now that waits, or the next part of one (`later`). `cutover_plan` is then the time of that order. `""` (left out of single-group answers) for one that was planned |
| `cutover_by` | string | who ordered the group's cutover or set its time, in the words of the [hand-off record](#the-hand-off-record) of its machines. Left out of single-group answers when empty |
| `plan_until` | RFC 3339 time or null | with a wait for such a machine: after that it does not start by itself. Left out of single-group answers when there is none |
| `plan_missed` | object or null | a cutover that was planned, or was ordered and had to wait, and did not start: `at` (planned for, or ordered), `why`, `when` (dropped) |
| `created` | RFC 3339 time | when it was made |
| `state` | string | lists and the single answer: `empty`, `copying`, `ready` (every machine has a good copy and none is cut over), `cutting-over`, `held` (its cutover, or its way back, waits for a person), `going-back` (the whole group goes back to its sources), `done`, `partly-done` (some cut over, the others ready), `stopped` (machines failed and none copies), `went-back` (a person went back from the cutover of some of its machines and none copies now) |
| `counts` | object | `machines`, `tiers` (the highest tier), `ready` (state `synced`), `copying`, `done`, `problems` (failed), `went_back` (of the problems, machines a person went back from) |
| `cutover` | object or null | the [group cutover](#the-group-cutover-object) that runs, or the last one |

A member, in `members` of `GET /api/app-groups/{group}`, by tier then name:

| Field | Type | Meaning |
|---|---|---|
| `id`, `name` | string | the job |
| `tier` | integer | its place in the start order (1 starts first) |
| `state` | string | the job's state |
| `went_back` | boolean | its state is `failed` because a person went back from its cutover; left out otherwise |
| `status` | string | its part in the running or last cutover: `""` (none), `waiting`, `copy-before`, `final-copy`, `ready` (final copy and adaptation good, new VM not started), `source-told` (as `ready`, and its source was told to go off or off its network, or is so already; one that is left running stays `ready`), `starting`, `started`, `up`, `failed`, `left-out`, `given-up`, `went-back` |
| `note` | string | why it was left out, or why its cutover could not start; before the group's final copies, what its copy waits for (its turn, its collector, its source), or that its new VM still reads its new disks through |
| `started`, `up` | RFC 3339 time | when its new VM was started by the group's cutover, and when it counted as up; left out until then |
| `up_how` | string | what "up" was decided from |
| `skipped` | boolean | a person chose not to wait for it |
| `source_after` | string | `keep`, `disconnect`, `shutdown` |
| `source_first` | boolean | that is done before its final copy |
| `wave` | string | its wave |
| `detail` | string | the job's line, 300 characters at most; left out when empty |
| `pause_hold` | object | only for a Linux machine with the agent on its own system: whether its writes stay paused until it is off the network (`fits`, `on`, `chosen`, `by`, `at`, ...) |
| `writes_paused_since` | RFC 3339 time | only while its writes are paused |
| `moment`, `moment_how` | time, string | when its final copy's view of the source was taken in the cutover, and how (`writes paused`, `shadow copy made`, `snapshot made`, `source opened`, `read to one moment`) |
| `moment_at_end` | bool | its final copy takes its moment at the end (a running Linux machine). That copy starts at once, whatever its tier, and waits with its moment for its turn; `detail` says so while it waits |

The job itself carries `app_group` and `app_tier` (left out when it is in no group) and, while it waits
for its group, `group_wait` (`since`, `run`, `switched`, `scp_seconds`: what the hand-over to SCP took, ...).

### The group cutover object

`cutover` in the answers of `/api/app-groups`: the running or last cutover of a group.

| Field | Type | Meaning |
|---|---|---|
| `id` | string | `<group>-<number>` |
| `asked`, `by` | time, string | when and by whom (`an admin`, `account operator1`, `its planned time`) |
| `phase` | string | `copies-before`, `final-copies` (tier by tier, the last tier first), `waiting`, `sources-off`, `starting` (tier by tier, tier 1 first), `giving-up`, `going-back` (after the cutover: [go-back](#post-apiapp-groupsgroupgo-back)); ended: `done`, `given-up`, `not-started`, `went-back` |
| `active` | boolean | it runs (not ended) |
| `back_asked`, `back_by` | time, string | when and by whom the group was sent back after its cutover; left out otherwise |
| `tier`, `tiers` | integer | the tier being worked on; the highest tier |
| `hold` | object or null | while it waits for a person: `at`, `why` (`member-failed`, `too-long`, `source-held`, `start-failed`, `went-back`, `not-up`, `not-off`, `sign-in`, `copy-failed`, `copy-stuck`), `job`, `name`, `text`, `choices` (of `retry`, `start-good`, `give-up`) |
| `give_up` | object or null | in `sources-off` and `starting`: what giving up would take back. `confirm`: what a person types for it (empty when no new VM was started). Names of machines: `started` (their new VMs are powered off), `stop_first` (of these, on a destination that hcimig does not operate: shut them down before), `by_hand` (a person starts or connects the source), `domain_controllers` (of `started`), `stays` (their source is gone: they stay on their new VM), `unlicensed` (hcimig starts their source on a host whose VMware licence has ended: it may not start). null in other phases |
| `leave_out` | object | while it is held before any new VM was started: what [start-good](#post-apiapp-groupsgroupstart-good) leaves out. Names of machines: `names`, and `runs` (of these, whose own cutover still runs and goes on by itself). Left out otherwise |
| `ended` | time or null | when it ended |
| `why` | string | why it ended without the cutover |
| `decisions` | array of string or null | what people chose while it was held, each `<time> <who>: <what>` |
| `holds` | array | every time it was held: `at`, `until` (absent while it is), `why`, `name`, `text`; left out when never held |
| `machines`, `ready`, `started`, `up`, `failed`, `left_out`, `went_back` | integer | counts of the machines that take part |
| `later` | array of string | the names of the machines that follow in a cutover of their own when these are checked ([Taking turns](#servers-that-stand-in-for-each-other)); left out when there are none |
| `notes` | array of string | what a person should know now, machine by machine (writes paused since when, a copy that failed and when it is tried again, a copy that cannot reach its new VM, another program at work on a source that the group waits for, a tier copied without the word of the tier behind it) |

### The plan (imported list) object

A list, as `POST /api/plans` and `GET /api/plans/{id}` answer it (`GET /api/plans` leaves out
`assessment` and `changes`).

| Field | Type | Meaning |
|---|---|---|
| `id` | string | the list's id |
| `name` | string | the file's name, cleaned |
| `kind` | string | `rvtools-xlsx`, `rvtools-csv`, `csv`, `xlsx` |
| `created`, `updated` | time | imported; `updated` only after a newer import with `replace` |
| `version` | integer | 1, and one more with each `replace` |
| `account` | string | who imported it; left out for an admin |
| `bytes`, `sha256` | integer, string | the file's size and SHA-256 (the file itself is not kept) |
| `rows` | integer | rows read |
| `sheets` | array | sheets (or CSV files) read |
| `unknown_columns` | array | columns hcimig did not use (the first 40) |
| `missing_columns` | array | columns it looked for and did not find |
| `notes` | array | what was left out and why |
| `assessment` | object | what the list alone says: `machines` (rows to migrate), `templates`, `placeholders`, `no_disks` (counted there and nowhere else), `powered_on`, `powered_off`, `suspended`, `power_unknown`, `cpus`, `memory_mb`, `provisioned_mb`, `used_mb`, `guest_used_mb` with `*_known` (how many machines the list gives that figure for), `verdicts` (`tested`: a machine of this system was migrated for real; `untested`: built for it, not run; `as-is`: not Linux or Windows, copied and not adapted; `not-known`: the list does not say), `routes` (`agentless`, `agent`, `off`), `systems` (`system`, `family`, `verdict`, `machines`, `provisioned_mb`, `note`), `flags` (`flag`, `machines`, `text`), `planned` (rows with a plan column filled in), `problems` (rows with a plan value that could not be read), `basis`, `unknown` (what no list can say) |
| `changes` | object | only after `replace`: `added`, `removed`, `changed`, `same`, and the first 20 names of each (`added_names`, `removed_names`, `changed_names`). Rows are compared by `key` |

What is read: an RVTools export as it is (`.xlsx` with a `vInfo` sheet; `vDisk`, `vNetwork`,
`vPartition`, `vDatastore` when present); those sheets saved as CSV (one file, or several in a `.zip`);
a CSV of hcimig's own (a header with a `name` column; `docs/example-list.csv`; `GET
/api/plans/{id}/csv` writes this form); any other `.xlsx` (its first sheet, read as hcimig's CSV).
Columns are found by name (case, spaces, punctuation and `MiB`/`MB` do not matter). A CSV may be
separated by `,` `;` or a tab, in UTF-8 or UTF-16; numbers may use either decimal mark. Limits: the
file 64 MiB, what a workbook or zip unpacks to 1 GiB, 100,000 rows, one row 4 MiB, 256 MiB of text
kept of the rows. At most two lists are read at once; a further import waits for its turn. A row over
the limit is refused with `a row of the list is longer than 4 MiB, which no list of machines has: save
the sheet again as CSV or .xlsx and give that`, and too much kept text with `the list holds more than
256 MiB of text in the columns hcimig keeps: split it by datacenter or cluster and import the parts`
(both 400). `.xls` is refused. Formulas are not evaluated, macros and links not opened, every value
cleaned.

A row (`list` of `GET /api/plans/{id}?rows=1`):

| Field | Type | Meaning |
|---|---|---|
| `key` | string | names the row across imports: the VM's instance UUID, else BIOS UUID and name, else id and name, else place and name |
| `name`, `ref`, `uuid`, `bios_uuid` | string | the VM's name, id on its platform, instance UUID, BIOS UUID |
| `datacenter`, `cluster`, `host`, `folder` | string | where it is |
| `power` | string | `on`, `off`, `suspended`, or left out |
| `template`, `placeholder` | boolean | a template; an SRM placeholder |
| `os`, `cpus`, `memory_mb`, `disks`, `nics` | | as the list says |
| `provisioned_mb`, `used_mb`, `guest_used_mb` | integer | sizes; `-1`: the list does not say |
| `networks`, `firmware`, `dns_name`, `ip`, `platform` | | as the list says |
| `flags` | array | `rdm`, `independent`, `shared-disk`, `vsan`, `vvol`, `no-disks`, `secure-boot`, `template`, `placeholder`, `fault-tolerant` |
| `wave`, `group`, `order`, `destination`, `datastore`, `network_map`, `window_start`, `window_end`, `owner`, `note`, `new_address`, `new_gateway`, `new_dns` | | the plan columns (below) |
| `problems` | array | plan columns of this row that could not be read |
| `system`, `verdict`, `route`, `why` | | hcimig's reading: the system, its verdict, `agentless` / `agent` / `off` / `skip`, and why |

The plan columns, in a CSV of hcimig's own (in an RVTools sheet they are called `hcimig wave`,
`hcimig group`, and so on; `Owner` alone is taken as it is):

| Column | Meaning |
|---|---|
| `wave` | the wave the machine joins (no `/ ? #`); an apply by an admin makes a wave that does not exist |
| `group`, `order` | the application group and the place in its start order (0 to 9999; as a tier 1 to 20). The machine is put into that group, which is made when missing; a name that is not a group's name, an order above 20, or a group that is cutting over does not refuse the machine: the item's notes and its record say why. A list never takes a machine out of a group |
| `destination` | a configured destination; empty: the mapping rules, the wave's target, the site default or the only destination decide. An SCP pool and tenant are not named here (use a rule or the wave's target) |
| `datastore`, `network_map` | used together with `destination`: the datastore, and `source network=destination network` pairs with `;` between (`*`: every other card) |
| `window_start`, `window_end` | the wave's cutover window when the apply makes the wave: `2027-01-16 22:00` (zone of `X-Hcimig-TZ`, else UTC) or RFC 3339; `16/01/2027` is not read |
| `owner`, `note` | who to ask, and a note; kept with the machine |
| `new_address` | the address of the new VM where it goes into another network, with the length of that network: `198.51.100.20/24`. With several network cards one for each in their order, with `;` between (`198.51.100.20/24;203.0.113.9/28`); an empty place says nothing of that card. `source`: it keeps the source's, and it is not asked about |
| `new_gateway`, `new_dns` | with `new_address`, for the same card: its gateway (empty: as in [POST /api/jobs/{id}/addresses](#post-apijobsidaddresses)), and its DNS servers with a space between (empty: as on the source) |

What a list said about a machine that was added is on the job as `plan`: `list`, `key`, `group`,
`order`, `owner`, `note` (in `GET /api/jobs/{id}`, not in machine rows).

The outcome (`GET /api/plans/{id}/preview` and `POST /api/plans/{id}/apply`):

| Field | Type | Meaning |
|---|---|---|
| `list`, `version`, `connection` | | what was worked out |
| `listed_at` | time | when the connection's VMs were last listed |
| `counts` | object | items per state, every state present |
| `waves` | array | each wave a row to add or move names: `name`, `exists`, `make` (the apply makes it; never for an operator), `machines`, `window_start`, `window_end` (when every row gives the same window), `note` (why no window is set, or that an existing wave's window is not changed from a list) |
| `destinations` | array | what would be added per destination, from the sizes the connection lists: `destination`, `machines`, `cpus`, `memory_mb`, `disk_mb` |
| `total`, `page`, `page_size` | integer | the items after `state` and `q`, and the page |
| `off` | integer | of the machines to add: switched off now |
| `items` | array | below |
| `applied` | boolean | true in the answer of an apply |
| `batch` | string | apply: the batch that adds the machines; left out when none |
| `waves_made` | array | apply: waves made |
| `updated` | integer | apply: machines changed |

An item: `key`, `name`, `state` (`add`, `update`, `same`, `not-planned`, `skip`, `ambiguous`,
`unmatched`, `refused`), `by` (how the VM was found: `uuid`, `bios-uuid`, `id`, `id+name`,
`name+place`, `name`), `ref` (the VM), `vm` (its name there when it differs), `job` (the machine it
already is), `wave`, `destination` and `decided` (what says so: `the list`, a rule, `the target of wave
wave-1`, `the only destination`), `datastore`, `networks`, `addresses` (`add`: the new VM's, as in
[POST /api/jobs/{id}/addresses](#post-apijobsidaddresses)), `group`, `order`, `verdict`, `changes`
(`update`: `wave: none -> wave-1`, `group: ...`, `new_address: none -> 198.51.100.20/24`), `off` (`add`: it is switched off now), `reason` (why it
is not added), `notes` (what an apply does not change, and why). Empty fields are left out.

### Another address on the new VM

A machine that moves into another network needs an address of that network. The
manager says so by itself, once it knows: the new VM has reported in, its card is
in a network that does not hold the source's address, and nobody answers there for
the source's gateway (for the source itself, while it runs, where its gateway is
not known). It is a hint and stops nothing: with no address chosen the new VM
gets the source's, as always.

`addresses` of a job (one entry for each card of the new VM; absent for a machine
that is cut over and got no other address), and of the
[cutover check](#the-cutover-check) (only the cards with something to say):

| Field | Type | Meaning |
|---|---|---|
| `card` | integer | the card of the new VM, from 1 |
| `source`, `source_gateway`, `dhcp` | array, string, boolean | the source's card of that number: its IPv4 addresses, its router, and that it has them from DHCP |
| `network`, `router` | string | the network the new VM's card is in now, with its router; for a subnet of an SCP tenant that subnet and its gateway. Absent until the new VM has reported in |
| `tenant` | boolean | a subnet of an SCP tenant, which gives the card one address |
| `keeps` | string | with `tenant`: the source's address that SCP is asked for while `address` is absent: the first that belongs to the subnet. Absent when none does: SCP then chooses one |
| `gone` | array | the source's IPv4 addresses that the new VM does not get on this card. Absent when it gets all, and while its network is not known |
| `other_network` | boolean | another network than the source's, and nobody has chosen yet |
| `may_ask_dhcp` | boolean | with `other_network`: the source may have its address from DHCP; the new VM then gets another one by itself |
| `address`, `gateway`, `dns` | string, string, array | what the new VM gets instead; absent: as on the source |
| `gateway_card` | integer | the card that has the machine's default gateway, where the source had none on this one. It stays the only one: this card gets no default gateway, and `gateway` is used for its own routes only |
| `chosen` | boolean | a person has decided on this card, for another address or for the source's |
| `outside` | boolean | the new address is not in `network`: the card has to be moved to the right network at the cutover |
| `taken_by` | string | the MAC address of a machine that answers for the new address, or for `taken` |
| `taken` | string | the source's address that stays, where another machine has it on the new VM's network |
| `set` | boolean | after the final copy: it stands in the copied system's settings |
| `not_set` | string | after the final copy: why it does not. The cutover goes on, and the check after it says what to do |
| `older_image` | boolean | the new VM runs a boot image from before this, which cannot set it ([reimage](#post-apijobsidreimage)) |

`new_addrs` of a job is what was chosen (one entry for each card: `address`,
`gateway`, `dns`, `taken_by`); `other_net` the cards the hint is about (`card`,
`addrs`, `network`, `router`, `may_ask_dhcp`), as the manager keeps them.

What is written where in the copied system is in `docs/changes.md`. IPv6 addresses
are left as they are.

### The hand-off record

`handoff` of [GET /api/jobs/{id}?handoff=1](#get-apijobsidhandoff1): what the source platform calls the
machine, where it was, its cards, the new VM and its cards, the disks, and who ordered the cutover.
Made from what the manager recorded; nothing is guessed. Empty fields are left out.

| Field | Type | Meaning |
|---|---|---|
| `job`, `machine`, `state`, `wave` | string | the job |
| `source.name` | string | the source's name |
| `source.platform` | string | `vsphere`, `hyperv`, `nutanix`, `scp`, `hci`, `agent` |
| `source.ref` | string | the platform's own reference (a vCenter's managed object id such as `vm-101`, a Hyper-V or Nutanix VM id, an SCP id); absent for a machine read by an agent inside it |
| `source.server_id`, `source.vm_uuid`, `source.bios_uuid` | string | the platform's own id (a vCenter's instance UUID), VMware's instance UUID, the id the guest sees |
| `source.site`, `source.connection`, `source.datacenter`, `source.cluster`, `source.host`, `source.folder` | string | where it was |
| `source.maker`, `source.model`, `source.serial_number` | string | a physical machine, as its firmware names it; absent for a VM |
| `source.limits` | array | what somebody set for it on VMware or Hyper-V and the new VM does not have (as `limits` of a node's `machine`) |
| `source.asset_number` | string | the asset number in the firmware, or of a VM the one in a custom attribute whose name says so (`Asset number`, `Asset tag`) |
| `source.cards[]` | array | `card` (1 = the first), `name`, `mac`, `network`, `addrs` |
| `source.addrs` | array of string | a machine with several cards that was read from the hcimig image: the addresses set in its own system, whose card is not known. What the image itself held is not listed |
| `source.notes`, `source.attributes`, `source.tags` | string, object, array | what people wrote about the VM on the source platform (notes up to 2000 characters) |
| `source.after` | string | what the cutover does (did) to the source: `keep`, `disconnect`, `shutdown` |
| `source.before_final` | string | `off` or `net-off` when it was shut down or taken off the network before the final copy |
| `new_vm.id`, `new_vm.name`, `new_vm.destination` | string | the new VM |
| `new_vm.platform` | string | `hci`, `scp`, `manual` |
| `new_vm.datastore`, `new_vm.pool`, `new_vm.tenant`, `new_vm.group` | string | where it is |
| `new_vm.cards[]` | array | `card`, `mac` (as the card has it from the cutover on: the source's for a job with `keep_mac`, also while the new VM still copies with one of its own), `network`, `mac_kept` (the card has the MAC of the source's card of the same number), `model` (`virtio`, `e1000`; absent before the cutover), `addrs` with `addrs_from` (`guest`: the new system's first-start report; `platform`: the address SCP gave the card; `adaptation`: the fixed address the adaptation wrote; absent until one said so), `chosen` and `chosen_gateway` (the address a person gave it instead of the source's). Card *n* of the source is card *n* of the new VM |
| `new_vm.other_addrs` | array | addresses the new system reported on something that is not one of its cards (a bond or bridge), or that were set for its first start on a card the record does not name |
| `new_vm.other_addrs_from` | string | who said `other_addrs`: `guest`, `platform`, or `adaptation` (set, and not reported); absent in a record of an earlier release |
| `new_vm.carried` | array | what of the source's notes, attributes and tags was written onto the new VM, in words |
| `disks[]` | array | `name`, `bytes`, `bus` (after the cutover: `virtio`, `ide`), `added_later`; `new_empty`: it is new and empty on the new VM, as chosen, with `shares`, the shared folders that were on it |
| `disks_left_out[]` | array | disks this migration does not copy, as chosen or added to the source later: `name`, `bytes`, `added_later`; `usb`: it is on USB and nobody named it, with `shares`, the shared folders on it |
| `copies[]` | array | other VMs with a copy of this machine: `vm`, `vm_id`, `kind` (`test`: of a test start; `earlier`: a new VM that was deleted to be made again), `destination`, `deleted_at` (since then it is in the platform's recycle bin, until that is emptied; absent: the VM exists), `deleted_by_hand` (it was gone when hcimig was to delete it) |
| `firmware` | string | `bios` or `uefi` |
| `cutover_at` | time | when the new VM was switched to its own disk; absent until then |
| `cutover_by` | string | who ordered the cutover: an account's name, `admin` for the admin token or console password, `<name> (planned)` when it started by itself at a time that person set (for the machine, its wave or its application group), `planned` where that person is not known |

The same record in the CSV of [GET /api/migration-report?format=csv](#get-apimigration-reportformatcsv),
after the report's columns, in this order (several values in one cell joined with `"; "`; a machine
archived without the record has them empty):

| Column | From |
|---|---|
| `job_id`, `wave` | `job`, `wave` |
| `source_site`, `source_connection`, `source_server_id`, `source_ref`, `source_vm_uuid`, `source_bios_uuid`, `source_datacenter`, `source_cluster`, `source_host`, `source_folder` | `source.*` |
| `source_macs`, `source_networks`, `source_ips` | the source's cards |
| `new_macs`, `new_networks`, `new_ips` | the new VM's cards (and `other_addrs`) |
| `new_ips_from` | `guest`, `platform`, `adaptation` |
| `mac_kept` | `yes` (every card), `no` (none), `some` |
| `firmware` | `firmware` |
| `disks` | each `name bytes bus`, and `new-empty` after it for one with `new_empty` |
| `cutover_by`, `source_after`, `source_before_final` | as above |
| `source_notes`, `source_attributes` (`name=value`), `source_tags`, `carried_to_new_vm` | as above |
| `disks_left_out` | each `name bytes`, `name bytes usb` for one with `usb` |

`result` follows them, and at the end of the line stand `source_maker`, `source_model`, `source_serial_number`, `source_asset_number`, `planned_at`, `expected_seconds`, `disk_data_encrypted`, `left_copies`, `source_limits` and `owner`.

### The notification destination object

One destination in `GET /api/notifications`. Its address, secret and password are never returned.

| Field | Type | Meaning |
|---|---|---|
| `id`, `name` | string | |
| `kind` | string | `webhook`, `line` or `email` |
| `off` | boolean | switched off |
| `events` | array | categories it wants: of `problem`, `offline`, `platform`, `cutover-start`, `cutover-done`, `wave-done`. One that was told everything before 2026-12-27 has all but `cutover-start`. (Before capability `notifications.start` an empty list stood for all) |
| `zone` | string | the time zone of whoever saved it last, for the times in messages about planned cutovers; `""`: not known, UTC |
| `fingerprint` | string | pinned SHA-256 of the certificate; `""`: the system's authorities |
| `has_secret` | boolean | a shared secret (webhook), a password (email) or the token (line; without it nothing can be sent) is kept |
| `where` | string | webhook only: scheme, host and the last four characters of the address |
| `address_kept` | boolean | webhook only: the address is kept (false after a restart when sign-ins are not kept) |
| `host`, `port`, `tls`, `user`, `from`, `to` | | email only; `to` also line: the ids |
| `month` | object or null | line only: LINE's own count of the messages of the month, asked for after each message: `used`, `limit` (null: none), `at` |
| `last` | object or null | the last message or test: `at`, `ok`, `kind`, `error` |
| `sent_last_hour` | integer | messages sent in the last hour |
| `held_back` | integer | messages not sent because of the hourly limit and not yet reported to it |
| `created`, `by` | time, string | |

A webhook message (the body POSTed; fields are only ever added):

| Field | Type | Meaning |
|---|---|---|
| `version` | integer | 1 |
| `id` | string | the message's id |
| `kind`, `category` | string | see [When notifications are sent](#when-notifications-are-sent-and-how-retries-work); `test` for a test |
| `time` | time | |
| `manager` | object | `id`, `name` |
| `text` | string | the whole message in one line of plain English (a chat tool that takes `{"text": ...}` shows it as it is) |
| `count` | integer | machines it is about |
| `machine` | object | when `count` is 1 (instead of `machines`): `id`, `name`, and whose it is, each only when it is known: `owner` (from the imported list), `tenant` and `tenant_id` (the SCP tenant it goes to), `app_group` |
| `machines` | array | at most 20 of them, each as `machine` |
| `wave` | string | when all of them are in one wave |
| `app_group` | string | the application group it is about |
| `cause`, `cause_text` | string | the cause, as in `GET /api/machines` |
| `detail` | string | the machine's own line, when there is one machine |
| `counts` | object | `wave.done` only: `machines`, `done`, `problems` |
| `cutover` | object | category `cutover-start` only: `planned_at` (of `cutover.cancelled`: when it was to start); `moved_from`, of `cutover.moved`: the time before; `finish`, about when all are finished, where that is known; `unknown`, how many machines `finish` does not count (left out: none); `until`, of `cutover.waits`: after that they do not start by themselves; `held`, of `cutover.ahead`, `cutover.soon` and `cutover.moved`: how many will not start as things are now, because something is to be decided first; `silent` and `copying`, of `cutover.soon`, and of `cutover.moved` within half an hour of the time: how many start only when their source or their new VM reports in, which it does not now, and how many have a copy that runs beyond their time (`finish` is that of the others) |
| `link` | string | the console page |
| `held_back`, `limit_reached` | integer, boolean | the hourly limit: how many messages before this one were not sent; this is the last one of the hour |
| `test` | boolean | a test |

```json
{"version": 1, "id": "c8c41df59283424b", "kind": "machine.failed", "category": "problem", "time": "2026-12-11T15:20:37Z",
 "manager": {"id": "m-7f3a9c"},
 "text": "2 machines (wave wave-1) need you. Stopped at the step \"Compare and send changed blocks\". Machines: web01_20261211-0900, db01_20261211-0900",
 "count": 2, "machines": [{"id": "jweb01aaaa", "name": "web01_20261211-0900"}, {"id": "jdb01bbbbb", "name": "db01_20261211-0900"}],
 "wave": "wave-1", "cause": "failed:disk.send", "cause_text": "Stopped at the step \"Compare and send changed blocks\"",
 "link": "https://192.0.2.5:8443/#/machines?view=table&group=problem"}
```

An email carries the same text as subject and body, with the link. LINE gets it as a text message, with the link on a
line of its own.

### The hook object

One hook in `GET /api/hooks`. Its address and secret are never returned.

| Field | Type | Meaning |
|---|---|---|
| `where` | string | scheme, host and the last four characters of the address |
| `fingerprint` | string | pinned SHA-256 of the certificate; `""`: the system's authorities |
| `timeout_seconds` | integer | the limit that applies (the default when none was set) |
| `on_silent` | string | gates: `stop` or `go`; `""` for `after-cutover` |
| `has_secret` | boolean | a shared secret is kept |
| `address_kept` | boolean | the address is kept |
| `set`, `by` | time, string | |
| `off` | boolean | "none here": only `off`, `set`, `by` are present |
| `from` | string | in `effective` only: `machine`, `wave`, `global` |

The body a hook gets is described in [What a cutover hook may hold](#what-a-cutover-hook-may-hold).

### The account object

What `GET /api/accounts`, `POST /api/accounts`, `PUT /api/accounts/{name}` and the `account` of
`POST /api/login` answer. The password (its hash) is never in an answer.

| Field | Type | Meaning |
|---|---|---|
| `name` | string | the account's name; it is the `actor` in the audit record and the `account` on what it made (jobs, batches, connections, lists) |
| `role` | string | `admin`: everything, accounts included, `scope` is ignored; `operator`: sees and acts within its scope; `read-only`: sees within its scope, changes nothing |
| `scope.connections` | list of strings | source connections whose VMs it sees and adds. `"*"`: all. Empty or `null`: none |
| `scope.destinations` | list of strings | destinations its machines may go to |
| `scope.tenants` | list of strings | SCP tenants, `"<scp connection>/<tenant id or exact name>"` (letter case included; a name several tenants of that SCP share grants none of them); `"<scp>/admin"` is the no-tenant case, never a tenant called admin, `"<scp>/*"` every tenant of that SCP (`"*/..."` any SCP). A job with an SCP target is decided by its tenant, not its destination |
| `scope.waves` | list of strings | narrows only: a machine in a wave is in scope when the wave is listed (when the account has any). It never grants by itself. An operator acts on the waves listed |
| `scope.add_sources` | bool | it may add its own source connections, which are then in its scope; absent when false |
| `disabled` | bool | it cannot sign in (it is answered like a wrong password) |
| `created` | time | when it was made |
| `created_by` | string | who made it (`admin` for the break-glass account) |
| `second_factor` | bool | it signs in with a code from an app as well; absent when not (capability `accounts.second-factor`) |
| `sessions` | int | only in `GET /api/accounts`: sign-ins open now; absent when none (capability `accounts.sessions`) |

The scope rule, the same for seeing and for acting: a machine is in an account's scope only when
**both** its source side (its connection is listed or was added by the account; an agent source when
the account made its job, or enrolled it with its own install code) **and** its destination side (the
destination, or for an SCP target the tenant) are in it; a machine without a destination yet is decided
by its source side alone; and a listed wave only narrows. A machine outside the scope answers `404`, as
if it did not exist; a call the role may not make answers `403`
`your account operator1 (operator) may not GET /api/audit`.

What a non-admin account may call (everything else is `403`):

| Calls | read-only | operator |
|---|---|---|
| `GET /api/me`, `GET /api/capabilities`, `GET /api/events`, `POST /api/logout`, `POST /api/me/password`, `POST /api/me/second-factor` | yes | yes |
| `GET /api/machines`, `/api/summary`, `/api/waves`, `/api/connections`, `/api/plans`, `/api/app-groups[/…]`, `/api/jobs/batch[/…]` (filtered to its scope) | yes | yes |
| `GET /api/waves/{wave in scope}`, `GET /api/jobs/{id in scope}[/…]`, `GET /api/connections/{name in scope}` and its `/vms`, `/tree` | yes | yes |
| `GET /api/state?jobs=0` (the shell, held to its scope), `GET /api/migration-report` and `/open` (its machines) | yes | yes |
| `POST /api/migration-report/marks` (its machines) | | yes |
| `GET /api/enroll` (an install code for its own sources), `GET /api/nodes?free=1`, `GET /api/nodes/{id in scope}` | | yes |
| `POST /api/jobs`, `POST /api/jobs/batch[/…]`, `POST /api/machines/act`, `GET /api/machines/act/{id}`, `POST /api/mappings/resolve`, `POST /api/mappings/networks` (the handler checks the scope of what is named) | | yes |
| `/api/plans[/…]`, `/api/app-groups[/…]` changes | | yes |
| job actions `POST /api/jobs/{id in scope}/…` except `takeover`; `POST /api/waves/{wave in scope}/{action}` | | yes |
| `POST /api/connections` | | with `add_sources` |

### The manager object

What `GET /api/manager` and `POST /api/manager` answer.

| Field | Type | Meaning |
|---|---|---|
| `id` | string | the manager's id: 8 lowercase hex digits, made at its first start and kept in its state (so also in a backup) |
| `name` | string | the display name that was set (`""` when none) |
| `display_name` | string | `name`, or the manager machine's host name when none is set |
| `version` | string | the release |
| `images` | list | boot images this manager uploaded: `name`, `datastore`, `destination`, `at`, `current` (new VMs boot from it now, a destination uses it, or an unfinished job's new VM boots from it), `removable` (an older one nothing uses) |
| `image_delete` | string | always `not supported by the HCI driver: removable images are listed, not deleted`: delete removable images in HCI by hand |
| `new_vm_key` | object | the key new VMs report in with: `gen` (generation), `created`, `renews` (when it renews by itself), `why`. Never the key. Capability `manager.new-vm-key`; `POST /api/enroll/renew` makes the next generation |
| `unreadable` | list of strings | only when not empty: records the last start could not read from the data disk (`"job web01_20261211-0900 (jweb01aaaa)"`, `"node …"`); the manager runs with the rest |
| `unreadable_note` | string | with `unreadable`: one sentence to show admins |

## Behaviour worth knowing

The rules behind the answers a caller meets.

- [Why a cutover is refused](#why-a-cutover-is-refused)
- [Trust in a source's record of what changed](#trust-in-a-sources-record-of-what-changed)
- [How a destination is chosen when none is given](#how-a-destination-is-chosen-when-none-is-given)
- [A job's target after creation](#a-jobs-target-after-creation)
- [Machines with a role: domain controllers and database servers](#machines-with-a-role-domain-controllers-and-database-servers)
- [Unreadable source ranges](#unreadable-source-ranges)
- [What a verify compares](#what-a-verify-compares)
- [Software RAID as plain disks](#software-raid-as-plain-disks)
- [New and empty disks](#new-and-empty-disks)
- [A job's token](#a-jobs-token)
- [The check after a cutover and going back](#the-check-after-a-cutover-and-going-back)
- [Following progress at scale](#following-progress-at-scale)
- [Groups and problem causes of a machine](#groups-and-problem-causes-of-a-machine)
- [How mapping rules place a machine](#how-mapping-rules-place-a-machine)
- [Where each machine comes from (origin)](#where-each-machine-comes-from-origin)
- [Platform certificates are pinned on first use](#platform-certificates-are-pinned-on-first-use)
- [Collector updates and running copies](#collector-updates-and-running-copies)
- [A pass whose reader is gone](#a-pass-whose-reader-is-gone)
- [Install codes and the new VMs' key](#install-codes-and-the-new-vms-key)
- [The SCP route](#the-scp-route)
- [The hold of a wave](#the-hold-of-a-wave)
- [How an application group cuts over](#how-an-application-group-cuts-over)
- [What a plan matches and never guesses](#what-a-plan-matches-and-never-guesses)
- [When notifications are sent and how retries work](#when-notifications-are-sent-and-how-retries-work)
- [What a cutover hook may hold](#what-a-cutover-hook-may-hold)
- [Several managers on the same platforms](#several-managers-on-the-same-platforms)
- [Sign-in, sessions and lock-out](#sign-in-sessions-and-lock-out)
- [Time zone of job names](#time-zone-of-job-names)

### Why a cutover is refused

A refused cutover changes nothing: the job, its planned time, the new VM
and the source stay as they were. [POST /api/jobs/{id}/cutover](#post-apijobsidcutover)
is refused when:

- the job is not `ready`, `synced` or `failed`: a copy runs, the cutover
  runs or is over, or the machine has no new VM yet;
- the copy before a cutover already runs (the final copy follows by
  itself);
- the machine is in the running cutover of its application group;
- the manager is asking the platform for this job (`busy`);
- the cutover hook before the cutover does not agree;
- the machine is a domain controller whose source would run on the
  network past the final copy, and no person gave their word
  ([accept-role](#post-apijobsidaccept-role));
- the last copy of a Windows machine read volumes without a shadow copy,
  the end of the final copy cannot bring them to one moment, and no person
  gave their word ([accept-live](#post-apijobsidaccept-live));
- the machine uses disks that no copy has, and no person gave their word
  ([accept-stay-behind](#post-apijobsidaccept-stay-behind));
- a running Linux machine's writes are not recorded, they are not to be
  paused for the final copy, and no person gave their word (the same);
- SCP would not take the new VM (tenant, group, networks, quota);
- the copy cannot start: two machines claim the new VM, no new VM is
  bound or it does not report, the source's reader does not report.

[GET /api/jobs/{id}/cutover-check](#get-apijobsidcutover-check) says most
of this before you ask (`can`, `not_now`, `role_hold`, `live_hold`,
`moment_hold`, `stay_hold`, `scp`).
Once started, a final copy can still stop the cutover: when it meets
source ranges it cannot read ([Unreadable source ranges](#unreadable-source-ranges)),
when the compare before it finds the source's record wrong, or when the
source must be shut down or taken off the network and that is not
confirmed (the job is then `failed` with a `source_hold`). One that waits
for its source to shut down does not begin after the time the cutover had
(`source_shutting.until`; the job is then `failed` with `failed_step`
`power.source-wait`, and the source is started again when it is off). A planned
cutover that cannot start within an hour of its time is not started
(`plan_missed`). [cutover-at](#post-apijobsidcutover-at) refuses a time
when a cutover then would be refused for a role or for volumes read live;
when that comes up later, or source ranges could not be read, the job's
`plan_held` says so at once and the planned cutover does not start.

### Trust in a source's record of what changed

Copies after the first read only what the source's record says was
written (VMware changed-block tracking, Hyper-V RCT, Nutanix changed
regions, the write counters of the boot image, …). How far that record is
trusted is a mode per kind of source:

| Mode | What copies do | Before a cutover |
|---|---|---|
| `off` | compare everything | nothing more |
| `checked` | use the record, and compare a random sample outside it (0.1 % of the disk's blocks, 256 to 8192, at most about a minute of reading) | a compare-everything copy while the source keeps running, unless one ended less than 3 hours ago or the final copy reads everything anyway |
| `trusted` | use the record (fixed check blocks only) | nothing more |

A record proven on real systems is `trusted` by default, any other
`checked`, but `off` for a running Linux with a kernel before 3.10
(`linux-old`). There `off` also means that the agent records nothing, so
a cutover while the machine runs asks a person first (`moment_hold` in
[the cutover check](#the-cutover-check)). The mode is set per kind in Settings (`change_record` in
[`GET /api/options`](#get-apioptions)) and per machine with the action
[change-record](#post-apijobsidchange-record) or `params.change_record`.
Only an admin may set `trusted`. The cutover check's `record` says which
rule applies and where it comes from (`job`, `settings`, `default`). For a
planned cutover with `checked`, the compare starts by itself so that it
ends 15 minutes before the planned time of the machine or of its
application group (`forecast.compare_at`). When a
sample or a compare finds a block the record did not report, the copy
repairs it, the job gets `record_wrong`, and every later copy of the job
compares everything; if it was the compare before a cutover, the final
copy is not started.

### How a destination is chosen when none is given

[POST /api/jobs](#post-apijobs) decides where a machine goes in this
order: the request's `target`, then its `destination`, then the first
mapping rule that matches the source, then the wave's target, then the
site defaults of the mapping rules, then:

- exactly one destination (not `manual`): that one;
- none: `manual` (a VM a person makes by hand);
- several: refused, `there are 2 destinations (hci-a, hci-b): say which one this machine goes to`
  (with rules present: `no rule matches and there are 2 destinations …`).

A destination the manager set up by itself counts only while no person
has set one up. `manual` is otherwise used only when it is asked for by
name. The job's `target.rule` says what placed it.

### A job's target after creation

[PUT /api/jobs/{id}/target](#put-apijobsidtarget) changes where a machine
goes until its cutover starts, with the checks of creation. While no new VM
exists anything may change. Once it exists its destination, datastore and
(outside SCP) networks stay, because hcimig does not move a VM; only what
the hand-over to SCP does may change. To put it elsewhere anyway, `remake=1`
deletes the new VM hcimig made and makes it again with the new target: the
copies so far are lost. A machine placed by a rule can be placed again by
the rules as they are now with `POST /api/machines/act` action
`apply-rules`, until its new VM is made. The job's `made` keeps what the
VM was made with, whatever changes later.

### Machines with a role: domain controllers and database servers

hcimig reads what a machine is used for where that decides how it may be
migrated: a domain controller, SQL Server, Exchange, a failover cluster
node, PostgreSQL, MySQL, Oracle, MongoDB, another database that recovers by
itself (`database`; `name` says which, e.g. `Firebird`), a Windows that shares
folders (`file-server`, by an agent only), and a machine that replicates with
others (`dfs-replication`, `etcd`, `drbd`: it mirrors disks to another one). An agent or the boot image says
it of the running or powered-off source; for a VM read through its
platform the new VM's boot image looks at the copied disks after a copy.
The job keeps it in `guest_roles` (`from`: `source`, `source-disks`,
`copied-disks`), and the cutover check lists it in `roles` with what it
means for a cutover now. The copied disks of every Windows are looked at,
also with an agent, for what may keep it from its next start (a disk filter
whose driver is gone, a nearly full system volume, hibernation), and those of
a Linux for whether its programs run on the CPU model of the new VM (with an
agent only when that model is below x86-64-v3): lines of the check before
starting, noted in `look_said`; `looked_at` is the time of the last look.

- **A domain controller** whose source keeps running on the network until
  after the final copy is refused for a cutover, a planned cutover and a
  final copy (`role_hold.holds`, with `why` and the ways to go on), because
  the new VM would start with a directory the others have moved past.
  Choosing `shutdown` or `disconnect` for a source that hcimig takes off
  before the final copy (`role_hold.safe_after`) removes the hold; so does,
  with the agent in Windows, stopping its directory service for the final copy
  (`role_hold.safe_stop`) together with `shutdown` or `disconnect`; so does a
  person's word ([accept-role](#post-apijobsidaccept-role)). A test start
  of a domain controller needs `arg=isolated`.
- **A database server** is not refused. Its `roles[].stop` names the
  services or units to stop for a clean final copy (`params.stop_services`
  on a machine with the agent), and `pause_hold` is on by default for it.
  `roles[].state` is `stopped` where the source's agent saw that it does not
  run. `roles[].old_tables` counts the MyISAM tables of a MySQL or MariaDB
  that were written lately: they do not recover by themselves, only a clean
  stop closes them.
- **A file server** is not refused. What users save in its shared folders after
  the final copy is lost, unless the source goes off at the cutover or the
  service in `stop` is stopped for the final copy.
- **A machine that replicates with others** (`roles[].partners` says what shows
  it) is not refused either. What the others get from the source after the final
  copy, the new VM does not have: stop the service named in `stop` for the final
  copy, or have the source off or off the network first. `roles[].link` says
  where it is another matter: `follows` (a standby: it catches up by itself),
  `node` (one of several that settle by themselves which one is in charge: it takes what it lacks from the others),
  `both` (it sends its changes and takes those of another server),
  `subscribes` (what the source takes after the final copy never comes again).
- **A licence service** (`licence`; `name`: which one or which ones) is not refused. For a FlexNet server
  `roles[].hosts` in `guest_roles` says what its licence is bound to, as its licence file has it: `kind` `mac`
  (with `value`, the address), `vm` (a virtual machine: by its hardware id, with `value`, or because it is one of another platform),
  `physical` (a physical machine), `key` (one that is plugged in), `stays` (something that the new VM has as well) or
  `other`. A Windows that activates others is one with the name `KMS` and the `kind` `activation`: its own activation is
  bound to the old hardware.

### Servers that stand in for each other

`stand_ins` says which other servers take over while a source is off ([after-migration.md](after-migration.md), 13.11):
on a source's `machine` (by its agent), on a node of a source that is read through its platform as `seen_stand_ins`
(from its copied disks), and on a job, where it follows the source until the cutover starts.

| Field | Meaning |
|---|---|
| `kind` | `cluster` (cluster software settles which one is in charge), `address` (an address goes from one server to the other), `balance` (Network Load Balancing of Windows: all of them serve one address at a time), `domain` (a domain controller) |
| `name` | the name of the cluster or the domain, or what tells this shared address from others (the router id of keepalived) |
| `with` | the other servers, by name or address, as the source knows them |
| `addrs` | the addresses that they share |
| `disks` | they share disks as well, which are not copied |

In the [cutover check](#the-cutover-check) this is one entry of `roles`, of kind `stand-in-cluster`, `stand-in-address` or
`stand-in-balance`, with a `note` for a person. `with` holds the names under which this manager knows them, `addrs` the
shared addresses that the source has now, `shared_disks` is `disks`. There is no such entry for a source that has none of
its shared addresses now, except for a cluster. A database or `drbd` that another server has as well has `with` in its own
entry, and `takes_over` when nothing settles which of the two is in charge: a take-over by itself has to be switched off
before the cutover. The other entries are then left out. A `domain` has no entry: `domain-controller` is one.

**Taking turns.** Machines that stand in for each other are not off for their cutovers at the same time
([operations.md](operations.md), 6.2). A cutover that is due while the other one is away waits and starts by itself:

- The other one is away while it is cut over and until it is checked, while its `check` has the state `look` (where its
  system is up, not for a row that [holds no wave](#the-hold-of-a-wave)), while its cutover waits for a person, and while
  it is started from the boot image. A planned cutover also waits for one whose cutover failed or was taken back.
- The job has `cutover_waits` (why) and `cutover_waits_for` (`job`, `name`). It waits for 3 hours, or to the end of the
  wave's window when that is later; then the plan is dropped (`plan_missed`).
- Of two that are due at the same time, the one that does not do the work now goes first, where that is known.
- An application group is cut over in parts. `later` of the [group cutover](#the-group-cutover-object) names the
  machines of the next part. When this part is done the group has a `cutover_plan` with `plan_by`, and the next part
  starts when the machines of this one are checked.
- `domain` and `balance`: up to half of the machines may be away together, and never both of two.
- The [setting](#post-apijobsidsettings) `pair_wait` of either machine, or `at_once` for a group, switches it off.

When both new VMs run, the platform is asked for their nodes. Both on one node: the job that was cut over later has
`same_node` (`job`, `name`, `node`, `at`), and the report an open point `role.node`.

### Scheduled jobs

What a system starts by itself at certain times: the scheduled tasks of a Windows, the timers of systemd, cron.
Only what somebody set up on this machine, not what belongs to the system or came with a package
([operations.md](operations.md), section 6, "Jobs that are due then"). It is in `scheduled` of a source's `machine`
(by its agent, or as the look at its copied disks says it: `seen_scheduled` on the node). Absent: nobody can say.

| Field | Meaning |
|---|---|
| `zone` | the clock that they go by: its name (`Asia/Bangkok`), or how far it is from UTC now (`+07:00`) |
| `jobs` | at most 60, each with `name` (of a line of cron the name of the program; never the rest of its command), `times`, `took_s` (about how many seconds it took when it ran last), `catches_up` (`true`: when its time was missed, it starts later by itself) and `elsewhere` (`true`: a program that keeps the times of its jobs to itself, such as SQL Server Agent) |
| `jobs[].times` | each with `at` (minutes after midnight; from 1440 on they are of the next day) or `often` (more than 48 starts a day), and, where it is not every day: `days` (`mon` to `sun`), `nth` (only the first, second, … of them in a month, `-1` the last), `dates` (days of the month, `-1` the last), `either` (one of `days` and `dates` is enough), `months`, `years`, `every_days` and `every_weeks` (counted from `from`), `from`, `until`, `zone` (another clock than the machine's) |

What a cutover cuts into is in `due` of the [cutover check](#the-cutover-check) (a cutover now) and of
[GET /api/jobs/{id}/cutover-time](#get-apijobsidcutover-time) (one at that time, also of a wave and of a group):

| Field | Meaning |
|---|---|
| `due.jobs` | at most 3, by their time: `name`, `at` (when it starts, or started), `took_s` and, of several machines, `machine`. A job counts from twice the expected length of the cutover before its start (at least 30 minutes) until it is through (an hour, where its last length is not known) |
| `due.more` | so many besides these |
| `own_times` | `programs` that start jobs at times that hcimig does not see, and of several machines `machines` (`names`, at most 3, and `n`, how many there are) |
| `scheduled` | only in the cutover check: the `names` of all jobs of the source, at most 3, and `n`, how many there are |

A job that starts again within three hours is not in `due`. Of a source that is off, or was started from the boot
image, there is none.

### When several cutovers are finished

`finish` of [GET /api/waves/{wave}](#get-apiwaveswave) and [GET /api/app-groups/{group}](#get-apiapp-groupsgroup): when
the cutovers that are planned or run are finished, with the systems of the new VMs up. In `cutover-time` of a wave and
of a group: when they are if all that have not begun are planned for `at`. Capability `cutover-finish`. Absent: none
is planned or runs, or of none it can be said.

| Field | Meaning |
|---|---|
| `at` | when the last of them is finished, to five minutes |
| `seconds` | until then, from the time for which the first one is planned, or from now |
| `begun` | `true`: at least one of them has begun |
| `window_end`, `wave` | the end of the window in which they begin, and the wave whose window that is; of several the one that ends first. Absent: they begin in none |
| `late_s` | so many seconds after `window_end`; absent: in time. No cutover is held back or stopped for it |
| `begin_by` | with `late_s`: begun by then they are finished in time. Absent: at no time in the window, they have begun, or they begin at different times |
| `longest` | with `late_s`: the machines that take longest, each with `name` and `seconds`, at most 3 and none that takes less than half as long as the first |
| `unknown` | the machines that are not counted: `names`, at most 3, and `n`, how many there are. A machine that was copied only once, one whose cutover waits for a person, and the group that one of these is in |

It is a forecast. The last copy takes as long as the copies that ran say. Copies that begin at one time and read from
one host, or write to one datastore or site, share it: more of them than it takes at once make each other longer. For a
source that is shut down it adds a minute, and for a new VM whose system nobody knows two (of a group: its
`tier_wait_seconds`), once for each tier.

### What does not come along: devices, cards and licences

What hangs on a source is not on its disks ([after-migration.md](after-migration.md), 13.6 and 13.9). A job says
what was found, and follows its source until the cutover starts; from then on the list stands as it is.

| Field of a job | Meaning |
|---|---|
| `attached` | array of `kind`, `name`, `on` (what a port belongs to, or the port of a printer) and `by` (the program that has it open). `kind`: `licence-key`, `usb` (another device that is worked with), `port` (serial or parallel), `card`, `tape`, `printer` (others print on it through this machine), `ups`, `program` (PCs start it from a shared folder of this machine; `on` is its maker and the share. It comes along, its registration may not), `card-choice` (a program on a Windows that is set to one of its network cards; `on` is the connection. The copied disks tell it; it is in no `see_to` and in no row, because there is something to do for it on the new VM only), `file-encryption` (a driver on a Windows Server that can encrypt files; `on` is its service; in no `see_to` either) and `program-control` (a driver that lets programs do only what they may; nothing is said of it before the cutover, and the check after it names it when the first start was not heard of) |
| `see_to` | one line for a person: what of these does not come along, each kind with what it is in front of its names, and the licences that do not simply go on, by their service or program (`licence (FlexNet)`); between them `; `. Without a UPS. A Windows that activates others is not among them: what it needs is for after the cutover. Absent when there is nothing to see to, and from the start of the cutover on |
| `keep_mac_for` | the new VM needs the MAC addresses of the source: `why` `licence` (of the FlexNet server `what`, bound to the address `mac` of the card `card`) or `system` (one that hcimig does not adapt, often a router; when its settings were seen to name a card: `what`, the file, `card` and `mac`) or `dhcp` (others use the machine, and the card `card` with the address `mac` has its IPv4 address `what` from DHCP: the new VM may get another one); `on` (it gets them, as set up now); `by` where that is chosen: `settings` ([settings](#post-apijobsidsettings) `keep_mac`) or `platform` (a VM that a person made, or a source on HCI). Absent when nothing asks for it, and from the start of the cutover on |
| `keep_uuid_for` | the new VM needs the hardware id of the source: a licence of the server `what` is bound to it. `on`: it gets it, as set up now. `by`, where that is chosen: `settings` ([settings](#post-apijobsidsettings) `keep_uuid`), `late` (the new VM exists, and SCP gives an id only to a VM that it is making) or `platform` (a VM that a person makes). Absent when no such licence is known |
| `gets_uuid` | the new VM gets the hardware id of the source, or has it: `shown` (the id, as the system on the source shows it), `has` (it has it now), `needs_off` (true: as set up now, the source is not shut down at the cutover. It has to be: on HCI the new VM keeps its own id otherwise, and through SCP two running machines would have one). Absent unless `keep_uuid` is set and can be done |
| `named_mac` | the `mac` and the `file` behind that |

```json
"attached": [{"kind": "licence-key", "name": "Sentinel HL (SafeNet)"},
             {"kind": "port", "name": "ttyUSB0", "on": "USB-Serial Controller", "by": "scaled"}],
"see_to": "USB licence key Sentinel HL (SafeNet); serial or parallel port ttyUSB0 (USB-Serial Controller, scaled)",
"keep_mac_for": {"why": "licence", "what": "FlexNet", "card": "eth0", "mac": "00:50:56:aa:10:01",
                 "on": false, "by": "settings"}
```

No cutover is refused for any of it. After the cutover each is an open point of the report
([GET /api/migration-report/open](#get-apimigration-reportopen)), until a person marks it as done.

### Unreadable source ranges

A copy that cannot read part of the source sends zeros there and leaves
no record for the next copy (which reads everything again). The job's
`unreadable` (`bytes`, `at`, `final`, `detail`, `accepted`, `accepted_at`)
is set by any copy that met such ranges and cleared by a later ordinary
copy that read everything. A final copy that meets them refuses the
cutover before the system is adapted: nothing is switched, the source
keeps running, the pass fails at step `source.unreadable`, and it is not
tried again by itself. [accept-unreadable](#post-apijobsidaccept-unreadable)
with `yes` lets the next final copy go on with zeros there. The cutover
check carries the same `unreadable`.

### What a verify compares

[verify](#post-apijobsidverify) re-reads the new VM's disks and compares
every block with the source; differences are repaired. Areas the source
platform calls unused are zeros on its word: every copy reads a sample of
them all the same (the first 16 blocks, then one in 64), a
compare-everything copy one in 8, and one sampled block holding data
stops trusting that list for the machine. Free space of a Windows agent's
NTFS volumes, and its page and hibernation files, are not read in any
copy: they are zeros on the new VM (`fs_free`, `fs_files` of a pass). So is
the free space of a running Linux machine's file systems and its swap
(`fs_free`), where its agent can ask the kernel for it, and the free space
of the NTFS volumes of a VM that is off, or of a machine started from the
boot image, where Windows has closed them. The
verify's line in the job's log says what was compared, what was repaired,
and what was taken as zeros. In the [trail](#get-apijobsidtrail): step
`source.vss` has one line per volume and the fields `volumes`,
`fs_free_not_read` and `fs_files_not_read` (bytes); step `disk.send` has
`fs_free_blocks`, `fs_free_bytes`, `fs_files_blocks`, `fs_files_bytes`.
When blocks differ outside what the record reported, a Windows agent
names the files that hold them (`owners`, at most 8 paths; Windows 7 /
Server 2008 R2 and later), in the `disk.send` warning and in
`source.record-wrong`.

### Software RAID as plain disks

A source whose reader can turn a software RAID set (Linux md) into one
plain disk with the same data offers it in its `machine.plain` (`disks`,
`usb_disks`, `changes`, `dropped`, `kept`). By default ([POST /api/jobs](#post-apijobs)
without `raid_as_is`) the job does so: `plain_disks: true`, with
`plain_changes` and `plain_dropped`, and `disks`, when given, names disks
of `plain.disks` and `plain.usb_disks`. With `raid_as_is: true`, or `params.adapt=off`, the
sets are copied as they are. The choice is fixed at set-up: to change it,
delete the machine and set it up again. The job keeps each set's own id
(`plain_ids`) and the reader follows the set by it when the system
numbers its sets anew after a restart. Capability `jobs.plain-disks`.

### New and empty disks

A disk whose content need not move (recordings, backups) can be new and
empty on the new VM: `empty_disks` in [POST /api/jobs](#post-apijobs), or
later in the action settings. No copy reads it. At
every adaptation, for a test start and for the cutover, the new VM's boot
image makes it: the partition table as it was on the source, and new file
systems with the letters, UUIDs, labels and features of the old ones.
Capability `jobs.empty-disks`; the reader of the source and the new VM's
boot image have to know it too (`empty-disks` in the node's `knows`).

An agent in the running system says of each disk what lies on it (`holds`)
and why it cannot be new and empty (`not_empty`). `why` is one of:

| `why` | The disk is refused because |
|---|---|
| `start` | the machine starts from it |
| `system` | a part of the system lies on it (`on`) |
| `paging` | the page file or a swap file lies on it |
| `programs` | a service or an installed program lies on it (`who`) |
| `data` | data of a database lies on it (`who`) |
| `homes` | the folders of accounts lie on it |
| `joined` | it is one part of something larger: LVM, RAID, a dynamic disk (`who`) |
| `encrypted` | it is encrypted (`who`) |
| `kind` | its file system cannot be made again (`who`), or it is not known what is on it |
| `old` | the program that reads the machine is too old to say it |

ext2, ext3, ext4, XFS, NTFS and a swap area can be made again. For a machine
read through its platform nobody looks inside before the copy: the boot
image of the new VM looks at the copied system after the first good copy,
and once more at the adaptation. What it finds is in `empty_needed`, and the
cutover is held (`empty_hold`, or `source_hold.starts` `empty` when only the
adaptation found it) until these disks are copied.

### A job's token

Each job has a token that only its own nodes (the source and the new VM)
use; they get it in their commands. It is never in an answer:
[GET /api/jobs/{id}](#get-apijobsid), `/api/state`, `/api/machines` and the
diagnostics bundle leave it out. It is in the manager's state and
therefore in a backup ([`GET /api/backup`](#get-apibackup)), because a
restored manager needs it for the nodes bound to its jobs: keep a backup
like a password.

### The check after a cutover and going back

A cutover is `done` when the platform took the order to start the new VM.
Whether the new system came up is the job's `check` (capability
`after-check`): `state` is `checked`, `pending` (nothing has said yet that
the system is up), `look` (a person should look) or `off` (the new VM was
left off because its source was switched off: `left_off`; there is nothing
to check until it is started), with `why`, `since`,
`at`, `told`, `looks`, `closed`, and `rows`, one per statement: `started`,
`up`, `answers` (the manager looks whether the new VM answers where the
source did: at its main address or, when nothing answered there, at the one
from which its agent talks to the manager; compared with `answer_before`, the
look before the cutover: `addr`, `port`, `how`, `at` and `open`, every port that accepted,
each `port` and, where it is known, `by`, the program that held it, `alone`: none of the servers that stand in for
the source had it open then, and `at`: the one of them that has it open since the cutover, which counts as back; and with
`answer_between`, the same look right before the new VM was started: who
answered then is not the new VM and is not looked at again; `any`: a port that
nothing uses accepted too; `refused`: one or more refused),
`websites` (each web site of the source answers as before; in `web_look` of the job: `host`, the address at
which the source was asked, `over`: they are asked for no more, and `sites`, each with `name` (absent: the site
that answers at the address alone), `port`, `tls`, `addr` (the one address it is bound to), `was`, what it answered
before the cutover: `status` and, when it leads elsewhere, `to`; `now`, the last answer of the new VM (without
`status`: none), `back`: it answered as before, and `say`: what is to be said of it, `reg.example.org (error 500)`.
Those on a port that another server has open since the cutover (`at` above) are not counted; with none left there is
no such row),
`serves` (the UDP ports the source had open are open again on the new VM; in `serves_udp`
of the job: `before`, each with `alone` as above, `answered`: those a question of the manager's got an answer from before
the cutover, `back`. One that is `alone` and not open again is `unknown`, not `look`: another server may have it.
What the source has open now is `listens_udp` of its `machine`: `[]`: none, `null`: its reader does not say),
`users` (the machines that used the source have connected to the new VM; in `users` of the job `of`, `back`
and `over`; who has not: [GET /api/jobs/{id}/used-by](#get-apijobsidused-by). It is `look` only when a whole
network is missing whose machines are at work),
`calls` (the new VM reaches the machines that the source connected to; in `calls` of the job `of`, `back`, `over`
and `moves`: another server may do the work now, and whom the new VM has not connected to is not named;
each of them: [GET /api/jobs/{id}/calls](#get-apijobsidcalls). It is `look` when the new VM still
connects to an address of before a cutover, does not reach the internet, has no connection to any machine of a
network, or gets no answer from one that always answered the source),
`old-works` (only while it is so: a source that was left running with its agent goes on fetching from others
what the new VM should fetch; `look`, until it stops or is off),
`clock` (the new system's clock shows the right time, as its reports say; `unknown` in the ten minutes that a time
service has to set it, then `look`), `own-services` (the services that ran on the source run on the new VM, as it says
itself; `unknown` in its first ten minutes, then `look` where one failed), `kernels` (only as `look`: a kernel that the
new system does not start by itself has no ramdisk for the new VM), `added-disk` (only as `look`: the source got a disk
after the set-up, and no copy has it). A `look` of `users`, `calls`, `old-works`, `clock`, `own-services`, `kernels` or
`added-disk` keeps neither the job's wave nor its group, nor a machine that stands in for it,
`cards` (`net` beside `rows`: what a migrated Windows said itself about the
settings of its network cards, the last line of its log), `disks` (the drives of the source are on the new VM, as it
says itself; `unknown` in the first five minutes, then `look` where one is missing; before its first word, what the
cutover did about them), and where they apply `addr`, `source-off`, `services-stay`,
`hook.after-cutover`, `live`, `from-copy`, `moment`, `report`. A row's `state` is `checked`
(something looked and it was right), `done` (hcimig did it, nothing
looked), `look` or `unknown`; `text` says what it rests on. `waits` is a
sentence while ports that accepted before the cutover are still looked for:
the state is `pending` then, although the system is up; `waits_udp` is the same for the UDP
ports, and for at most 3 minutes after the system is up while nothing is known of them yet; `waits_web` the same
for its web sites, `waits_drives` for a drive of the source that is not there yet. The same for a new
VM that has the source's address and whose card is known to be on another
network, until something reaches it: `heard_at` says when a report of the
new system itself arrived. When nothing does for 10 minutes the state is
`look`. `person` is a person's word that the machine is in order
([mark-checked](#post-apijobsidmark-checked)), or, with `left`, only that its new VM was started: `left` names the
statements of the migration report that stay open; `settled` are findings a person
marked as done one by one in the migration report (`key`: the row's, `by`,
`at`, `note`), which count no longer until something else is found there;
`by_word`: the machine was cut over by a version without this check, and only
a person's word is in it. A new VM still `pending` a day later is not given
up: the manager asks its platform once a day whether the tools in it run, and
that closes the check. A new VM that was found off (`look` in the row `started`)
is asked about every 5 minutes for a day (less often while many questions wait
for its platform); when it runs, or its system reports,
the row is `checked` and what did not answer meanwhile is asked again. `params.answer_look`
`off` switches the look at the address, and the question for its web sites, off for one machine.

hcimig never undoes a cutover by itself. A person may:
[go-back](#post-apijobsidgo-back) with the machine's name powers the new
VM off through its platform (it is not deleted; what was written on it
stays there), then brings the source back the way hcimig took it off (a VM
its reader shut down is started, cards it disconnected are connected
again). What hcimig cannot do for the source is said in `back.source`,
with `back.by_hand` true. The job becomes `failed` (`failed_step`
`cutover.go-back`), its `check` is removed (`back.check` and `back.why`
keep what it said), its last pass is `given_up`, a planned cutover is
dropped, and
[boot](#post-apijobsidboot) is refused. To cut over again: restart the new
VM from the hcimig image ([reimage](#post-apijobsidreimage)), copy, cut
over; the next copy compares everything and sends only what differs. It
overwrites what was written on the new VM since the cutover.

### Following progress at scale

Thousands of machines are the normal case. What each call costs, as the code builds it:

| Call | What it costs | Use it for |
|---|---|---|
| [GET /api/events](#get-apievents) | one open connection; a few bytes per change, a heartbeat every 15 s | knowing *when* to read again |
| [GET /api/summary](#get-apisummary) | a pass over the kept machine rows; a few KB whatever the number of machines | counts, problems by cause |
| [GET /api/machines](#get-apimachines) | a pass over the kept rows (filter, count, sort), then one page; `facets=0` skips the counting | lists, one page at a time (`page_size` up to 1000) |
| [GET /api/jobs/{id}](#get-apijobsid) | one job, whole | one machine's page |
| [GET /api/state?slim=1&ids=…](#get-apistateidsids) | the named jobs without their history, their own nodes, plus the shell | a few named jobs |
| [GET /api/state?jobs=0](#get-apistatejobs0) | connections, destinations, options; does not grow with machines | the shell of a page, once and on change |
| [GET /api/jobs/batch/{id}?since=…](#get-apijobsbatchidsincecursor) | the counts and only the items changed | following a batch |
| [GET /api/machines/act/{id}?since=…](#get-apimachinesactidsincecursor) | the counts and only what was added | following an operation |
| [GET /api/state](#get-apistate), [GET /api/state?slim=1](#get-apistateslim1) | every job (whole, or without history) and every node, encoded under the manager's lock | not for polling |

How to follow without load:

- Keep [GET /api/events](#get-apievents) open and read again only on `changed`. The manager checks a
  fingerprint of the state once a second and at once after a change through the API, so `changed`
  comes at most about once a second. A copy in progress changes the state often (progress, log
  lines); a quiet fleet does not (the polls of online nodes are no change). Without the stream,
  poll the summary or one list page every 5 to 10 seconds: the rows are built again at most once a
  second (at once after a change through the API) and at least every 5 seconds, so polling faster
  returns the same `built_at`.
- `built_at` in the list and the summary says which build of the rows an answer comes from: an
  unchanged `built_at` means nothing new.
- Never poll the full state: it carries every job's log and passes and every node, and the manager
  holds its lock while encoding it. `slim=1` drops the history but still lists every job.
- Ask for what you show: one page, the filter of what you watch (`group=problem`, `wave=wave-1`),
  `facets=0` when you do not show counts, [`slim=1`](#get-apimachinesslim1) for a list.
- The lists, the summary and the state are packed (gzip) for a caller that sends
  `Accept-Encoding: gzip`: a page of the list is then about a twentieth of its size. Browsers,
  `hcimig ctl` and most HTTP libraries do this by themselves; with curl add `--compressed`.
- A batch or an operation: ask every 2 to 5 seconds while `state` is `running`, with `since` set to
  the last `cursor`; `hcimig ctl` asks every 2 s.
- The rows are built in chunks of 1000 machines per hold of the manager's lock, so building them does
  not stop the manager for longer as the number of machines grows.

### Groups and problem causes of a machine

Every row of [GET /api/machines](#get-apimachines) has a `status`, a `turn` and a `group`, worked out
by the manager from the job, its source and its new VM (the values are in
[the machine row](#the-machine-row)).

`turn` says who acts next:
- `done`: migrated.
- `auto`: the manager does, by itself: the new VM is being made or started, the first copy is
  scheduled or waits its turn, a copy or the cutover runs, a planned cutover waits for its time, or a
  failed copy is tried again by itself (`retry_at`). Not while the planned cutover would be refused as
  the machine is now (`plan_held`): then it is `you`.
- `you`: everything else.

`group` follows:

| Group | Machines |
|---|---|
| `done` | migrated (also with a note, or a check that needs a look) |
| `problem` | failed and not retried by itself, source or new VM offline, hand-over to SCP failed, a new VM started and not reporting in (`vm-late`), a copy session that ended (`pass-session-ended`), a copy that breaks off in every try (`not-through`), a claimed new VM (`vm-claimed`, `vm-new-address`), a source that asks from another network (`source-elsewhere`), a source still off after a cutover that did not happen (`source-off`), a planned cutover that would be refused as the machine is now (`plan-held`), a source whose service never came (`agent-service`), a source without a job that is offline |
| `moving` | the manager's turn (above) |
| `ready` | copied (`synced`) and nothing planned |
| `to-start` | the rest: a source without a job, a machine whose VM or first copy is not started, a paused one, one whose source VM was put back (`src-put-back`) |

`cause` is a stable key of what holds a machine up, for grouping many machines under one problem:
the [summary](#get-apisummary)'s `problems` counts machines per cause, and `cause=` filters the
list. A cause can be on a machine outside group `problem` (`connection-locked` on one that waits to
start). The keys and their meaning are in [the machine row](#the-machine-row). The key is the same
for every machine with that problem, so act on all of them at once: list with
`GET /api/machines?cause=handover:finance`, then
[POST /api/machines/act](#post-apimachinesact) with that filter and the `actions` the rows name.

A cutover that waits for a person (the copied system may not start, an address of the source answered,
the hook before the start did not agree, the source is not confirmed off, or it has not confirmed that its
stopped services stay stopped) has state `failed` and cause
`failed:finalize.starts`, `failed:address.look`, `failed:hook.before-start`,
`failed:power.source-off` or `failed:source.services-stay`; its words are `cause.held.adapt`, `cause.held.address`, `cause.held.hook`,
`cause.held.source`, `cause.held.services`, not a failure. The machine's own source being silent is then
not reported as `src-offline`. A first copy that waits for a word on the clock of its VM's host has cause
`failed:source.clock` and the words `cause.held.clock`.

### How mapping rules place a machine

When a machine is added ([POST /api/jobs](#post-apijobs), [POST /api/jobs/batch](#post-apijobsbatch),
a list) without its own place, the manager decides its [target](#the-target) in this order:

1. A target or destination the request gives (`given`). A request with `destination` only is just
   that destination.
2. The first [mapping rule](#the-mapping-rule) that matches its origin and name
   (`rule web (1 of 2)`).
3. The target of its wave (`the wave's target`).
4. The default of its site, then the default for every site (`default for site …`,
   `default for every site`).
5. The one real destination (`the only destination`); with several, the machine is refused:
   `there are 2 destinations (hci-a, hci-b): say which one this machine goes to` (`no rule matches
   and …` when rules exist).

A rule's `networks` become one card entry per network card of the new VM, by the card's source
network, `"*"` for the others; a card with no entry keeps the destination's network (HCI) or stays
where it is (SCP). The resolved target's `rule` says what chose it, and the machine row's `rule`
names the rule (empty when the place was given).

Rules apply when a machine is added. Changing them does not move machines already added:
`apply-rules` on [POST /api/machines/act](#post-apimachinesact) places a machine a rule placed again,
until its new VM is made. [POST /api/mappings/resolve](#post-apimappingsresolve) shows the outcome,
per card and with capacity and quota, before anything is added; with `mappings` in the body (admin)
it tries rules not stored yet.

### Where each machine comes from (origin)

Every machine carries an [origin](#origin): the site, connection, platform
and, as far as the platform tells, datacenter, cluster, host, VM folder,
networks and datastores it was found in. It is read when the VMs are listed
([`GET /api/connections/{name}/vms`](#get-apiconnectionsnamevms)) and kept
with the source node and the job, so filters and waves can use it after the
source is gone. What each platform gives:

| Platform | What the origin holds |
|---|---|
| vSphere | datacenter, cluster, host, folder, networks, datastores, ids, notes, custom attributes, tags |
| Nutanix | cluster, host, networks, datastores (storage containers), notes |
| Hyper-V | host |
| HCI (as a source) | host, folder (the VM group), datastores (the storage) |
| SCP | cluster (the resource pool's name), host, folder (the VM group), datastores, networks (the switch names), notes |
| agent | site, and what the agent reported (`reports`) |

When a later listing no longer has a VM, its origin gets `gone: true`; it
is not deleted. A machine is matched to a VM by its `ref`.

### Platform certificates are pinned on first use

When a connection is added, the manager reads the server's certificate and
keeps its SHA-256 (`certificate.by: first-use`), unless the call gave a
`thumbprint` (`given`). Every later call to that platform checks it. When
the server shows another certificate, nothing is sent to it: sign-ins and
calls fail with a sentence that names both fingerprints, and the connection
carries `certificate_changed`. An admin looks at the new one and trusts it
with [`POST /api/connections/{name}/certificate`](#post-apiconnectionsnamecertificate)
(`accepted`, audited as `connection.certificate-accepted`). When the
pinned certificate and the new one are both valid for the address under
the system's certificate authorities (`ca: true`), the new one is taken by
itself (`renewed`, audited as `connection.certificate-renewed`). Signing
in again at the same address keeps the pin; at a new address the
certificate there is pinned anew. A Hyper-V host is not signed in to (its
host agent calls the manager), so nothing is pinned there.

A connection an earlier release added without a pin is pinned when the
manager starts, if its server answers within a few seconds. One whose
server did not answer is not signed in to: every use of it (sign-in,
check, reading its VMs, a collector's readers, a destination's calls)
answers `no certificate is trusted for vc-b yet, so its sign-in is not
sent to it: an admin accepts the certificate the server shows on the
connection's card, or signs in to the connection again`. Its card carries
`certificate_unpinned: true`, and a check reads the certificate the server
shows (without a sign-in) and keeps it in `certificate_changed`. An admin
compares it with the server's own and accepts it with
[`POST /api/connections/{name}/certificate`](#post-apiconnectionsnamecertificate),
or signs in to the connection again, which pins the certificate the server
shows then. When the pin is accepted, a collector's readers are sent their
order again with it.

A sign-in the platform itself refuses (wrong password, account locked;
not a server that does not answer, a certificate or a missing right) is
kept on the connection as `sign_in_refused`. Until its `retry_at` the
manager does not use that sign-in by itself, so that the account is not
locked out; one try after it clears the note or renews it (15 minutes each
time). A sign-in that Nutanix Prism took within the last hour is first tried
again after 30 seconds and after 2 more minutes: the field is there only when
it is refused then as well. A sign-in a person enters is always tried. Machines read through
that connection have the cause `connection-locked:<connection>`. An SCP
signed in with an access key pair is not covered (its refusals are per
call).

### Collector updates and running copies

A collector that reports an older build than the manager's shows
`update.state: available` and is updated by itself when nothing holds it
back. An update and the copies of the VMs it reads keep out of each other's
way:

- While an update has not touched the collector VM yet, a new copy through
  it waits at most 10 minutes, then starts on the old collector and the
  update is put off. A cutover never waits: it puts the update off at once.
- The update does not touch the collector VM while a copy of its readers
  runs, a cutover runs, or a cutover is planned within 30 minutes. It is
  put off (`update.state: waiting-copy`, `update.job`) and tried again 15
  minutes later at the earliest.
- Once the old VM is being replaced, copies and cutovers wait for the
  collector to report in again ("the cutover waits: …; it starts by itself
  as soon as the collector is back").
- An update or removal a caller asks for is refused while copies run
  (409 `busy`) or a cutover is near (400). With `wait` it is done when they
  end (`pending: true`, and `collector.pending` says what it waits for);
  with `force` it goes ahead over copies (they stop and go on by themselves
  when the collector is back), never over a cutover.

See [`POST …/collector/update`](#post-apiconnectionsnamecollectorupdate)
and [`DELETE …/collector`](#delete-apiconnectionsnamecollector).

### A pass whose reader is gone

A running pass (`syncing`, or `cutover` before the guest is adapted) is
ended as failed by the manager when its reader cannot finish it:

- the reader enrolls again (its program started anew): "the reader was
  restarted while the copy ran (it reported in again from <address>) …";
- the new VM says its session ended (failed or idle, after the pass
  began) and the reader has sent no progress for four times the longest
  pause between its reports in this pass (2 to 15 minutes): "the copy
  stopped: the new VM ended its session (…) and the reader has sent
  nothing for …".

A reader that is retrying its link is not cut off. The automatic tries
then start the pass again (after 1, 2, 5, 10 and 15 minutes; trail step
`pass.retry`). A cutover's final pass is started again the same way, and
the job's log says "the cutover's final pass is started again by itself
at 22:40: nothing was switched, the guest was not adapted yet". Once the
new VM adapts the guest (`finalizing`, `finalized`), nothing of this
acts. Trail step: `pass.lost`.

### Install codes and the new VMs' key

- An **install code** admits sources. [`GET /api/enroll`](#get-apienroll)
  gives one in its commands: valid 24 hours, 7 days or 30 days, any number
  of machines, in the caller's scope. The same code is given again while it
  has at least half its life left. A Hyper-V host command has its own code:
  one use, 24 hours.
- The **source boot image** ([`GET /dl/site.iso`](#get-dlsiteiso)) carries
  a source code valid 30 days; the image for a job of a manual destination
  carries a code for that job's new VM, valid 7 days for one machine. That
  machine (by its network cards) is taken back when it is started from the
  same image again, also later than that, or from one downloaded since: 90
  seconds after its last report, with an image that was used from the same
  network (/24, /64) or with the same hardware UUID. What was copied stays. Another machine takes its place
  only with an image downloaded after the earlier one went silent, and with
  empty disks. Anything else is refused with the reason, to the machine and
  as the job's `new_vm_refused`.
- The **new VMs' key** is only in the boot image the manager puts on a
  destination. A new VM is admitted only with both the key of the image it
  was booted with and the MAC addresses of a new VM the manager made and
  still waits for; it then gets its own credential. The key renews by
  itself every 30 days, and at once with
  [`POST /api/enroll/renew`](#post-apienrollrenew); an older key stays good
  only for new VMs made with it that have not reported yet. No call
  returns it.
- A **collector** enrolls with the join code built into its own ISO when
  it was deployed: one use, for a collector of that name only, good again
  for the same node after a restart. A Hyper-V host enrolls with its own
  code (above). Each gets a one-use code per reader it starts
  (`POST /api/node/child-code`).
- A node's kind is fixed at its first enrolment, and so is the name of a
  collector or Hyper-V host; enrolling again as another is refused and
  audited (`node.refused`). An expired or revoked code is refused with one
  sentence (English, then Thai) naming the console's address; the agent
  prints it and exits with status 3.

### The SCP route

An SCP resource pool takes machines in one of two ways (`route` in
[`GET …/scp`](#get-apiconnectionsnamescp)):

- `hci` (the default when it can be used): an HCI connection at the pool's
  cluster address (or linked by hand with
  [`PUT …/scp/pools/{az}`](#put-apiconnectionsnamescppoolsaz)) and an HCI
  destination on it. The new VM is made and copied on HCI and handed to
  SCP at the cutover.
- `scp`: no HCI sign-in. An SCP destination
  ([`POST …/scp/pools/{az}/route`](#post-apiconnectionsnamescppoolsazroute))
  makes, copies and starts the new VM through SCP, under the admin project.
  When an admin adds an SCP, its first read of the pools (and each
  `refresh=1`) makes such a destination by itself, named `scp-<pool>` with
  `"auto": "1"` in its parameters, for each pool that has no ready HCI
  route and no SCP destination, when the admin project has exactly one
  network there to copy on. Not while the manager has exactly one real
  destination (a job without a destination takes that one), not for a
  pool whose SCP destination a person removed, and not when the name is
  taken.

Either way, at the cutover the new VM is handed over: SCP finds it, it is
moved to its tenant (`allocate`), its VM group and networks (`place`), and
SCP is asked whether it runs (`verify`). The job's `scp` field follows this:
`connection`, `state` (`waiting`, `running`, `done`, `failed`),
`server_id`, `found_s`, `allocated`, `placed`, `started`, `seconds`,
`task_text`, `error`, `at`, `pending`, `verified`, `verify`. A failed
hand-over never undoes the cutover: the new VM stays where it is, not
started, and the source is not touched; the job's actions then include
`handover` (try again, safe to repeat) and `start-anyway` (start it
outside the tenant).

### The hold of a wave

When a machine of a wave is cut over and its check after the cutover says it needs a look (or the
check could not finish), the wave is held: `hold` on the [wave](#the-wave-object) names the machine
(`job`, `name`), says why, and when. While the wave is held its planned cutovers wait: they do not
start at their time, and `plan_wait` on each job says why; a cutover a person starts by hand is not
held. A notification of kind `check.wave-held` (category `problem`) is sent.

The hold ends:

- on a person's word: [POST /api/waves/{wave}/release-hold](#post-apiwaveswaverelease-hold). The
  machines of the wave that need a look then stay as they are and do not hold it again; something new
  that is found on one of them does (`hold_released` on the wave says when that was);
- by itself, when that machine no longer needs a look, went back to its source, or left the wave, and no
  other machine of the wave needs one. While another one does, `hold` names that one, and no second
  notification is sent.

A look that is needed only for `users`, `calls`, `old-works`, `clock`, `own-services`, `desk`, `activation`, `kernels` or
`added-disk` (the rows of [the check](#the-check-after-a-cutover-and-going-back)) holds no wave, and neither does a source
that is found on again when the cutover is long over.

A wave with `no_check_hold: true` is never held; setting it on a held wave ends the hold. A planned
cutover that still cannot start an hour after its time is not started (`plan_missed` on the job, that of an
application group on the group and on each of its jobs, a
`cutover.missed` notification).

### How an application group cuts over

[POST /api/app-groups/{group}/cutover](#post-apiapp-groupsgroupcutover) (or the planned time) starts
it only when every machine of the group that is not cut over is ready; otherwise nothing changes and
the answer (409) names each machine and why. Machines already cut over are left as they are. The
cutover then runs as phases (`phase` of the [group cutover](#the-group-cutover-object)):

1. `copies-before` (only when a machine's source is shut down or disconnected before its final copy):
   those sources are dealt with first.
2. `final-copies`: each machine gets its final copy and adaptation, tier by tier from the last tier to
   the first (the front end stops taking writes before the database); its new VM is not started. A
   machine that is ready waits for the others (`status: ready`). If not every machine is ready within
   `hold_after_minutes` (30 min when 0), the cutover is held (`too-long`).
3. `waiting`, then `sources-off`: when all are ready, the sources are told as chosen
   (`source_after`), last tier first.
4. `starting`: new VMs are started tier by tier, tier 1 first. The next tier starts when every machine
   of this one is up: its new system reports to the manager, or, where nothing can say so, after
   `tier_wait_seconds` (120 s when 0). The before-start hook is asked for each machine right before
   its start, as in a single cutover; the before-cutover hook is not asked for a group's cutover.
5. `done`; or `given-up`, or `not-started` when it ended in `copies-before`.

**Held.** When something goes wrong the cutover stops where it is and waits for a person: `hold` says
`why` (`member-failed`, `copy-failed`, `copy-stuck`, `too-long`, `source-held`, `start-failed`,
`went-back`, `not-up`, `not-off`, `sign-in`), which machine, and the `choices`. `went-back`: a person took a started machine
back to its source while the group runs; its new VM is never started again by the group, and the choices
are `start-good` and `give-up`. `not-off`: the group is being given up or goes back, and a new VM that was started could
not be powered off. `sign-in`: the sources are to go off next, and hcimig is not signed in to the platform of
this machine's new VM; the cutover goes on by itself when it is, and the only choice is `give-up`.
`/api/summary` counts it in `app_groups_held`. For `copy-stuck`, `too-long`, `not-up`, `not-off` and
`sign-in` a notification of kind `group.held` goes out; the others are told with the machine that failed
or waits. Every hold is kept in `holds`, every answer in `decisions`.

- `retry`: tries again what failed (a final copy, the start of a new VM; the start asks what the
  machine's own start asks first, the before-start hook too) or, for `too-long` and
  `not-up`, waits longer (another `hold_after_minutes`). For `not-off` the new VM is powered off
  again; where hcimig is not signed in to its platform, it counts as shut down by the person who
  chose this. Not a choice (and refused) for a
  `start-failed` machine whose stopped services have run again on its source since the final copy:
  that copy misses what they wrote. `boot` on the machine's own job still starts it from there.
- `start-good`: before any new VM is started, goes on without the machines that are not ready; they
  are left out (`left_out`, member `status: left-out`) and are cut over on their own later. After the
  start began, it goes on without waiting for the machine that is not up. For `not-off`, the machine
  stays on its new VM and the others are taken back.
- `give-up`: what was done is taken back. New VMs that were started are powered off first, all at the
  same time (they are not deleted); the others are restarted from the boot image. Then a source that was
  shut down or disconnected is started or connected again, in start order. The machines are `failed`
  with that sentence and can be cut over again. After the group's cutover has ended, the same is
  [go-back](#post-apiapp-groupsgroupgo-back) for the whole group, or going back machine by machine
  (see "Going back after a cutover" in the operations guide).

While a group cuts over or goes back, its machines cannot be added, removed, moved to another tier, paused or
cut over alone, the group cannot be renamed or removed, and a wave's actions refuse its machines
with the reason.

### What a plan matches and never guesses

A row of a list is matched with the connection's VMs by the strongest thing it gives, and `by` says
which: the VM's instance UUID (`uuid`), its BIOS UUID (`bios-uuid`), the platform id (`id`, or
`id+name` when the name must agree), the name in the same place (`name+place`: datacenter, cluster,
folder as far as the list gives them), and the name alone (`name`) only when it is unique on the
connection. A name that fits two VMs is `ambiguous` and is never picked; a name that fits none is
`unmatched`. A VM already added as a machine is `same` (nothing to change) or `update` (with the
`changes`). Other states: `not-planned` (not added yet, and the list gives it no wave and no
destination), `skip` (a template, placeholder, VM without disks), `refused` (with the reason: the
account may not use the wave, destination or tenant, the wave does not exist and the account is not an
admin, the destination is not configured, the VM is added outside the account's scope or cannot be
read). Rows of waves not named in `waves` are not part of the outcome at all.

Where a machine to add goes is decided as for any batch: the list's `destination` column, else the
mapping rules, the wave's target, the site default, or the only destination; `decided` says which.
Nothing is guessed: no destination means the item says so instead of picking one.

An apply never removes a machine, never changes a source, never adds a VM twice, and never takes a
machine out of its application group. An operator's apply never makes a wave: rows of a missing wave
are refused for adding (and only noted for updating). A window is set only on a wave the apply makes;
an existing wave's window is not changed from a list. Everything in the list is checked again,
against the machine itself, when it is added; the assessment says so in `basis` and `unknown`.

### When notifications are sent and how retries work

The manager looks at the same rows as `GET /api/machines` and tells when a machine starts to need a
person; it does not repeat while that stays so, and does not tell what was already so when the first
destination was added or the manager started. One stretch of trouble (until the machine is fine again
or cut over) is told once per kind, also when its cause changes on the way; of a failure (cause
`failed:<step>`) each step is told once. What a machine's job comes to after the manager started is told
also when the machine was in trouble at that moment (the source that its cutover had just shut down was
silent), and so is a cutover that this start itself stopped. A reader that had been silent for less than
`offline_minutes` by then is told after that time as always. An event whose state is over when the
gathered messages are sent is left out, and does not count as told.

| `kind` | category | when |
|---|---|---|
| `machine.failed` | `problem` | a step failed and is not tried again by itself; or a copy broke off in all of its first five tries and is tried only every hour (told once) |
| `machine.waiting` | `problem` | a machine waits for a person's decision for another reason: its planned cutover would be refused as it is now (cause `plan-held`), another machine claims to be its new VM or that one came back with another address (`vm-claimed`, `vm-new-address`), its source seems to have another address (`source-elsewhere`), its first copy waits under a wrong clock, and others |
| `cutover.held` | `problem` | a new VM is ready but not started (source not confirmed off, the before-start hook did not agree) |
| `cutover.missed` | `problem` | a cutover that was planned, or was ordered and had to wait, did not start (that of an application group: one message, with `app_group`) |
| `group.held` | `problem` | the cutover of an application group waits for a person, because a machine keeps the others waiting |
| `handover.failed` | `problem` | the hand-over to SCP failed |
| `hook.after-failed` | `problem` | the after-cutover hook could not be told |
| `check.look` | `problem` | the check after a cutover says the machine needs a look |
| `check.pending` | `problem` | the check after a cutover could not finish |
| `check.wave-held` | `problem` | a wave is held for such a machine |
| `destination.orders` | `problem` | a platform gives no answer, or takes orders and does not begin them: a new VM could not be switched to its own disk, or it was found out before anything was done to a source. The cutovers to that platform wait |
| `source.shutting-down` | `problem` | a source was told to shut down an hour ago and is still on, and its system still works; once for each such wait |
| `check.why` | `problem` | a new VM whose disks were read could not be given its own disk back, three times ([see-why](#post-apijobsidsee-why)) |
| `source.on-again` | `problem` | the source of a machine that is cut over was off and runs again |
| `source.left` | `problem` | a snapshot or checkpoint of hcimig is still on a source VM after several tries to remove it |
| `manager.state-not-written` | `problem` | the manager cannot write to its data disk: cutovers wait |
| `manager.state-written` | `problem` | it can again, and what waited goes on |
| `manager.data-disk-low` | `problem` | less than 1 GiB (on a disk under 5 GiB: less than a fifth) is free on the manager's data disk, although the oldest logs were deleted |
| `collector.offline`, `source.offline`, `new-vm.silent` | `offline` | silent for `offline_minutes` |
| `destination.unusable` | `platform` | a destination is full or blocked, or a platform sign-in is needed |
| `cutover.ahead` | `cutover-start` | a cutover that was planned more than two weeks before comes after this working day: from 08:00 on the last day from Monday to Friday before its day (public holidays are not known) |
| `cutover.soon` | `cutover-start` | a planned cutover starts in 30 minutes, or will not as things are now (`cutover.held`, with why in `detail`). Not where it was planned less than 5 minutes ahead |
| `cutover.moved` | `cutover-start` | a planned cutover has another time than this destination was told. Two minutes after the change |
| `cutover.cancelled` | `cutover-start` | a cutover whose time this destination was told is not planned any more. Two minutes after the change |
| `cutover.starts` | `cutover-start` | a planned cutover starts, also where a person starts it before its time and somebody was told of that |
| `cutover.waits` | `cutover-start` | the time of a planned cutover came more than a minute ago and something is in its way (`detail`); once for each time |
| `cutover.done` | `cutover-done` | a cutover finished. By mail and LINE it is left out beside a `check.look` of the same machine, which says that it is migrated |
| `wave.done` | `wave-done` | nothing in a wave moves by itself any more: every machine is cut over or needs a person. A machine that is silent for less than `offline_minutes` is waited for. Again only when more of them are cut over |
| `test` | `test` | a test |

Of the category `cutover-start` one message is about all that is planned for the same minute: the machines of a
wave, an application group (`app_group`; within its wave, where that has others at that minute), and the machines
without either. Where only some of them start or wait, `count` and `machines` are about those; one that had to wait
is told when it does start (`cutover.starts` comes at most five times for one wave and minute). `cutover` has the
times. A cutover that is ordered for now is not told, nor is a change to a destination that was not told the time
before. What was told is known after a restart of the manager.

Events of one kind and cause within `gather_seconds` become one message. A destination gets at most
`per_hour` messages an hour: the last says that no more come (`limit_reached`), the first after that
says how many were (`held_back`). A message that fails is tried three times (at once, after 5 s, after
30 s), then dropped, and the destination's `last` says why; a mail relay's permanent refusal (5xx) is
not tried again, nor is what LINE refuses for good (its token, an id, the month's messages used up). A try
again to LINE carries the key of the first (`X-Line-Retry-Key`), so nobody gets a message twice. At most 5000 messages wait in all, 100 per destination; sending never holds up the
manager.

Every call (webhooks and hooks): HTTPS only; the certificate is checked against the system's
authorities or, with `fingerprint`, against that only, and the check cannot be switched off; a
redirect is not followed, it counts as the answer. Headers: `Content-Type: application/json`,
`User-Agent: hcimig-manager`, `X-Hcimig-Event` (`notify.<kind>` or `hook.<point>`), `X-Hcimig-Delivery`
(an id, also in the record) and, with a shared secret, `X-Hcimig-Signature: sha256=<hex>`, the
HMAC-SHA256 of the exact body keyed with the secret: check it before trusting the body. Only the first
line of the answer, 300 characters at most, is kept.

### What a cutover hook may hold

**The body** (fields are only ever added):

```json
{"version": 1, "point": "before-start", "time": "2026-12-11T15:20:37Z",
 "manager": {"id": "m-7f3a9c"},
 "machine": {"id": "jweb01aaaa", "name": "web01_20261211-0900", "os": "Ubuntu 22.04.5 LTS", "owner": "Acme Co.", "app_group": "shop"},
 "wave": "wave-1",
 "source": {"name": "web01", "platform": "vsphere", "addresses": ["192.0.2.21"], "macs": ["00:50:56:00:00:01"], "after": "keep"},
 "new_vm": {"id": "4000001", "name": "web01_20261211-0900", "macs": ["fe:fc:fe:00:00:01"], "keeps_mac": false, "keeps_hardware_id": false},
 "destination": {"name": "hci-a", "kind": "hci"},
 "link": "https://192.0.2.5:8443/#/machine/jweb01aaaa"}
```

`machine.owner` (from the imported list), `machine.tenant` and `machine.tenant_id` (the SCP tenant it goes to) and
`machine.app_group` say whose machine it is; each is there only when it is known. `source.after`: `keep`, `disconnect` or `shutdown`. `new_vm.macs`: as its cards have them from the cutover on, with
`keeps_mac` the source's. `new_vm.keeps_hardware_id`: it has the BIOS UUID of its source. `new_vm.started` (true or false) is in
`after-cutover` only. `test: true` marks a test. A hook can be called more than once for a machine (asked
again, a cutover tried again): make it give the same answer to the same question.

**What a gate decides.** A 2xx answer within the time limit: the cutover goes on. Any other answer: it
stops. No answer (time over, not reachable, certificate not as expected, address not kept): it stops,
unless `on_silent` is `go`. One call per question; a gate is not retried by itself.

- `before-cutover` is asked by `POST /api/jobs/{id}/cutover` and by a planned single cutover at its
  time, before anything is changed. Refused: the call answers 400 (`<the hook's answer>. The cutover
  was not started; nothing was changed`); a planned cutover is dropped as in `plan_missed`. It is not
  asked for an application group's cutover.
- `before-start` is asked after the final copy and adaptation, when the source was dealt with, right
  before the manager starts the new VM; only when the manager starts it. Refused: the job is `failed`
  with `failed_step: "hook.before-start"` and `hook_hold {at, point, why: refused|silent, status,
  answer, where, from}`; `POST /api/jobs/{id}/boot` asks again, `?arg=without-hook` starts on the
  caller's word and the record says so.
- `after-cutover` is sent when the cutover is recorded as done, three tries (at once, after 30 s,
  after 2 min); nothing waits for it. When all fail, `hook.after-failed` is notified.

Each call is a step `hook.<point>` in the job's trail (`where`, `status`, `ms`, `set_for`, `delivery`).

### Several managers on the same platforms

Every manager has an **id**: 8 lowercase hex digits, made at its first start and kept in its state, so
a restored backup is the same manager. It has a display name too. Both are in
[GET /api/manager](#get-apimanager); the name is set with [POST /api/manager](#post-apimanager).

The readers name what they leave on a source with the id of the manager they work for, and remove only
that manager's leftovers (plus old names without an id):

| Source | Names |
|---|---|
| VMware | snapshots `hcimig-m<id>-<UTC time>`; the description carries the manager's name |
| Nutanix AHV | `hcimig-<VM id, 8 characters>-m<id>-…` for snapshots, images, volume groups and protection domains |
| HCI or SCP VM read through its platform | snapshots `hcimig-m<id>-<YYYYMMDD-HHMMSS>` |
| Hyper-V | checkpoints are named after the job (`hcimig-<job id>-…`); job ids differ per manager, so two managers never meet here |

When a VM carries another manager's snapshot, the copy stops, nothing is removed and the job's `detail`
says, on VMware:

> manager "Site East" (aaaa1111) is copying this VM: VM "web01" has its snapshot
> "hcimig-maaaa1111-20261203T081500Z". Nothing was removed. If that manager is gone for good, take this
> machine over from it (Take over, or: hcimig ctl takeover <job> aaaa1111)

On Nutanix the sentence starts `manager aaaa1111 is copying this VM: VM "web01" has its snapshot "…"`.
On an HCI or SCP source it is `VM web01 carries the snapshot hcimig-maaaa1111-… of another hcimig
manager (aaaa1111): two managers must not copy one VM. Remove the machine there, or delete that snapshot
in the platform if that manager is gone`.

For a VMware source the machine's row in `GET /api/machines` has the cause `other-manager:<id>`.

**Taking over.** When the other manager is gone for good (or no longer copies the machine), an admin
calls [POST /api/jobs/{id}/takeover](#post-apijobsidtakeover) with `?arg=<its id>`: this manager's next
copy of **this machine only** removes that manager's snapshots of it. The job lists the managers it
took over from in `adopt`. Operators may not take over (`403`). Take-over acts on VMware and Nutanix
sources; on an HCI or SCP source the snapshot is deleted in the platform by hand, as its sentence says. A new manager built from a lost
manager's backup is the same manager and needs no take-over.

New VMs on HCI do not carry the manager's id (the create form has no description field): the job
(`destination`, `vm.id`) is the record of which manager made a VM. Boot images carry a hash of the
manager's address and enrolment secret in their name, so two managers never share one.

### Sign-in, sessions and lock-out

**Three ways in.**

| Sign-in | How it is sent | Lasts | Ends |
|---|---|---|---|
| Admin token (`<data>/admin-token`, mode 600) | `Authorization: Bearer <token>` | does not expire | when an admin replaces it ([`POST /api/manager {"rotate_admin_token": true}`](#post-apimanager), `hcimig ctl manager rotate-admin-token --yes`); the browser sessions opened with it end with it |
| Named account | `POST /api/login {"name","password"}` (and `otp` where it has a second factor) → `token` as `Authorization: Bearer`; also the cookie `hcimig_account` | 12 hours from the sign-in (`expires`), and **2 hours unused** | [POST /api/logout](#post-apilogout); its own password change (its other sessions); an admin's [signout](#post-apiaccountsnamesignout), disabling, deleting it or setting its password |
| Console password or admin token in a browser | `POST /api/login {"password"}` / `{"token"}` → cookie `hcimig_admin` | 12 hours | logout; a change of the console password (the other sessions); a password reset on the manager machine |

Sessions live in the manager's memory: a restart signs everyone out (the admin token still works). A
session that ended answers `401` `sign in with the admin token`: sign in again. Changes need the
header `X-Hcimig: 1` whatever the sign-in.

**Wrong passwords.** Failed sign-ins are counted **per address**: [POST /api/login](#post-apilogin)
(every form), [POST /api/password](#post-apipassword) and
[POST /api/me/password](#post-apimepassword) with a wrong current password share one count. Five
failures are let through; each further one locks the address for 2 s, then 4 s, 8 s and so on, up to
15 minutes. While the address is locked every one of those calls is refused, even with the right
password:

```
HTTP/1.1 429 Too Many Requests
Retry-After: 2
Content-Type: application/json

{"error": "too many failed attempts from this address; try again in 2 s"}
```

Wrong codes of a second factor (`otp`) are counted **per sign-in**, wherever they come from, with the same
waits. A successful sign-in from the address clears its count. An unknown or disabled name answers exactly
like a wrong password (`401` `wrong name or password`, and in the same time). Wrong setup codes on
[POST /api/setup](#post-apisetup) have their own count with the same steps, and after 20 wrong codes
from anywhere the code is replaced.

Every sign-in and every failure is in the audit record: `account.login` (named; `target` is the name
tried, and a failure's actor is `anonymous`) and `console.login` (console password or admin token), with the address and the reason.

### Time zone of job names

A job created without a `name` is named `mig_<source>_<YYYYMMDD-HHMM>` (the source's name keeps
letters, digits and `. _ -`; anything else becomes `-`; at most 40 characters of it). The time is in:

1. the zone set in Settings: `POST /api/options {"time_zone": "Asia/Bangkok"}` (an IANA name, or an
   offset such as `+07:00`; `""` goes back to rule 2; anything else is `400`);
2. otherwise the zone of whoever asks: the header `X-Hcimig-TZ` (same forms) on `POST /api/jobs`,
   `POST /api/jobs/batch` and when a list is applied (`/api/plans`);
3. otherwise UTC.

`hcimig ctl` sends its computer's zone with every call. A script that wants local names sends the
header too:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -H 'X-Hcimig-TZ: Asia/Bangkok' -X POST "$M/api/jobs" \
  -d '{"source_node":"web01","destination":"hci-a"}'
```

The same header gives the zone of the times in the CSV lists the manager writes
(`GET /api/connections/{name}/vms?format=csv`, a list's CSV under `/api/plans`) and of the times read
from an imported list; without it they are UTC. Capability `jobs.time-zone`. All times in JSON answers
are RFC 3339 in UTC whatever the zone.
