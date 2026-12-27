package main

import (
	"fmt"
	"testing"
)

func TestRoutersInTheRouteTable(t *testing.T) {
	text := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t010200C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"eth0\t000200C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n" +
		"eth0\t0000000A\t010200C0\t0003\t0\t0\t0\t000000FF\t0\t0\t0\n" +
		"eth1\t0000A8C0\tFE6433C6\t0003\t0\t0\t0\t0000FFFF\t0\t0\t0\n"
	if got := fmt.Sprint(routersIn(text)); got != "map[eth0:[192.0.2.1] eth1:[198.51.100.254]]" {
		t.Error(got)
	}
}
