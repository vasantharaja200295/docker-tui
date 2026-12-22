package main

// This file runs a shell of a container inside the app. The shell writes to a
// small virtual screen in memory, and view.go draws that screen in a tab.

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/xpty"
)

const bashOrSh = "if command -v bash >/dev/null 2>&1; then exec bash; else exec sh; fi"

type shell struct {
	key    string // container ID and tab
	term   *cvt.Emulator
	pty    xpty.Pty
	cmd    *exec.Cmd
	output chan []byte
	done   chan struct{} // closed when the program ends
	err    error         // valid after done is closed
	begin  time.Time
	back   int // how many lines the user scrolled back
}

type shellMsg struct {
	shell *shell
	data  []byte
	ended bool
}

func startShell(key, id, script string, w, h int) (*shell, error) {
	cmd := exec.Command("docker", "exec", "-it", "-e", "TERM=xterm-256color", id, "sh", "-c", script)
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	cmd.Dir = os.TempDir()
	cmd.Env = append(os.Environ(), "DOCKER_CLI_HINTS=false") // no "What's next" text after an error
	pty, err := xpty.NewPty(w, h)
	if err != nil {
		return nil, err
	}
	if err := pty.Start(cmd); err != nil {
		pty.Close()
		return nil, err
	}
	s := &shell{key: key, term: cvt.NewEmulator(w, h), pty: pty, cmd: cmd, begin: time.Now(),
		output: make(chan []byte, 256), done: make(chan struct{})}
	s.term.SetScrollbackSize(2000)
	go func() { // output of the program
		defer close(s.output)
		buf := make([]byte, 32*1024)
		for {
			n, err := pty.Read(buf)
			if n > 0 {
				s.output <- append([]byte(nil), buf[:n]...)
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { // keys, and answers of the virtual screen
		buf := make([]byte, 4096)
		for {
			n, err := s.term.Read(buf)
			if err != nil {
				return
			}
			select {
			case <-s.done: // read, but do not write: the terminal is closed
			default:
				_, _ = pty.Write(buf[:n])
			}
		}
	}()
	go func() {
		s.err = xpty.WaitProcess(context.Background(), cmd)
		close(s.done)
		time.Sleep(100 * time.Millisecond) // time to read the last output
		pty.Close()
	}()
	return s, nil
}

// read waits for output. It collects output for a moment, to draw less often.
func (s *shell) read() tea.Msg {
	msg := shellMsg{shell: s}
	data, ok := <-s.output
	timeout := time.After(10 * time.Millisecond)
	for ok {
		msg.data = append(msg.data, data...)
		select {
		case data, ok = <-s.output:
		case <-timeout:
			return msg
		}
	}
	msg.ended = true
	<-s.done
	return msg
}

// close ends the shell. If docker.exe stops first, the program stays in the container.
// So ask the program to end: Ctrl+C clears the line, and Ctrl+D means "no more input".
// There must be a pause between them, because Ctrl+C also erases the input that waits.
func (s *shell) close() {
	for i := range 8 {
		select {
		case <-s.done:
			return
		default:
			_, _ = s.pty.Write([]byte([]string{"\x03", "\x04"}[i%2]))
		}
		select {
		case <-s.done:
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
	_ = s.cmd.Process.Kill()
}

func (s *shell) press(msg tea.KeyPressMsg) {
	s.back = 0
	if msg.Text != "" && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
		s.term.SendText(msg.Text)
		return
	}
	s.term.SendKey(uv.KeyPressEvent(msg))
}

func (s *shell) resize(w, h int) {
	if s.term.Width() != w || s.term.Height() != h {
		s.term.Resize(w, h)
		_ = s.pty.Resize(w, h)
	}
}

// scroll looks at older lines. A full-screen program, for example less, gets arrow keys.
func (s *shell) scroll(up int) {
	if s.term.IsAltScreen() {
		key := uv.KeyPressEvent{Code: tea.KeyUp}
		if up < 0 {
			key.Code, up = tea.KeyDown, -up
		}
		for range up {
			s.term.SendKey(key)
		}
		return
	}
	s.back = max(0, min(s.back+up, s.term.ScrollbackLen()))
}

func (s *shell) lines() []string {
	screen := strings.Split(s.term.Render(), "\n")
	if s.back == 0 || s.term.IsAltScreen() {
		return screen
	}
	old := s.term.Scrollback()
	s.back = min(s.back, old.Len())
	var lines []string
	for i := old.Len() - s.back; i < old.Len() && len(lines) < s.term.Height(); i++ {
		lines = append(lines, old.Line(i).Render())
	}
	return append(lines, screen[:max(0, min(len(screen), s.term.Height()-len(lines)))]...)
}
