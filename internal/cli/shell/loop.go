// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bufio"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// interactiveLoop runs the batch reader until the terminal loop exists.
func (s *session) interactiveLoop() int { return s.batch() }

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
