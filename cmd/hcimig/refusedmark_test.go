package main

import (
	"errors"
	"fmt"
	"testing"

	"hcimig/internal/collector"
	"hcimig/internal/nutanix"
	"hcimig/internal/platform"
	"hcimig/internal/scp"
	"hcimig/internal/vmware"
)

// Only a platform's own refusal of the user name and password gets the mark
// that makes a collector hold the sign-in; anything else is retried as before.
func TestRefusedMarkOnlyForThePlatformsOwnRefusal(t *testing.T) {
	// The other mark: the platform does not have the VM.
	if got := endMark(fmt.Errorf("SCP: %w", platform.NoVM("it has no VM with the id x"))); got != collector.GoneMark+": " {
		t.Errorf("a VM that is gone: mark %q", got)
	}
	if got := endMark(&nutanix.APIError{Status: 401}); got != collector.RefusedMark+": " {
		t.Errorf("a refused sign-in: mark %q", got)
	}
	if got := endMark(&scp.Error{Status: 404}); got != "" {
		t.Errorf("a 404 that is not the platform's word on the VM: mark %q", got)
	}
	want := collector.RefusedMark + ": "
	for name, err := range map[string]error{
		"vSphere InvalidLogin": fmt.Errorf("login: %w", &vmware.Fault{Type: "InvalidLogin", Message: "Cannot complete login due to an incorrect user name or password."}),
		"Prism 401":            fmt.Errorf("prism: %w", &nutanix.APIError{Status: 401}),
		"SCP refusal":          &scp.SignInRefused{Err: errors.New("the keys are not valid")},
	} {
		if got := refusedMark(err); got != want {
			t.Errorf("%s: mark %q, want %q", name, got, want)
		}
	}
	for name, err := range map[string]error{
		"no answer":        errors.New("dial tcp 192.0.2.10:443: i/o timeout"),
		"missing right":    &vmware.Fault{Type: "NoPermission", Message: "Permission to perform this operation was denied."},
		"Prism 403":        &nutanix.APIError{Status: 403},
		"Prism 503":        &nutanix.APIError{Status: 503},
		"certificate":      errors.New("x509: certificate signed by unknown authority"),
		"nothing happened": nil,
	} {
		if got := refusedMark(err); got != "" {
			t.Errorf("%s: must not be marked as a refused sign-in, got %q", name, got)
		}
	}
}
