// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"io"
)

// errorPrefix is what a one-shot command puts at the start of each error line.
const errorPrefix = "selfcloud: "

// prefixWriter removes the one-shot commands' "selfcloud: " line prefix, since inside the shell the
// person is already in selfcloud.
type prefixWriter struct {
	out      io.Writer
	lineHead bool
}

func newPrefixWriter(out io.Writer) *prefixWriter { return &prefixWriter{out: out, lineHead: true} }

// Write removes the prefix at the start of every line and passes the other bytes unchanged.
//
// shortcut: every writer here writes whole lines per call, so the prefix itself is never split
// between two writes; only whether the next byte starts a line is carried over.
func (w *prefixWriter) Write(p []byte) (int, error) {
	line := make([]byte, 0, len(p))
	for i := 0; i < len(p); {
		if w.lineHead && bytes.HasPrefix(p[i:], []byte(errorPrefix)) {
			i += len(errorPrefix)
			w.lineHead = false
			continue
		}
		line = append(line, p[i])
		w.lineHead = p[i] == '\n'
		i++
	}
	if len(line) > 0 {
		if _, err := w.out.Write(line); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
