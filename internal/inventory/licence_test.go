package inventory

import (
	"reflect"
	"testing"
)

func TestLicenceService(t *testing.T) {
	for _, c := range []struct{ name, shown, image, want string }{
		// By the name of a product, or its program under a name of the owner's.
		{"hasplms", "Sentinel LDK License Manager", `C:\Windows\system32\hasplms.exe -run`, "Sentinel"},
		{"ANSYS, Inc. License Manager", "ANSYS, Inc. License Manager", `"C:\Program Files\ANSYS Inc\Shared Files\Licensing\winx64\lmgrd.exe"`, "FlexNet"},
		{"CodeMeter.exe", "CodeMeter Runtime Server", `"C:\Program Files (x86)\CodeMeter\Runtime\bin\CodeMeter.exe"`, "CodeMeter"},
		// By what it is called.
		{"SolidWorks Licensing Service", "SolidWorks Licensing Service", `"C:\Program Files (x86)\Common Files\SolidWorks Shared\Service\SolidWorksLicensing.exe"`, "SolidWorks Licensing Service"},
		{"FlexNet Licensing Service 64", "FlexNet Licensing Service 64", `"C:\Program Files\Common Files\Macrovision Shared\FlexNet Publisher\FNPLicensingService64.exe"`, "FlexNet Licensing Service 64"},
		{"Crypkey License", "Crypkey License", `C:\WINDOWS\SYSTEM32\crypserv.exe`, "Crypkey License"},
		{"SentinelKeysServer", "Sentinel Keys Server", `"C:\Program Files\Common Files\SafeNet Sentinel\Sentinel Keys Server\sntlkeyssrvr.exe"`, "Sentinel Keys Server"},
		{"plcact", "@C:\\x\\act.dll,-100", `C:\PLC\LicenceServer.exe`, "plcact"},
		// Windows' own, a chipset's, a sound card's, a virus scanner's, a watcher's.
		{"LicenseManager", "Windows License Manager Service", `%SystemRoot%\System32\svchost.exe -k LocalService -p`, ""},
		{"TermServLicensing", "Terminal Server Licensing", `%SystemRoot%\System32\lserver.exe`, ""},
		{"WLMS", "Windows Licensing Monitoring Service", `C:\Windows\system32\wlms\wlms.exe`, ""},
		{"Intel(R) Capability Licensing Service TCP IP Interface", "Intel(R) Capability Licensing Service TCP IP Interface", `"C:\Program Files\Intel\iCLS Client\SocketHeciServer.exe"`, ""},
		{"xyzLicensing", "x", `C:\WINDOWS\System32\DriverStore\FileRepository\iclsclient.inf_amd64_76523213b78d9046\lib\SocketHeciServer.exe`, ""},
		{"Creative Audio Engine Licensing Service", "Creative Audio Engine Licensing Service", `"C:\Program Files\Common Files\Creative Labs Shared\Service\CTAELicensing.exe"`, ""},
		{"SentinelAgent", "Sentinel Agent", `"C:\Program Files\SentinelOne\Sentinel Agent 23.1\SentinelAgent.exe"`, ""},
		{"hardlock", "hardlock", `\??\C:\Windows\system32\drivers\hardlock.sys`, ""},
		{"Spooler", "Print Spooler", `%SystemRoot%\System32\spoolsv.exe`, ""},
	} {
		if got := LicenceService(c.name, c.shown, c.image); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	for u, want := range map[string]string{
		"lmgrd.service": "FlexNet", "hasplmd": "Sentinel", "acme-license-server.service": "acme-license-server", "ansys_licensing": "ansys_licensing",
		"redis-sentinel.service": "", "ua-license-check.path": "", "ua-license-check.service": "", "sshd.service": "", "acme-license.timer": "", "lvm2-activation-early.service": "",
	} {
		if got := LicenceUnit(u); got != want {
			t.Errorf("unit %s: %q, want %q", u, got, want)
		}
	}
}

func TestFlexNetHosts(t *testing.T) {
	mac := func(v string) []LicenceHost { return []LicenceHost{{Kind: LicenceMAC, Value: v}} }
	kind := func(k string) []LicenceHost { return []LicenceHost{{Kind: k}} }
	for _, c := range []struct {
		why, text string
		want      []LicenceHost
		no        bool
	}{
		{"a card", "# Acme\nSERVER lic01 001122aabbcc 27000\nVENDOR acmelmd C:\\acme\\acmelmd.exe\nFEATURE cad acmelmd 1.0 permanent 5 SIGN=\"00\"\n", mac("00:11:22:aa:bb:cc"), false},
		{"the older word for the maker's program, Windows line ends, signs in the address", "SERVER this_host 00-11-22-AA-BB-CC 27000\r\nDAEMON acmelmd\r\n", mac("00:11:22:aa:bb:cc"), false},
		{"any machine", "SERVER this_host ANY\nVENDOR acmelmd\n", kind(LicenceStays), false},
		{"the name", "SERVER lic01 HOSTNAME=lic01 27000\nVENDOR acmelmd\n", kind(LicenceStays), false},
		{"a key", "SERVER lic01 FLEXID=9-b28520b9 27000\nVENDOR acmelmd\n", kind(LicenceKey), false},
		{"the number of a VM", "SERVER lic01 VMW_UUID=564d2a1e-0000-1111-2222-333344445555 27000\nVENDOR acmelmd\n", kind(LicenceVM), false},
		{"a VM by its own number", "SERVER lic01 VM_UUID=564D2A1E-0000-1111-2222-333344445555 27000\nVENDOR acmelmd\n", []LicenceHost{{Kind: LicenceVM, Value: "564d2a1e-0000-1111-2222-333344445555"}}, false},
		{"the same without the signs", "SERVER lic01 VM_UUID=564D2A1E000011112222333344445555 27000\nVENDOR acmelmd\n", []LicenceHost{{Kind: LicenceVM, Value: "564d2a1e-0000-1111-2222-333344445555"}}, false},
		{"a VM by something that is no such number", "SERVER lic01 VM_UUID=00000000-0000-0000-0000-000000000000 27000\nVENDOR acmelmd\n", kind(LicenceVM), false},
		{"a machine beside this one", "SERVER lic01 LMB_ETHER=001122aabbcc 27000\nVENDOR acmelmd\n", kind(LicenceOther), false},
		{"a machine that is no VM", "SERVER lic01 PHY_ETHER=001122aabbcc 27000\nVENDOR acmelmd\n", kind(LicencePhysical), false},
		{"several, any of them will do", "SERVER lic01 \"001122aabbcc 001122aabbdd\" 27000\nVENDOR acmelmd\n", append(mac("00:11:22:aa:bb:cc"), mac("00:11:22:aa:bb:dd")...), false},
		{"three servers, one of them this", "SERVER a 001122000001 27000\nSERVER LIC01 001122000002 27000\nSERVER c 001122000003 27000\nVENDOR acmelmd\n", mac("00:11:22:00:00:02"), false},
		{"three servers under other names", "SERVER a 001122000001\nSERVER b 001122000002\nSERVER c 001122000003\nVENDOR acmelmd\n", append(append(mac("00:11:22:00:00:01"), mac("00:11:22:00:00:02")...), mac("00:11:22:00:00:03")...), false},
		{"an old number", "SERVER lic01 #170482342 27000\nVENDOR acmelmd\n", kind(LicenceOther), false},
		{"a file of a program without a server", "FEATURE cad acmelmd 1.0 permanent uncounted HOSTID=001122aabbcc SIGN=00\n", nil, true},
		{"no licence file", "server {\n  listen 80;\n}\nserver this is text\n", nil, true},
	} {
		got, ok := FlexNetHosts(c.text, "lic01.example.org")
		if ok == c.no || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %+v, want %+v", c.why, ok, got, c.want)
		}
	}
	if got := LicenceFiles(`/opt/flexlm/lmgrd -c /opt/flexlm/a.lic:/opt/flexlm/licenses:27000@other -l /var/log/lm.log`, ":"); !reflect.DeepEqual(got, []string{"/opt/flexlm/a.lic", "/opt/flexlm/licenses"}) {
		t.Errorf("files %q", got)
	}
	if got := LicenceFiles(`"C:\flex lm\lmgrd.exe" -z -c "C:\flex lm\a.lic;D:\lic"`, ";"); !reflect.DeepEqual(got, []string{`C:\flex lm\a.lic`, `D:\lic`}) {
		t.Errorf("files %q", got)
	}
	got := CleanHosts([]LicenceHost{{Kind: LicenceVM, Value: "x"}, {Kind: LicencePhysical, Value: "564d2a1e-0000-1111-2222-333344445555"}, {Kind: LicenceMAC, Value: "no"}, {Kind: "?"}, {Kind: LicenceMAC, Value: "001122AABBCC"}})
	if want := append(append(mac("00:11:22:aa:bb:cc"), kind(LicencePhysical)...), kind(LicenceVM)...); !reflect.DeepEqual(got, want) {
		t.Errorf("cleaned %+v", got)
	}
}
