package main

// This file has the Builds page: the builds that Docker remembers, and their logs.

import (
	"encoding/json"
	"fmt"
	"image/color"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type Build struct {
	Ref       string
	Name      string
	Status    string
	Created   time.Time  `json:"created_at"`
	Completed *time.Time `json:"completed_at"`
	Steps     int        `json:"total_steps"`
	Cached    int        `json:"cached_steps"`

	info *buildInfo // nil until it is loaded
}

type buildInfo struct {
	Name, Context, Dockerfile, Status string
	Error                             *struct{ Message string }
	Labels                            []struct{ Name, Value string }
}

func (b *Build) id() string { return b.Ref[strings.LastIndexByte(b.Ref, '/')+1:] }

func (b *Build) title() string {
	name := b.Name
	if b.info != nil && name == "" {
		for _, l := range b.info.Labels {
			if l.Name == composeLabel+"service" {
				name = l.Value
			}
		}
		if name = first(name, b.info.Name); name == "" && b.info.Context != "" {
			name = filepath.Base(b.info.Context)
		}
	}
	return first(name, "build "+b.id()[:min(7, len(b.id()))])
}

// state returns the mark, the word and the color for the result.
func (b *Build) state() (mark, word string, c color.Color) {
	status := strings.ToLower(b.Status)
	if b.info != nil && status != "running" {
		status = first(strings.ToLower(b.info.Status), status) // the list says "Error" for a canceled build
	}
	switch status {
	case "completed":
		return "✓", "done", theme.good
	case "running":
		return "◐", "running", theme.warn
	case "canceled":
		return "○", "canceled", theme.faint
	}
	return "✗", "failed", theme.bad
}

func (b *Build) took() string {
	if b.Completed == nil {
		return ""
	}
	d := b.Completed.Sub(b.Created)
	if d < time.Minute {
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

func loadBuilds() tea.Msg {
	out, err := docker(20*time.Second, "buildx", "history", "ls", "--no-trunc", "--format", "json")
	if err != nil {
		return buildsMsg{err: err}
	}
	list, err := jsonLines[Build](out)
	return buildsMsg{list, err}
}

// loadBuildInfo reads the details of some builds. Each one is a separate command, so run a few at once.
func loadBuildInfo(ids []string) tea.Msg {
	found := buildInfoMsg{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, id := range ids {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			info := &buildInfo{}
			if out, err := docker(20*time.Second, "buildx", "history", "inspect", "--format", "json", id); err == nil {
				_ = json.Unmarshal([]byte(out), info) // no details is also a result: do not ask again
			}
			mu.Lock()
			found[id] = info
			mu.Unlock()
		})
	}
	wg.Wait()
	return found
}

func loadCacheSize() tea.Msg {
	out, err := docker(time.Minute, "system", "df", "--format", "json")
	if err != nil {
		return cacheMsg("")
	}
	list, _ := jsonLines[struct{ Type, Size string }](out)
	for _, l := range list {
		if l.Type == "Build Cache" {
			return cacheMsg(l.Size)
		}
	}
	return cacheMsg("")
}

// setBuilds keeps the details that are already loaded, and gets the ones that are missing.
func (m *model) setBuilds(list []*Build) tea.Cmd {
	if m.newBuild && len(list) > 0 && (len(m.builds) == 0 || m.builds[0].id() != list[0].id()) {
		m.newBuild, m.wanted = false, "b:"+list[0].id()
	}
	m.builds = list
	var missing []string
	for _, b := range list {
		b.info = m.buildInfo[b.id()]
		if b.info == nil && !strings.EqualFold(b.Status, "running") && len(missing) < 50 {
			missing = append(missing, b.id())
		}
	}
	if len(missing) == 0 || m.buildInfoBusy {
		return nil
	}
	m.buildInfoBusy = true
	return func() tea.Msg { return loadBuildInfo(missing) }
}

func (m *model) buildActions(key string, b *Build) []action {
	return []action{
		{"r", "build again", func() tea.Cmd {
			if b.info != nil && b.info.Context != "" {
				return m.askBuildIn(b.info.Context, first(b.info.Dockerfile, "Dockerfile"))
			}
			return m.askBuild()
		}},
		{"x", "delete from the list", func() tea.Cmd {
			return m.dockerAction(key, "deleting", "The build is not in the list now", "buildx", "history", "rm", b.id())
		}},
	}
}

func (m *model) askBuild() tea.Cmd { return m.askBuildIn(m.dir, "Dockerfile") }

func (m *model) askBuildIn(dir, dockerfile string) tea.Cmd {
	f := &form{title: "Build an image", submitText: "build"}
	f.fields = []field{
		newField("Folder", dir, "The folder of your app"),
		newField("Dockerfile", dockerfile, "The file name in that folder"),
		newField("Image name", projectName(filepath.Base(dir))+":latest", "The name of the new image"),
	}
	f.submit = func(f *form) tea.Cmd {
		dir, file, name := f.value(0), f.value(1), f.value(2)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(m.dir, dir)
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		switch {
		case !exists(file):
			f.problem = "This file is not there: " + file
			return nil
		case !validImage.MatchString(name):
			f.problem = "Type an image name, for example my-app:latest"
			return nil
		}
		m.form, m.newBuild = nil, true
		return m.startTask("Build "+name, nil, "build", "--progress", "plain", "-t", name, "-f", file, dir)
	}
	m.form = f
	return f.setFocus(0)
}

func (m *model) buildDetails(d *details, b *Build) {
	mark, word, c := b.state()
	line := bold(c).Render(mark+" "+strings.ToUpper(word[:1])+word[1:]) + fg(theme.text).Render("  "+duration(time.Since(b.Created))+" ago")
	d.line(line)
	if b.info != nil && b.info.Error != nil && word == "failed" {
		d.heading("Error")
		d.line(fg(theme.bad).Render(cleanLine(strings.ReplaceAll(b.info.Error.Message, "\n", " "))))
		d.line(fg(theme.dim).Render("Look at the Logs tab to see what happened."))
	}
	d.heading("About")
	if took := b.took(); took != "" {
		d.pair("Time", fg(theme.text).Render(took))
	}
	if b.Steps > 0 {
		d.pair("Steps", fg(theme.text).Render(fmt.Sprintf("%d, and %d came from the cache", b.Steps, b.Cached)))
	}
	if b.info != nil {
		if b.info.Context != "" {
			d.pair("Folder", fg(theme.text).Render(b.info.Context))
		}
		if b.info.Dockerfile != "" {
			d.pair("Dockerfile", fg(theme.text).Render(b.info.Dockerfile))
		}
		for _, l := range b.info.Labels {
			if l.Name == composeLabel+"project" {
				d.pair("Project", fg(theme.text).Render(l.Value))
			}
		}
	}
	d.pair("ID", fg(theme.dim).Render(b.id()))
	d.heading("Build cache")
	d.line(fg(theme.text).Render(first(m.cacheSize, "measuring")) + fg(theme.dim).Render(" for all builds. The cache makes the next build faster. Press c to clean up."))
}

// ---------- Build logs ----------

var (
	buildStep = regexp.MustCompile(`^(#\d+) (.*)$`)
	stepName  = regexp.MustCompile(`^(\[[^\]]+\]) (.*)$`)
	stepTime  = regexp.MustCompile(`^(\d+\.\d+) (.*)$`)
)

// colorBuild colors one line of the output of a build or a download.
func colorBuild(line string) string {
	if strings.Contains(line, "\x1b[") {
		return line + "\x1b[m"
	}
	m := buildStep.FindStringSubmatch(line)
	if m == nil {
		if errorWords.MatchString(line) {
			return highlight(line, theme.bad)
		}
		return highlight(line, theme.text)
	}
	number, rest := fg(theme.faint).Render(m[1])+" ", m[2]
	starts := func(s string) bool { return strings.HasPrefix(rest, s) }
	switch {
	case starts("DONE"):
		return number + fg(theme.good).Render("✓ "+rest)
	case starts("CACHED"):
		return number + fg(theme.focus).Render("✓ from the cache")
	case starts("CANCELED"):
		return number + fg(theme.warn).Render(rest)
	case starts("ERROR"):
		return number + bold(theme.bad).Render("✗ "+rest)
	}
	if s := stepName.FindStringSubmatch(rest); s != nil {
		return number + bold(theme.number).Render(s[1]) + " " + bold(theme.text).Render(s[2])
	}
	if s := stepTime.FindStringSubmatch(rest); s != nil {
		base := theme.text
		if errorWords.MatchString(s[2]) {
			base = theme.bad
		}
		return number + fg(theme.faint).Render(s[1]) + " " + highlight(s[2], base)
	}
	return number + fg(theme.dim).Render(rest)
}

func buildLogView(list []string, w int) (lines []string) {
	for _, l := range list {
		lines = append(lines, strings.Split(lipgloss.Wrap(colorBuild(l), max(10, w), " "), "\n")...)
	}
	return lines
}
