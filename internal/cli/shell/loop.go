// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"

	"golang.org/x/term"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// ctrlCReader turns Ctrl-C (0x03) into end-of-line and delete-to-start, so the line editor clears
// the line instead of ending the shell.
type ctrlCReader struct {
	r       io.Reader
	pending []byte
}

func (c *ctrlCReader) Read(p []byte) (int, error) {
	for len(c.pending) == 0 {
		var one [1]byte
		n, err := c.r.Read(one[:])
		if n > 0 {
			if one[0] == 0x03 {
				c.pending = []byte{0x05, 0x15}
			} else {
				c.pending = []byte{one[0]}
			}
		}
		if err != nil {
			if len(c.pending) == 0 {
				return 0, err
			}
			break
		}
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

// readWriter is the terminal's input and output.
type readWriter struct {
	io.Reader
	io.Writer
}

// initTerminal makes the line editor over a reader, with completion and, interactively, history.
func (s *session) initTerminal(r io.Reader, prompt string) {
	s.term = term.NewTerminal(readWriter{Reader: r, Writer: s.stdout}, prompt)
	s.term.AutoCompleteCallback = s.autoComplete
	if s.hist != nil {
		s.term.History = s.hist
	}
}

// interactiveLoop reads lines through a terminal and runs them as commands.
func (s *session) interactiveLoop() int {
	s.hist = newHistory(s)
	s.initTerminal(&ctrlCReader{r: stdin}, s.prompt())

	// One signal handler for the whole session: Ctrl-C never ends it, and an interrupted transfer
	// still gets its own signal from the one-shot command.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-interrupts:
			case <-done:
				return
			}
		}
	}()
	defer func() {
		signal.Stop(interrupts)
		close(done)
	}()

	for {
		line, err := s.readLine(s.prompt())
		if err != nil {
			if errors.Is(err, io.EOF) {
				return exitcode.OK
			}
			_, _ = fmt.Fprintln(s.stderr, err)
			return exitcode.Failed
		}
		if _, quit := s.exec(line); quit {
			return exitcode.OK
		}
	}
}

// readLine reads one line through the terminal, in raw mode only while the line is typed.
func (s *session) readLine(prompt string) (string, error) {
	if s.term == nil {
		return "", io.EOF
	}
	s.term.SetPrompt(prompt)
	restore := rawMode()
	line, err := s.term.ReadLine()
	restore()
	return line, err
}

// rawMode puts the input terminal in raw mode and returns the function that restores it.
func rawMode() func() {
	f, ok := stdin.(*os.File)
	if !ok {
		return func() {}
	}
	fd := int(f.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return func() {}
	}
	return func() { _ = term.Restore(fd, state) }
}

// batch reads standard input line by line and stops at the first command that fails.
func (s *session) batch() int {
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		code, quit := s.exec(sc.Text())
		if quit {
			return exitcode.OK
		}
		if code != exitcode.OK {
			return code
		}
	}
	if err := sc.Err(); err != nil {
		return s.fail(err)
	}
	return exitcode.OK
}
