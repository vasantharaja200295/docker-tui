package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestSizes(t *testing.T) {
	for text, want := range map[string]float64{"0B": 0, "116B": 116, "61.44kB": 61440, "1.07GB": 1.07e9, "2TB": 2e12, "28.7kB (virtual 1GB)": 28700, "": 0, "12193513472\n": 12193513472} {
		if got := parseSize(text); got < want*0.999 || got > want*1.001 {
			t.Errorf("parseSize(%q) = %v", text, got)
		}
	}
	for n, want := range map[float64]string{0: "0 B", 999: "999 B", 1000: "1 KB", 2340: "2.3 KB", 9960: "10 KB", 999_700: "1 MB", 4.12e8: "412 MB", 1.22e10: "12 GB"} {
		if got := bytesText(n); got != want {
			t.Errorf("bytesText(%v) = %q, not %q", n, got, want)
		}
	}
	for v, want := range map[float64]float64{10: 10, 11: 20, 38: 40, 55: 60, 61: 100, 4.12e8: 6e8} {
		if got := niceTop(v); got != want {
			t.Errorf("niceTop(%v) = %v", v, got)
		}
	}
}

func TestCompare(t *testing.T) {
	raw := func(second int, cpu, system, in float64) *rawStats {
		r := &rawStats{Read: time.Unix(int64(second), 0)}
		r.CPU.Usage.Total, r.CPU.System, r.CPU.Online = cpu, system, 12
		r.Memory.Usage, r.Memory.Stats = 500, map[string]float64{"inactive_file": 100}
		r.Networks = map[string]struct {
			In  float64 `json:"rx_bytes"`
			Out float64 `json:"tx_bytes"`
		}{"eth0": {In: in}}
		return r
	}
	old := raw(10, 1e9, 100e9, 1000)
	// 2 seconds on 12 CPUs are 24 seconds of system time. One second of work is 50% of one CPU.
	s, ok := raw(12, 2e9, 124e9, 5000).compare(old, time.Now())
	if !ok || s.cpu < 49.9 || s.cpu > 50.1 || s.memory != 400 || s.in != 2000 {
		t.Errorf("%v %+v", ok, s)
	}
	if _, ok := raw(12, 5, 124e9, 0).compare(old, time.Now()); ok {
		t.Error("a container that started again must not have a load from before")
	}
	if _, ok := raw(100, 2e9, 1e12, 0).compare(old, time.Now()); ok {
		t.Error("the last measurement is too old")
	}
}

func TestGraph(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	var list []sample
	for i := range 31 { // one minute, with one high value
		list = append(list, sample{at: start.Add(time.Duration(i) * 2 * time.Second), cpu: 5})
	}
	list[15].cpu = 38
	cpu := func(s sample) float64 { return s.cpu }
	columns := graphColumns(list, cpu, time.Minute, 30)
	if slices.Max(columns) != 38 || slices.Min(columns) != 5 {
		t.Error(columns)
	}
	if columns := graphColumns(list[:1], cpu, time.Minute, 30); columns[29] != 5 || columns[0] != -1 {
		t.Error("a column without data must stay empty", columns)
	}
	if graphSpan(list) != time.Minute || graphSpan(nil) != keepStats {
		t.Error("wrong time")
	}
	lines := graph{title: "CPU", color: theme.good, value: cpu, label: percentText, low: 10}.draw(list, 40, 6)
	for _, l := range lines {
		if ansi.StringWidth(l) != 40 {
			t.Errorf("%q is not 40 wide", l)
		}
		if strings.ContainsRune(l, 0x2800) {
			t.Errorf("%q has an empty braille character", l)
		}
	}
	if len(lines) != 8 || !strings.Contains(lines[1], "40.0%") {
		t.Error(lines)
	}
	graph{color: theme.good, value: cpu, label: percentText, low: 10}.draw(nil, 5, 4) // must not crash
}

func TestCleanItems(t *testing.T) {
	m := newModel(t.TempDir())
	stopped := testContainer("postgres", nil, "5432/tcp", "1")
	stopped.ID, stopped.State.Status = "c1", "exited"
	stopped.Mounts = append(stopped.Mounts, struct{ Type, Name, Source, Destination string }{Type: "volume", Name: "used"})
	running := testContainer("redis", nil, "6379/tcp", "2")
	m.containers = []*Container{stopped, running}
	m.images = []*Image{{ID: "i1", Repository: "postgres", Tag: "latest"}, {ID: "i2", Repository: "mongo", Tag: "8"}, {ID: "i2", Repository: "mongo", Tag: "latest"}, {ID: "i3", Repository: "<none>", Tag: "<none>"}}
	m.images[0].ID, stopped.Image = "i1", "i1"
	m.volumes = []*Volume{{Name: "used"}, {Name: "old"}}
	m.disk = &diskUse{image: map[string]float64{"i2": 100, "i3": 7}, volume: map[string]float64{"old": 5}}
	want := []string{"", "image rm i3", "image rm mongo:8, image rm mongo:latest", "rm c1", "volume rm old"}
	for i, k := range cleanKinds {
		var got []string
		for _, item := range m.cleanItems(k) {
			got = append(got, strings.Join(item.args, " "))
		}
		if text := strings.Join(got, ", "); text != want[i] {
			t.Errorf("%s: %q, not %q", k.name, text, want[i])
		}
		if k.danger && m.picks[k] {
			t.Errorf("%s must not be selected from the start", k.name)
		}
	}
	if n := sizeOf(m.cleanItems(cleanKinds[2])); n != 100 {
		t.Error("an image with two names has only one size", n)
	}
}
