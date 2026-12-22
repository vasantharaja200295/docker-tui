package main

// This file has the Resources page: the load of all containers, the disk space, and the clean up.

import (
	"cmp"
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// ---------- Data ----------

// diskUse is the disk space that Docker uses.
type diskUse struct {
	images, volumes, cache, containers float64
	memory                             float64 // memory that Docker has, for all containers

	image, volume, container map[string]float64 // sizes by ID, or by name for volumes
	oldSteps                 int                // build cache that you can delete
	oldCache                 float64
}

type diskMsg struct {
	use *diskUse
	err error
}

// parseSize reads the sizes that Docker writes, for example "61.44kB".
func parseSize(s string) float64 {
	s, _, _ = strings.Cut(strings.TrimSpace(s), " ")
	number := strings.TrimRight(s, "BkKMGTi")
	n, _ := strconv.ParseFloat(number, 64)
	for i, unit := range "kMGT" {
		if strings.HasPrefix(strings.Replace(s[len(number):], "K", "k", 1), string(unit)) {
			for range i + 1 {
				n *= 1000
			}
		}
	}
	return n
}

// loadDisk can be slow, because Docker measures each volume on the disk.
func loadDisk() tea.Msg {
	totals, err := docker(2*time.Minute, "system", "df", "--format", "json")
	if err != nil {
		return diskMsg{err: err}
	}
	types, err := jsonLines[struct{ Type, Size string }](totals)
	if err != nil {
		return diskMsg{err: err}
	}
	use := &diskUse{image: map[string]float64{}, volume: map[string]float64{}, container: map[string]float64{}}
	for _, t := range types {
		switch n := parseSize(t.Size); t.Type {
		case "Images":
			use.images = n
		case "Containers":
			use.containers = n
		case "Local Volumes":
			use.volumes = n
		case "Build Cache":
			use.cache = n
		}
	}
	out, err := docker(2*time.Minute, "system", "df", "-v", "--format", "json")
	if err != nil {
		return diskMsg{err: err}
	}
	all, err := jsonLines[struct {
		Images     []struct{ ID, UniqueSize string }
		Containers []struct{ ID, Size string }
		Volumes    []struct{ Name, Size string }
		BuildCache []struct{ InUse, Shared, Size string }
	}](out)
	if err != nil || len(all) == 0 {
		return diskMsg{err: errors.Join(err, errors.New("cannot read the disk space"))}
	}
	for _, i := range all[0].Images {
		use.image[i.ID] = parseSize(i.UniqueSize)
	}
	for _, c := range all[0].Containers {
		use.container[c.ID] = parseSize(c.Size)
	}
	for _, v := range all[0].Volumes {
		use.volume[v.Name] = parseSize(v.Size)
	}
	for _, b := range all[0].BuildCache {
		// An image also uses the shared parts, so they stay on the disk.
		if b.InUse == "false" && b.Shared == "false" {
			use.oldSteps++
			use.oldCache += parseSize(b.Size)
		}
	}
	if text, err := docker(15*time.Second, "info", "--format", "{{.MemTotal}}"); err == nil {
		use.memory = parseSize(text)
	}
	return diskMsg{use: use}
}

func (m *model) refreshDisk() tea.Cmd {
	if m.diskBusy {
		return nil
	}
	m.diskBusy, m.diskAt = true, time.Now()
	return loadDisk
}

// ---------- Clean up ----------

type cleanKind struct {
	name, about, effect string
	danger              bool // you cannot get it back
	pick                bool // selected from the start
}

var cleanKinds = []*cleanKind{
	{"Build cache", "Docker keeps the steps of old builds, to make the next build faster.", "The next build is slower. Docker makes the cache again.", false, true},
	{"Old image parts", "Images with no name. They stay when you build an image again.", "Nothing uses them.", false, true},
	{"Unused images", "Images that no container uses.", "You must download or build them again when you need them.", false, false},
	{"Stopped containers", "Containers that do not run now.", "The containers go away, with the files that they wrote. The data in volumes stays.", true, false},
	{"Unused volumes", "Volumes that no container uses.", "The data is lost, for example all the tables of a database. You cannot get it back.", true, false},
}

func defaultPicks() map[*cleanKind]bool {
	picks := map[*cleanKind]bool{}
	for _, k := range cleanKinds {
		picks[k] = k.pick
	}
	return picks
}

// cleanItem is one thing to delete, with the command that deletes only this thing.
type cleanItem struct {
	name string
	size float64
	args []string
}

func (m *model) cleanItems(k *cleanKind) (list []cleanItem) {
	use := m.disk
	if use == nil {
		return nil
	}
	switch k {
	case cleanKinds[0]:
		if use.oldSteps > 0 {
			list = append(list, cleanItem{fmt.Sprintf("%d build steps", use.oldSteps), use.oldCache, []string{"builder", "prune", "-a", "-f"}})
		}
	case cleanKinds[1], cleanKinds[2]:
		counted := map[string]bool{}
		for _, i := range m.images {
			if i.unnamed() != (k == cleanKinds[1]) || len(m.imageUsers(i)) > 0 {
				continue
			}
			size := use.image[i.ID]
			if counted[i.ID] { // a second name of the same image
				size = 0
			}
			counted[i.ID] = true
			list = append(list, cleanItem{i.name(), size, []string{"image", "rm", i.ref()}})
		}
	case cleanKinds[3]:
		for _, c := range m.containers {
			if s := c.State.Status; s == "exited" || s == "created" || s == "dead" {
				list = append(list, cleanItem{c.fullName(), use.container[c.ID], []string{"rm", c.ID}})
			}
		}
	case cleanKinds[4]:
		for _, v := range m.volumes {
			if len(m.volumeUsers(v)) == 0 {
				list = append(list, cleanItem{v.title(), use.volume[v.Name], []string{"volume", "rm", v.Name}})
			}
		}
	}
	return list
}

func sizeOf(list []cleanItem) (n float64) {
	for _, i := range list {
		n += i.size
	}
	return n
}

func (m *model) resourceActions(k *cleanKind) []action {
	var list []action
	if k != nil {
		label := "select"
		if m.picks[k] {
			label = "do not select"
		}
		list = append(list, action{"Space", label, func() tea.Cmd { m.picks[k] = !m.picks[k]; return nil }})
	}
	var size float64
	for _, k := range cleanKinds {
		if m.picks[k] {
			size += sizeOf(m.cleanItems(k))
		}
	}
	return append(list, action{"c", "clean up " + bytesText(size), m.askCleanPicks})
}

// askCleanPicks deletes only the items that the user sees now, not items that come later.
func (m *model) askCleanPicks() tea.Cmd {
	if m.busy["clean"] != "" {
		return m.say("Wait, Docker is cleaning up")
	}
	var items []cleanItem
	var parts []string
	danger := false
	for _, k := range slices.Backward(cleanKinds) { // the most important text is first
		list := m.cleanItems(k)
		if !m.picks[k] || len(list) == 0 {
			continue
		}
		items = append(items, list...)
		danger = danger || k.danger
		var names []string
		for _, i := range list {
			names = append(names, i.name)
		}
		parts = append(parts, k.name+": "+strings.Join(names, ", ")+".\n"+k.effect)
	}
	if len(items) == 0 {
		return m.say("There is nothing to clean up in your selection")
	}
	size := bytesText(sizeOf(items))
	m.confirm = &confirm{title: "Delete these items (" + size + ")?", body: strings.Join(parts, "\n\n"), yes: "Delete", danger: danger,
		run: func() tea.Cmd {
			m.picks = defaultPicks()
			return m.do("clean", "cleaning up", "Clean up is done", func() error {
				var problems []error
				for _, i := range items {
					if _, err := docker(5*time.Minute, i.args...); err != nil {
						problems = append(problems, fmt.Errorf("%s: %w", i.name, err))
					}
				}
				return errors.Join(problems...)
			})
		}}
	return nil
}

func (m *model) cleanDetails(d *details, k *cleanKind) {
	d.line(fg(theme.text).Render(k.about))
	d.heading("What happens if you delete them")
	c := theme.text
	if k.danger {
		c = theme.bad
	}
	d.line(fg(c).Render(k.effect))
	d.heading("Items")
	list := m.cleanItems(k)
	switch {
	case m.disk == nil:
		d.line(fg(theme.dim).Render("Measuring"))
	case len(list) == 0:
		d.line(fg(theme.dim).Render("None"))
	}
	for _, i := range list {
		d.line(fg(theme.text).Render(i.name) + fg(theme.dim).Render("  "+bytesText(i.size)))
	}
}

// ---------- Overview ----------

type tableRow struct {
	name  string
	cells [2]string
	order float64
}

// table shows the rows with the highest numbers.
func table(title, second, third string, rows []tableRow, w int) []string {
	const show, cell = 5, 11
	slices.SortStableFunc(rows, func(a, b tableRow) int { return cmp.Compare(b.order, a.order) })
	name := max(1, w-2*cell)
	lines := []string{fit(bold(theme.text).Render(title), name) + fg(theme.faint).Render(fmt.Sprintf("%*s%*s", cell, second, cell, third))}
	for _, r := range rows[:min(show, len(rows))] {
		lines = append(lines, fg(theme.text).Render(fit(r.name, name))+fg(theme.dim).Render(fmt.Sprintf("%*s%*s", cell, r.cells[0], cell, r.cells[1])))
	}
	if len(rows) == 0 {
		lines = append(lines, fg(theme.dim).Render(fit("None", w)))
	}
	return lines
}

func (m *model) resourceDetails(d *details) {
	running := 0
	var active, large []tableRow
	for _, c := range m.containers {
		if !c.running() {
			continue
		}
		running++
		if s, _ := m.loadOf(c); s != nil {
			active = append(active, tableRow{c.title(), [2]string{percentText(s.cpu), bytesText(s.memory)}, s.cpu})
		}
	}
	d.line(fg(theme.text).Render(fmt.Sprintf("%d of %d containers run.", running, len(m.containers))))
	d.lines = append(d.lines, "")
	note := ""
	if m.disk != nil && m.disk.memory > 0 {
		note = " of " + bytesText(m.disk.memory)
	}
	d.lines = append(d.lines, graphs(m.total.samples, note, d.w, m.detail.Height()-14)...)

	use := m.disk
	if use == nil {
		text := "Measuring the disk space"
		if m.diskErr != nil {
			text = "Cannot measure the disk space. " + explain(m.diskErr)
		}
		d.line(fg(theme.dim).Render(text))
		return
	}
	d.diskBar(use)

	for _, i := range m.images {
		if !slices.ContainsFunc(large, func(r tableRow) bool { return r.name == i.name() }) {
			large = append(large, tableRow{i.name(), [2]string{"image", bytesText(use.image[i.ID])}, use.image[i.ID]})
		}
	}
	for _, v := range m.volumes {
		large = append(large, tableRow{v.title(), [2]string{"volume", bytesText(use.volume[v.Name])}, use.volume[v.Name]})
	}
	d.lines = append(d.lines, "")
	const between = 3
	one := (d.w - between) / 2
	if one < 36 {
		d.lines = append(d.lines, table("Most active", "CPU", "Memory", active, d.w)...)
		d.lines = append(append(d.lines, ""), table("Largest", "Kind", "Size", large, d.w)...)
		return
	}
	left, right := table("Most active", "CPU", "Memory", active, one), table("Largest", "Kind", "Size", large, one)
	for y := range max(len(left), len(right)) {
		l, r := "", ""
		if y < len(left) {
			l = left[y]
		}
		if y < len(right) {
			r = right[y]
		}
		d.lines = append(d.lines, fit(l, one+between)+r)
	}
}

func (d *details) diskBar(use *diskUse) {
	parts := []struct {
		name  string
		size  float64
		color color.Color
	}{{"images", use.images, theme.focus}, {"volumes", use.volumes, theme.number}, {"build cache", use.cache, theme.key}, {"containers", use.containers, theme.warn}}
	total := use.images + use.volumes + use.cache + use.containers
	d.line(bold(theme.text).Render("Disk space") + "  " + fg(theme.text).Render(bytesText(total)) + fg(theme.dim).Render(" used by Docker"))
	if total == 0 {
		return
	}
	bar, used := "", 0
	legend := []string{""}
	sum := 0.0
	for _, p := range parts {
		if p.size == 0 {
			continue
		}
		// Each part gets a minimum of one cell. The rounding never makes the bar longer than the line.
		sum += p.size
		n := min(max(1, int(sum/total*float64(d.w)+0.5)-used), d.w-used)
		used += n
		block := lipgloss.NewStyle().Background(p.color)
		bar += block.Render(strings.Repeat(" ", n))
		text := block.Render(" ") + fg(theme.dim).Render(" "+p.name+" ") + fg(theme.text).Render(bytesText(p.size)) + "   "
		if ansi.StringWidth(legend[len(legend)-1]+text) > d.w {
			legend = append(legend, "")
		}
		legend[len(legend)-1] += text
	}
	d.lines = append(d.lines, bar)
	d.lines = append(d.lines, legend...)
}
