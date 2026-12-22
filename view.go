package main

// This file draws the screen.

import (
	"fmt"
	"image/color"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	formWidth   = 64
	narrowWidth = 84 // below this width, the app shows one side at a time
	minWidth    = 44
	minHeight   = 12
)

// ---------- Colors ----------

var theme struct {
	text, dim, faint, line, focus, accent, onAccent, brand, onBrand, sel, key, good, bad, onBad, warn, number color.Color
}

func setTheme(dark bool) {
	pick := func(light, darkColor string) color.Color {
		return lipgloss.LightDark(dark)(lipgloss.Color(light), lipgloss.Color(darkColor))
	}
	theme.text = pick("#24232E", "#E4E2F0")
	theme.dim = pick("#625F78", "#9894B0")
	theme.faint = pick("#8E8BA3", "#6C6885")
	theme.line = pick("#C9C6D8", "#46425C")
	theme.focus = pick("#1B7FB8", "#5FB3E0")
	theme.accent = pick("#6A3FE0", "#7D56F4")
	theme.onAccent = lipgloss.Color("#FFFFFF")
	theme.brand = pick("#1D74C9", "#6CB6FF")
	theme.onBrand = pick("#FFFFFF", "#0B1622")
	theme.sel = pick("#E6DFFB", "#2E2348")
	theme.key = pick("#0F7A86", "#7FE0E8")
	theme.good = pick("#1A7F4B", "#3DD68C")
	theme.bad = pick("#C62F3B", "#FF7070")
	theme.onBad = pick("#FFFFFF", "#2A0A0A")
	theme.warn = pick("#9A6200", "#FFC857")
	theme.number = pick("#A3408F", "#D9A6FF")
}

func fg(c color.Color) lipgloss.Style   { return lipgloss.NewStyle().Foreground(c) }
func bold(c color.Color) lipgloss.Style { return fg(c).Bold(true) }

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m *model) spin() string { return spinner[m.anim%len(spinner)] }

// ---------- Text helpers ----------

// fit makes a line exactly w cells wide.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

// spread puts one text on the left and one on the right. The left text gets shorter first.
func spread(left, right string, w int) string {
	return fit(left, w-ansi.StringWidth(right)) + right
}

func wrap(s string, w int) []string {
	return strings.Split(ansi.Wrap(s, max(1, w), " /,"), "\n")
}

// ---------- Mouse areas ----------

type zone struct {
	x, y, w, h int
	run        func() tea.Cmd
}

func (m *model) addZone(x, y, w, h int, run func()) {
	m.zones = append(m.zones, zone{x, y, w, h, func() tea.Cmd { run(); return nil }})
}

// ---------- Screen ----------

func (m *model) paneWidths() (left, right int) {
	if m.width < narrowWidth {
		if m.rightFocus {
			return 0, m.width
		}
		return m.width, 0
	}
	if m.layout.Hidden && m.rightFocus {
		return 0, m.width
	}
	left = max(34, min(54, m.width*36/100))
	if m.layout.Sidebar > 0 {
		left = m.clampSidebar(m.layout.Sidebar)
	}
	return left, m.width - left
}

func (m *model) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "Docker"
	m.zones = nil
	switch {
	case m.width == 0:
		return v
	case m.width < minWidth || m.height < minHeight:
		v.SetContent(fit("Make the window larger", m.width))
		return v
	}

	lines := []string{m.header(), fg(theme.line).Render(strings.Repeat("─", m.width)), m.keyLine()}
	h := m.height - len(lines) - 1
	if m.downErr != nil || !m.loaded {
		lines = append(lines, lipgloss.Place(m.width, h, lipgloss.Center, lipgloss.Center, m.downScreen()))
	} else {
		left, right := m.paneWidths()
		var panes []string
		if left > 0 {
			panes = append(panes, m.leftPane(left, h, len(lines)))
		}
		if right > 0 {
			panes = append(panes, m.rightPane(left, right, h, len(lines)))
		}
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, panes...))
	}
	lines = append(lines, m.statusLine())
	screen := strings.Join(lines, "\n")
	if box := m.box(); box != "" {
		x := max(0, (m.width-lipgloss.Width(box))/2)
		y := max(0, (m.height-lipgloss.Height(box))/2)
		screen = lipgloss.NewCompositor(lipgloss.NewLayer(screen), lipgloss.NewLayer(box).X(x).Y(y).Z(1)).Render()
	} else if s := m.typingIn(); s != nil && s.back == 0 && !s.term.CursorHidden() {
		left, _ := m.paneWidths()
		at := s.term.CursorPosition()
		v.Cursor = tea.NewCursor(left+2+min(at.X, m.detail.Width()-1), 6+at.Y)
	}
	v.SetContent(screen)
	return v
}

// badge is a label with a background color.
func badge(text string, front, back color.Color) string {
	return bold(front).Background(back).Render(" " + text + " ")
}

// engineState is a box with the state of Docker.
func (m *model) engineState() string {
	engine := "Engine "
	if m.width < narrowWidth {
		engine = ""
	}
	switch {
	case m.starts:
		return badge(m.spin()+" "+engine+"starting", theme.onBrand, theme.warn)
	case !m.loaded:
		return badge(m.spin()+" "+engine+"connecting", theme.onBrand, theme.warn)
	case m.downErr != nil && dockerIsDown(m.downErr):
		return badge(engine+"stopped", theme.onBad, theme.bad)
	case m.downErr != nil:
		return badge(engine+"error", theme.onBad, theme.bad)
	}
	return badge(engine+"running", theme.onBrand, theme.good)
}

func (m *model) header() string {
	right := m.engineState() + fg(theme.line).Render("  │  ") + bold(theme.key).Render("?") + fg(theme.dim).Render(" Help ")
	m.addZone(m.width-7, 0, 7, 1, func() { m.help = true })

	pages := []struct {
		icon, name string
		count      int
	}{
		{iconContainers, "Containers", len(m.containers)}, {iconImage, "Images", len(m.images)}, {iconVolume, "Volumes", len(m.volumes)},
		{iconNetwork, "Networks", len(m.networks)}, {iconBuild, "Builds", -1}, {iconHub, "Hub", -1}, {iconResources, "Resources", -1},
	}
	// Use the longest form that fits: with counts, without counts, without icons, numbers only.
	for form := range 4 {
		line := badge(icon(iconDocker)+"Docker", theme.onBrand, theme.brand) + "  "
		x := ansi.StringWidth(line)
		var zones []zone
		for i, p := range pages {
			active := page(i) == m.page
			text := fmt.Sprintf("%d %s", i+1, p.name)
			switch {
			case form < 2:
				text = fmt.Sprintf("%d %s%s", i+1, icon(p.icon), p.name)
			case form == 3 && !active:
				text = fmt.Sprint(i + 1)
			}
			if form == 0 && p.count >= 0 {
				text += fmt.Sprintf(" %d", p.count)
			}
			part := fg(theme.dim).Render(" " + text + " ")
			if active {
				part = badge(text, theme.onAccent, theme.accent)
			}
			w := ansi.StringWidth(part)
			zones = append(zones, zone{x, 0, w, 1, func() tea.Cmd { return m.openPage(page(i)) }})
			line, x = line+part, x+w
		}
		if x+ansi.StringWidth(right)+2 <= m.width || form == 3 {
			m.zones = append(m.zones, zones...)
			return spread(line, right, m.width)
		}
	}
	return ""
}

func keyHint(key, label string) string {
	return bold(theme.key).Render(key) + " " + fg(theme.dim).Render(label)
}

// keyLine shows the keys that work on the selected item.
func (m *model) keyLine() string {
	if s := m.typingIn(); s != nil {
		text := "You type in the shell of " + m.current().container.title()
		if m.activeTab() == tabDatabase {
			text = "You type in the database console of " + m.current().container.title()
		}
		return fit(" "+keyHint("Ctrl+Q", "leave the shell open and go back")+"   "+fg(theme.warn).Render(text), m.width)
	}
	if m.filtering || m.filter.Value() != "" {
		where, hub := "Search the list", m.page == pageHub
		switch {
		case hub:
			where = "Search the versions"
		case m.rightFocus:
			where = "Search the logs"
		}
		if hub {
			m.filter.SetWidth(max(10, min(40, m.width-52)))
			return fit(" "+bold(theme.warn).Render(where)+" "+m.filter.View()+"   "+keyHint("Enter", "search")+"   "+keyHint("Esc", "cancel"), m.width)
		}
		m.filter.SetWidth(max(10, min(40, m.width-40)))
		return fit(" "+bold(theme.warn).Render(where)+" "+m.filter.View()+"   "+keyHint("Esc", "clear"), m.width)
	}
	if m.hubTyping {
		return fit(" "+keyHint("↓", "go to the results")+"   "+keyHint("Esc", "clear"), m.width)
	}
	line, x := " ", 1
	for _, a := range m.actions() {
		hint := keyHint(a.key, a.label)
		w := ansi.StringWidth(hint)
		if x+w > m.width {
			break
		}
		m.zones = append(m.zones, zone{x, 2, w, 1, func() tea.Cmd {
			if m.busy[m.current().key()] != "" {
				return nil
			}
			return a.run()
		}})
		line, x = line+hint+"   ", x+w+3
	}
	return fit(line, m.width)
}

func (m *model) downScreen() string {
	if !m.loaded {
		return fg(theme.dim).Render(m.spin() + " Connecting to Docker")
	}
	if m.starts {
		return bold(theme.warn).Render(m.spin()+" Docker Desktop starts") + "\n\n" + fg(theme.dim).Render("This can take a minute.")
	}
	if text := explain(m.downErr); !dockerIsDown(m.downErr) {
		return bold(theme.bad).Render("Cannot read from Docker") + "\n\n" + fg(theme.text).Render(strings.Join(wrap(text, min(70, m.width-4)), "\n"))
	}
	return bold(theme.text).Render("Docker is not running") + "\n\n" + keyHint("Enter", "start Docker Desktop") + "     " + keyHint("q", "quit")
}

// pane draws a box with its title in the top right corner.
func pane(title string, lines []string, w, h int, focused bool) string {
	border, titleStyle := fg(theme.line), fg(theme.faint)
	if focused {
		border, titleStyle = fg(theme.focus), bold(theme.focus)
	}
	title = ansi.Truncate(title, max(0, w-6), "…")
	var b strings.Builder
	b.WriteString(border.Render("╭"+strings.Repeat("─", max(0, w-5-ansi.StringWidth(title)))+" ") + titleStyle.Render(title) + border.Render(" ─╮"))
	for i := range h - 2 {
		text := ""
		if i < len(lines) {
			text = lines[i]
		}
		b.WriteString("\n" + border.Render("│") + fit(text, w-2) + border.Render("│"))
	}
	b.WriteString("\n" + border.Render("╰"+strings.Repeat("─", w-2)+"╯"))
	return b.String()
}

// ---------- Left side ----------

func (m *model) leftPane(w, h, top int) string {
	var lines []string
	if m.page == pageHub {
		lines = m.hubSearchBar(w - 2)
		m.zones = append(m.zones, zone{1, top + 1, w - 2, len(lines), func() tea.Cmd {
			m.setFocus(false)
			m.hubTyping = true
			return m.hubInput.Focus()
		}})
	}
	head := len(lines)
	inner, sel := h-2-head, m.index[m.page]
	if sel < m.listTop {
		m.listTop = sel
	} else if sel >= m.listTop+inner {
		m.listTop = sel - inner + 1
	}
	m.listTop = max(0, min(m.listTop, len(m.rows)-inner))
	if m.listTop == 1 && sel > 0 && sel < inner {
		m.listTop = 0
	}

	for i := m.listTop; i < min(len(m.rows), m.listTop+inner); i++ {
		r := m.rows[i]
		m.addZone(1, top+1+len(lines), w-2, 1, func() {
			if m.current() == r && r.project != nil {
				m.collapsed[r.project.Name] = !m.collapsed[r.project.Name]
			} else if m.current() == r && r.clean != nil {
				m.picks[r.clean] = !m.picks[r.clean]
			}
			m.selectRow(i)
			m.setFocus(false)
		})
		lines = append(lines, m.drawRow(r, r == m.current(), w-2))
	}
	if len(m.rows) == 0 {
		lines = append(lines, "")
		for _, t := range wrap(m.emptyText(), w-6) {
			lines = append(lines, "  "+fg(theme.dim).Render(t))
		}
	}
	title := [...]string{"Containers", "Images", "Volumes", "Networks", "Builds", "Docker Hub", "Resources"}[m.page]
	return pane(title, lines, w, h, !m.rightFocus || m.dragging)
}

func (m *model) hubSearchBar(w int) []string {
	border := fg(theme.line)
	if m.hubTyping {
		border = fg(theme.accent)
	}
	mark := fg(theme.dim).Render(first(icon(iconSearch), "/ "))
	if m.hubLoading {
		mark = fg(theme.warn).Render(m.spin() + " ")
	}
	m.hubInput.SetWidth(max(1, w-8))
	m.hubInput.SetStyles(textinput.DefaultStyles(m.dark))
	return []string{
		border.Render("╭" + strings.Repeat("─", w-2) + "╮"),
		border.Render("│") + " " + fit(mark+m.hubInput.View(), w-4) + " " + border.Render("│"),
		border.Render("╰" + strings.Repeat("─", w-2) + "╯"),
	}
}

func (m *model) emptyText() string {
	if m.filter.Value() != "" {
		return "Nothing has this text. Press Esc to clear the search."
	}
	switch m.page {
	case pageImages:
		return "No images yet. Press 6 to find one on Docker Hub."
	case pageVolumes:
		return "No volumes yet. A volume keeps the data of a database."
	case pageBuilds:
		return "No builds yet. Press n to build an image from a Dockerfile."
	case pageHub:
		switch {
		case m.hubLoading:
			return "Searching for " + m.hubQuery
		case m.hubErr != nil:
			return "The search did not work. " + explain(m.hubErr)
		}
		return "Docker Hub has no image with the name " + m.hubQuery + ". Press Esc to go back."
	}
	return "No containers yet. Press 6 to find an image on Docker Hub and run it. Or start this app in a folder that has a compose file."
}

// statusMark shows the state with a shape and a color, so that it is clear without color.
func statusMark(c *Container) (string, color.Color) {
	switch {
	case c.crashed():
		return "✗", theme.bad
	case c.running() && c.health() == "unhealthy":
		return "!", theme.bad
	case c.running() && c.health() == "starting", c.State.Status == "paused":
		return "◐", theme.warn
	case c.running():
		return "●", theme.good
	}
	return "○", theme.faint
}

func (m *model) drawRow(r *row, selected bool, w int) string {
	if r.key() == "" {
		return " " + fg(theme.faint).Render(r.text)
	}
	style := func(c color.Color) lipgloss.Style {
		if selected {
			return fg(c).Background(theme.sel)
		}
		return fg(c)
	}
	plain := style(theme.text)
	if selected {
		plain = plain.Bold(true)
	}
	var left, right string
	rightColor := theme.dim
	switch {
	case r.container != nil:
		c := r.container
		mark, markColor := statusMark(c)
		indent := "  "
		if c.label("project") != "" {
			indent = "    "
		}
		left = style(markColor).Render(indent+mark+" ") + plain.Render(c.title())
		if db := c.database(); db != nil {
			left += style(theme.dim).Render("  " + db.name)
		}
		switch {
		case c.State.Status == "restarting":
			right, rightColor = "crash loop", theme.bad
		case c.crashed():
			right, rightColor = "crashed", theme.bad
		case c.State.Status == "paused":
			right, rightColor = "paused", theme.warn
		case !c.running():
			right, rightColor = "stopped", theme.faint
		default:
			var hosts []string
			for _, p := range c.ports() {
				hosts = append(hosts, ":"+p.host)
			}
			right = first(strings.Join(hosts[:min(2, len(hosts))], " "), "running")
		}
	case r.project != nil:
		p := r.project
		arrow := "▾ "
		if m.collapsed[p.Name] || len(p.Containers) == 0 {
			arrow = "▸ "
		}
		left = style(theme.focus).Render(" "+arrow) + style(theme.focus).Bold(true).Render(p.Name)
		if p.Here {
			left += style(theme.dim).Render("  this folder")
		}
		switch {
		case p.Problem != "":
			right, rightColor = "file has an error", theme.bad
		case p.Dockerfile != "":
			right = "Dockerfile"
		case len(p.Containers) == 0:
			right, rightColor = "not started", theme.faint
		default:
			right = fmt.Sprintf("%d of %d on", p.runningCount(), len(p.Containers))
		}
	case r.image != nil:
		used := len(m.imageUsers(r.image)) > 0
		left = style(theme.good).Render("  ● ")
		if !used {
			left = style(theme.faint).Render("  ○ ")
		}
		left += style(theme.focus).Render(imageIcon(r.image.Repository)) + plain.Render(r.image.name())
		right = r.image.Size
	case r.volume != nil:
		left = style(theme.good).Render("  ● ")
		right = "in use"
		if len(m.volumeUsers(r.volume)) == 0 {
			left, right, rightColor = style(theme.faint).Render("  ○ "), "not used", theme.faint
		}
		left += style(theme.focus).Render(icon(iconVolume)) + plain.Render(r.volume.title())
	case r.network != nil:
		users := len(m.networkUsers(r.network))
		left, right = style(theme.good).Render("  ● "), fmt.Sprintf("%d containers", users)
		switch users {
		case 0:
			left, right, rightColor = style(theme.faint).Render("  ○ "), "not used", theme.faint
		case 1:
			right = "1 container"
		}
		left += style(theme.focus).Render(icon(iconNetwork)) + plain.Render(r.network.Name) + style(theme.dim).Render("  "+r.network.Driver)
	case r.build != nil:
		mark, word, c := r.build.state()
		left = style(c).Render("  "+mark+" ") + style(theme.focus).Render(icon(iconBuild)) + plain.Render(r.build.title())
		if word != "done" {
			left += style(c).Render("  " + word)
		}
		right = duration(time.Since(r.build.Created)) + " ago"
	case r.hub != nil:
		left = style(theme.faint).Render("  ○ ")
		if slices.ContainsFunc(m.images, func(i *Image) bool { return i.Repository == r.hub.Name }) {
			left = style(theme.good).Render("  ● ")
		}
		left += style(theme.focus).Render(imageIcon(r.hub.Name)) + plain.Render(r.hub.Name)
		if r.hub.Official {
			left += style(theme.good).Render(" " + first(icon(iconOfficial), "✓"))
		}
		right = ""
		if r.hub.Downloads > 0 {
			right = first(icon(iconDownload), "↓ ") + countText(r.hub.Downloads)
		}
	case r.load:
		left = plain.Render("  Load and disk space")
	case r.clean != nil:
		left = style(theme.faint).Render("  [ ] ")
		if m.picks[r.clean] {
			left = style(theme.good).Render("  [x] ")
		}
		left += plain.Render(r.clean.name)
		if list := m.cleanItems(r.clean); m.disk == nil {
			right = "measuring"
		} else if len(list) == 0 {
			right, rightColor = "nothing", theme.faint
		} else {
			right = bytesText(sizeOf(list))
		}
		if doing := m.busy["clean"]; doing != "" {
			right, rightColor = m.spin()+" "+doing, theme.warn
		}
	}
	if doing := m.busy[r.key()]; doing != "" {
		right, rightColor = m.spin()+" "+doing, theme.warn
	}
	right = style(rightColor).Render(" " + right + " ")
	leftWidth := max(0, w-ansi.StringWidth(right))
	left = ansi.Truncate(left, leftWidth, "…")
	return left + plain.Render(strings.Repeat(" ", max(0, leftWidth-ansi.StringWidth(left)))) + right
}

// ---------- Right side ----------

func (m *model) rightPane(x, w, h, top int) string {
	active := m.activeTab()
	tabs := m.tabs()
	room := w - 10
	for _, t := range tabs {
		room -= len(t) + 5
	}
	side := " " // the space around a label. It goes away if the tabs do not fit.
	if room < -2*len(tabs)-5 {
		side = ""
	}
	line, tx := " ", x+2
	for _, t := range tabs {
		label := t
		if t == tabTask && !m.task.done {
			label = m.spin() + " " + t
		} else if room >= 0 {
			label = icon(tabIcons[t]) + t
		}
		if t == active {
			label = badge(label, theme.onAccent, theme.accent)
		} else {
			label = fg(theme.dim).Render(side + label + side)
		}
		m.addZone(tx, top+1, ansi.StringWidth(label), 1, func() { m.tab = t })
		line += label + " "
		tx += ansi.StringWidth(label) + 1
	}
	m.addZone(x, top+2, w, h-2, func() {
		m.setFocus(true)
		m.typing = m.currentShell() != nil
	})
	if active == tabVersions {
		if t := m.tags[m.current().key()]; t != nil {
			for i := range t.list {
				if y := m.tagTop + i - m.detail.YOffset(); y >= 0 && y < m.detail.Height() {
					m.zones = slices.Insert(m.zones, len(m.zones)-1, zone{x, top + 3 + y, w, 1, func() tea.Cmd {
						m.setFocus(true)
						t.index = i
						return nil
					}})
				}
			}
		}
	}
	position := ""
	if m.detail.TotalLineCount() > m.detail.Height() {
		position = fg(theme.faint).Render(fmt.Sprintf("%3.0f%% ", m.detail.ScrollPercent()*100))
	}
	lines := []string{spread(line, position, w-2), " " + fg(theme.line).Render(strings.Repeat("─", max(0, w-4)))}
	for _, l := range strings.Split(m.detail.View(), "\n") {
		lines = append(lines, " "+l)
	}
	title := "Details"
	if r := m.current(); r != nil {
		switch {
		case r.container != nil:
			title = r.container.title()
		case r.project != nil:
			title = r.project.Name
		case r.image != nil:
			title = r.image.name()
		case r.volume != nil:
			title = r.volume.title()
		case r.network != nil:
			title = r.network.Name
		case r.build != nil:
			title = r.build.title()
		case r.hub != nil:
			title = r.hub.Name
		case r.load:
			title = "All containers"
		case r.clean != nil:
			title = r.clean.name
		}
	}
	return pane(title, lines, w, h, m.rightFocus || m.dragging)
}

// syncDetail puts the correct text in the right side. It keeps the scroll position,
// and it follows new lines only if you look at the end of the log.
func (m *model) syncDetail() {
	_, w := m.paneWidths()
	if w == 0 || m.height == 0 {
		return
	}
	m.detail.SetWidth(max(1, w-4))
	m.detail.SetHeight(max(1, m.height-4-4))
	tab := m.activeTab()
	if s := m.currentShell(); s != nil {
		s.resize(m.detail.Width(), m.detail.Height())
		m.detail.SetContentLines(s.lines())
		m.detail.GotoTop()
		m.detailKey = ""
		return
	}
	key := m.current().key() + tab
	if tab == tabTask {
		key = tab + m.task.title
	}
	isLog := tab == tabLogs || tab == tabTask
	follow := key != m.detailKey || m.detail.AtBottom()
	m.detail.SetContentLines(m.detailLines(tab, m.detail.Width()))
	if isLog && follow {
		m.detail.GotoBottom()
	} else if key != m.detailKey {
		m.detail.GotoTop()
	}
	m.detailKey = key
	if tab == tabVersions && m.current() != nil {
		if t := m.tags[m.current().key()]; t.current() != nil {
			if t.index == 0 {
				m.detail.GotoTop()
			}
			m.detail.EnsureVisible(m.tagTop+t.index, 0, 0)
		}
	}
}

func (m *model) detailLines(tab string, w int) []string {
	r := m.current()
	switch tab {
	case tabTask:
		lines := []string{bold(theme.text).Render(m.task.title), ""}
		lines = append(lines, buildLogView(m.task.lines, w)...)
		switch {
		case !m.task.done:
			return append(lines, "", fg(theme.warn).Render(m.spin()+" Working")+"   "+keyHint("Ctrl+X", "cancel"))
		case m.task.cancel:
			return append(lines, "", bold(theme.warn).Render("Canceled"))
		case m.task.err != nil:
			return append(lines, "", bold(theme.bad).Render("✗ Failed"))
		}
		return append(lines, "", bold(theme.good).Render("✓ Done"))
	case tabLogs:
		filter := ""
		if m.rightFocus {
			filter = m.filter.Value()
		}
		lines := logLinesView(m.logLines, filter, w, m.dark)
		if m.rawLogs {
			lines = rawLogsView(m.logLines, filter, w)
		}
		if len(lines) == 0 {
			text := "No logs yet."
			if filter != "" {
				text = "No line has this text."
			}
			return []string{"", fg(theme.dim).Render(text)}
		}
		return lines
	case tabStats:
		return m.statsView(r.container, w)
	case tabShell, tabDatabase:
		what := "Press Enter to open a shell in this container."
		more := "In the shell, you can run Linux commands, for example: ls, cat, env."
		if tab == tabDatabase {
			what = "Press Enter to open the " + r.container.database().name + " console."
			more = "In the console, you can type queries. You are signed in."
		}
		return append([]string{"", fg(theme.text).Render(what), ""}, wrap(fg(theme.dim).Render(more+" Press Ctrl+Q to come back. The shell stays open until you type exit."), w)...)
	case tabVersions:
		if r != nil {
			return m.hubDetails(r, w)
		}
	case tabSettings:
		lines := []string{fg(theme.dim).Render("Environment variables of this container"), ""}
		for _, e := range slices.Sorted(slices.Values(r.container.Config.Env)) {
			k, v, _ := strings.Cut(e, "=")
			lines = append(lines, wrap(fg(theme.key).Render(k)+fg(theme.faint).Render(" = ")+fg(theme.text).Render(cleanLine(v)), w)...)
		}
		return lines
	case tabCompose:
		var lines []string
		for _, f := range r.project.Files {
			lines = append(lines, fileView(f, w)...)
			lines = append(lines, "")
		}
		return lines
	case tabDockerfile:
		return fileView(r.project.Dockerfile, w)
	}
	d := &details{w: w}
	switch {
	case r == nil:
		d.line(fg(theme.dim).Render("Select something on the left."))
	case r.container != nil:
		m.containerDetails(d, r.container)
	case r.project != nil:
		m.projectDetails(d, r.project)
	case r.image != nil:
		m.imageDetails(d, r.image)
	case r.volume != nil:
		m.volumeDetails(d, r.volume)
	case r.network != nil:
		m.networkDetails(d, r.network)
	case r.build != nil:
		m.buildDetails(d, r.build)
	case r.load:
		m.resourceDetails(d)
	case r.clean != nil:
		m.cleanDetails(d, r.clean)
	}
	return d.lines
}

func (m *model) hubDetails(r *row, w int) []string {
	d := &details{w: w}
	d.line(fg(theme.text).Render(first(r.hub.Description, "This image has no description.")))
	if r.hub.Downloads > 0 {
		d.line(fg(theme.dim).Render(fmt.Sprintf("%s%s downloads   %s%s stars", icon(iconDownload), countText(r.hub.Downloads), icon(iconStar), countText(int64(r.hub.Stars)))))
	}
	if r.hub.Official {
		d.line(fg(theme.good).Render("✓ Official image") + fg(theme.dim).Render(": Docker checks it."))
	} else {
		d.line(fg(theme.warn).Render("Not an official image") + fg(theme.dim).Render(": make sure that you trust "+strings.Split(r.hub.Name, "/")[0]+"."))
	}
	t := m.tags[r.key()]
	if t != nil && t.query != "" {
		d.heading("Versions with " + t.query)
	} else {
		d.heading("Versions")
	}
	switch {
	case t == nil || t.loading:
		d.line(fg(theme.dim).Render(m.spin() + " Loading the versions"))
		return d.lines
	case t.err != nil:
		d.line(fg(theme.bad).Render(explain(t.err)))
		return d.lines
	case len(t.list) == 0:
		d.line(fg(theme.dim).Render("No version has this text. Press Esc to see all."))
		return d.lines
	}
	m.tagTop = len(d.lines)
	name := 12
	for _, tag := range t.list {
		name = max(name, min(ansi.StringWidth(tag.Name), w-34))
	}
	for i, tag := range t.list {
		style, info, mark := fg(theme.text), fg(theme.dim), "  "
		if i == t.index {
			style, info, mark = bold(theme.text).Background(theme.sel), info.Background(theme.sel), "› "
		}
		size := "not for this computer"
		if n := tag.size(); n > 0 {
			size = fit(sizeText(n), 9) + duration(time.Since(tag.Updated)) + " ago"
		}
		line := style.Render(mark+fit(tag.Name, name)) + info.Render("  "+fit(size, 24))
		if m.hasImage(r.hub.Name + ":" + tag.Name) {
			line += info.Foreground(theme.good).Render("✓ you have it")
		}
		d.lines = append(d.lines, ansi.Truncate(line, w, "…"))
	}
	if t.query == "" && len(t.list) >= 100 {
		d.lines = append(d.lines, "", fg(theme.dim).Render("These are the 100 newest. Press Tab, then / to search for others."))
	}
	return d.lines
}

func logView(raw []string, filter string, w int) []string {
	filter = strings.ToLower(filter)
	var lines []string
	for _, l := range raw {
		if filter != "" && !strings.Contains(strings.ToLower(ansi.Strip(l)), filter) {
			continue
		}
		style := fg(theme.text)
		switch {
		case errorWords.MatchString(l):
			style = fg(theme.bad)
		case warnWords.MatchString(l):
			style = fg(theme.warn)
		}
		hasColor := strings.Contains(l, "\x1b[")
		for _, part := range strings.Split(ansi.Hardwrap(l, max(1, w), true), "\n") {
			if !hasColor {
				part = style.Render(part)
			} else {
				part += "\x1b[m"
			}
			lines = append(lines, part)
		}
	}
	return lines
}

func fileView(file string, w int) []string {
	lines := []string{fg(theme.faint).Render(file), ""}
	data, err := os.ReadFile(file)
	if err != nil {
		return append(lines, fg(theme.bad).Render("Cannot read this file: "+err.Error()))
	}
	for i, l := range strings.Split(strings.TrimRight(string(data), "\r\n"), "\n") {
		l = ansi.Strip(cleanLine(l))
		style := fg(theme.text)
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			style = fg(theme.faint)
		} else if k, v, ok := strings.Cut(l, ":"); ok && !strings.ContainsAny(k, `"'/ `+"$") || ok && !strings.ContainsAny(strings.TrimSpace(k), `"'/ -$`) {
			l = fg(theme.focus).Render(k+":") + fg(theme.text).Render(v)
		}
		lines = append(lines, ansi.Truncate(fg(theme.faint).Render(fmt.Sprintf("%3d  ", i+1))+style.Render(l), w, "…"))
	}
	return lines
}

// details collects the lines of the Overview tab.
type details struct {
	w     int
	lines []string
}

func (d *details) line(s string) { d.lines = append(d.lines, wrap(s, d.w)...) }
func (d *details) heading(s string) {
	d.lines = append(d.lines, "", bold(theme.focus).Render(s))
}

func (d *details) pair(label, value string) {
	const labelWidth = 11
	for i, part := range wrap(value, d.w-labelWidth) {
		if i > 0 {
			label = ""
		}
		d.lines = append(d.lines, fg(theme.dim).Render(fit(label, labelWidth))+part)
	}
}

func spark(values []float64) string {
	top := 5.0 // a small load must not look like a large one
	for _, v := range values {
		top = max(top, v)
	}
	var b strings.Builder
	for _, v := range values {
		b.WriteRune([]rune("▁▂▃▄▅▆▇█")[min(7, int(v/top*7.99))])
	}
	return b.String()
}

func (m *model) containerDetails(d *details, c *Container) {
	mark, markColor := statusMark(c)
	d.line(bold(markColor).Render(mark+" ") + fg(theme.text).Render(c.statusText(time.Now())))

	if address := c.address(); address != "" {
		d.heading("Address")
		d.line(fg(theme.key).Render(address))
		switch {
		case !c.running():
			d.line(fg(theme.dim).Render("Start the container to use this address."))
		case c.database() != nil:
			d.line(fg(theme.dim).Render("Use this in your app. Press y to copy it."))
		default:
			d.line(fg(theme.dim).Render("Press o to open it, or y to copy it."))
		}
		if service := c.label("service"); service != "" && c.database() != nil {
			d.line(fg(theme.dim).Render("From other containers in this project, use ") + fg(theme.text).Render(service+":"+c.database().port) + fg(theme.dim).Render("."))
		}
	}
	if c.running() {
		d.heading("Load")
		if s, limit := m.loadOf(c); s != nil {
			var cpu []float64
			samples := m.stats[c.ID].samples
			for _, old := range samples[max(0, len(samples)-40):] {
				cpu = append(cpu, old.cpu)
			}
			d.pair("CPU", fg(theme.text).Render(fmt.Sprintf("%-8s", percentText(s.cpu)))+fg(theme.good).Render(spark(cpu)))
			d.pair("Memory", fg(theme.text).Render(bytesText(s.memory))+fg(theme.dim).Render(" of "+bytesText(limit)))
		} else {
			d.line(fg(theme.dim).Render("Measuring"))
		}
	}
	if ports := c.ports(); len(ports) > 0 {
		d.heading("Ports")
		for _, p := range ports {
			d.line(fg(theme.text).Render("localhost:"+p.host) + fg(theme.dim).Render(" -> ") + fg(theme.text).Render(strings.TrimSuffix(p.container, "/tcp")) + fg(theme.dim).Render(" in the container"))
		}
	}
	if len(c.Mounts) > 0 {
		d.heading("Data")
		for _, mount := range c.Mounts {
			kind, name := "volume", (&Volume{Name: mount.Name}).title()
			if mount.Type != "volume" {
				kind, name = "folder", mount.Source
			}
			d.pair(kind, fg(theme.text).Render(name)+fg(theme.dim).Render(" -> ")+fg(theme.text).Render(mount.Destination))
		}
	}
	if len(c.NetworkSettings.Networks) > 0 {
		d.heading("Networks")
		for _, name := range slices.Sorted(maps.Keys(c.NetworkSettings.Networks)) {
			line := fg(theme.text).Render(name)
			if ip := c.NetworkSettings.Networks[name].IPAddress; ip != "" {
				line += fg(theme.dim).Render(" -> ") + fg(theme.key).Render(ip)
			}
			d.line(line)
		}
	}
	d.heading("About")
	d.pair("Image", fg(theme.text).Render(c.Config.Image))
	d.pair("Name", fg(theme.text).Render(strings.TrimPrefix(c.Name, "/")))
	d.pair("Made", fg(theme.text).Render(duration(time.Since(c.Created))+" ago"))
	restart := "Stays stopped until you start it"
	switch c.HostConfig.RestartPolicy.Name {
	case "always", "unless-stopped":
		restart = "Starts again after a crash, and when Docker starts"
	case "on-failure":
		restart = "Starts again after a crash"
	}
	d.pair("Restart", fg(theme.text).Render(restart))
}

func (m *model) projectDetails(d *details, p *Project) {
	switch {
	case p.Dockerfile != "":
		d.line(fg(theme.text).Render("This folder has a Dockerfile."))
		d.line(fg(theme.dim).Render("Press u to build the image and run it."))
	case len(p.Containers) == 0 && p.Problem == "":
		d.line(fg(theme.text).Render("This project has no containers now."))
		if p.canStart() {
			d.line(fg(theme.dim).Render("Press u to build and start it."))
		} else {
			d.line(fg(theme.dim).Render("Its compose file is not there any more. Press x to remove it from the list."))
		}
	case len(p.Containers) > 0:
		d.line(fg(theme.text).Render(fmt.Sprintf("%d of %d containers run.", p.runningCount(), len(p.Containers))))
	}
	if p.Problem != "" {
		d.heading("The compose file has an error")
		for _, l := range strings.Split(p.Problem, "\n") {
			d.line(fg(theme.bad).Render(l))
		}
	}
	if len(p.Containers) > 0 {
		d.heading("Containers")
		for _, c := range p.Containers {
			mark, markColor := statusMark(c)
			d.line(fg(markColor).Render(mark+" ") + fg(theme.text).Render(c.title()) + fg(theme.dim).Render("  "+c.statusText(time.Now())))
			if s, _ := m.loadOf(c); s != nil && c.running() {
				d.line(fg(theme.dim).Render("    CPU " + percentText(s.cpu) + ", memory " + bytesText(s.memory)))
			}
			if a := c.address(); a != "" && c.running() {
				d.line("    " + fg(theme.key).Render(a))
			}
		}
	}
	d.heading("Folder")
	d.line(fg(theme.text).Render(p.Dir))
}

func (m *model) imageDetails(d *details, i *Image) {
	d.line(fg(theme.text).Render("An image is the template for containers."))
	d.line(fg(theme.dim).Render("Press r to run it as a new container."))
	d.heading("About")
	d.pair("Size", fg(theme.text).Render(i.Size))
	d.pair("Made", fg(theme.text).Render(i.CreatedSince))
	d.pair("ID", fg(theme.dim).Render(shortID(i.ID)))
	usedBy(d, m.imageUsers(i))
}

func (m *model) volumeDetails(d *details, v *Volume) {
	d.line(fg(theme.text).Render("A volume keeps data, also if you delete its container."))
	d.heading("About")
	d.pair("Name", fg(theme.text).Render(v.Name))
	d.pair("Size", fg(theme.text).Render(first(m.sizes[v.Name], "measuring")))
	usedBy(d, m.volumeUsers(v))
}

func usedBy(d *details, names []string) {
	d.heading("Containers that use it")
	if len(names) == 0 {
		d.line(fg(theme.dim).Render("None"))
	}
	for _, n := range names {
		d.line(fg(theme.text).Render(n))
	}
}

// ---------- Bottom line ----------

func (m *model) statusLine() string {
	if m.typingIn() != nil {
		return spread(" "+keyHint("Ctrl+Q", "leave the shell open and go back")+"  "+keyHint("exit", "close the shell"), "", m.width)
	}
	left := " " + keyHint("↑↓", "select") + "  " + keyHint("←→", "tabs") + "  " + keyHint("Tab", "other side") + "  " + keyHint("/", "search") + "  " + keyHint("[ ]", "size") + "  " + keyHint("b", "sidebar") + "  " + keyHint("q", "quit")
	if m.toast != "" {
		left = badge("✓ "+m.toast, theme.onBrand, theme.good)
	}
	right := ""
	if m.task != nil && !m.task.done {
		right = badge(m.spin()+" "+m.task.title, theme.onBrand, theme.warn)
	} else if m.width >= narrowWidth {
		right = fg(theme.faint).Render(ansi.TruncateLeft(m.dir, max(0, ansi.StringWidth(m.dir)-m.width/3), "…") + " ")
	}
	return spread(left, right, m.width)
}

// ---------- Boxes on top ----------

func (m *model) box() string {
	w := min(formWidth, m.width-6)
	frame := func(c color.Color, lines ...string) string {
		if limit := m.height - 4; len(lines) > limit {
			lines = append(lines[:limit-1:limit-1], fg(theme.dim).Render("…"))
		}
		for i := range lines {
			lines[i] = fit(lines[i], w)
		}
		return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c).Padding(0, 1).Render(strings.Join(lines, "\n"))
	}
	message := func(c *confirm, keys string) string {
		titleColor, border := theme.text, theme.focus
		if c.danger {
			titleColor, border = theme.bad, theme.bad
		}
		lines := []string{}
		for _, t := range wrap(c.title, w) {
			lines = append(lines, bold(titleColor).Render(t))
		}
		lines = append(lines, "")
		body := wrap(c.body, w)
		if limit := max(1, m.height-4-len(lines)-2); len(body) > limit {
			body = append(body[:limit-1:limit-1], "…")
		}
		for _, t := range body {
			lines = append(lines, fg(theme.text).Render(t))
		}
		return frame(border, append(lines, "", keys)...)
	}
	switch {
	case m.alert != nil:
		return message(m.alert, keyHint("Enter", "close"))
	case m.confirm != nil:
		return message(m.confirm, keyHint("y", m.confirm.yes)+"     "+keyHint("n", "go back"))
	case m.picker != nil:
		p := m.picker
		lines := []string{bold(theme.text).Render(p.title), ""}
		show := max(1, m.height-10)
		from := max(0, min(p.index-show/2, len(p.items)-show))
		for i := from; i < min(len(p.items), from+show); i++ {
			if i == p.index {
				lines = append(lines, bold(theme.text).Background(theme.sel).Render(fit("› "+p.items[i], w)))
			} else {
				lines = append(lines, fg(theme.text).Render("  "+p.items[i]))
			}
		}
		return frame(theme.focus, append(lines, "", keyHint("Enter", "select")+"     "+keyHint("Esc", "cancel"))...)
	case m.form != nil:
		return frame(theme.focus, m.formLines(w)...)
	case m.help:
		return frame(theme.focus, helpLines()...)
	}
	return ""
}

func (m *model) formLines(w int) []string {
	f := m.form
	lines := []string{bold(theme.text).Render(f.title), ""}
	for i := range f.fields {
		fd := &f.fields[i]
		mark, label := "  ", fg(theme.dim)
		if i == f.focus {
			mark, label = bold(theme.accent).Render("› "), bold(theme.text)
		}
		fd.input.SetWidth(w - 4)
		fd.input.SetStyles(textinput.DefaultStyles(m.dark))
		lines = append(lines, mark+label.Render(fd.label)+fg(theme.faint).Render("  "+fd.hint), "  "+fd.input.View())
		if m.height >= 24 {
			lines = append(lines, "")
		}
	}
	if f.problem != "" {
		for _, t := range wrap(f.problem, w) {
			lines = append(lines, bold(theme.bad).Render(t))
		}
		lines = append(lines, "")
	}
	if f.busy {
		return append(lines, fg(theme.warn).Render(m.spin()+" Docker works on it"))
	}
	keys := keyHint("Enter", f.submitText)
	if len(f.fields) > 1 {
		keys += "     " + keyHint("Tab", "next field")
	}
	return append(lines, keys+"     "+keyHint("Esc", "cancel"))
}

func helpLines() []string {
	lines := []string{bold(theme.text).Render("Help") + fg(theme.dim).Render("   The line at the top shows keys for the selected item."), ""}
	key := func(k, text string) {
		lines = append(lines, bold(theme.key).Render(fit(k, 12))+fg(theme.text).Render(text))
	}
	key("1 to 7", "Containers, images, and the other pages")
	key("↑ ↓", "Select an item, or scroll the right side")
	key("← →", "Change the tab: Overview, Logs, Stats, Shell")
	key("Tab", "Go to the other side")
	key("PgUp PgDn", "Scroll the right side")
	key("/", "Search the list, the logs, or Docker Hub")
	key("Enter", "Open or close a project")
	key("n", "New container, new network, or new build")
	key("[ ]", "Change the size of the sidebar, or drag its border")
	key("b", "Hide the sidebar while you use the right side")
	key("Ctrl+Q", "Leave the shell of a container. It stays open")
	lines = append(lines, "", bold(theme.focus).Render("Words"))
	word := func(k, text string) {
		lines = append(lines, fg(theme.text).Render(fit(k, 12))+fg(theme.dim).Render(text))
	}
	word("Image", "The template that a Dockerfile makes")
	word("Container", "A program that runs from an image")
	word("Project", "All the containers of one compose file")
	word("Volume", "Data that stays if you delete a container")
	word("Network", "Containers in the same network can connect")
	lines = append(lines, "",
		fg(theme.good).Render("●")+" running   "+fg(theme.warn).Render("◐")+" not ready   "+fg(theme.faint).Render("○")+" stopped   "+fg(theme.bad).Render("✗")+" crashed")
	return append(lines, "", keyHint("Any key", "close"))
}
