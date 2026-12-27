package svc

import (
	"testing"
	"time"
)

// What systemd says of units that ran on the source, ten minutes after the new VM was
// started.
func TestHowUnitsAre(t *testing.T) {
	said := `Id=runs.service
LoadState=loaded
UnitFileState=enabled
ActiveState=active
SubState=running
ActiveEnterTimestampMonotonic=20000000
Result=success

Id=new.service
UnitFileState=enabled
ActiveState=active
SubState=running
ActiveEnterTimestampMonotonic=580000000

Id=done.service
UnitFileState=disabled
ActiveState=active
SubState=exited
ActiveEnterTimestampMonotonic=599000000

Id=again.service
UnitFileState=enabled
ActiveState=activating
SubState=auto-restart
Result=exit-code
ExecMainStatus=3

Id=failed.service
UnitFileState=enabled
WantedBy=multi-user.target
ActiveState=failed
SubState=failed
Result=exit-code
ExecMainStatus=1
ConditionTimestampMonotonic=20000000
ConditionResult=yes

Id=late.service
UnitFileState=enabled
ActiveState=failed
Result=timeout
ConditionTimestampMonotonic=20000000

Id=line.service
UnitFileState=enabled
WantedBy=multi-user.target
ActiveState=inactive
Job=411
Result=success
ConditionTimestampMonotonic=0

Id=needs.service
UnitFileState=enabled
WantedBy=multi-user.target
ActiveState=inactive
Result=success
ConditionTimestampMonotonic=0

Id=device.service
UnitFileState=enabled
WantedBy=dev-x.device
ActiveState=inactive
Result=success
ConditionTimestampMonotonic=0

Id=unmet.service
UnitFileState=enabled
WantedBy=multi-user.target
ActiveState=inactive
Result=success
ConditionTimestampMonotonic=20000000
ConditionResult=no

Id=ended.service
UnitFileState=enabled
WantedBy=multi-user.target
ActiveState=inactive
Result=success
ConditionTimestampMonotonic=20000000
ConditionResult=yes

Id=hand.service
UnitFileState=disabled
ActiveState=inactive
Result=success
ConditionTimestampMonotonic=0

Id=script.service
UnitFileState=generated
SourcePath=/etc/init.d/script
WantedBy=multi-user.target
ActiveState=active
SubState=running
ActiveEnterTimestampMonotonic=20000000

Id=gone.service
LoadState=not-found
ActiveState=inactive

Id=off.service
LoadState=masked
UnitFileState=masked
ActiveState=inactive`
	got := unitStates(said, 10*time.Minute)
	for n, want := range map[string]State{
		"runs.service":   {Up: true, Auto: true},
		"new.service":    {Up: true, New: true, Auto: true},
		"done.service":   {Up: true},
		"again.service":  {Waits: true, Auto: true, Error: "exit-code 3"},
		"failed.service": {Auto: true, Error: "exit-code 1"},
		"late.service":   {Auto: true, Error: "timeout"},
		"line.service":   {Auto: true, Waits: true},
		"needs.service":  {Auto: true, Error: "dependency"},
		"device.service": {Auto: true},
		"unmet.service":  {Auto: true},
		"ended.service":  {Auto: true},
		"hand.service":   {},
		"script.service": {Up: true, Auto: true},
		"gone.service":   {Gone: true},
		"off.service":    {Gone: true},
	} {
		if g, ok := got[n]; !ok || g != want {
			t.Errorf("%s: %+v (%v), want %+v", n, g, ok, want)
		}
	}
	if len(got) != 15 {
		t.Errorf("%d units", len(got))
	}
}
