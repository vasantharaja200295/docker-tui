package main

// This file measures the containers, and has the Stats tab with its graphs.

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"math"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

const (
	measureEvery = 2 * time.Second
	keepStats    = 10 * time.Minute
	oldStats     = 10 * time.Second // after this time without data, a number is not correct any more
)

// ---------- Docker API ----------

// "docker stats" rounds its numbers too much to calculate a speed. The API of Docker gives
// exact numbers. "docker system dial-stdio" connects to the same Docker as all other commands.
var engine = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
	MaxConnsPerHost: 1, // each connection is one docker process
	DialContext: func(context.Context, string, string) (net.Conn, error) {
		cmd := dockerCmd(context.Background(), "system", "dial-stdio")
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		return &cmdConn{in, out, cmd}, cmd.Start()
	},
}}

// cmdConn uses the input and output of a command as a network connection.
type cmdConn struct {
	io.WriteCloser
	out io.Reader
	cmd *exec.Cmd
}

func (c *cmdConn) Read(b []byte) (int, error) { return c.out.Read(b) }
func (c *cmdConn) Close() error {
	_ = c.WriteCloser.Close()
	_ = c.cmd.Process.Kill()
	go c.cmd.Wait()
	return nil
}
func (*cmdConn) LocalAddr() net.Addr              { return &net.UnixAddr{} }
func (*cmdConn) RemoteAddr() net.Addr             { return &net.UnixAddr{} }
func (*cmdConn) SetDeadline(time.Time) error      { return nil } // the client has a timeout
func (*cmdConn) SetReadDeadline(time.Time) error  { return nil }
func (*cmdConn) SetWriteDeadline(time.Time) error { return nil }

// rawStats has the counters of one container. Most of them only go up.
type rawStats struct {
	Read time.Time
	CPU  struct {
		Usage struct {
			Total float64 `json:"total_usage"`
		} `json:"cpu_usage"`
		System float64 `json:"system_cpu_usage"`
		Online float64 `json:"online_cpus"`
	} `json:"cpu_stats"`
	Memory struct {
		Usage, Limit float64
		Stats        map[string]float64
	} `json:"memory_stats"`
	Networks map[string]struct {
		In  float64 `json:"rx_bytes"`
		Out float64 `json:"tx_bytes"`
	}
	Disk struct {
		Bytes []struct {
			Op    string
			Value float64
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

func (r *rawStats) network() (in, out float64) {
	for _, n := range r.Networks {
		in, out = in+n.In, out+n.Out
	}
	return in, out
}

func (r *rawStats) disk() (read, write float64) {
	for _, b := range r.Disk.Bytes {
		switch strings.ToLower(b.Op) {
		case "read":
			read += b.Value
		case "write":
			write += b.Value
		}
	}
	return read, write
}

func loadStats(ids []string) (map[string]*rawStats, error) {
	all := map[string]*rawStats{}
	for _, id := range ids {
		res, err := engine.Get("http://docker/containers/" + id + "/stats?stream=false&one-shot=true")
		if err != nil {
			return nil, err
		}
		r := &rawStats{}
		err = json.NewDecoder(res.Body).Decode(r)
		_, _ = io.Copy(io.Discard, res.Body) // the connection can be used again only after its end
		res.Body.Close()
		if res.StatusCode != http.StatusOK || err != nil || r.Read.IsZero() {
			continue // the container stopped or went away
		}
		all[id] = r
	}
	return all, nil
}

// ---------- History ----------

// sample is one measurement. The CPU is in percent of one CPU, all others are in bytes or bytes per second.
type sample struct {
	at                                  time.Time
	cpu, memory, in, out, read, written float64
}

type history struct {
	last    *rawStats
	limit   float64 // memory that the container can use
	samples []sample
}

func (h *history) add(s sample) {
	h.samples = append(h.samples, s)
	h.samples = slices.DeleteFunc(h.samples, func(old sample) bool { return s.at.Sub(old.at) > keepStats })
}

// now is the last measurement, or nil if there is no new one.
func (h *history) now() *sample {
	if h == nil || len(h.samples) == 0 || time.Since(h.samples[len(h.samples)-1].at) > oldStats {
		return nil
	}
	return &h.samples[len(h.samples)-1]
}

// compare calculates the load between two measurements. It returns false if that is not possible.
func (r *rawStats) compare(old *rawStats, at time.Time) (sample, bool) {
	if old == nil || r.CPU.Usage.Total < old.CPU.Usage.Total { // new, or started again
		return sample{}, false
	}
	seconds := r.Read.Sub(old.Read).Seconds()
	if seconds <= 0 || seconds > oldStats.Seconds() {
		return sample{}, false
	}
	rate := func(now, before float64) float64 { return max(0, now-before) / seconds }
	s := sample{at: at}
	if system := r.CPU.System - old.CPU.System; system > 0 {
		s.cpu = (r.CPU.Usage.Total - old.CPU.Usage.Total) / system * r.CPU.Online * 100
	}
	// Linux keeps files in free memory. Docker does not count them, because Linux can use that memory again.
	files := r.Memory.Stats["inactive_file"]
	if v, ok := r.Memory.Stats["total_inactive_file"]; ok {
		files = v
	}
	s.memory = max(0, r.Memory.Usage-files)
	in, out := r.network()
	oldIn, oldOut := old.network()
	s.in, s.out = rate(in, oldIn), rate(out, oldOut)
	read, written := r.disk()
	oldRead, oldWritten := old.disk()
	s.read, s.written = rate(read, oldRead), rate(written, oldWritten)
	return s, true
}

type statsMsg struct {
	all map[string]*rawStats
	at  time.Time
	err error
}

func (m *model) measure() tea.Cmd {
	if m.downErr != nil || !m.loaded {
		return after(measureEvery, measureMsg{})
	}
	var ids []string
	for _, c := range m.containers {
		if c.running() {
			ids = append(ids, c.ID)
		}
	}
	return func() tea.Msg {
		all, err := loadStats(ids)
		return statsMsg{all, time.Now(), err}
	}
}

func (m *model) takeStats(msg statsMsg) {
	if msg.err != nil {
		return // the regular refresh tells if Docker is off
	}
	for id := range m.stats {
		if !slices.ContainsFunc(m.containers, func(c *Container) bool { return c.ID == id }) {
			delete(m.stats, id)
		}
	}
	total, ready := sample{at: msg.at}, len(msg.all) == 0
	for id, raw := range msg.all {
		h := m.stats[id]
		if h == nil {
			h = &history{}
			m.stats[id] = h
		}
		s, ok := raw.compare(h.last, msg.at)
		h.last, h.limit = raw, raw.Memory.Limit
		if !ok {
			continue
		}
		h.add(s)
		ready = true
		total.cpu += s.cpu
		total.memory += s.memory
		total.in += s.in
		total.out += s.out
		total.read += s.read
		total.written += s.written
	}
	if ready {
		m.total.add(total)
	}
}

// ---------- Graphs ----------

// bytesText writes a size with a maximum of three digits, for example "2.3 MB".
func bytesText(n float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 999.5 && i < len(units)-1 {
		n /= 1000
		i++
	}
	if i > 0 && n < 9.95 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", n), ".0") + " " + units[i]
	}
	return fmt.Sprintf("%.0f %s", n, units[i])
}

func percentText(n float64) string { return fmt.Sprintf("%.1f%%", n) }

// niceTop finds a round number for the top of a graph. Its half is also easy to read.
func niceTop(v float64) float64 {
	unit := math.Pow(10, math.Floor(math.Log10(v)))
	for _, n := range []float64{1, 2, 4, 6} {
		if v <= n*unit {
			return n * unit
		}
	}
	return 10 * unit
}

// graphSpan is the time that a graph shows. It grows with the data, so that a new graph is not empty.
func graphSpan(samples []sample) time.Duration {
	if len(samples) > 0 {
		age := samples[len(samples)-1].at.Sub(samples[0].at)
		for _, minutes := range []time.Duration{1, 2, 5} {
			if age <= minutes*time.Minute {
				return minutes * time.Minute
			}
		}
	}
	return keepStats
}

// graphColumns finds the highest value for each column. A column without data is -1.
func graphColumns(samples []sample, value func(sample) float64, span time.Duration, n int) []float64 {
	columns := make([]float64, n)
	for i := range columns {
		columns[i] = -1
	}
	if len(samples) == 0 || n == 0 {
		return columns
	}
	step := span / time.Duration(n)
	// Columns start at fixed times. If not, the shape of the graph changes at each measurement.
	end := samples[len(samples)-1].at.Truncate(step).Add(step)
	next, last := 0, -1
	for i := range columns {
		to := end.Add(-step * time.Duration(n-1-i))
		for ; next < len(samples) && samples[next].at.Before(to); next++ {
			if !samples[next].at.Before(to.Add(-step)) {
				columns[i] = max(columns[i], value(samples[next]))
			}
			last = next
		}
		if columns[i] < 0 && last >= 0 && to.Sub(samples[last].at) < oldStats {
			columns[i] = value(samples[last])
		}
	}
	return columns
}

type graph struct {
	title, now string
	color      color.Color
	value      func(sample) float64
	label      func(float64) string
	low        float64 // the smallest top, so that a small load does not look like a large one
}

const graphLabel = 8 // width of the numbers on the left side

// draw returns h+2 lines: the title, the graph, and the time.
func (g graph) draw(samples []sample, w, h int) []string {
	width := max(1, w-graphLabel)
	span := graphSpan(samples)
	columns := graphColumns(samples, g.value, span, width*2)
	top := niceTop(max(g.low, slices.Max(columns)))

	lines := []string{fit(bold(theme.text).Render(g.title)+"  "+g.now, w)}
	// The dots of a braille character, from the bottom to the top.
	dots := [2][4]rune{{0x40, 0x04, 0x02, 0x01}, {0x80, 0x20, 0x10, 0x08}}
	for y := range h {
		text := ""
		switch y {
		case 0:
			text = g.label(top)
		case h / 2:
			text = g.label(top / 2)
		case h - 1:
			text = "0"
		}
		var b strings.Builder
		below := (h - 1 - y) * 4 // dots under this line
		for x := range width {
			char := rune(0x2800)
			for side := range 2 {
				v := columns[x*2+side]
				if v < 0 {
					continue
				}
				height := max(1, int(math.Ceil(v/top*float64(h*4))))
				for i, dot := range dots[side] {
					if below+i < height {
						char |= dot
					}
				}
			}
			if char == 0x2800 {
				char = ' ' // some terminals give the empty braille character no width, and the line moves to the left
			}
			b.WriteRune(char)
		}
		lines = append(lines, fg(theme.faint).Render(fmt.Sprintf("%*s ", graphLabel-1, text))+fg(g.color).Render(b.String()))
	}
	past := fmt.Sprintf("%.0f min ago", span.Minutes())
	return append(lines, strings.Repeat(" ", graphLabel)+fg(theme.faint).Render(spread(past, "now", width)))
}

// graphs draws the four graphs: two in a line, or one if the space is small.
func graphs(samples []sample, memoryNote string, w, height int) []string {
	s := sample{}
	if len(samples) > 0 {
		s = samples[len(samples)-1]
	}
	show := func(c color.Color, text, note string) string {
		return fg(c).Render(text) + fg(theme.dim).Render(note)
	}
	two := func(c color.Color, a string, x float64, b string, y float64) string {
		return fg(c).Render(a + " " + bytesText(x) + "/s  " + b + " " + bytesText(y) + "/s")
	}
	list := []graph{
		{"CPU", show(theme.good, percentText(s.cpu), " of one CPU"), theme.good, func(s sample) float64 { return s.cpu }, func(n float64) string { return fmt.Sprintf("%g%%", n) }, 10},
		{"Memory", show(theme.number, bytesText(s.memory), memoryNote), theme.number, func(s sample) float64 { return s.memory }, bytesText, 1e7},
		{"Network", two(theme.focus, "in", s.in, "out", s.out), theme.focus, func(s sample) float64 { return s.in + s.out }, bytesText, 1e4},
		{"Disk", two(theme.key, "read", s.read, "write", s.written), theme.key, func(s sample) float64 { return s.read + s.written }, bytesText, 1e4},
	}
	const between = 3
	var lines []string
	if one := (w - between) / 2; one >= 36 {
		h := max(4, min(10, height/2-3)) / 2 * 2
		for i := 0; i < len(list); i += 2 {
			left, right := list[i].draw(samples, one, h), list[i+1].draw(samples, one, h)
			for y := range left {
				lines = append(lines, fit(left[y], one+between)+right[y])
			}
			lines = append(lines, "")
		}
		return lines
	}
	for _, g := range list {
		lines = append(append(lines, g.draw(samples, w, 4)...), "")
	}
	return lines
}

func (m *model) statsView(c *Container, w int) []string {
	h := m.stats[c.ID]
	if h.now() == nil {
		return []string{"", fg(theme.dim).Render("Measuring")}
	}
	return graphs(h.samples, " of "+bytesText(h.limit), w, m.detail.Height())
}

// loadOf is the load of a container now, and the memory that it can use.
func (m *model) loadOf(c *Container) (s *sample, limit float64) {
	h := m.stats[c.ID]
	if s = h.now(); s == nil {
		return nil, 0
	}
	return s, h.limit
}
