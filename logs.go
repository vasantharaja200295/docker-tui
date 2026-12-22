package main

// This file makes logs easy to read. Each program writes its logs in a different
// format. The app finds the time, the level and the message, and shows them in columns.

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"image/color"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	levelError = "ERROR"
	levelWarn  = "WARN"
	levelInfo  = "INFO"
	levelDebug = "DEBUG"
)

type logLine struct {
	raw     string // the line as the program wrote it
	build   bool   // a line of a build has its own format
	service string // only in the log of a project
	at      time.Time
	level   string
	source  string // the part of the program, for example [InnoDB]
	text    string
	code    string // an error code, for example MY-010068

	// The drawn line. It is slow to make, so keep it until the look changes.
	drawn     []string
	drawnLook logLook
}

type logLook struct {
	w    int
	dark bool
}

// ---------- Read a line ----------

var levelNames = map[string]string{
	"trace": levelDebug, "debug": levelDebug, "dbg": levelDebug, "verbose": levelDebug,
	"info": levelInfo, "inf": levelInfo, "information": levelInfo, "log": levelInfo, "note": levelInfo, "notice": levelInfo, "system": levelInfo,
	"warn": levelWarn, "warning": levelWarn, "wrn": levelWarn,
	"error": levelError, "err": levelError, "fatal": levelError, "panic": levelError, "critical": levelError, "crit": levelError, "alert": levelError, "emerg": levelError, "severe": levelError,
}

func levelOf(word string) string {
	return levelNames[strings.TrimRight(strings.ToLower(word), "12345")] // PostgreSQL has DEBUG1 to DEBUG5
}

var (
	composePrefix = regexp.MustCompile(`^([\w.-]+)\s*\| ?(.*)$`)
	ownTime       = regexp.MustCompile(`^\[?(?:\d{4}[-/]\d\d[-/]\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?|\d{1,2}/\d{1,2}/\d{4},? \d{1,2}:\d\d:\d\d(?: [AP]M)?)(?: ?(?:Z|[+-]\d\d:?\d\d|UTC|GMT|CES?T|IST|[ECMP][SD]T)\b)?\]?[\s:-]*`)
	redisStart    = regexp.MustCompile(`^\d+:[XCSM] \d\d \w{3} \d{4} [\d:.]+ ([*#.-]) `)
	processID     = regexp.MustCompile(`^(?:\[\d+\]:?\s+|\d+#\d+:\s+(?:\*\d+\s+)?|\d+\s+-\s+)`)
	bracketed     = regexp.MustCompile(`^\[([^\[\]]{1,40})\]:?\s*`)
	levelStart    = regexp.MustCompile(`^(?:([A-Za-z]{3,11}\d?)\s*(?::|\||- )\s*|([A-Z]{3,9})\s+)`)
	nameThenLevel = regexp.MustCompile(`^([\w.]+) - ([A-Z]+) - `)
	errorCode     = regexp.MustCompile(`^[A-Z]{2,5}-\d+$`)
	webRequest    = regexp.MustCompile(`^(\S+) \S+ \S+ \[[^\]]+\] "([A-Z]+ \S+)[^"]*" (\d{3}) `)
	logfmtLevel   = regexp.MustCompile(`\b(?:level|lvl|severity)="?(\w+)"?`)
	logfmtText    = regexp.MustCompile(`\bmsg=("(?:[^"\\]|\\.)*"|\S+)`)
	logfmtNoise   = regexp.MustCompile(`\b(?:time|ts|level|lvl|severity|msg)=(?:"(?:[^"\\]|\\.)*"|\S+)\s*`)
	errorWords    = regexp.MustCompile(`(?i)\b(\w*error|fatal|panic|\w*exception|failed)\b`)
	warnWords     = regexp.MustCompile(`(?i)\b(warn|warning)\b`)
)

// parseLog reads one line from "docker logs -t" or "docker compose logs -t".
func parseLog(line string, project bool) *logLine {
	l := &logLine{}
	if project {
		if m := composePrefix.FindStringSubmatch(line); m != nil {
			l.service, line = m[1], m[2]
		}
	}
	stamp, rest, _ := strings.Cut(line, " ")
	if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
		l.at, line = at.Local(), rest
	}
	l.raw = line
	l.text = strings.TrimRight(ansi.Strip(line), " ")

	switch {
	case strings.HasPrefix(l.text, "{") && l.readJSON():
	case l.readWebRequest():
	case l.readLogfmt():
	default:
		l.readText()
	}
	if l.level == "" {
		switch {
		case errorWords.MatchString(l.text):
			l.level = levelError
		case warnWords.MatchString(l.text):
			l.level = levelWarn
		}
	}
	return l
}

// readText removes the parts at the start of the line one by one.
func (l *logLine) readText() {
	rest := l.text
	if m := redisStart.FindStringSubmatch(rest); m != nil {
		l.level = map[string]string{"#": levelWarn, "*": levelInfo}[m[1]]
		l.level = first(l.level, levelDebug)
		l.text = rest[len(m[0]):]
		return
	}
	for range 8 {
		before := rest
		rest = rest[len(ownTime.FindString(rest)):]
		rest = rest[len(processID.FindString(rest)):]
		if number, after, ok := strings.Cut(rest, " "); ok && strings.HasPrefix(after, "[") {
			if _, err := strconv.Atoi(number); err == nil {
				rest = after // the thread number of MySQL
			}
		}
		if m := nameThenLevel.FindStringSubmatch(rest); m != nil && l.level == "" && levelOf(m[2]) != "" {
			l.source, l.level, rest = "["+m[1]+"]", levelOf(m[2]), rest[len(m[0]):]
		}
		if m := bracketed.FindStringSubmatch(rest); m != nil {
			word := strings.TrimSpace(m[1])
			switch {
			case l.level == "" && levelOf(word) != "":
				l.level = levelOf(word)
			case errorCode.MatchString(word):
				l.code = word
			default:
				l.source = strings.TrimSpace(l.source + " [" + word + "]")
			}
			rest = rest[len(m[0]):]
		} else if m := levelStart.FindStringSubmatch(rest); m != nil && l.level == "" {
			if level := levelOf(m[1] + m[2]); level != "" {
				l.level, rest = level, rest[len(m[0]):]
			}
		}
		if rest == before {
			break
		}
	}
	if strings.TrimSpace(rest) == "" && l.source == "" {
		return // there is only a time or a level, so show the line as it is
	}
	l.text = rest
}

func (l *logLine) readWebRequest() bool {
	m := webRequest.FindStringSubmatch(l.text)
	if m == nil {
		return false
	}
	l.level = levelInfo
	if m[3][0] == '5' {
		l.level = levelError
	} else if m[3][0] == '4' {
		l.level = levelWarn
	}
	l.text = m[2] + " " + m[3] + "  from " + m[1]
	return true
}

func (l *logLine) readLogfmt() bool {
	level, text := logfmtLevel.FindStringSubmatch(l.text), logfmtText.FindStringSubmatch(l.text)
	if level == nil || text == nil || levelOf(level[1]) == "" {
		return false
	}
	msg := text[1]
	if s, err := strconv.Unquote(msg); err == nil {
		msg = s
	}
	l.level = levelOf(level[1])
	l.text = strings.TrimSpace(oneLine(msg) + "  " + logfmtNoise.ReplaceAllString(l.text, ""))
	return true
}

func (l *logLine) readJSON() bool {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(l.text))
	dec.UseNumber() // keeps large numbers as they are
	if dec.Decode(&m) != nil {
		return false
	}
	take := func(keys ...string) (found string) {
		for _, k := range keys {
			if v, ok := m[k]; ok && found == "" {
				found = jsonText(v)
				delete(m, k)
			}
		}
		return found
	}
	if _, isMongo := m["attr"]; isMongo || m["c"] != nil && m["ctx"] != nil {
		l.level = map[string]string{"I": levelInfo, "W": levelWarn, "E": levelError, "F": levelError}[take("s")]
		l.level = first(l.level, levelDebug)
		l.source = "[" + take("c") + "]"
		msg := take("msg")
		if attr, ok := m["attr"].(map[string]any); ok {
			m = attr
		}
		m["msg"] = msg
	}
	text := take("msg", "message", "event")
	if text == "" {
		return false
	}
	if level := take("level", "severity", "lvl", "levelname"); l.level == "" {
		l.level = levelOf(level)
		if n, err := strconv.Atoi(level); err == nil { // pino and bunyan use 10, 20, 30 ...
			l.level = [...]string{levelDebug, levelDebug, levelDebug, levelInfo, levelWarn, levelError, levelError}[max(0, min(n/10, 6))]
		}
	}
	for _, noise := range []string{"t", "ts", "time", "timestamp", "@timestamp", "pid", "hostname", "v", "id", "ctx"} {
		if _, isObject := m[noise].(map[string]any); noise != "id" || !isObject {
			delete(m, noise)
		}
	}
	l.text = oneLine(text)
	for i, k := range slices.Sorted(maps.Keys(m)) {
		if i == 0 {
			l.text += " "
		}
		v := jsonText(m[k])
		if strings.Contains(v, " ") && !strings.HasPrefix(v, "{") && !strings.HasPrefix(v, "[") {
			v = strconv.Quote(v)
		}
		l.text += " " + k + "=" + oneLine(v)
	}
	return true
}

func jsonText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	data, _ := json.Marshal(v)
	return string(data)
}

func oneLine(s string) string { return cleanLine(strings.ReplaceAll(s, "\n", " ")) }

// ---------- Draw a line ----------

const (
	timeWidth    = 10
	levelWidth   = 7
	serviceWidth = 14
)

func (l *logLine) draw(w int, dark bool) []string {
	look := logLook{w, dark}
	if l.drawn != nil && l.drawnLook == look {
		return l.drawn
	}
	if l.build {
		l.drawn, l.drawnLook = buildLogView([]string{l.raw}, w), look
		return l.drawn
	}
	prefix, indent := "", 0
	column := func(text string, width int, style lipgloss.Style) {
		text = ansi.Truncate(text, width-2, "…")
		prefix += style.Render(text) + strings.Repeat(" ", width-ansi.StringWidth(text))
		indent += width
	}
	if w >= 50 && !l.at.IsZero() {
		clock := l.at.Format("15:04:05")
		if strings.TrimSpace(l.text) == "" {
			clock = "" // an empty line
		}
		column(clock, timeWidth, fg(theme.faint))
	}
	style := map[string]lipgloss.Style{
		levelError: bold(theme.onBad).Background(theme.bad),
		levelWarn:  bold(theme.warn),
		levelInfo:  fg(theme.focus),
	}
	if s, ok := style[l.level]; ok {
		column(l.level, levelWidth, s)
	} else {
		column(l.level, levelWidth, fg(theme.faint))
	}
	if l.service != "" {
		column(l.service, serviceWidth, bold(serviceColor(l.service)))
	}

	base := theme.text
	switch l.level {
	case levelError:
		base = theme.bad
	case levelDebug:
		base = theme.dim
	}
	body := highlight(l.text, base)
	if l.source != "" {
		body = fg(theme.dim).Render(l.source) + " " + body
	}
	l.drawn, l.drawnLook = nil, look
	for i, part := range strings.Split(lipgloss.Wrap(body, max(10, w-indent), " "), "\n") {
		if i > 0 {
			prefix = strings.Repeat(" ", indent)
		}
		l.drawn = append(l.drawn, prefix+part)
	}
	if l.code != "" {
		last := &l.drawn[len(l.drawn)-1]
		if ansi.StringWidth(*last)+2+len(l.code) <= w {
			*last += fg(theme.faint).Render("  " + l.code)
		} else {
			l.drawn = append(l.drawn, strings.Repeat(" ", indent)+fg(theme.faint).Render(l.code))
		}
	}
	return l.drawn
}

// serviceColor gives each service of a project its own color.
func serviceColor(name string) color.Color {
	h := fnv.New32a()
	h.Write([]byte(name))
	colors := []color.Color{theme.key, theme.good, theme.number, theme.brand, theme.warn}
	return colors[h.Sum32()%uint32(len(colors))]
}

var tokens = regexp.MustCompile(
	`\b(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)( /[^\s"]*)(?: HTTP/[\d.]+)?"?( \d{3}\b)?` + // 1 method, 2 path, 3 status
		`|("(?:[^"\\]|\\.)*"|'[^'\s]*')` + // 4 text in quotes
		`|(\b[a-z][a-z0-9+.-]*://[^\s"'<>]+)` + // 5 URL
		`|(\b[A-Za-z_][\w.-]*=[=>]?)` + // 6 name of a setting, or a name before => or ==
		`|((?:/[\w.@%+~-]+){2,}/?)` + // 7 file
		`|(\b\d+(?:[.:]\d+)*(?:%|\s?(?:ms|s|kB|KB|MB|GB|MiB|GiB)\b|\b))` + // 8 number
		`|(=>|<=|>=|!=|==|->|<-|&&|\|\||::)`) // 9 operator: one color, so that a font can draw a ligature

// highlight gives each kind of word its own color.
func highlight(text string, base color.Color) string {
	var b strings.Builder
	put := func(c color.Color, from, to int) {
		if from >= 0 && from < to {
			b.WriteString(fg(c).Render(text[from:to]))
		}
	}
	at := 0
	for _, m := range tokens.FindAllStringSubmatchIndex(text, -1) {
		put(base, at, m[0])
		at = m[1]
		if m[2] >= 0 {
			b.WriteString(bold(theme.number).Render(text[m[2]:m[3]]))
			put(theme.key, m[4], m[5])
			if m[6] >= 0 {
				put(base, m[5], m[6])
				status := map[byte]color.Color{'2': theme.good, '3': theme.focus, '4': theme.warn, '5': theme.bad}[text[m[6]+1]]
				if status == nil {
					status = base
				}
				b.WriteString(bold(status).Render(text[m[6]:m[7]]))
			} else {
				put(base, m[5], m[1])
			}
			continue
		}
		put(theme.good, m[8], m[9])
		put(theme.focus, m[10], m[11])
		if m[12] >= 0 {
			name := strings.TrimRight(text[m[12]:m[13]], "=>")
			if m[12]+len(name) == m[13]-1 {
				put(theme.dim, m[12], m[13])
			} else {
				put(base, m[12], m[12]+len(name))
				put(theme.focus, m[12]+len(name), m[13])
			}
		}
		put(theme.key, m[14], m[15])
		put(theme.number, m[16], m[17])
		put(theme.focus, m[18], m[19])
	}
	put(base, at, len(text))
	return b.String()
}

// logLinesView draws the log in columns, with a line between two days.
func logLinesView(list []*logLine, filter string, w int, dark bool) []string {
	filter = strings.ToLower(filter)
	var lines []string
	day := ""
	for _, l := range list {
		if filter != "" && !strings.Contains(strings.ToLower(l.service+" "+l.raw+" "+l.text+" "+l.level), filter) {
			continue
		}
		if !l.at.IsZero() {
			if d := l.at.Format("Monday, 2 January 2006"); d != day {
				day = d
				if len(lines) > 0 {
					lines = append(lines, "")
				}
				lines = append(lines, fg(theme.line).Render("── ")+bold(theme.dim).Render(d)+fg(theme.line).Render(" "+strings.Repeat("─", max(0, w-len(d)-4))))
			}
		}
		lines = append(lines, l.draw(w, dark)...)
	}
	return lines
}

// rawLogsView shows the log as the program wrote it.
func rawLogsView(list []*logLine, filter string, w int) []string {
	raw := make([]string, len(list))
	for i, l := range list {
		raw[i] = l.raw
		if l.service != "" {
			raw[i] = fmt.Sprintf("%s | %s", l.service, l.raw)
		}
	}
	return logView(raw, filter, w)
}
