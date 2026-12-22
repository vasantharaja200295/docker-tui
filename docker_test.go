package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func testContainer(image string, env []string, inside, host string) *Container {
	c := &Container{Name: "/x"}
	c.State.Status = "running"
	c.Config.Image, c.Config.Env = image, env
	c.NetworkSettings.Ports = map[string][]portBinding{inside: {{"0.0.0.0", host}, {"::", host}}}
	return c
}

func TestAddress(t *testing.T) {
	for _, tt := range []struct {
		image  string
		env    []string
		inside string
		want   string
	}{
		{"postgres:17", []string{"POSTGRES_PASSWORD=p@ss/word", "POSTGRES_DB=shop"}, "5432/tcp", "postgresql://postgres:p%40ss%2Fword@localhost:9999/shop"},
		{"docker.io/postgis/postgis:17@sha256:abc", nil, "5432/tcp", "postgresql://postgres@localhost:9999/postgres"},
		{"mysql", []string{"MYSQL_ROOT_PASSWORD=r"}, "3306/tcp", "mysql://root:r@localhost:9999"},
		{"mariadb", []string{"MARIADB_USER=u", "MARIADB_PASSWORD=p", "MARIADB_DATABASE=d"}, "3306/tcp", "mysql://u:p@localhost:9999/d"},
		{"mongo:8", nil, "27017/tcp", "mongodb://localhost:9999"},
		{"redis", nil, "6379/tcp", "redis://localhost:9999"},
		{"mongo-express", nil, "8081/tcp", "http://localhost:9999"},
		{"localhost:5000/my-app", nil, "443/tcp", "https://localhost:9999"},
		{"dns", nil, "53/udp", ""},
	} {
		c := testContainer(tt.image, tt.env, tt.inside, "9999")
		if got := c.address(); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.image, got, tt.want)
		}
		if n := len(c.ports()); n != 1 {
			t.Errorf("%s: the IPv4 and IPv6 ports must be one line, got %d", tt.image, n)
		}
	}
}

func TestCrashed(t *testing.T) {
	for code, want := range map[int]bool{0: false, 1: true, 127: true, 137: false, 143: false, 255: false} {
		c := &Container{}
		c.State.Status, c.State.ExitCode = "exited", code
		if c.crashed() != want {
			t.Errorf("exit code %d: crashed must be %v", code, want)
		}
	}
}

func TestGroupProjects(t *testing.T) {
	db := testContainer("postgres", nil, "5432/tcp", "1")
	db.Config.Labels = map[string]string{composeLabel + "project": "shop", composeLabel + "service": "db", composeLabel + "project.config_files": "a.yaml,b.yaml"}
	solo := testContainer("redis", nil, "6379/tcp", "2")
	projects, single := groupProjects([]*Container{db, solo}, &Project{Name: "zeta", Here: true}, []*Project{{Name: "old"}, {Name: "shop"}})
	var names []string
	for _, p := range projects {
		names = append(names, p.Name)
	}
	if want := []string{"zeta", "old", "shop"}; !slices.Equal(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	if shop := projects[2]; len(shop.Files) != 2 || len(shop.Containers) != 1 || shop.Containers[0].title() != "db" {
		t.Errorf("shop is wrong: %+v", shop)
	}
	if len(single) != 1 || single[0] != solo {
		t.Errorf("the container with no project is wrong: %v", single)
	}
}

func TestNewContainerArgs(t *testing.T) {
	n := newContainer{"postgres:17", "db", "5433:5432", `POSTGRES_PASSWORD=x NOTE="two words"`, "db-data:/data", "my-net"}
	got, err := n.args()
	want := []string{"create", "--name", "db", "-p", "5433:5432", "-e", "POSTGRES_PASSWORD=x", "-e", "NOTE=two words", "-v", "db-data:/data", "--network=my-net", "postgres:17"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{"NO_VALUE", `A="open`} {
		n.env = bad
		if _, err := n.args(); err == nil {
			t.Errorf("setting %q must give an error", bad)
		}
	}
}

func TestCleanLine(t *testing.T) {
	for in, want := range map[string]string{
		"10%\r50%\r100%\r\n":                 "100%",
		"\x1b[2J\x1b[31mred\x1b[0m\x1b[1A\n": "\x1b[31mred\x1b[0m",
		"\x1b]0;title\x07a\tb\x08":           "a    b",
	} {
		if got := cleanLine(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestExplain(t *testing.T) {
	for in, want := range map[string]string{
		"Error response from daemon: Bind for 0.0.0.0:5432 failed: port is already allocated":                  "Port 5432 is already in use by another program or container. Stop that one, or use a different port.",
		`Error response from daemon: Conflict. The container name "/db" is already in use by container "abc".`: "Another container has the name db. Delete that container first, or use a different name.",
		"Error response from daemon: something new":                                                            "something new",
	} {
		if got := explain(errors.New(in)); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if !dockerIsDown(errors.New("failed to connect to the docker API at npipe:////./pipe/x; check if the daemon is running")) {
		t.Error("this error must mean that Docker is off")
	}
}

func TestStatusText(t *testing.T) {
	now := time.Now()
	c := testContainer("redis", nil, "6379/tcp", "1")
	c.State.StartedAt = now.Add(-3 * time.Hour)
	if got := c.statusText(now); got != "Running for 3 hours" {
		t.Error(got)
	}
	c.State.Status, c.State.ExitCode = "exited", 1
	if got := c.statusText(now); got != "Crashed (exit code 1). Look at the logs." {
		t.Error(got)
	}
	c.State.ExitCode = 0
	if got := c.statusText(now); got != "Stopped" {
		t.Error(got)
	}
}

func TestParseLog(t *testing.T) {
	for _, tt := range []struct{ line, level, source, text string }{
		// MySQL
		{"2026-12-17T19:29:31.098102Z 0 [Warning] [MY-010068] [Server] CA certificate ca.pem is self signed.", levelWarn, "[Server]", "CA certificate ca.pem is self signed."},
		{"2026-12-22 08:17:36+00:00 [Note] [Entrypoint]: Switching to dedicated user 'mysql'", levelInfo, "[Entrypoint]", "Switching to dedicated user 'mysql'"},
		{"'/var/lib/mysql/mysql.sock' -> '/var/run/mysqld/mysqld.sock'", "", "", "'/var/lib/mysql/mysql.sock' -> '/var/run/mysqld/mysqld.sock'"},
		// PostgreSQL
		{"2026-12-11 17:23:10.795 UTC [1] LOG:  database system is ready to accept connections", levelInfo, "", "database system is ready to accept connections"},
		{`2026-12-11 17:23:56.084 UTC [74] ERROR:  syntax error at or near "g_" at character 1`, levelError, "", `syntax error at or near "g_" at character 1`},
		{"2026-12-11 17:23:56.084 UTC [74] STATEMENT:  g_", "", "", "STATEMENT:  g_"},
		// Redis, MongoDB, nginx
		{"1:M 22 Dec 2026 08:17:36.123 * Ready to accept connections tcp", levelInfo, "", "Ready to accept connections tcp"},
		{"1:C 22 Dec 2026 08:17:36.123 # Warning: no config file", levelWarn, "", "Warning: no config file"},
		{`{"t":{"$date":"2026-12-22T08:17:36.123+00:00"},"s":"I","c":"NETWORK","id":23016,"ctx":"listener","msg":"Waiting for connections","attr":{"port":27017,"ssl":"off"}}`, levelInfo, "[NETWORK]", "Waiting for connections  port=27017 ssl=off"},
		{`172.17.0.1 - - [22/Dec/2026:08:17:36 +0000] "GET /missing HTTP/1.1" 404 153 "-" "curl/8.7" "-"`, levelWarn, "", "GET /missing 404  from 172.17.0.1"},
		{"2026/12/22 08:17:36 [notice] 1#1: start worker processes", levelInfo, "", "start worker processes"},
		// Apps: pino, zap, logfmt, Python, NestJS, plain text
		{`{"level":50,"time":1766391456123,"pid":1,"hostname":"abc","msg":"payment failed","orderId":7,"note":"two words"}`, levelError, "", `payment failed  note="two words" orderId=7`},
		{`{"severity":"warning","message":"slow query","ms":812}`, levelWarn, "", "slow query  ms=812"},
		{`time="2026-12-22T08:17:36Z" level=info msg="server started" port=8080`, levelInfo, "", "server started  port=8080"},
		{"2026-12-22 08:17:36,123 - app.db - ERROR - cannot connect", levelError, "[app.db]", "cannot connect"},
		{"[2026-12-22 08:17:36 +0000] [1] [INFO] Listening at: http://0.0.0.0:8000", levelInfo, "", "Listening at: http://0.0.0.0:8000"},
		{"INFO:     Application startup complete.", levelInfo, "", "Application startup complete."},
		{"[Nest] 1  - 12/22/2026, 8:17:36 AM     LOG [NestFactory] Starting Nest application...", levelInfo, "[Nest] [NestFactory]", "Starting Nest application..."},
		{"Error: connect ECONNREFUSED 127.0.0.1:5432", levelError, "", "connect ECONNREFUSED 127.0.0.1:5432"},
		{"    at listenInCluster (node:net:1997:12)", "", "", "    at listenInCluster (node:net:1997:12)"},
		{"TypeError: x is not a function", levelError, "", "TypeError: x is not a function"},
		{"Server listens on port 3000", "", "", "Server listens on port 3000"},
		{"{not json", "", "", "{not json"},
		{"", "", "", ""},
	} {
		l := parseLog("2026-12-22T08:17:36.123456789Z "+tt.line, false)
		if l.level != tt.level || l.source != tt.source || l.text != tt.text {
			t.Errorf("%s\n got %q %q %q\nwant %q %q %q", tt.line, l.level, l.source, l.text, tt.level, tt.source, tt.text)
		}
		if l.at.IsZero() || l.raw != tt.line {
			t.Errorf("%s: wrong time or original text: %v %q", tt.line, l.at, l.raw)
		}
		// Colors must not change the text.
		if got := ansi.Strip(highlight(l.text, theme.text)); got != l.text {
			t.Errorf("highlight changed the text: %q", got)
		}
	}
	l := parseLog("shop-db-1  | 2026-12-22T08:17:36Z hello", true)
	if l.service != "shop-db-1" || l.text != "hello" || l.at.IsZero() {
		t.Errorf("a compose line is wrong: %+v", l)
	}
	if l := parseLog("a | b", false); l.text != "a | b" || !l.at.IsZero() {
		t.Errorf("a line with no time is wrong: %+v", l)
	}
}

func TestDrawLog(t *testing.T) {
	l := parseLog("2026-12-22T08:17:36Z ERROR "+strings.Repeat("long words ", 30), false)
	for _, w := range []int{12, 40, 80} {
		for _, part := range l.draw(w, true) {
			if got := ansi.StringWidth(part); got > max(w, 17) {
				t.Errorf("width %d: a line has %d cells", w, got)
			}
		}
	}
}

func TestSortTags(t *testing.T) {
	var tags []*hubTag
	for _, n := range []string{"trixie", "16.4", "17-alpine", "9", "latest", "17", "17.2", "16-alpine", "18-rc1"} {
		tags = append(tags, &hubTag{Name: n})
	}
	sortTags(tags)
	var got []string
	for _, tag := range tags {
		got = append(got, tag.Name)
	}
	if want := []string{"latest", "17", "17.2", "16.4", "9", "17-alpine", "16-alpine", "trixie", "18-rc1"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestHighlightKeepsText(t *testing.T) {
	for _, text := range []string{"a=>b", "x == 1 && y != 2", "key=value", "map[a]=>/tmp/x/y", "x=", "a==b", "std::io -> 5 <= 6", "=> -> <-"} {
		if got := ansi.Strip(highlight(text, theme.text)); got != text {
			t.Errorf("got %q, want %q", got, text)
		}
	}
}

func TestExplainDaemon(t *testing.T) {
	for text, want := range map[string]string{
		"Error response from daemon: failed to set up container networking: network nope not found\nfailed to start containers: 7fc": "There is no network with the name nope. Press 4 to see your networks.",
		"Error response from daemon: something bad\nfailed to start containers: 7fc":                                                 "something bad",
		"one\nError: two": "two",
	} {
		if got := explain(errors.New(text)); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestCountText(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1500: "1K", 382942: "382K", 13416921702: "13B"} {
		if got := countText(n); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestBuild(t *testing.T) {
	b := &Build{Ref: "desktop-linux/desktop-linux/9y5msxywkbhw", Status: "Error"}
	if b.title() != "build 9y5msxy" {
		t.Error(b.title())
	}
	b.info = &buildInfo{Status: "canceled", Context: `C:\code\shop`}
	if _, word, _ := b.state(); word != "canceled" {
		t.Error("a canceled build must not look like a failed build:", word)
	}
	b.info.Labels = []struct{ Name, Value string }{{composeLabel + "service", "web"}}
	if b.title() != "web" {
		t.Error(b.title())
	}
}

// Each screen must have the exact size of the window, also with a small window or a changed sidebar.
func TestScreenSize(t *testing.T) {
	t.Setenv("AppData", t.TempDir())
	m := newModel(t.TempDir())
	m.loaded = true
	m.containers = []*Container{testContainer("postgres", nil, "5432/tcp", "1")}
	m.networks = []*Network{{Name: "shop", Driver: "bridge"}, {Name: "bridge", Driver: "bridge"}}
	m.builds = []*Build{{Ref: "a/b/c", Status: "Completed"}}
	m.regroup()
	for _, size := range [][2]int{{44, 12}, {70, 24}, {84, 24}, {100, 30}, {130, 40}, {200, 50}} {
		for p := range pageCount {
			for _, sidebar := range []int{0, 10, 500} {
				m.layout.Sidebar, m.page = sidebar, p
				m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				lines := strings.Split(m.View().Content, "\n")
				if len(lines) != size[1] {
					t.Errorf("%v page %d: %d lines", size, p, len(lines))
				}
				for i, l := range lines {
					if w := ansi.StringWidth(l); w != size[0] {
						t.Errorf("%v page %d sidebar %d line %d: %d cells", size, p, sidebar, i, w)
						break
					}
				}
			}
		}
	}
}
