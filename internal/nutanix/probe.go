package nutanix

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/compat"
)

// Probe tries, read-only, the calls this package makes on Prism Element:
// GET v2.0 /cluster (sign-in, version, Prism Element or Central,
// hypervisor), GET v2.0 /vms, /snapshots and /images (the listings a copy
// reads and its leftover clean-up uses) and the v3 image file endpoint the
// disk bytes are downloaded from. The writes (snapshot, image clone) are
// not tried. Nutanix is an untested platform as a whole: the report says
// so through the version check.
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
			ck.Detail += "; reading Nutanix AHV VMs is untested as a whole"
			ck.Fix = "for an important machine, use the agent inside the guest instead; if a step fails, send the diagnostics file"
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
			Blocks: "VM disks cannot be copied: a copy takes a snapshot, clones its disks into images and removes both afterwards",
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
	v3 := compat.Spec{ID: "v3-images", Title: "Image download endpoint (v3)", Needs: []string{compat.NeedRead},
		Blocks: "VM disks cannot be downloaded (they are read through v3 /images/{uuid}/file)",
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
	rn.Skip(compat.Spec{ID: "role", Title: "Role of the account"},
		"Prism Element v2.0 has no call hcimig uses that names the role; the listings above show what this account can read, and taking a snapshot is tried by the first copy")
	if c != nil {
		c.Close()
	}
	return rn.Done()
}
