package main

import (
	"bytes"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	u := parseUnits("Id=a.service\nMemoryCurrent=1024\nTasksCurrent=18446744073709551615\n\nId=b.timer\n", time.Now())
	if len(u) != 2 || u[0].Type != "service" || *u[0].Memory != 1024 || u[0].Tasks != nil {
		t.Fatal(u)
	}
}
func TestCPU(t *testing.T) {
	now := time.Now()
	a := parseUnits("Id=a.service\nInvocationID=x\nCPUUsageNSec=0", now)
	b := parseUnits("Id=a.service\nInvocationID=x\nCPUUsageNSec=500000000", now.Add(time.Second))
	applyCPU(a, b)
	if b[0].CPU == nil || *b[0].CPU != 50 {
		t.Fatal(b)
	}
	b[0].CPU = nil
	b[0].invocation = "y"
	applyCPU(a, b)
	if b[0].CPU != nil {
		t.Fatal("restart not detected")
	}
}
func TestExpression(t *testing.T) {
	p, e := expression(">=50MiB", true)
	if e != nil || !p(50*1024*1024) || p(49*1024*1024) {
		t.Fatal(e)
	}
	if _, e = expression("NaN", false); e == nil {
		t.Fatal("accepted NaN")
	}
}
func TestRender(t *testing.T) {
	var b bytes.Buffer
	if e := render(&b, []Unit{}, "json"); e != nil || b.String() != "[]\n" {
		t.Fatal(b.String(), e)
	}
}
