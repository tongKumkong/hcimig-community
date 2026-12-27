package scp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// Image is an image (ISO or template) SCP knows. An ISO hcimig puts into an
// HCI datastore itself is not listed: SCP only lists images uploaded to it
// (seen on SCP 6.12).
type Image struct {
	ID          string
	Name        string
	Status      string // "active" when usable
	Type        string // image_type: "private", "public", "service", ...
	Visibility  string
	DiskFormat  string // "ISO", "aCloud"
	OSType      string
	OwnerID     string // the tenant that owns a private image
	Description string
	SizeMB      float64
	Pools       []ImagePool
}

// ImagePool is a pool an image is bound to.
type ImagePool struct {
	ID        string
	Available bool
	Arch      string
}

// InPool reports whether the image is bound to the pool.
func (im Image) InPool(poolID string) bool {
	for _, p := range im.Pools {
		if p.ID == poolID {
			return true
		}
	}
	return false
}

// Images lists images, those owned by one tenant when given ("" = all)
// (GET /janus/20180725/images; the 20200725 list answered HTTP 500 with
// filters on SCP 6.12).
func (c *Client) Images(ctx context.Context, tenantID string) ([]Image, error) {
	rows, err := listOf[struct {
		ID         str `json:"id"`
		Name       str `json:"name"`
		Status     str `json:"status"`
		Type       str `json:"image_type"`
		Visibility str `json:"visibility"`
		DiskFormat str `json:"disk_format"`
		OSType     str `json:"os_type"`
		Owner      str `json:"owner_id"`
		Desc       str `json:"description"`
		SizeMB     num `json:"size_mb"`
		AZs        []struct {
			ID        str `json:"id"`
			Available num `json:"is_available"`
			Arch      str `json:"arch_type"`
		} `json:"azs"`
	}](ctx, c, "/janus/20180725/images", filter("owner_id", tenantID))
	var out []Image
	for _, r := range rows {
		if !match(string(r.Owner), tenantID) {
			continue
		}
		im := Image{ID: string(r.ID), Name: string(r.Name), Status: string(r.Status), Type: string(r.Type), Visibility: string(r.Visibility),
			DiskFormat: string(r.DiskFormat), OSType: string(r.OSType), OwnerID: string(r.Owner), Description: string(r.Desc), SizeMB: float64(r.SizeMB)}
		for _, a := range r.AZs {
			im.Pools = append(im.Pools, ImagePool{ID: string(a.ID), Available: a.Available != 0, Arch: string(a.Arch)})
		}
		out = append(out, im)
	}
	return out, err
}

// Made reports whether im is the image EnsureImage makes from spec for
// owner and a file of size bytes: spec's name, owned by owner, with
// spec's description as SCP keeps it and, once it is active, the file's
// size (SCP lists it in megabytes: within one). An image that fails any
// of these is not the caller's, whatever its name: another project, or
// another person, made it.
func (im Image) Made(spec ImageSpec, owner string, size int64) bool {
	if im.Name != spec.Name || owner == "" || im.OwnerID != owner || im.Description != clip(spec.Description, 100) {
		return false
	}
	if im.Status != "active" {
		return true
	}
	d := im.SizeMB*(1<<20) - float64(size)
	return size > 0 && d > -(1<<20) && d < 1<<20
}

// DefaultImageOSType is the os_type hcimig gives its boot ISO: SCP accepts
// only values from its own list ("linux-other" was refused on SCP 6.12;
// "l2664", 64-bit Linux 2.6 and later, was accepted).
const DefaultImageOSType = "l2664"

// ImageSpec describes an ISO image to make in SCP.
type ImageSpec struct {
	// Name must say which manager and which version the image belongs to,
	// so two managers or two hcimig versions never pick each other's image.
	Name        string
	Description string
	PoolIDs     []string
	// TenantID makes a private image owned by that tenant. Empty: an
	// image of the admin project, private unless Public is set.
	TenantID string
	Public   bool
	OSType   string // default DefaultImageOSType
}

func (s ImageSpec) check() error {
	switch {
	case strings.TrimSpace(s.Name) == "":
		return errors.New("scp: the image needs a name")
	case len(s.PoolIDs) == 0:
		return errors.New("scp: the image needs at least one pool")
	case s.TenantID != "" && s.Public:
		return errors.New("scp: an image owned by a tenant cannot be public")
	}
	return nil
}

// CreateImage makes an empty ISO image record (POST /janus/20180725/images)
// and returns its id and the task that ends once the file is uploaded and
// distributed to the pools ("Distribution successful: <pool>").
func (c *Client) CreateImage(ctx context.Context, spec ImageSpec) (id, taskID string, err error) {
	if err := spec.check(); err != nil {
		return "", "", err
	}
	typ := "private"
	if spec.Public {
		typ = "public"
	}
	body := map[string]interface{}{"image_type": typ, "disk_format": "ISO", "name": spec.Name,
		"os_type": orText(spec.OSType, DefaultImageOSType), "azs": spec.PoolIDs}
	if spec.Description != "" {
		body["description"] = clip(spec.Description, 100) // SCP refuses longer
	}
	if spec.TenantID != "" {
		body["owner_id"] = spec.TenantID
	}
	var r struct {
		ID     str `json:"id"`
		TaskID str `json:"task_id"`
	}
	if err := c.call(ctx, http.MethodPost, "/janus/20180725/images", nil, body, &r); err != nil {
		return "", "", err
	}
	if r.ID == "" {
		return "", "", errors.New("SCP accepted the image but returned no id: look for it with Images")
	}
	return string(r.ID), string(r.TaskID), nil
}

// uploadPath: the two ways to send an image. SCP's gateway checks the
// signature of the documented one against the whole file, and holds the file
// in memory for that: about 600 MB for the 231 MB of the boot image, of the
// 1 GB the gateway may use. On the lab's SCP (6.12, 2026-12-26) that was too
// much twice on one day: the gateway's process was killed 20 s into the
// upload, with whatever else it was serving. The other one is SCP's own path
// for large files: the gateway passes the file on as it comes, and the
// signature is made over an empty body.
func uploadPath(id string, stream bool) string {
	if stream {
		return "/janus/files/20180725/images/" + url.PathEscape(id) + "/upload"
	}
	return "/janus/20180725/images/" + url.PathEscape(id) + "/upload"
}

// UploadImage sends the file of an image made by CreateImage, the file itself
// as the body, by SCP's path for large files; an SCP that refuses that one
// gets it by the documented path (uploadPath). The file is never held in
// memory. size must be the file's length. An upload that breaks off is not
// repeated here (a NoAnswerError): SCP fails an interrupted upload, so the
// image is deleted and made again (EnsureImage does), and goes the other way
// then. Returns the distribution task id if SCP gives one.
func (c *Client) UploadImage(ctx context.Context, id string, file io.ReadSeeker, size int64) (string, error) {
	if id == "" || file == nil {
		return "", errors.New("scp: UploadImage needs the image id and the file")
	}
	n, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return "", fmt.Errorf("reading the image file: %v", err)
	}
	if size > 0 && n != size {
		return "", fmt.Errorf("the image file has %d bytes, not the %d expected: has it changed?", n, size)
	}
	if n == 0 {
		return "", errors.New("the image file is empty")
	}
	if err := c.writePace.wait(ctx); err != nil { // one write, however long it takes
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, c.uploadTime)
	defer cancel()
	stream := !c.wholeUpload.Load()
	task, err := c.sendImage(ctx, id, file, n, stream)
	if err != nil && stream && !Unanswered(err) {
		c.tr.Event(trace.Info, "api.scp", fmt.Sprintf("this SCP does not take image %s by its path for large files (%v): sent by the documented one", id, err), trace.F{"image": id})
		stream = false
		task, err = c.sendImage(ctx, id, file, n, stream)
	}
	c.wholeUpload.Store(stream == (err != nil)) // the way that worked stays, after one that did not comes the other
	return task, err
}

// sendImage is one PUT of an image's file (uploadPath).
func (c *Client) sendImage(ctx context.Context, id string, file io.ReadSeeker, size int64, stream bool) (string, error) {
	path, h := uploadPath(id, stream), sha256.New()
	if !stream { // the signature covers the file: it is read twice
		if s, ok := file.(*sentReader); ok {
			s.quiet = true
			defer func() { s.quiet = false }()
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return "", fmt.Errorf("reading the image file: %v", err)
		}
		if n, err := io.Copy(h, file); err != nil || n != size {
			return "", fmt.Errorf("reading the image file: %d of %d bytes: %v", n, size, err)
		}
		if s, ok := file.(*sentReader); ok {
			s.quiet = false
		}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("reading the image file: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.base+path, io.LimitReader(file, size))
	if err != nil {
		return "", err
	}
	if c.host != "" {
		req.Host = c.host
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Client-Token", newClientToken())
	if stream {
		req.Header.Set("Expect", "100-continue") // an SCP without this path says so before the file is sent
	}
	if c.sk != "" {
		auth, date := signSum(c.ak, c.sk, http.MethodPut, req.URL.EscapedPath(), hex.EncodeToString(h.Sum(nil)), c.now())
		req.Header.Set("Authorization", auth)
		req.Header.Set("X-Amz-Date", date)
	} else {
		tok, err := c.ensureToken(ctx)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Token "+tok)
	}
	// The client's own per-request timeout would cut a long upload off.
	hc := &http.Client{Transport: c.hc.Transport}
	start := time.Now()
	resp, err := hc.Do(req)
	var env envelope
	status := 0
	if err == nil {
		status = resp.StatusCode
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if len(strings.TrimSpace(string(b))) > 0 && json.Unmarshal(b, &env) != nil {
			env = envelope{Code: -1, Message: str("an answer that is not SCP's JSON: " + trim(strings.TrimSpace(string(b)), 120))}
		}
	}
	c.traceCall(http.MethodPut, path, status, env, err, time.Since(start), false)
	if err != nil {
		return "", &NoAnswerError{Msg: fmt.Sprintf("the upload of image %s broke off after %s: %v (SCP fails an interrupted upload: delete the image and make it again)",
			id, time.Since(start).Round(time.Second), trace.Redact(err.Error()))}
	}
	if silence(status, env) {
		return "", &NoAnswerError{Msg: c.refusal(http.MethodPut, path, status, env).Error()}
	}
	if status >= 300 || env.Code.Int() != 0 {
		return "", c.refusal(http.MethodPut, path, status, env)
	}
	c.tr.Event(trace.Info, "api.scp", fmt.Sprintf("uploaded %d MB to SCP image %s in %s", size>>20, id, time.Since(start).Round(time.Second)),
		trace.F{"image": id, "bytes": size, "dur_ms": time.Since(start).Milliseconds()})
	var r struct {
		TaskID str `json:"task_id"`
	}
	json.Unmarshal(env.Data, &r)
	return string(r.TaskID), nil
}

// sentReader is an image file as UploadImage reads it: to send it, and on one of the two
// ways once more before that for its hash (quiet). every hears of the sending only.
type sentReader struct {
	io.ReadSeeker
	size, at int64
	last     int
	quiet    bool
	every    func(percent int)
}

// Sent returns file for EnsureImage and UploadImage, and tells every how much of it is
// sent, in percent.
func Sent(file io.ReadSeeker, size int64, every func(percent int)) io.ReadSeeker {
	return &sentReader{ReadSeeker: file, size: size, every: every}
}

func (s *sentReader) Seek(off int64, whence int) (int64, error) {
	n, err := s.ReadSeeker.Seek(off, whence)
	s.at = n
	return n, err
}

func (s *sentReader) Read(b []byte) (int, error) {
	n, err := s.ReadSeeker.Read(b)
	s.at += int64(n)
	if !s.quiet && s.size > 0 {
		if p := int(s.at * 100 / s.size); p != s.last {
			s.last = p
			s.every(p)
		}
	}
	return n, err
}

// EnsureImage returns the active image it made before from spec and a
// file of this size (Image.Made: spec's name and description, owned by
// spec's tenant or the admin project, the file's size) bound to all of
// spec's pools; when there is none it creates it, uploads file and waits
// until SCP has distributed it. Calling it again finds the same image. An
// image of that name that another project or person made is never
// returned: SCP keeps both, and each is told apart by its id.
//
// When SCP does not answer the creation or the upload breaks off, what it
// left is deleted and the image made again, imageTries times in all: left
// where it is, it would stand in the way of every later call.
func (c *Client) EnsureImage(ctx context.Context, spec ImageSpec, file io.ReadSeeker, size int64) (Image, error) {
	if err := spec.check(); err != nil {
		return Image{}, err
	}
	owner := spec.TenantID
	if owner == "" {
		adm, err := c.AdminTenant(ctx)
		if err != nil {
			return Image{}, err
		}
		owner = adm.ID
	}
	find := func() (*Image, error) {
		all, err := c.Images(ctx, "")
		if err != nil {
			return nil, err
		}
		for i := range all {
			im := all[i]
			if !im.Made(spec, owner, size) {
				continue
			}
			all := true
			for _, p := range spec.PoolIDs {
				all = all && im.InPool(p)
			}
			if !all {
				continue
			}
			return &im, nil
		}
		return nil, nil
	}
	im, err := find()
	if err != nil {
		return Image{}, err
	}
	if im != nil && im.Status == "error" {
		// An upload that broke off with the program that made it.
		if err := c.DeleteImage(ctx, im.ID); err != nil {
			return Image{}, fmt.Errorf("deleting image %q (id %s), whose upload had failed: %w", spec.Name, im.ID, err)
		}
		if im, err = find(); err != nil {
			return Image{}, err
		}
	}
	if im != nil {
		if im.Status == "active" {
			return *im, nil
		}
		return Image{}, fmt.Errorf("SCP has an image named %q (id %s) in state %q, not active: if no upload is running for it, delete it (DeleteImage) and try again",
			spec.Name, im.ID, im.Status)
	}
	// A private image needs an owner, also one of the admin project
	// ("Missing parameter: owner", SCP 6.12).
	mk := spec
	if !mk.Public {
		mk.TenantID = owner
	}
	var id, task, upTask string
	for try := 1; ; try++ {
		if id, task, err = c.CreateImage(ctx, mk); err == nil {
			upTask, err = c.UploadImage(ctx, id, file, size)
		}
		if err == nil {
			break
		}
		if !Unanswered(err) || try == imageTries || ctx.Err() != nil {
			return Image{}, err
		}
		c.tr.Event(trace.Info, "api.scp", fmt.Sprintf("making image %q in SCP again: %v", spec.Name, err), trace.F{"image": id, "try": try})
		// SCP may be at work on it: only the answer was lost then.
		var im *Image
		for end := time.Now().Add(c.settled()); ; {
			var lerr error
			if im, lerr = find(); lerr != nil {
				return Image{}, fmt.Errorf("%w; what it left in SCP is not known: %v", err, lerr)
			}
			if im != nil && im.Status == "active" {
				return *im, nil
			}
			if im != nil && im.Status == "error" || !time.Now().Before(end) || sleep(ctx, 2*c.pollEvery) != nil {
				break
			}
		}
		if im != nil {
			id = im.ID
		}
		if id != "" {
			if derr := c.DeleteImage(ctx, id); derr != nil {
				return Image{}, fmt.Errorf("%w; the image it left in SCP (id %s) could not be deleted: %v", err, id, derr)
			}
		}
	}
	if upTask == task {
		upTask = ""
	}
	there := &proof{still: c.settled(), look: func(context.Context) (bool, string, error) {
		im, err := find()
		if err != nil || im == nil || im.ID != id {
			return false, "SCP does not list the image yet", err
		}
		ready := im.Status == "active"
		for _, p := range im.Pools {
			ready = ready && p.Available
		}
		return ready, fmt.Sprintf("SCP lists the image as %q", im.Status), nil
	}}
	for _, t := range []string{upTask, task} {
		if t == "" || there.held {
			continue
		}
		if _, err := c.follow(ctx, t, there); err != nil {
			return Image{}, fmt.Errorf("distributing image %q: %w", spec.Name, err)
		}
	}
	// SCP's list of images can be behind its own tasks: on a real SCP 6.12
	// (the lab, 2026-12-07) both tasks had finished ("Distribution
	// successful") and the list asked at once did not show the image in
	// its pool; minutes later it did, active. The list is asked again for
	// a while before that is called a failure.
	deadline := time.Now().Add(imageListedWait)
	for {
		if im, err = find(); err != nil {
			return Image{}, err
		}
		if im != nil && im.ID == id && im.Status == "active" {
			return *im, nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		if err := sleep(ctx, c.pollEvery); err != nil {
			return Image{}, err
		}
	}
	what := "does not list it in all the pools asked for"
	if im != nil && im.ID == id {
		what = fmt.Sprintf("lists it in state %q, not active", im.Status)
	}
	return Image{}, fmt.Errorf("SCP finished image %q (id %s) but %s, %s after its tasks ended: try again (the image is used, not uploaded again, once SCP lists it)",
		spec.Name, id, what, imageListedWait)
}

// imageTries: how often EnsureImage makes an image when SCP does not answer.
const imageTries = 3

// imageListedWait: how long SCP's image list is asked again for an image
// whose tasks have finished (a variable for the tests).
var imageListedWait = 3 * time.Minute

// DeleteImage deletes an image (DELETE /janus/20180725/images/{id}: HTTP
// 204 on SCP 6.12.0, 2026-12-04; the document's /janus/v20180725 form is a
// typo).
func (c *Client) DeleteImage(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("scp: DeleteImage needs the image id")
	}
	listed := func(ctx context.Context) (bool, error) {
		all, err := c.Images(ctx, "")
		for _, im := range all {
			if im.ID == id {
				return true, nil
			}
		}
		return false, err
	}
	// The list can be behind: one that did not show the image proves nothing.
	var there *proof
	if was, _ := listed(ctx); was {
		there = &proof{still: c.soon(), look: func(ctx context.Context) (bool, string, error) {
			is, err := listed(ctx)
			return !is && err == nil, "SCP does not list the image any more", err
		}}
	}
	_, err := c.runShown(ctx, http.MethodDelete, "/janus/20180725/images/"+url.PathEscape(id), nil, there)
	return err
}
