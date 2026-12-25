package nutanix

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"hcimig/internal/compat"
)

// Probe tries, read-only, the calls this package makes on Prism Element:
// GET v2.0 /cluster (sign-in, version, Prism Element or Central,
// hypervisor), GET v2.0 /vms, /snapshots and /images (the listings a copy
// reads and its leftover clean-up uses) and the v3 image file endpoint the
// disk bytes are downloaded from. The writes (snapshot, image clone) are
// not tried. The version check says whether hcimig was run against this
// version of AOS.
func Probe(cfg Config, target string) *compat.Report {
	rn := compat.NewRunner("nutanix", target, false, cfg.Trace)
	r := rn.R
	r.Product = "Nutanix AOS"
	var c *Client
	var cl clusterDTO
	rn.Run(compat.Spec{ID: "signin", Title: "Sign in to Prism", Core: true,
		Blocks: "nothing can be read from this cluster",
		Fix:    "check the Prism Element address (https://<cluster or CVM address>:9440), the user name and the password"},
		func(ck *compat.Check) error {
			cc, err := newClient(cfg)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			if _, err := cc.call(ctx, "GET", v2Base, "/cluster", nil, nil, &cl); err != nil {
				return err
			}
			c = cc
			ck.Detail = fmt.Sprintf("signed in as %s; cluster %q", cfg.User, cl.Name)
			return nil
		})
	skip := func(s compat.Spec) bool {
		if c == nil {
			rn.Skip(s, "needs a working sign-in")
			return true
		}
		return false
	}
	vs := compat.Spec{ID: "version", Title: "Product and version"}
	if !skip(vs) {
		r.Version = cl.Version
		r.About = strings.TrimSpace("Nutanix AOS " + cl.Version + " (cluster " + cl.Name + ")")
		rn.Run(vs, func(ck *compat.Check) error {
			*ck = r.VersionCheck("nutanix")
			return nil
		})
	}
	pe := compat.Spec{ID: "prism-element", Title: "Prism Element (not Prism Central)", Core: true,
		Blocks: "the VM, snapshot and image calls hcimig uses are Prism Element calls",
		Fix:    "connect to the Prism Element address of the cluster that runs the VMs, not Prism Central"}
	if !skip(pe) {
		rn.Run(pe, func(ck *compat.Check) error {
			for _, f := range cl.Functions {
				if strings.EqualFold(f, "MULTICLUSTER") {
					return errors.New("this address is Prism Central")
				}
			}
			ck.Detail = "cluster functions: " + strings.Join(cl.Functions, ", ")
			return nil
		})
	}
	hv := compat.Spec{ID: "hypervisor", Title: "Hypervisor is AHV", Core: true,
		Blocks: "only AHV VMs can be read through Prism",
		Fix:    "VMs of a Nutanix cluster that runs ESXi are read through vCenter: add it as a VMware connection instead"}
	if !skip(hv) {
		rn.Run(hv, func(ck *compat.Check) error {
			if len(cl.HypervisorTypes) == 0 {
				ck.Status, ck.Detail = compat.Warn, "the cluster did not say which hypervisor it runs; AHV is assumed"
				return nil
			}
			ck.Detail = strings.Join(cl.HypervisorTypes, ", ")
			for _, h := range cl.HypervisorTypes {
				if strings.EqualFold(h, "kKvm") {
					ck.Detail = "AHV (" + ck.Detail + ")"
					return nil
				}
			}
			return fmt.Errorf("the cluster runs %s, not AHV", strings.Join(cl.HypervisorTypes, ", "))
		})
	}
	lv := compat.Spec{ID: "list-vms", Title: "List the VMs (v2.0)", Core: true, Needs: []string{compat.NeedList},
		Blocks: "no VM can be picked from this cluster",
		Fix:    "give this account a role that can see the VMs (Viewer at least; Cluster Admin for copies)"}
	if !skip(lv) {
		rn.Run(lv, func(ck *compat.Check) error {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			vms, err := c.ListVMsContext(ctx)
			if err != nil {
				return err
			}
			on := 0
			for _, v := range vms {
				if v.PoweredOn() {
					on++
				}
			}
			ck.Detail = fmt.Sprintf("%d VM(s), %d running", len(vms), on)
			return nil
		})
	}
	list := func(id, title, p string) {
		s := compat.Spec{ID: id, Title: title, Needs: []string{compat.NeedRead},
			Blocks: "VM disks cannot be copied: a copy takes a snapshot, reads its disks through temporary images or volume groups and removes them again",
			Fix:    "give this account the Cluster Admin role (snapshots and images need it)"}
		if skip(s) {
			return
		}
		rn.Run(s, func(ck *compat.Check) error {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			var l struct {
				Entities []struct{} `json:"entities"`
			}
			if _, err := c.call(ctx, "GET", v2Base, p, nil, nil, &l); err != nil {
				return err
			}
			ck.Detail = fmt.Sprintf("%d listed", len(l.Entities))
			return nil
		})
	}
	list("snapshots", "Snapshot service (v2.0 /snapshots)", "/snapshots")
	list("images", "Image service (v2.0 /images)", "/images")
	list("volume-groups", "Volume groups (v2.0 /volume_groups)", "/volume_groups")
	isc := compat.Spec{ID: "iscsi", Title: "Fast read over iSCSI (Data Services IP, port 3260)",
		Blocks: "disks are read through the image download instead, which is slower",
		Fix:    "set a Data Services IP on the cluster (Prism: Settings > Cluster Details) and allow TCP 3260 to it and TCP 3205 to every controller VM from this manager, or put a collector on the cluster"}
	// collectorFix: what to do when this manager cannot reach the iSCSI
	// ports. The collector is optional: copies work without it.
	collectorFix := "allow TCP %s to the Data Services IP and TCP %s to every controller VM from this manager, or put a collector on the cluster (the button on this connection)"
	if !skip(isc) {
		rn.Run(isc, func(ck *compat.Check) error {
			ip, own := strings.TrimSpace(cl.DataServicesIP), string(cl.VolumesAddress)
			if own == ip {
				own = "" // no network of its own
			}
			at := About{DataServices: ip, VolumesAddress: own}.iscsiAddresses()
			if len(at) == 0 {
				ck.Status, ck.Detail = compat.Warn, "the cluster has no Data Services IP"
				return nil
			}
			dial := cfg.ProbeDial
			if dial == nil {
				dial = func(ctx context.Context, addr string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "tcp", addr)
				}
			}
			var err error
			for _, ip = range at {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				var conn net.Conn
				conn, err = dial(ctx, net.JoinHostPort(ip, iscsiPort))
				cancel()
				if err == nil {
					conn.Close()
					break
				}
			}
			switch {
			case err != nil && own != "":
				ck.Status, ck.Detail = compat.Warn, fmt.Sprintf("the cluster has a network of its own for iSCSI (network segmentation), and port %s does not answer from here at any of its addresses (%s): %v", iscsiPort, strings.Join(at, ", "), err)
				ck.Fix = fmt.Sprintf("give the computer that reads the disks (this manager, or a collector on the cluster) a network card in that network, or allow TCP %s to %s and TCP %s to the controller VMs' addresses there", iscsiPort, own, cvmISCSIPort)
				return nil
			case err != nil:
				ck.Status, ck.Detail = compat.Warn, fmt.Sprintf("Data Services IP %s, but port %s is not reachable from here: %v", ip, iscsiPort, err)
				ck.Fix = fmt.Sprintf(collectorFix, iscsiPort, cvmISCSIPort)
				return nil
			case ip == own:
				// Prism does not list the controller VMs' addresses there.
				ck.Detail = fmt.Sprintf("the cluster has a network of its own for iSCSI: its address there, %s, answers on port %s. Disks are read over iSCSI from temporary volume groups. The controller VMs hand them out on port %s in that network, which the first copy tries", ip, iscsiPort, cvmISCSIPort)
				return nil
			}
			// The Data Services IP hands each login to a controller VM,
			// on port 3205: every one of them must answer.
			var hosts struct {
				Entities []struct {
					Name string `json:"name"`
					CVM  string `json:"service_vmexternal_ip"`
				} `json:"entities"`
			}
			hctx, hcancel := context.WithTimeout(context.Background(), 40*time.Second)
			_, err = c.call(hctx, "GET", v2Base, "/hosts", nil, nil, &hosts)
			hcancel()
			if err != nil {
				ck.Status, ck.Detail = compat.Warn, fmt.Sprintf("Data Services IP %s answers on port %s, but the controller VMs could not be listed to try port %s on them: %v", ip, iscsiPort, cvmISCSIPort, err)
				return nil
			}
			var bad, good []string
			for _, h := range hosts.Entities {
				cvm := strings.TrimSpace(h.CVM)
				if cvm == "" {
					continue
				}
				dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
				cc, err := dial(dctx, net.JoinHostPort(cvm, cvmISCSIPort))
				dcancel()
				if err != nil {
					bad = append(bad, cvm)
					continue
				}
				cc.Close()
				good = append(good, cvm)
			}
			if len(bad) > 0 {
				ck.Status = compat.Warn
				ck.Detail = fmt.Sprintf("Data Services IP %s answers on port %s, but controller VM(s) %s do not answer on port %s. The cluster serves each copy's volume group from one controller VM: a copy that lands on one of these tries a new volume group, up to %d times, then reads through the slower image download",
					ip, iscsiPort, strings.Join(bad, ", "), cvmISCSIPort, vgTries)
				ck.Fix = fmt.Sprintf(collectorFix, iscsiPort, cvmISCSIPort)
				return nil
			}
			ck.Detail = fmt.Sprintf("Data Services IP %s (port %s) and the controller VMs %s (port %s) answer: disks are read over iSCSI from temporary volume groups",
				ip, iscsiPort, strings.Join(good, ", "), cvmISCSIPort)
			return nil
		})
	}
	v3 := compat.Spec{ID: "v3-images", Title: "Image download endpoint (v3)", Needs: []string{compat.NeedRead},
		Blocks: "VM disks cannot be downloaded as images",
		Fix:    "use the Prism Element address and an account that may use the v3 API"}
	if !skip(v3) {
		rn.Run(v3, func(ck *compat.Check) error {
			// No image is downloaded: an id that does not exist must be
			// answered "not found" by an authenticated v3 API.
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			old := c.retries
			c.retries = 0
			defer func() { c.retries = old }()
			_, err := c.call(ctx, "GET", v3Base, "/images/00000000-0000-0000-0000-000000000000", nil, nil, nil)
			switch {
			case err == nil, IsStatus(err, 404):
				ck.Detail = "v3 answers (asked about an image that does not exist; nothing was downloaded)"
				return nil
			case IsStatus(err, 401, 403):
				return err
			default:
				ck.Status, ck.Detail = compat.Warn, "v3 answered unexpectedly: "+err.Error()
				ck.Fix = "if copies fail when the disks are downloaded, send the diagnostics file"
				return nil
			}
		})
	}
	cp := compat.Spec{ID: "collector-places", Title: "Storage containers and networks (for a collector VM)", Needs: []string{compat.NeedCollector},
		Blocks: "a collector VM cannot be put on this cluster (no storage container for its image or no network for it)",
		Fix:    "use an account that can list storage containers and networks, and give the cluster at least one network"}
	if !skip(cp) {
		rn.Run(cp, func(ck *compat.Check) error {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			cts, err := c.containers(ctx)
			if err != nil {
				return err
			}
			nets, err := c.networks(ctx)
			if err != nil {
				return err
			}
			if len(cts) == 0 || len(nets) == 0 {
				ck.Status = compat.Warn
				ck.Detail = fmt.Sprintf("%d storage container(s) and %d network(s) found; a collector VM needs one of each", len(cts), len(nets))
				return nil
			}
			ck.Detail = fmt.Sprintf("%d storage container(s), %d network(s); nothing is created by this check", len(cts), len(nets))
			return nil
		})
	}
	rn.Skip(compat.Spec{ID: "role", Title: "Role of the account"},
		"Prism Element v2.0 has no call hcimig uses that names the role; the listings above show what this account can read, and taking a snapshot is tried by the first copy")
	if c != nil {
		c.Close()
	}
	return rn.Done()
}
