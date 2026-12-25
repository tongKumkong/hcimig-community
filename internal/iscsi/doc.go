// Package iscsi is a small, read-only iSCSI initiator (RFC 7143) written
// with the Go standard library only, so it builds without cgo for Linux,
// Windows and macOS and needs no iSCSI software, drivers or administrator
// rights on the machine that runs it.
//
// It exists so the manager can read the disks of a Nutanix AHV snapshot
// that it has cloned into a temporary Volume Group, straight from the
// cluster's Data Services IP.
//
// What it does:
//
//   - SendTargets discovery (Discover).
//   - Login without authentication (AuthMethod=None), one connection per
//     session, ErrorRecoveryLevel 0, no header or data digests. Login
//     redirects are followed through Config.Dial, because a Nutanix Data
//     Services IP always redirects the login to a controller VM.
//   - REPORT LUNS, READ CAPACITY(16) with a READ CAPACITY(10) fallback,
//     TEST UNIT READY and READ(16), pipelined up to Config.QueueDepth within
//     the target's command window.
//   - When the connection is lost, the session logs in again for some
//     minutes (Config.Relogin), because a storage cluster moves the target to
//     another controller, and the command is repeated. Reads change nothing,
//     so repeating one is safe.
//
// What it does not do:
//
//   - Write. Every SCSI command passes an allow-list of read-only operations
//     before it is put on the wire, no command is ever built with the Write
//     bit, and there is no code that builds Data-Out PDUs. A target that asks
//     for write data (R2T) is treated as a protocol error.
//   - CHAP. A target that insists on authentication is reported with an
//     error that wraps ErrCHAPRequired.
//   - Multiple connections per session, digests and error recovery levels
//     above 0.
//
// Run against one real Nutanix cluster (AOS 7.3, a volume group of one disk);
// everything else only against the fake target of its tests.
package iscsi
