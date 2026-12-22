package main

// This file talks to Docker. It runs the "docker" command and reads its output.
// It has no user interface code.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// ---------- Run commands ----------

func dockerCmd(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", args...)
	// Compose reads a compose file from the current folder, even with "-p other".
	// A neutral folder makes sure that a command affects only the project we name.
	cmd.Dir = os.TempDir()
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// docker runs one command and returns its output. The error has the text from Docker.
func docker(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := dockerCmd(ctx, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if err == nil {
		return out.String(), nil
	}
	if ctx.Err() != nil {
		return out.String(), fmt.Errorf("Docker did not answer in %s", timeout)
	}
	if text := strings.TrimSpace(errOut.String()); text != "" {
		return out.String(), errors.New(text)
	}
	return out.String(), err
}

// stream is a command that sends its output line by line (logs, builds, downloads).
type stream struct {
	lines  chan string
	cancel context.CancelFunc
	err    error // valid after lines is closed
}

func startStream(args ...string) *stream {
	ctx, cancel := context.WithCancel(context.Background())
	s := &stream{lines: make(chan string, 1024), cancel: cancel}
	pr, pw := io.Pipe()
	cmd := dockerCmd(ctx, args...)
	cmd.Stdout, cmd.Stderr = pw, pw
	if runtime.GOOS == "windows" {
		// "docker compose" and "docker build" start a second program. Windows does not
		// stop it together with docker.exe, so stop the full process tree.
		cmd.Cancel = func() error {
			return exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(cmd.Process.Pid)).Run()
		}
	}
	result := make(chan error, 1)
	go func() {
		err := cmd.Run()
		pw.Close()
		result <- err
	}()
	go func() {
		defer close(s.lines)
		r := bufio.NewReader(pr)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				select {
				case s.lines <- cleanLine(line):
				case <-ctx.Done():
				}
			}
			if err != nil {
				s.err = <-result
				return
			}
		}
	}()
	return s
}

// close stops the command and waits for its end, but not longer than 3 seconds.
func (s *stream) close() {
	if s == nil {
		return
	}
	s.cancel()
	limit := time.After(3 * time.Second)
	for {
		select {
		case _, open := <-s.lines:
			if !open {
				return
			}
		case <-limit:
			return
		}
	}
}

var escapes = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)

// cleanLine keeps colors but removes codes that can move the cursor and break the screen.
func cleanLine(line string) string {
	line = strings.TrimRight(line, "\r\n")
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		line = line[i+1:]
	}
	line = escapes.ReplaceAllStringFunc(line, func(e string) string {
		if strings.HasPrefix(e, "\x1b[") && strings.HasSuffix(e, "m") {
			return e
		}
		return ""
	})
	line = strings.ReplaceAll(line, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r < 32 && r != 27 || r == 127 {
			return -1
		}
		return r
	}, line)
}

// ---------- Containers ----------

type portBinding struct{ HostIp, HostPort string }

// Container has the parts of "docker inspect" that the app shows.
type Container struct {
	ID      string `json:"Id"`
	Name    string
	Image   string // image ID
	Created time.Time
	State   struct {
		Status    string
		ExitCode  int
		OOMKilled bool
		Error     string
		StartedAt time.Time
		Health    *struct{ Status string }
	}
	Config struct {
		Image  string
		Env    []string
		Labels map[string]string
	}
	HostConfig struct {
		PortBindings  map[string][]portBinding
		RestartPolicy struct{ Name string }
		NetworkMode   string
	}
	Mounts          []struct{ Type, Name, Source, Destination string }
	NetworkSettings struct {
		Ports    map[string][]portBinding
		Networks map[string]struct{ IPAddress string }
	}
}

const composeLabel = "com.docker.compose."

func (c *Container) label(name string) string { return c.Config.Labels[composeLabel+name] }
func (c *Container) running() bool            { return c.State.Status == "running" }
func (c *Container) health() string {
	if c.State.Health == nil || c.State.Health.Status == "none" {
		return ""
	}
	return c.State.Health.Status
}

// title is the short name: the service name for compose, else the container name.
func (c *Container) title() string {
	if s := c.label("service"); s != "" {
		if n := c.label("container-number"); n != "" && n != "1" {
			return s + " #" + n
		}
		return s
	}
	return strings.TrimPrefix(c.Name, "/")
}

func (c *Container) env(key string) string {
	for _, e := range c.Config.Env {
		if k, v, _ := strings.Cut(e, "="); k == key {
			return v
		}
	}
	return ""
}

// crashed is true if the container stopped because of a problem.
// 130, 137 and 143 are the normal results of Ctrl+C and "docker stop".
// 255 is what Docker writes if Docker itself closed while the container ran.
func (c *Container) crashed() bool {
	s := c.State
	if s.Status == "restarting" || s.Status == "dead" {
		return true
	}
	return s.Status == "exited" && (s.OOMKilled || !slices.Contains([]int{0, 130, 137, 143, 255}, s.ExitCode))
}

// statusText tells the state in plain words.
func (c *Container) statusText(now time.Time) string {
	s := c.State
	switch s.Status {
	case "running":
		text := "Running for " + duration(now.Sub(s.StartedAt))
		switch c.health() {
		case "healthy":
			text += ", healthy"
		case "unhealthy":
			text += ", but its health check fails"
		case "starting":
			text += ", health check not ready yet"
		}
		return text
	case "restarting":
		return fmt.Sprintf("Crashes and restarts again and again (exit code %d). Look at the logs.", s.ExitCode)
	case "paused":
		return "Paused"
	case "created":
		if s.Error != "" {
			return "Did not start. " + explain(errors.New(s.Error))
		}
		return "Created, but not started yet"
	}
	switch {
	case s.OOMKilled:
		return "Ran out of memory. Look at the logs."
	case c.crashed():
		return fmt.Sprintf("Crashed (exit code %d). Look at the logs.", s.ExitCode)
	case s.ExitCode == 255:
		return "Stopped, because Docker closed"
	}
	return "Stopped"
}

func duration(d time.Duration) string {
	n, unit := int(d.Seconds()), "second"
	switch {
	case d >= 2*365*24*time.Hour:
		n, unit = int(d.Hours()/24/365), "year"
	case d >= 60*24*time.Hour:
		n, unit = int(d.Hours()/24/30), "month"
	case d >= 48*time.Hour:
		n, unit = int(d.Hours()/24), "day"
	case d >= time.Hour:
		n, unit = int(d.Hours()), "hour"
	case d >= time.Minute:
		n, unit = int(d.Minutes()), "minute"
	}
	if n = max(n, 0); n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

type port struct{ host, container string } // container is like "5432/tcp"

// ports returns the ports that your computer can reach, without IPv4/IPv6 duplicates.
func (c *Container) ports() []port {
	m := c.NetworkSettings.Ports
	if !c.running() {
		m = c.HostConfig.PortBindings
	}
	var out []port
	for inside, binds := range m {
		for _, b := range binds {
			p := port{b.HostPort, inside}
			if b.HostPort != "" && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	slices.SortFunc(out, func(a, b port) int {
		return strings.Compare(fmt.Sprintf("%6s%s", a.host, a.container), fmt.Sprintf("%6s%s", b.host, b.container))
	})
	return out
}

func loadContainers() ([]*Container, error) {
	ids, err := docker(15*time.Second, "ps", "-aq", "--no-trunc")
	if err != nil || strings.TrimSpace(ids) == "" {
		return nil, err
	}
	out, err := docker(15*time.Second, append([]string{"container", "inspect"}, strings.Fields(ids)...)...)
	// A container can go away between the two commands. Docker still prints the others.
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such container") {
		return nil, err
	}
	var list []*Container
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("cannot read the container list: %w", err)
	}
	slices.SortFunc(list, func(a, b *Container) int { return strings.Compare(a.title()+a.Name, b.title()+b.Name) })
	return list, nil
}

// ---------- Databases ----------

type database struct {
	name    string
	images  []string
	port    string
	env     string // settings that a new container needs
	console string // shell command that opens the database console
	address func(c *Container, host string) string
}

func dbURL(scheme, user, pass, host, db string) string {
	u := url.URL{Scheme: scheme, Host: host, Path: db}
	if user != "" && pass != "" {
		u.User = url.UserPassword(user, pass)
	} else if user != "" {
		u.User = url.User(user)
	}
	return u.String()
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func mysqlAddress(c *Container, host string) string {
	get := func(k string) string { return first(c.env("MYSQL_"+k), c.env("MARIADB_"+k)) }
	if user := get("USER"); user != "" {
		return dbURL("mysql", user, get("PASSWORD"), host, get("DATABASE"))
	}
	return dbURL("mysql", "root", get("ROOT_PASSWORD"), host, get("DATABASE"))
}

var databases = []database{
	{
		name: "PostgreSQL", port: "5432", env: "POSTGRES_PASSWORD=postgres",
		images:  []string{"postgres", "postgresql", "postgis", "pgvector", "timescaledb", "timescaledb-ha"},
		console: `exec psql -U "${POSTGRES_USER:-postgres}" "${POSTGRES_DB:-${POSTGRES_USER:-postgres}}"`,
		address: func(c *Container, host string) string {
			user := first(c.env("POSTGRES_USER"), "postgres")
			return dbURL("postgresql", user, c.env("POSTGRES_PASSWORD"), host, first(c.env("POSTGRES_DB"), user))
		},
	},
	{
		name: "MySQL", port: "3306", env: "MYSQL_ROOT_PASSWORD=root",
		images:  []string{"mysql", "mysql-server"},
		console: `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -uroot $MYSQL_DATABASE`,
		address: mysqlAddress,
	},
	{
		name: "MariaDB", port: "3306", env: "MARIADB_ROOT_PASSWORD=root",
		images:  []string{"mariadb"},
		console: `MYSQL_PWD="${MARIADB_ROOT_PASSWORD:-$MYSQL_ROOT_PASSWORD}" exec mariadb -uroot ${MARIADB_DATABASE:-$MYSQL_DATABASE}`,
		address: mysqlAddress,
	},
	{
		name: "MongoDB", port: "27017",
		images:  []string{"mongo", "mongodb", "mongodb-community-server"},
		console: `if [ -n "$MONGO_INITDB_ROOT_USERNAME" ]; then exec mongosh -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD"; else exec mongosh; fi`,
		address: func(c *Container, host string) string {
			return dbURL("mongodb", c.env("MONGO_INITDB_ROOT_USERNAME"), c.env("MONGO_INITDB_ROOT_PASSWORD"), host, "")
		},
	},
	{
		name: "Redis", port: "6379",
		images:  []string{"redis", "redis-stack", "redis-stack-server", "valkey"},
		console: `exec redis-cli`,
		address: func(c *Container, host string) string { return "redis://" + host },
	},
}

// imageBase gets "postgres" from "docker.io/library/postgres:17@sha256:...".
func imageBase(image string) string {
	image, _, _ = strings.Cut(image, "@")
	base, _, _ := strings.Cut(path.Base(image), ":")
	return base
}

func findDatabase(image string) *database {
	base := imageBase(image)
	for i := range databases {
		if slices.Contains(databases[i].images, base) {
			return &databases[i]
		}
	}
	return nil
}

func (c *Container) database() *database { return findDatabase(c.Config.Image) }

// address is what you paste into your app or browser: a database URL or a web URL.
func (c *Container) address() string {
	db := c.database()
	for _, p := range c.ports() {
		inside, proto, _ := strings.Cut(p.container, "/")
		isWeb := db == nil && proto == "tcp" && !slices.ContainsFunc(databases, func(d database) bool { return d.port == inside })
		switch {
		case db != nil && inside == db.port:
			return db.address(c, "localhost:"+p.host)
		case isWeb && inside == "443":
			return "https://localhost:" + p.host
		case isWeb:
			return "http://localhost:" + p.host
		}
	}
	return ""
}

// ---------- Images and volumes ----------

type Image struct{ ID, Repository, Tag, Size, CreatedSince string }

func (i *Image) unnamed() bool { return i.Repository == "<none>" }
func (i *Image) name() string {
	switch {
	case i.unnamed():
		return "(no name) " + shortID(i.ID)
	case i.Tag == "<none>":
		return i.Repository
	}
	return i.Repository + ":" + i.Tag
}

// ref is what Docker commands accept for this image.
func (i *Image) ref() string {
	if i.unnamed() || i.Tag == "<none>" {
		return i.ID
	}
	return i.name()
}

type Volume struct{ Name, Size string }

// title shortens the long random names that Docker gives to unnamed volumes.
func (v *Volume) title() string {
	if len(v.Name) == 64 {
		return "(no name) " + v.Name[:12]
	}
	return v.Name
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

func jsonLines[T any](text string) ([]*T, error) {
	var list []*T
	dec := json.NewDecoder(strings.NewReader(text))
	for {
		v := new(T)
		if err := dec.Decode(v); err == io.EOF {
			return list, nil
		} else if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
}

func loadImages() ([]*Image, error) {
	out, err := docker(15*time.Second, "image", "ls", "--no-trunc", "--format", "json")
	if err != nil {
		return nil, err
	}
	list, err := jsonLines[Image](out)
	slices.SortStableFunc(list, func(a, b *Image) int { return strings.Compare(a.name(), b.name()) })
	return list, err
}

func loadVolumes() ([]*Volume, error) {
	out, err := docker(15*time.Second, "volume", "ls", "--format", "json")
	if err != nil {
		return nil, err
	}
	return jsonLines[Volume](out)
}

// loadVolumeSizes can be slow, because Docker measures each volume on the disk.
func loadVolumeSizes() map[string]string {
	sizes := map[string]string{}
	out, err := docker(time.Minute, "system", "df", "-v", "--format", "{{json .Volumes}}")
	if err != nil {
		return sizes
	}
	var list []Volume
	if json.Unmarshal([]byte(out), &list) == nil {
		for _, v := range list {
			sizes[v.Name] = v.Size
		}
	}
	return sizes
}

// ---------- Projects (compose files and Dockerfiles) ----------

// Project is a compose project, or a folder with only a Dockerfile.
type Project struct {
	Name       string
	Dir        string
	Files      []string `json:",omitempty"` // compose files
	EnvFiles   []string `json:",omitempty"`
	Dockerfile string   `json:"-"`
	Here       bool     `json:"-"` // the folder where the app started
	Problem    string   `json:"-"` // why the compose file is not valid

	Containers []*Container `json:"-"`
}

func (p *Project) runningCount() (n int) {
	for _, c := range p.Containers {
		if c.running() {
			n++
		}
	}
	return n
}

func exists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}

// canStart is true if the compose files are on this computer.
func (p *Project) canStart() bool {
	return len(p.Files) > 0 && !slices.ContainsFunc(p.Files, func(f string) bool { return !exists(f) })
}

func (p *Project) upArgs() []string {
	args := []string{"compose", "--ansi", "never", "--progress", "plain", "-p", p.Name, "--project-directory", p.Dir}
	for _, f := range p.EnvFiles {
		args = append(args, "--env-file", f)
	}
	for _, f := range p.Files {
		args = append(args, "-f", f)
	}
	return append(args, "up", "-d", "--build")
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// groupProjects puts each compose container in its project. It returns the
// projects and the containers that have no project.
func groupProjects(containers []*Container, here *Project, saved []*Project) (projects []*Project, single []*Container) {
	byName := map[string]*Project{}
	add := func(p Project) *Project {
		if old := byName[p.Name]; old != nil {
			return old
		}
		p.Containers = nil
		byName[p.Name] = &p
		projects = append(projects, &p)
		return &p
	}
	if here != nil {
		add(*here)
	}
	for _, c := range containers {
		name := c.label("project")
		if name == "" {
			single = append(single, c)
			continue
		}
		p := add(Project{
			Name:     name,
			Dir:      c.label("project.working_dir"),
			Files:    splitList(c.label("project.config_files")),
			EnvFiles: splitList(c.label("project.environment_file")),
		})
		p.Containers = append(p.Containers, c)
	}
	for _, p := range saved {
		add(*p)
	}
	slices.SortStableFunc(projects, func(a, b *Project) int {
		if a.Here != b.Here {
			if a.Here {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return projects, single
}

func findFile(dir string, names ...string) string {
	for _, n := range names {
		if f := filepath.Join(dir, n); exists(f) {
			return f
		}
	}
	return ""
}

// projectIn looks for a compose file or a Dockerfile in a folder.
func projectIn(dir string) *Project {
	p := &Project{Dir: dir, Here: true, Name: projectName(filepath.Base(dir))}
	file := findFile(dir, "compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml")
	if file == "" {
		if p.Dockerfile = findFile(dir, "Dockerfile"); p.Dockerfile == "" {
			return nil
		}
		return p
	}
	p.Files = []string{file}
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	if o := findFile(dir, base+".override.yml", base+".override.yaml"); o != "" {
		p.Files = append(p.Files, o)
	}
	args := []string{"compose", "--project-directory", dir}
	for _, f := range p.Files {
		args = append(args, "-f", f)
	}
	out, err := docker(20*time.Second, append(args, "config", "--format", "json")...)
	if err != nil {
		p.Problem = err.Error()
		return p
	}
	var cfg struct{ Name string }
	if json.Unmarshal([]byte(out), &cfg) == nil && cfg.Name != "" {
		p.Name = cfg.Name
	}
	return p
}

var notNameChars = regexp.MustCompile(`[^a-z0-9_-]`)

// projectName uses the same rule as compose, so that both get the same name.
func projectName(s string) string {
	return first(strings.TrimLeft(notNameChars.ReplaceAllString(strings.ToLower(s), ""), "_-"), "app")
}

func savedProjectsFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "dockterm", "projects.json")
}

// layout is the size of the sidebar. The app keeps it for the next start.
type layout struct {
	Sidebar int  // width, or 0 for automatic
	Hidden  bool // hide the sidebar while the right side has the focus
}

func layoutFile() string { return filepath.Join(filepath.Dir(savedProjectsFile()), "layout.json") }

func readLayout() (l layout) {
	if data, err := os.ReadFile(layoutFile()); err == nil {
		_ = json.Unmarshal(data, &l)
	}
	return l
}

func (l layout) save() {
	data, _ := json.Marshal(l)
	_ = os.MkdirAll(filepath.Dir(layoutFile()), 0o755)
	_ = os.WriteFile(layoutFile(), data, 0o644) // only a convenience: the app works without it
}

func readSavedProjects() (list []*Project) {
	data, err := os.ReadFile(savedProjectsFile())
	if err == nil {
		_ = json.Unmarshal(data, &list) // a damaged file is the same as an empty list
	}
	return slices.DeleteFunc(list, func(p *Project) bool { return p == nil || p.Name == "" })
}

func writeSavedProjects(list []*Project) error {
	file := savedProjectsFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(list, "", "  ")
	return os.WriteFile(file, data, 0o644)
}

// ---------- New containers ----------

type newContainer struct{ image, name, ports, env, volumes, network string }

// suggest fills in good defaults from the image, so that the user can only press Enter.
func suggest(image string, used []string) (newContainer, error) {
	n := newContainer{image: image, name: projectName(imageBase(image))}
	out, err := docker(15*time.Second, "image", "inspect", image)
	if err != nil {
		return n, err
	}
	for i, base := 2, n.name; slices.Contains(used, n.name); i++ {
		n.name = fmt.Sprintf("%s-%d", base, i)
	}
	var info []struct {
		Config struct{ ExposedPorts, Volumes map[string]struct{} }
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil || len(info) == 0 {
		return n, fmt.Errorf("cannot read the image %s", image)
	}
	db := findDatabase(image)
	var ports, volumes []string
	for p := range info[0].Config.ExposedPorts {
		inside, proto, _ := strings.Cut(p, "/")
		if proto == "udp" || db != nil && inside != db.port {
			continue
		}
		ports = append(ports, freePort(inside)+":"+inside)
	}
	for v := range info[0].Config.Volumes {
		volumes = append(volumes, n.name+"-"+path.Base(v)+":"+v)
	}
	slices.Sort(ports)
	slices.Sort(volumes)
	n.ports, n.volumes = strings.Join(ports, " "), strings.Join(volumes, " ")
	if db != nil {
		n.env = db.env
	}
	return n, nil
}

// freePort returns the port, or the next one that no program uses.
func freePort(p string) string {
	var n int
	if _, err := fmt.Sscan(p, &n); err != nil {
		return p
	}
	for try := n; try < n+20 && try < 65536; try++ {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", try), 150*time.Millisecond)
		if err != nil {
			return fmt.Sprint(try)
		}
		conn.Close()
	}
	return p
}

func (n newContainer) args() ([]string, error) {
	args := []string{"create"}
	if n.name != "" {
		args = append(args, "--name", n.name)
	}
	for _, f := range []struct{ flag, text string }{{"-p", n.ports}, {"-e", n.env}, {"-v", n.volumes}} {
		words, err := splitWords(f.text)
		if err != nil {
			return nil, err
		}
		for _, w := range words {
			if f.flag == "-e" && !strings.Contains(w, "=") {
				return nil, fmt.Errorf("setting %q must look like NAME=value", w)
			}
			args = append(args, f.flag, w)
		}
	}
	if n.network != "" {
		args = append(args, "--network="+n.network)
	}
	return append(args, n.image), nil
}

// start makes the container and starts it. If the start fails, it deletes the new
// container again, so that the user can correct the form and use the same name.
func (n newContainer) start() (id string, err error) {
	args, err := n.args()
	if err != nil {
		return "", err
	}
	out, err := docker(time.Minute, args...)
	if err != nil {
		return "", err
	}
	id = strings.TrimSpace(out)
	if _, err = docker(time.Minute, "start", id); err != nil {
		_, _ = docker(time.Minute, "rm", "--volumes", id) // also the unnamed volumes that it made
	}
	return id, err
}

// splitWords splits on spaces. Text in double quotes stays together.
func splitWords(s string) (words []string, err error) {
	var word strings.Builder
	quoted, started := false, false
	flush := func() {
		if started {
			words = append(words, word.String())
		}
		word.Reset()
		started = false
	}
	for _, r := range s {
		switch {
		case r == '"':
			quoted, started = !quoted, true
		case r == ' ' && !quoted:
			flush()
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if quoted {
		return nil, errors.New(`a " is missing`)
	}
	flush()
	return words, nil
}

// ---------- Errors in plain words ----------

var (
	portInError = regexp.MustCompile(`(?:\d+\.\d+\.\d+\.\d+|\[::\]|::):(\d+)`)
	nameInError = regexp.MustCompile(`container name "/?([^"]+)"`)
)

func dockerIsDown(err error) bool {
	if err == nil {
		return false
	}
	t := strings.ToLower(err.Error())
	for _, s := range []string{"failed to connect to the docker api", "cannot connect to the docker daemon", "error during connect", "docker desktop is unable", "docker did not answer"} {
		if strings.Contains(t, s) {
			return true
		}
	}
	return false
}

var networkInError = regexp.MustCompile(`network (\S+) not found`)

// explain changes a Docker error to a sentence that tells what to do.
func explain(err error) string {
	text := err.Error()
	low := strings.ToLower(text)
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(low, p) })
	}
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "The docker command is not installed, or it is not in your PATH."
	case dockerIsDown(err):
		return "Docker is not running."
	case has("port is already allocated", "ports are not available", "address already in use", "only one usage of each socket"):
		which := "A port"
		if m := portInError.FindStringSubmatch(text); m != nil {
			which = "Port " + m[1]
		}
		return which + " is already in use by another program or container. Stop that one, or use a different port."
	case has("is already in use by container"):
		which := "this name"
		if m := nameInError.FindStringSubmatch(text); m != nil {
			which = "the name " + m[1]
		}
		return "Another container has " + which + ". Delete that container first, or use a different name."
	case has("volume is in use"):
		return "A container uses this volume. Delete that container first."
	case has("image is being used", "image is referenced", "must be forced"):
		return "A container uses this image. Delete that container first."
	case has("pull access denied", "manifest unknown", "not found: manifest", "repository does not exist", "failed to resolve reference"):
		return "Docker cannot find this image. Check the name and the version."
	case has("no such host", "tls handshake timeout", "i/o timeout"):
		return "Docker cannot reach the internet. Check your connection."
	}
	if m := networkInError.FindStringSubmatch(text); m != nil {
		return "There is no network with the name " + m[1] + ". Press 4 to see your networks."
	}
	if has("pool overlaps") {
		return "Another network uses these addresses. Use a different subnet, or leave it empty."
	}
	if _, daemon, ok := strings.Cut(text, "Error response from daemon: "); ok {
		text, _, _ = strings.Cut(daemon, "\n") // the lines after it only repeat the command
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	return strings.TrimPrefix(strings.TrimPrefix(last, "Error response from daemon: "), "Error: ")
}
