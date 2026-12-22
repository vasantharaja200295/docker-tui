// docker-tui is a terminal app to manage Docker containers for local development.
package main

// This file has the state of the app and what each key does. view.go draws it.

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	refreshEvery = 2 * time.Second
	maxLogLines  = 2000
)

func main() {
	flag.Usage = func() {
		fmt.Println("docker-tui: manage Docker containers in your terminal.\n\nUsage: docker-tui [folder]\n\nThe folder can have a compose file or a Dockerfile. The default is the current folder.")
	}
	flag.Parse()
	dir, err := filepath.Abs(first(flag.Arg(0), "."))
	if info, statErr := os.Stat(dir); err != nil || statErr != nil || !info.IsDir() {
		fmt.Fprintf(os.Stderr, "docker-tui: %q is not a folder\n", flag.Arg(0))
		os.Exit(2)
	}
	m := newModel(dir)
	_, err = tea.NewProgram(m).Run()
	var wg sync.WaitGroup
	wg.Go(m.logs.close)
	if m.task != nil {
		wg.Go(m.task.stream.close)
	}
	for _, s := range m.shells {
		wg.Go(s.close)
	}
	wg.Wait()
	if err != nil {
		fmt.Fprintln(os.Stderr, "docker-tui:", err)
		os.Exit(1)
	}
}

// ---------- State ----------

type page int

const (
	pageContainers page = iota
	pageImages
	pageVolumes
	pageNetworks
	pageBuilds
	pageHub
	pageResources
	pageCount
)

// row is one line in the left list. A row with no item is a heading.
type row struct {
	text      string // heading text
	project   *Project
	container *Container
	image     *Image
	volume    *Volume
	network   *Network
	build     *Build
	hub       *HubImage
	load      bool // the first line of the Resources page
	clean     *cleanKind
}

func (r *row) key() string {
	switch {
	case r == nil:
		return ""
	case r.container != nil:
		return "c:" + r.container.ID
	case r.project != nil:
		return "p:" + r.project.Name
	case r.image != nil:
		return "i:" + r.image.ID + r.image.name()
	case r.volume != nil:
		return "v:" + r.volume.Name
	case r.network != nil:
		return "n:" + r.network.Name
	case r.build != nil:
		return "b:" + r.build.id()
	case r.hub != nil:
		return "h:" + r.hub.Name
	case r.load:
		return "r:"
	case r.clean != nil:
		return "r:" + r.clean.name
	}
	return ""
}

// task is a long command with output to look at: a build or a download.
type task struct {
	title  string
	stream *stream
	lines  []string
	done   bool
	cancel bool // the user canceled it
	err    error
	then   func() tea.Cmd // runs if the task has no error
}

type confirm struct {
	title, body, yes string
	danger           bool
	run              func() tea.Cmd
}

type field struct {
	label, hint string
	input       textinput.Model
}

type form struct {
	title, submitText string
	fields            []field
	focus             int
	problem           string
	busy              bool
	submit            func(f *form) tea.Cmd
}

// picker is a small list to select one item from.
type picker struct {
	title string
	items []string
	index int
	run   func(i int) tea.Cmd
}

type model struct {
	width, height int
	dark          bool
	dir           string

	// Data from Docker
	loaded     bool
	downErr    error // not nil if Docker does not answer
	containers []*Container
	projects   []*Project
	single     []*Container
	images     []*Image
	volumes    []*Volume
	networks   []*Network
	sizes      map[string]string
	stats      map[string]*history // by container ID
	total      history             // all containers together
	here       *Project
	saved      []*Project

	// What the user looks at
	page       page
	rows       []*row
	selected   [pageCount]string // row key for each page
	index      [pageCount]int    // last position, used if the selected row goes away
	touched    bool              // the user pressed a key or clicked
	wanted     string            // key of a new item to select when it is in the list
	listTop    int
	collapsed  map[string]bool
	rightFocus bool
	tab        string
	detail     viewport.Model
	detailKey  string
	filter     textinput.Model
	filtering  bool

	// Logs of the selected item
	logs      *stream
	logsKey   string
	logLines  []*logLine
	logsEnded bool
	rawLogs   bool // show the log as the program wrote it

	// Docker Hub
	hubQuery   string
	hubList    []*HubImage
	hubErr     error
	hubLoading bool
	hubPage    int  // the last page of results that is loaded
	hubMore    bool // Docker Hub has more results
	hubTotal   int
	hubInput   textinput.Model
	hubTyping  bool

	// Builds
	builds        []*Build
	buildInfo     map[string]*buildInfo
	buildInfoBusy bool
	buildsAt      time.Time // when the list was loaded
	cacheSize     string
	newBuild      bool // select the next new build

	// Resources
	disk     *diskUse
	diskErr  error
	diskBusy bool
	diskAt   time.Time // when the last measurement started
	picks    map[*cleanKind]bool

	// Size of the sidebar
	layout   layout
	dragging bool
	tags     map[string]*tagList // image name -> versions
	tagWait  string              // the image that waits for its versions
	tagTop   int                 // the line of the first version on the right side

	// Shells in containers
	shells    map[string]*shell // container ID and tab -> shell
	typing    bool              // the keys go to the shell
	typedLast time.Time         // when a shell closed while the user typed

	// Work in progress
	task    *task
	busy    map[string]string // row key -> "stopping"
	anim    int
	animOn  bool
	starts  bool // Docker Desktop is starting
	toast   string
	toastID int

	// Boxes on top of the screen
	confirm *confirm
	form    *form
	alert   *confirm
	picker  *picker
	help    bool

	zones []zone // clickable areas of the last drawn screen
}

func newModel(dir string) *model {
	m := &model{
		dir: dir, dark: os.Getenv("DOCKTERM_THEME") != "light", tab: tabOverview,
		saved:     readSavedProjects(),
		collapsed: map[string]bool{},
		busy:      map[string]string{},
		stats:     map[string]*history{},
		picks:     defaultPicks(),
		sizes:     map[string]string{},
		hubList:   popular,
		hubInput:  textinput.New(),
		buildInfo: map[string]*buildInfo{},
		layout:    readLayout(),
		tags:      map[string]*tagList{},
		shells:    map[string]*shell{},
		detail:    viewport.New(),
		filter:    textinput.New(),
	}
	m.filter.Prompt = "/ "
	m.filter.Placeholder = "type to search"
	m.hubInput.Prompt = ""
	m.hubInput.Placeholder = "Press / to search all images"
	setTheme(m.dark)
	return m
}

// ---------- Messages ----------

type (
	containersMsg struct {
		list []*Container
		err  error
	}
	thingsMsg struct {
		images  []*Image
		volumes []*Volume
		err     error
	}
	networksMsg  []*Network
	buildInfoMsg map[string]*buildInfo
	cacheMsg     string
	buildsMsg    struct {
		list []*Build
		err  error
	}
	hubTypeMsg  string
	sizesMsg    map[string]string
	projectMsg  struct{ project *Project }
	tickMsg     struct{}
	recheckMsg  struct{}
	measureMsg  struct{}
	animMsg     struct{}
	toastOffMsg int
	streamMsg   struct {
		stream *stream
		lines  []string
		ended  bool
	}
	doneMsg struct {
		key, text string
		err       error
	}
	startedMsg struct{ err error }
	formMsg    struct {
		form *form
		err  error
	}
	formDoneMsg struct {
		form *form
		page page
		key  string // the new item, to select it
		text string
		err  error
	}
	hubMsg struct {
		query string
		page  int
		found *hubPage
		err   error
	}
	tagWaitMsg string
	tagsMsg    struct {
		tags *tagList
		list []*hubTag
		err  error
	}
)

func refresh() tea.Msg {
	list, err := loadContainers()
	return containersMsg{list, err}
}

func loadThings() tea.Msg {
	return tea.BatchMsg{loadImagesAndVolumes, func() tea.Msg {
		list, err := loadNetworks()
		if err != nil {
			return nil
		}
		return networksMsg(list)
	}}
}

func loadImagesAndVolumes() tea.Msg {
	images, err := loadImages()
	if err != nil {
		return thingsMsg{err: err}
	}
	volumes, err := loadVolumes()
	return thingsMsg{images, volumes, err}
}

func after(d time.Duration, msg tea.Msg) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return msg })
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, refresh, loadThings, after(time.Second, measureMsg{}),
		m.findProject)
}

func (m *model) findProject() tea.Msg { return projectMsg{projectIn(m.dir)} }

// readStream waits for output and returns many lines at once, to draw less often.
func readStream(s *stream) tea.Cmd {
	return func() tea.Msg {
		msg := streamMsg{stream: s}
		line, ok := <-s.lines
		if !ok {
			msg.ended = true
			return msg
		}
		msg.lines = append(msg.lines, line)
		timeout := time.After(60 * time.Millisecond)
		for len(msg.lines) < maxLogLines {
			select {
			case line, ok := <-s.lines:
				if !ok {
					msg.ended = true
					return msg
				}
				msg.lines = append(msg.lines, line)
			case <-timeout:
				return msg
			}
		}
		return msg
	}
}

func appendLines[T any](lines, more []T) []T {
	lines = append(lines, more...)
	if extra := len(lines) - maxLogLines; extra > 0 {
		lines = slices.Clone(lines[extra:])
	}
	return lines
}

// ---------- Update ----------

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.handle(msg)
	m.buildRows()
	if m.typing && m.typingIn() == nil {
		m.typing, m.typedLast = false, time.Now()
	}
	m.syncDetail()
	return m, tea.Batch(cmd, m.followLogs(), m.followTags(), m.followHub(), m.animate())
}

func (m *model) handle(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		// Some terminals do not tell their color, or tell a wrong one. The setting has priority.
		if os.Getenv("DOCKTERM_THEME") == "" {
			m.dark = msg.IsDark()
			setTheme(m.dark)
		}

	case tickMsg:
		if m.page == pageBuilds && m.downErr == nil && time.Since(m.buildsAt) > 6*time.Second {
			m.buildsAt = time.Now()
			return tea.Batch(refresh, loadBuilds)
		}
		if m.page == pageResources && m.downErr == nil && time.Since(m.diskAt) > 30*time.Second {
			return tea.Batch(refresh, loadThings, m.refreshDisk())
		}
		return refresh
	case containersMsg:
		m.loaded = true
		wasDown := m.downErr != nil
		m.downErr = msg.err
		if msg.err == nil {
			m.containers, m.starts = msg.list, false
			m.regroup()
		}
		next := after(refreshEvery, tickMsg{})
		if wasDown && msg.err == nil {
			return tea.Batch(next, loadThings)
		}
		return next
	case listMsg:
		m.containers = msg
		m.regroup()
	case thingsMsg:
		if msg.err == nil {
			m.images, m.volumes = msg.images, msg.volumes
		}
	case sizesMsg:
		m.sizes = msg
	case networksMsg:
		m.networks = msg
	case buildsMsg:
		if msg.err == nil {
			return m.setBuilds(msg.list)
		}
	case buildInfoMsg:
		m.buildInfoBusy = false
		maps.Copy(m.buildInfo, msg)
		return m.setBuilds(m.builds)
	case cacheMsg:
		m.cacheSize = string(msg)
	case projectMsg:
		m.here = msg.project
		m.regroup()
		if m.here != nil && !m.touched {
			m.selected[pageContainers] = "p:" + m.here.Name
		}
		if m.here != nil && m.here.Problem != "" {
			return after(3*time.Second, recheckMsg{}) // the user can correct the file at any time
		}
	case recheckMsg:
		return m.findProject

	case measureMsg:
		return m.measure()
	case statsMsg:
		m.takeStats(msg)
		return after(measureEvery, measureMsg{})
	case diskMsg:
		m.diskBusy, m.diskErr = false, msg.err
		if msg.err == nil {
			m.disk = msg.use
		}

	case streamMsg:
		return m.handleStream(msg)
	case animMsg:
		m.anim++
		m.animOn = false
	case toastOffMsg:
		if int(msg) == m.toastID {
			m.toast = ""
		}

	case startedMsg:
		m.starts = false
		if msg.err != nil {
			m.showError("Docker Desktop did not start", msg.err)
			return nil
		}
		return m.refreshNow()
	case doneMsg:
		delete(m.busy, msg.key)
		if msg.err != nil {
			m.showError("That did not work", msg.err)
			return m.refreshNow()
		}
		return tea.Batch(m.say(msg.text), m.refreshNow())
	case formMsg:
		if msg.err != nil {
			m.showError("That did not work", msg.err)
			return nil
		}
		m.form = msg.form
		return m.form.setFocus(0)
	case formDoneMsg:
		msg.form.busy = false
		if msg.err != nil {
			msg.form.problem = explain(msg.err)
			return nil
		}
		if m.form == msg.form {
			m.form = nil
		}
		m.page, m.tab, m.wanted = msg.page, tabOverview, msg.key
		return tea.Batch(m.say(msg.text), m.refreshNow())
	case shellMsg:
		return m.handleShell(msg)

	case hubMsg:
		m.takeHub(msg)
	case hubTypeMsg:
		if text := strings.TrimSpace(m.hubInput.Value()); m.hubTyping && text == string(msg) && text != m.hubQuery {
			return m.findImages(text)
		}
	case tagWaitMsg:
		m.tagWait = ""
		if r := m.current(); m.page == pageHub && r != nil && r.hub.Name == string(msg) {
			return m.fetchTags(r.hub.Name, "")
		}
	case tagsMsg:
		msg.tags.list, msg.tags.err, msg.tags.loading = msg.list, msg.err, false

	case tea.MouseClickMsg:
		m.touched = true
		if m.onDivider(msg.X, msg.Y) && !m.blocked() {
			m.dragging = true
			return nil
		}
		m.typing = false
		m.stopHubTyping()
		return m.click(msg.X, msg.Y)
	case tea.MouseMotionMsg:
		if m.dragging {
			m.layout.Sidebar = msg.X + 1
		}
	case tea.MouseReleaseMsg:
		if m.dragging {
			m.dragging = false
			m.resizeSidebar(0)
		}
	case tea.MouseWheelMsg:
		return m.wheel(msg)
	case tea.PasteMsg:
		if s := m.typingIn(); s != nil && !m.blocked() {
			s.term.Paste(msg.Content)
			return nil
		}
		return m.typeInto(msg)
	case tea.KeyPressMsg:
		m.touched = true
		return m.press(msg)
	default:
		return m.typeInto(msg) // cursor blink
	}
	return nil
}

// refreshNow reads everything one time. The regular refresh has its own timer.
func (m *model) refreshNow() tea.Cmd {
	var builds tea.Cmd
	if m.page == pageBuilds {
		builds = tea.Batch(loadBuilds, loadCacheSize)
	}
	var disk tea.Cmd
	if m.page == pageResources {
		disk = m.refreshDisk()
	}
	return tea.Batch(builds, disk, loadThings, func() tea.Msg {
		list, err := loadContainers()
		if err != nil {
			return nil // the regular refresh reports this
		}
		return listMsg(list)
	})
}

type listMsg []*Container

func (m *model) regroup() {
	m.projects, m.single = groupProjects(m.containers, m.here, m.saved)
	// Remember compose projects, so that you can start them again after you delete their containers.
	changed := false
	for _, p := range m.projects {
		known := slices.IndexFunc(m.saved, func(s *Project) bool { return s.Name == p.Name })
		if len(p.Containers) == 0 || !p.canStart() {
			continue
		}
		entry := &Project{Name: p.Name, Dir: p.Dir, Files: p.Files, EnvFiles: p.EnvFiles}
		if known < 0 {
			m.saved = append(m.saved, entry)
			changed = true
		} else if s := m.saved[known]; s.Dir != p.Dir || !slices.Equal(s.Files, p.Files) || !slices.Equal(s.EnvFiles, p.EnvFiles) {
			m.saved[known] = entry
			changed = true
		}
	}
	if changed {
		_ = writeSavedProjects(m.saved) // only a convenience: the app works without it
	}
}

func (m *model) handleStream(msg streamMsg) tea.Cmd {
	switch {
	case msg.stream == m.logs:
		isProject := strings.HasPrefix(m.logsKey, "p:")
		for _, line := range msg.lines {
			if strings.HasPrefix(m.logsKey, "b:") {
				m.logLines = append(m.logLines, &logLine{raw: line, build: true})
				continue
			}
			l := parseLog(line, isProject)
			if n := len(m.logLines); l.at.IsZero() && n > 0 {
				l.at = m.logLines[n-1].at
			}
			m.logLines = append(m.logLines, l)
		}
		if isProject { // compose sends the old lines of one service after the other
			slices.SortStableFunc(m.logLines, func(a, b *logLine) int { return a.at.Compare(b.at) })
		}
		m.logLines = appendLines(m.logLines, nil)
		m.logsEnded = msg.ended
	case m.task != nil && msg.stream == m.task.stream:
		t := m.task
		t.lines = appendLines(t.lines, msg.lines)
		if msg.ended {
			t.done, t.err = true, msg.stream.err
			if t.cancel {
				return tea.Batch(m.say("Canceled: "+t.title), m.refreshNow())
			}
			if t.err != nil {
				full := errors.New(strings.Join(t.lines[max(0, len(t.lines)-15):], "\n"))
				m.showError(t.title+" failed", full)
				return m.refreshNow()
			}
			if m.tab == tabTask {
				m.tab = tabOverview
			}
			cmd := tea.Batch(m.say(t.title+": done"), m.refreshNow())
			if t.then != nil {
				return tea.Batch(cmd, t.then())
			}
			return cmd
		}
	default:
		return nil // an old stream
	}
	if msg.ended {
		return nil
	}
	return readStream(msg.stream)
}

func (m *model) say(text string) tea.Cmd {
	m.toast = text
	m.toastID++
	return after(5*time.Second, toastOffMsg(m.toastID))
}

func (m *model) showError(title string, err error) {
	body := explain(err)
	raw := strings.TrimSpace(ansi.Strip(err.Error()))
	if raw != body {
		body += "\n\nMessage from Docker:\n" + raw
	}
	m.alert = &confirm{title: title, body: body, danger: true}
}

func (m *model) working() bool {
	if r := m.current(); m.page == pageHub && (m.hubLoading || r != nil && (m.tags[r.key()] == nil || m.tags[r.key()].loading)) {
		return true
	}
	return len(m.busy) > 0 || m.starts || !m.loaded || m.task != nil && !m.task.done || m.form != nil && m.form.busy
}

func (m *model) animate() tea.Cmd {
	if m.animOn || !m.working() {
		return nil
	}
	m.animOn = true
	return after(120*time.Millisecond, animMsg{})
}

// ---------- List ----------

func (m *model) matches(texts ...string) bool {
	q := strings.ToLower(m.filter.Value())
	if q == "" || m.rightFocus {
		return true
	}
	return slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(strings.ToLower(t), q) })
}

func (m *model) buildRows() {
	m.rows = nil
	add := func(r row) { m.rows = append(m.rows, &r) }
	switch m.page {
	case pageContainers:
		for _, p := range m.projects {
			var inside []*Container
			for _, c := range p.Containers {
				if m.matches(p.Name, c.title(), c.Config.Image) {
					inside = append(inside, c)
				}
			}
			if len(inside) == 0 && !m.matches(p.Name) {
				continue
			}
			add(row{project: p})
			if !m.collapsed[p.Name] {
				for _, c := range inside {
					add(row{container: c})
				}
			}
		}
		heading := len(m.projects) == 0
		for _, c := range m.single {
			if m.matches(c.title(), c.Config.Image) {
				if !heading {
					add(row{text: "Other containers"})
					heading = true
				}
				add(row{container: c})
			}
		}
	case pageImages:
		for _, i := range m.images {
			if m.matches(i.name()) {
				add(row{image: i})
			}
		}
	case pageVolumes:
		for _, v := range m.volumes {
			if m.matches(v.Name) {
				add(row{volume: v})
			}
		}
	case pageNetworks:
		group := ""
		for _, n := range m.networks {
			if !m.matches(n.Name, n.Driver) {
				continue
			}
			heading := "Your networks"
			if n.builtIn() {
				heading = "Networks of Docker"
			}
			if heading != group {
				add(row{text: heading})
				group = heading
			}
			add(row{network: n})
		}
	case pageBuilds:
		for _, b := range m.builds {
			if m.matches(b.title(), b.Status) {
				add(row{build: b})
			}
		}
	case pageHub:
		if m.hubQuery == "" {
			add(row{text: "Popular"})
		} else if len(m.hubList) > 0 {
			add(row{text: countText(int64(m.hubTotal)) + " images found"})
		}
		for _, h := range m.hubList {
			add(row{hub: h})
		}
	case pageResources:
		add(row{load: true})
		add(row{text: "Clean up"})
		for _, k := range cleanKinds {
			if m.matches(k.name) {
				add(row{clean: k})
			}
		}
	}
	for _, r := range m.rows {
		if m.wanted != "" && r.key() == m.wanted {
			m.selected[m.page], m.wanted = r.key(), ""
		}
	}
	// Keep the selection on the same item, also if the list changes.
	i := slices.IndexFunc(m.rows, func(r *row) bool { return r.key() != "" && r.key() == m.selected[m.page] })
	if i < 0 {
		i = min(m.index[m.page], len(m.rows)-1)
		for i > 0 && m.rows[i].key() == "" {
			i--
		}
		if i == 0 && len(m.rows) > 1 && m.rows[0].key() == "" {
			i = 1
		}
	}
	m.selectRow(i)
}

func (m *model) selectRow(i int) {
	if i >= 0 && i < len(m.rows) && m.rows[i].key() != "" {
		m.index[m.page], m.selected[m.page] = i, m.rows[i].key()
	}
}

func (m *model) current() *row {
	if i := m.index[m.page]; i >= 0 && i < len(m.rows) && m.rows[i].key() == m.selected[m.page] {
		return m.rows[i]
	}
	return nil
}

func (m *model) move(by int) {
	i := m.index[m.page] + by
	i = max(0, min(i, len(m.rows)-1))
	step := 1
	if by < 0 {
		step = -1
	}
	for i >= 0 && i < len(m.rows) && m.rows[i].key() == "" {
		i += step
	}
	m.selectRow(i)
}

// ---------- Tabs on the right side ----------

const (
	tabOverview   = "Overview"
	tabLogs       = "Logs"
	tabStats      = "Stats"
	tabSettings   = "Settings"
	tabCompose    = "Compose file"
	tabDockerfile = "Dockerfile"
	tabTask       = "Task"
	tabShell      = "Shell"
	tabDatabase   = "Database"
	tabVersions   = "Versions"
)

func (m *model) tabs() []string {
	tabs := []string{tabOverview}
	if r := m.current(); r != nil {
		switch {
		case r.container != nil:
			tabs = append(tabs, tabLogs)
			if r.container.running() {
				tabs = append(tabs, tabStats, tabShell)
				if r.container.database() != nil {
					tabs = append(tabs, tabDatabase)
				}
			}
			tabs = append(tabs, tabSettings)
		case r.build != nil:
			tabs = append(tabs, tabLogs)
		case r.hub != nil:
			tabs = []string{tabVersions}
		case r.project != nil && r.project.Dockerfile != "":
			tabs = append(tabs, tabDockerfile)
		case r.project != nil:
			if len(r.project.Containers) > 0 {
				tabs = append(tabs, tabLogs)
			}
			if r.project.canStart() {
				tabs = append(tabs, tabCompose)
			}
		}
	}
	if m.task != nil {
		tabs = append(tabs, tabTask)
	}
	return tabs
}

func (m *model) activeTab() string {
	if tabs := m.tabs(); !slices.Contains(tabs, m.tab) {
		return tabs[0]
	}
	return m.tab
}

func (m *model) moveTab(by int) {
	tabs := m.tabs()
	i := slices.Index(tabs, m.activeTab()) + by
	m.tab = tabs[(i+len(tabs))%len(tabs)]
}

func (m *model) stopLogs() {
	if m.logs != nil {
		m.logs.cancel()
	}
	m.logs, m.logsKey, m.logLines, m.logsEnded = nil, "", nil, false
}

// followLogs makes sure that the open log belongs to the selected item.
func (m *model) followLogs() tea.Cmd {
	r := m.current()
	if r == nil || m.activeTab() != tabLogs || m.downErr != nil {
		m.stopLogs()
		return nil
	}
	var key string
	var args []string
	if c := r.container; c != nil {
		key = r.key() + c.State.StartedAt.String() // a restart opens a new log
		args = []string{"logs", "-f", "-t", "--tail", "500", c.ID}
	} else if b := r.build; b != nil {
		key = r.key() + b.Status
		args = []string{"buildx", "history", "logs", "--progress", "plain", b.id()}
	} else {
		key = r.key()
		for _, c := range r.project.Containers {
			key += c.ID + c.State.StartedAt.String()
		}
		args = []string{"compose", "--ansi", "never", "-p", r.project.Name, "logs", "-f", "-t", "--tail", "200"}
	}
	if key == m.logsKey {
		return nil
	}
	m.stopLogs()
	m.logs, m.logsKey = startStream(args...), key
	return readStream(m.logs)
}

// ---------- Shells ----------

// currentShell is the shell that the right side shows now.
func (m *model) currentShell() *shell {
	if r, tab := m.current(), m.activeTab(); r != nil && r.container != nil && (tab == tabShell || tab == tabDatabase) {
		return m.shells[r.container.ID+tab]
	}
	return nil
}

// typingIn is the shell that gets the keys, or nil.
func (m *model) typingIn() *shell {
	if !m.typing || !m.rightFocus || m.downErr != nil {
		return nil
	}
	return m.currentShell()
}

// openShell shows the shell of a container and gives it the keys. The shell stays
// open if the user looks at something else.
func (m *model) openShell(c *Container, tab string) tea.Cmd {
	m.tab = tab
	m.setFocus(true)
	m.typing = true
	key := c.ID + tab
	if m.shells[key] != nil {
		return nil
	}
	script := bashOrSh
	if tab == tabDatabase {
		script = c.database().console
	}
	m.syncDetail() // sets the size of the right side
	s, err := startShell(key, c.ID, script, m.detail.Width(), m.detail.Height())
	if err != nil {
		m.showError("The shell did not open", err)
		return nil
	}
	m.shells[key] = s
	return s.read
}

func (m *model) handleShell(msg shellMsg) tea.Cmd {
	s := msg.shell
	_, _ = s.term.Write(msg.data)
	if !msg.ended {
		return s.read
	}
	delete(m.shells, s.key)
	text := strings.TrimSpace(ansi.Strip(s.term.Render()))
	s.term.Close()
	var exit *exec.ExitError
	if errors.As(s.err, &exit) && exit.ExitCode() >= 125 && time.Since(s.begin) < 2*time.Second {
		m.alert = &confirm{title: "The shell did not open", danger: true, body: "This container has no shell, or it stopped.\n\nMessage from Docker:\n" + text}
		return nil
	}
	return m.say("The shell is closed")
}

// ---------- Docker Hub ----------

func (m *model) findImages(query string) tea.Cmd {
	m.hubQuery, m.hubErr, m.hubMore = query, nil, false
	if query == "" {
		m.hubLoading, m.hubList = false, popular
		m.selected[pageHub], m.index[pageHub], m.listTop = "", 0, 0
		return nil
	}
	return m.fetchHub(1)
}

func (m *model) fetchHub(page int) tea.Cmd {
	query := m.hubQuery
	m.hubLoading = true
	return func() tea.Msg {
		found, err := searchHub(query, page)
		return hubMsg{query, page, found, err}
	}
}

func (m *model) takeHub(msg hubMsg) {
	if msg.query != m.hubQuery {
		return // the user typed something else
	}
	m.hubLoading, m.hubPage = false, msg.page
	m.hubMore = msg.err == nil && msg.found.Next != ""
	if msg.page == 1 {
		m.hubList, m.hubErr, m.hubTotal = nil, msg.err, msg.found.Count
		m.selected[pageHub], m.index[pageHub], m.listTop = "", 0, 0
	}
	known := map[string]bool{}
	for _, h := range m.hubList {
		known[h.Name] = true
	}
	for _, h := range msg.found.Results {
		if !known[h.Name] {
			known[h.Name] = true
			m.hubList = append(m.hubList, h)
		}
	}
}

// followHub loads more results before the user gets to the end of the list.
func (m *model) followHub() tea.Cmd {
	if m.page != pageHub || !m.hubMore || m.hubLoading || m.index[pageHub] < len(m.rows)-20 {
		return nil
	}
	return m.fetchHub(m.hubPage + 1)
}

func (m *model) stopHubTyping() {
	m.hubTyping = false
	m.hubInput.Blur()
}

func (m *model) pressHubSearch(key string, msg tea.Msg) tea.Cmd {
	switch key {
	case "esc":
		m.stopHubTyping()
		m.hubInput.SetValue("")
		return m.findImages("")
	case "enter", "down", "tab":
		m.stopHubTyping()
		if text := strings.TrimSpace(m.hubInput.Value()); text != m.hubQuery {
			return m.findImages(text)
		}
		return nil
	case "up":
		return nil
	}
	return m.typeInto(msg)
}

func (m *model) fetchTags(image, query string) tea.Cmd {
	t := &tagList{query: query, loading: true}
	m.tags["h:"+image] = t
	return func() tea.Msg {
		list, err := loadTags(image, query)
		return tagsMsg{t, list, err}
	}
}

// followTags gets the versions of the selected image. It waits a moment first, so that
// a fast move through the list does not send a request for each image.
func (m *model) followTags() tea.Cmd {
	r := m.current()
	if m.page != pageHub || r == nil || m.tagWait != "" || m.tags[r.key()] != nil {
		return nil
	}
	m.tagWait = r.hub.Name
	return after(250*time.Millisecond, tagWaitMsg(m.tagWait))
}

func (m *model) moveTag(by int) {
	if t := m.tags[m.current().key()]; t != nil {
		t.index = max(0, min(t.index+by, len(t.list)-1))
	}
}

func (m *model) hasImage(name string) bool {
	return slices.ContainsFunc(m.images, func(i *Image) bool { return i.name() == name })
}

func (m *model) hubActions(key string, h *HubImage) []action {
	list := []action{}
	if t := m.tags[key].current(); t != nil {
		image := h.Name + ":" + t.Name
		list = append(list,
			action{"r", "run " + t.Name, func() tea.Cmd { return m.runImage(image) }},
			action{"p", "download only", func() tea.Cmd { return m.startTask("Download "+image, nil, "pull", image) }})
	}
	return append(list, action{"o", "read about it in the browser", func() tea.Cmd {
		return func() tea.Msg { return doneMsg{text: "Opened " + h.page(), err: openBrowser(h.page())} }
	}})
}

// ---------- Keys ----------

func (m *model) typeInto(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	switch {
	case m.form != nil && !m.form.busy:
		f := &m.form.fields[m.form.focus]
		f.input, cmd = f.input.Update(msg)
	case m.hubTyping:
		before := m.hubInput.Value()
		m.hubInput, cmd = m.hubInput.Update(msg)
		if m.hubInput.Value() != before { // search when the user stops for a moment
			cmd = tea.Batch(cmd, after(400*time.Millisecond, hubTypeMsg(strings.TrimSpace(m.hubInput.Value()))))
		}
	case m.filtering:
		m.filter, cmd = m.filter.Update(msg)
	}
	return cmd
}

func (m *model) press(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if s := m.typingIn(); s != nil && !m.blocked() {
		if key == "ctrl+q" {
			m.typing = false
		} else {
			s.press(msg)
		}
		return nil
	}
	if !m.blocked() && time.Since(m.typedLast) < 700*time.Millisecond {
		// The shell closed while the user typed. Ignore keys until there is a pause:
		// they were for the shell, and here they could stop or delete a container.
		m.typedLast = time.Now()
		return nil
	}
	if key == "ctrl+c" {
		return tea.Quit
	}
	switch {
	case m.alert != nil:
		if key == "esc" || key == "enter" || key == "q" {
			m.alert = nil
		}
		return nil
	case m.confirm != nil:
		switch key {
		case "y", "Y":
			run := m.confirm.run
			m.confirm = nil
			return run()
		case "n", "N", "esc", "q":
			m.confirm = nil
		}
		return nil
	case m.picker != nil:
		p := m.picker
		switch key {
		case "esc", "q":
			m.picker = nil
		case "up", "k":
			p.index = max(0, p.index-1)
		case "down", "j":
			p.index = min(len(p.items)-1, p.index+1)
		case "enter":
			m.picker = nil
			return p.run(p.index)
		}
		return nil
	case m.form != nil:
		return m.pressForm(key, msg)
	case m.help:
		m.help = false
		return nil
	case m.hubTyping:
		return m.pressHubSearch(key, msg)
	case m.filtering:
		switch key {
		case "esc":
			m.filter.SetValue("")
			fallthrough
		case "enter":
			m.filtering = false
			m.filter.Blur()
			if query := strings.TrimSpace(m.filter.Value()); m.page == pageHub && query != "" {
				m.filter.SetValue("")
				if r := m.current(); r != nil {
					return m.fetchTags(r.hub.Name, query)
				}
			}
			return nil
		case "up", "down":
		default:
			return m.typeInto(msg)
		}
	}

	switch key {
	case "q":
		return tea.Quit
	case "?":
		m.help = true
		return nil
	case "esc":
		r := m.current()
		switch {
		case m.filter.Value() != "":
			m.filter.SetValue("")
		case m.page == pageHub && m.rightFocus && r != nil && m.tags[r.key()] != nil && m.tags[r.key()].query != "":
			return m.fetchTags(r.hub.Name, "")
		case m.page == pageHub && !m.rightFocus && m.hubQuery != "":
			m.hubInput.SetValue("")
			return m.findImages("")
		default:
			m.rightFocus = false
		}
		return nil
	}
	if m.downErr != nil {
		if key == "enter" && !m.starts {
			m.starts = true
			return func() tea.Msg {
				_, err := docker(3*time.Minute, "desktop", "start")
				return startedMsg{err}
			}
		}
		return nil
	}

	switch key {
	case "1", "2", "3", "4", "5", "6", "7":
		return m.openPage(page(key[0] - '1'))
	case "tab", "shift+tab":
		m.setFocus(!m.rightFocus)
	case "left", "h":
		m.moveTab(-1)
	case "right", "l":
		m.moveTab(1)
	case "[":
		m.resizeSidebar(-4)
	case "]":
		m.resizeSidebar(4)
	case "b":
		m.layout.Hidden = !m.layout.Hidden
		m.setFocus(m.layout.Hidden || m.rightFocus)
		m.layout.save()
	case "/":
		if m.page == pageHub && !m.rightFocus {
			m.hubTyping = true
			m.hubInput.CursorEnd()
			return m.hubInput.Focus()
		}
		if s := m.activeTab(); m.rightFocus && (s == tabShell || s == tabDatabase) {
			return nil
		}
		m.filtering = true
		return m.filter.Focus()
	case "up", "k", "down", "j", "pgup", "pgdown", "home", "end", "g", "G":
		m.scroll(key)
	case "enter":
		if r := m.current(); r != nil && r.project != nil && len(r.project.Containers) > 0 && !m.rightFocus {
			m.collapsed[r.project.Name] = !m.collapsed[r.project.Name]
		} else if tab := m.activeTab(); r != nil && r.container != nil && (tab == tabShell || tab == tabDatabase) {
			return m.openShell(r.container, tab)
		} else if r != nil && r.hub != nil && m.rightFocus && tab == tabVersions {
			if t := m.tags[r.key()].current(); t != nil {
				return m.runImage(r.hub.Name + ":" + t.Name)
			}
		} else if r != nil {
			m.setFocus(true)
		}
	case "ctrl+x":
		if m.task != nil && !m.task.done {
			t := m.task
			m.confirm = &confirm{title: "Cancel this task?", body: t.title, yes: "Cancel the task", run: func() tea.Cmd {
				t.cancel = true
				t.stream.cancel()
				return nil
			}}
		}
	default:
		for _, a := range m.actions() {
			if a.key == key || a.key == "Space" && key == "space" {
				if r := m.current(); m.busy[r.key()] != "" {
					return m.say("Wait, Docker is " + m.busy[r.key()] + " this one")
				}
				return a.run()
			}
		}
	}
	return nil
}

// resizeSidebar makes the left side wider or narrower, and remembers the size.
func (m *model) resizeSidebar(by int) {
	if left, right := m.paneWidths(); left > 0 && right > 0 {
		m.layout.Sidebar = m.clampSidebar(left + by)
		m.layout.save()
	}
}

func (m *model) clampSidebar(w int) int { return max(24, min(w, m.width-44)) }

// onDivider is true for the two border lines between the left side and the right side.
func (m *model) onDivider(x, y int) bool {
	left, right := m.paneWidths()
	return left > 0 && right > 0 && m.downErr == nil && y > 2 && y < m.height-1 && (x == left-1 || x == left)
}

func (m *model) setFocus(right bool) {
	if m.rightFocus != right {
		m.rightFocus = right
		m.filter.SetValue("") // a search belongs to one side
	}
}

func (m *model) openPage(p page) tea.Cmd {
	if p != m.page {
		m.page, m.listTop = p, 0
		m.setFocus(false)
		m.filter.SetValue("")
		m.stopHubTyping()
	}
	switch p {
	case pageNetworks:
		return loadThings
	case pageBuilds:
		m.buildsAt = time.Now()
		return tea.Batch(loadBuilds, loadCacheSize)
	case pageImages:
		return loadThings
	case pageResources:
		return tea.Batch(loadThings, m.refreshDisk())
	case pageVolumes:
		return tea.Batch(loadThings, func() tea.Msg { return sizesMsg(loadVolumeSizes()) })
	}
	return nil
}

func (m *model) scroll(key string) {
	pageSize := max(1, m.detail.Height()-2)
	if !m.rightFocus && (key == "up" || key == "k" || key == "down" || key == "j" || key == "home" || key == "end") {
		m.move(map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "home": -9999, "end": 9999}[key])
		return
	}
	by := map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "pgup": -pageSize, "pgdown": pageSize, "home": -9999, "g": -9999, "end": 9999, "G": 9999}[key]
	if s := m.currentShell(); s != nil {
		if !s.term.IsAltScreen() {
			s.scroll(-by)
		}
		return
	}
	if m.page == pageHub && m.activeTab() == tabVersions && m.current() != nil {
		m.moveTag(by)
		return
	}
	switch key {
	case "up", "k":
		m.detail.ScrollUp(1)
	case "down", "j":
		m.detail.ScrollDown(1)
	case "pgup":
		m.detail.ScrollUp(pageSize)
	case "pgdown":
		m.detail.ScrollDown(pageSize)
	case "home", "g":
		m.detail.GotoTop()
	case "end", "G":
		m.detail.GotoBottom()
	}
}

func (m *model) blocked() bool {
	return m.alert != nil || m.confirm != nil || m.picker != nil || m.form != nil || m.help
}

func (m *model) click(x, y int) tea.Cmd {
	if m.blocked() {
		return nil
	}
	for _, z := range m.zones {
		if y >= z.y && y < z.y+max(1, z.h) && x >= z.x && x < z.x+z.w {
			return z.run()
		}
	}
	return nil
}

func (m *model) wheel(msg tea.MouseWheelMsg) tea.Cmd {
	if m.blocked() || m.downErr != nil {
		return nil
	}
	by := 1
	if msg.Button == tea.MouseWheelUp {
		by = -1
	} else if msg.Button != tea.MouseWheelDown {
		return nil
	}
	if left, _ := m.paneWidths(); msg.X < left {
		if !m.typing {
			m.move(by)
		}
	} else if s := m.currentShell(); s != nil {
		s.scroll(-3 * by)
	} else if m.page == pageHub && m.activeTab() == tabVersions && m.current() != nil {
		m.moveTag(by)
	} else if by < 0 {
		m.detail.ScrollUp(3)
	} else {
		m.detail.ScrollDown(3)
	}
	return nil
}

// ---------- Actions ----------

// action is something the user can do now. The line of keys at the top and the
// key handler both use this list, so the screen always shows the correct keys.
type action struct {
	key, label string
	run        func() tea.Cmd
}

// do runs a short Docker command in the background.
func (m *model) do(key, doing, done string, fn func() error) tea.Cmd {
	m.busy[key] = doing
	return func() tea.Msg { return doneMsg{key: key, text: done, err: fn()} }
}

func (m *model) dockerAction(key, doing, done string, args ...string) tea.Cmd {
	return m.do(key, doing, done, func() error {
		_, err := docker(5*time.Minute, args...)
		return err
	})
}

func (m *model) startTask(title string, then func() tea.Cmd, args ...string) tea.Cmd {
	if m.task != nil && !m.task.done {
		return m.say("Wait until this is done: " + m.task.title)
	}
	m.task = &task{title: title, stream: startStream(args...), then: then}
	m.tab = tabTask
	return readStream(m.task.stream)
}

func (m *model) actions() []action {
	r := m.current()
	var list []action
	if m.downErr != nil {
		return nil
	}
	if r != nil {
		switch {
		case r.container != nil:
			list = m.containerActions(r.key(), r.container)
		case r.project != nil:
			list = m.projectActions(r.key(), r.project)
		case r.image != nil:
			list = m.imageActions(r.key(), r.image)
		case r.volume != nil:
			list = m.volumeActions(r.key(), r.volume)
		case r.network != nil:
			list = m.networkActions(r.key(), r.network)
		case r.build != nil:
			list = m.buildActions(r.key(), r.build)
		case r.hub != nil:
			list = m.hubActions(r.key(), r.hub)
		case r.load, r.clean != nil:
			list = m.resourceActions(r.clean)
		}
	}
	if m.activeTab() == tabLogs {
		label := "original logs"
		if m.rawLogs {
			label = "easy logs"
		}
		list = append(list, action{"f", label, func() tea.Cmd { m.rawLogs = !m.rawLogs; return nil }})
	}
	switch m.page {
	case pageHub, pageResources:
		return list
	case pageNetworks:
		return append(list, action{"n", "new network", m.askNetwork})
	case pageBuilds:
		return append(list, action{"n", "new build", m.askBuild}, action{"c", "clean up", m.askCleanUp})
	case pageImages:
		list = append(list, action{"c", "clean up", m.askCleanUp})
	}
	return append(list, action{"n", "new container", m.askImage})
}

func (m *model) containerActions(key string, c *Container) []action {
	name := c.title()
	remove := action{"x", "delete", func() tea.Cmd {
		body := "The container goes away. The image stays."
		for _, mount := range c.Mounts {
			if mount.Type == "volume" {
				body += " The data in its volume also stays."
				break
			}
		}
		if c.running() {
			body = "It is running now. " + body
		}
		m.confirm = &confirm{title: "Delete the container " + name + "?", body: body, yes: "Delete", danger: true,
			run: func() tea.Cmd { return m.dockerAction(key, "deleting", name+" is deleted", "rm", "-f", c.ID) }}
		return nil
	}}
	switch c.State.Status {
	case "running", "restarting":
		list := []action{
			{"s", "stop", func() tea.Cmd { return m.dockerAction(key, "stopping", name+" is stopped", "stop", c.ID) }},
			{"r", "restart", func() tea.Cmd { return m.dockerAction(key, "restarting", name+" is restarted", "restart", c.ID) }},
		}
		db, address := c.database(), c.address()
		if db != nil {
			list = append(list, action{"d", "open database", func() tea.Cmd {
				return m.openShell(c, tabDatabase)
			}})
		}
		if strings.HasPrefix(address, "http") {
			list = append(list, action{"o", "open in browser", func() tea.Cmd {
				return func() tea.Msg { return doneMsg{text: "Opened " + address, err: openBrowser(address)} }
			}})
		}
		if address != "" {
			list = append(list, action{"y", "copy address", func() tea.Cmd {
				return tea.Batch(tea.SetClipboard(address), m.say("Copied the address"))
			}})
		}
		return append(list, action{"e", "shell", func() tea.Cmd { return m.openShell(c, tabShell) }}, remove)
	case "paused":
		return []action{{"s", "continue", func() tea.Cmd { return m.dockerAction(key, "starting", name+" runs again", "unpause", c.ID) }}, remove}
	}
	return []action{{"s", "start", func() tea.Cmd { return m.dockerAction(key, "starting", name+" is started", "start", c.ID) }}, remove}
}

func openBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	}
	return exec.Command("xdg-open", url).Start()
}

func (m *model) projectActions(key string, p *Project) []action {
	name := p.Name
	if p.Dockerfile != "" {
		return []action{{"u", "build and run", func() tea.Cmd {
			return m.startTask("Build "+name, func() tea.Cmd { return m.openNewForm(name + ":latest") },
				"build", "--progress", "plain", "-t", name+":latest", "-f", p.Dockerfile, p.Dir)
		}}}
	}
	compose := func(doing, done string, args ...string) func() tea.Cmd {
		return func() tea.Cmd {
			return m.dockerAction(key, doing, done, append([]string{"compose", "-p", name}, args...)...)
		}
	}
	var list []action
	switch {
	case p.runningCount() > 0:
		list = append(list,
			action{"s", "stop all", compose("stopping", name+" is stopped", "stop")},
			action{"r", "restart all", compose("restarting", name+" is restarted", "restart")})
	case len(p.Containers) > 0:
		list = append(list, action{"s", "start all", compose("starting", name+" is started", "start")})
	}
	if p.canStart() {
		label := "build and start"
		if len(p.Containers) > 0 {
			label = "rebuild and update"
		}
		list = append(list, action{"u", label, func() tea.Cmd { return m.startTask("Start "+name, nil, p.upArgs()...) }})
	}
	if len(p.Containers) > 0 {
		list = append(list, action{"x", "delete containers", func() tea.Cmd {
			m.confirm = &confirm{title: "Delete the containers of " + name + "?", yes: "Delete", danger: true,
				body: "Your compose file, your images and the data in volumes stay. Press u to make the containers again.",
				run:  compose("deleting", "The containers of "+name+" are deleted", "down")}
			return nil
		}})
	} else if !p.Here {
		list = append(list, action{"x", "remove from list", func() tea.Cmd {
			m.saved = slices.DeleteFunc(m.saved, func(s *Project) bool { return s.Name == name })
			m.regroup()
			if err := writeSavedProjects(m.saved); err != nil {
				m.showError("Cannot save the list of projects", err)
			}
			return nil
		}})
	}
	return list
}

func (m *model) imageUsers(i *Image) (names []string) {
	for _, c := range m.containers {
		if c.Image == i.ID || c.Config.Image == i.name() {
			names = append(names, strings.TrimPrefix(c.Name, "/"))
		}
	}
	return names
}

func (m *model) volumeUsers(v *Volume) (names []string) {
	for _, c := range m.containers {
		for _, mount := range c.Mounts {
			if mount.Type == "volume" && mount.Name == v.Name {
				names = append(names, strings.TrimPrefix(c.Name, "/"))
				break
			}
		}
	}
	return names
}

func (m *model) imageActions(key string, i *Image) []action {
	return []action{
		{"r", "run", func() tea.Cmd { return m.openNewForm(i.ref()) }},
		{"x", "delete", func() tea.Cmd {
			if users := m.imageUsers(i); len(users) > 0 {
				m.alert = &confirm{title: "You cannot delete this image yet", body: "These containers use it: " + strings.Join(users, ", ") + ".\nDelete them first."}
				return nil
			}
			m.confirm = &confirm{title: "Delete the image " + i.name() + "?", yes: "Delete", danger: true,
				body: "This makes " + i.Size + " or less free. You can download or build the image again.",
				run:  func() tea.Cmd { return m.dockerAction(key, "deleting", i.name()+" is deleted", "image", "rm", i.ref()) }}
			return nil
		}},
	}
}

func (m *model) volumeActions(key string, v *Volume) []action {
	return []action{{"x", "delete", func() tea.Cmd {
		if users := m.volumeUsers(v); len(users) > 0 {
			m.alert = &confirm{title: "You cannot delete this volume yet", body: "These containers use it: " + strings.Join(users, ", ") + ".\nDelete them first."}
			return nil
		}
		m.confirm = &confirm{title: "Delete the volume " + v.title() + "?", yes: "Delete the data", danger: true,
			body: "WARNING: This deletes the data in it, for example all the tables of a database. You cannot get it back.",
			run: func() tea.Cmd {
				return m.dockerAction(key, "deleting", v.title()+" is deleted", "volume", "rm", v.Name)
			}}
		return nil
	}}}
}

func (m *model) askCleanUp() tea.Cmd {
	m.confirm = &confirm{title: "Clean up?", yes: "Clean up",
		body: "This deletes old image parts with no name, and the build cache. Your containers, your named images and your data stay. The next build can be slower.",
		run: func() tea.Cmd {
			return m.do("clean", "cleaning up", "Clean up is done", func() error {
				if _, err := docker(5*time.Minute, "image", "prune", "-f"); err != nil {
					return err
				}
				_, err := docker(5*time.Minute, "builder", "prune", "-f")
				return err
			})
		}}
	return nil
}

// ---------- Forms ----------

func newField(label, value, hint string) field {
	in := textinput.New()
	in.Prompt = ""
	in.SetWidth(formWidth - 4)
	in.SetValue(value)
	return field{label, hint, in}
}

func (f *form) setFocus(i int) tea.Cmd {
	f.fields[f.focus].input.Blur()
	f.focus = (i + len(f.fields)) % len(f.fields)
	f.fields[f.focus].input.CursorEnd()
	return f.fields[f.focus].input.Focus()
}

func (f *form) value(i int) string { return strings.TrimSpace(f.fields[i].input.Value()) }

func (m *model) pressForm(key string, msg tea.Msg) tea.Cmd {
	f := m.form
	if f.busy {
		return nil
	}
	switch key {
	case "esc":
		m.form = nil
		return nil
	case "tab", "down":
		return f.setFocus(f.focus + 1)
	case "shift+tab", "up":
		return f.setFocus(f.focus - 1)
	case "enter":
		f.problem = ""
		return f.submit(f)
	}
	return m.typeInto(msg)
}

var validImage = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$`)

func (m *model) askImage() tea.Cmd {
	f := &form{title: "New container", submitText: "next"}
	f.fields = []field{newField("Which image?", "", "For example: postgres:17. Press 6 to search Docker Hub")}
	f.submit = func(f *form) tea.Cmd {
		image := f.value(0)
		if !validImage.MatchString(image) {
			f.problem = "Type an image name, for example postgres:17"
			return nil
		}
		m.form = nil
		return m.runImage(image)
	}
	m.form = f
	return f.setFocus(0)
}

// runImage downloads the image if it is not on this computer. Then it asks for the settings.
func (m *model) runImage(image string) tea.Cmd {
	withTag := image
	if !strings.Contains(filepath.Base(image), ":") && !strings.Contains(image, "@") {
		withTag += ":latest"
	}
	if m.hasImage(withTag) {
		return m.openNewForm(image)
	}
	return m.startTask("Download "+image, func() tea.Cmd { return m.openNewForm(image) }, "pull", image)
}

func (m *model) openNewForm(image string) tea.Cmd {
	var used []string
	for _, c := range m.containers {
		used = append(used, strings.TrimPrefix(c.Name, "/"))
	}
	return func() tea.Msg {
		n, err := suggest(image, used)
		if err != nil {
			return formMsg{err: err}
		}
		f := &form{title: "Run " + image, submitText: "run"}
		f.fields = []field{
			newField("Name", n.name, "How you see it in the list"),
			newField("Ports", n.ports, "port on your computer : port in the container"),
			newField("Settings", n.env, "NAME=value, with a space between settings"),
			newField("Data", n.volumes, "volume : folder in the container"),
			newField("Network", "", "Empty: the default network. Press 4 to see your networks"),
		}
		f.submit = func(f *form) tea.Cmd {
			f.busy = true
			n := newContainer{image, f.value(0), f.value(1), f.value(2), f.value(3), f.value(4)}
			return func() tea.Msg {
				id, err := n.start()
				return formDoneMsg{f, pageContainers, "c:" + id, first(n.name, image) + " is started", err}
			}
		}
		return formMsg{form: f}
	}
}
