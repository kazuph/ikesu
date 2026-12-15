package vt

import (
	"github.com/charmbracelet/x/ansi"
)

// handleEsc handles an escape sequence.
func (e *Emulator) handleEsc(cmd ansi.Cmd) {
	e.flushGrapheme() // Flush any pending grapheme before handling ESC sequences.
	if !e.handlers.handleEsc(int(cmd)) {
		var str string
		if inter := cmd.Intermediate(); inter != 0 {
			str += string(inter) + " "
		}
		if final := cmd.Final(); final != 0 {
			str += string(final)
		}
		e.logf("unhandled sequence: ESC %q", str)
	}
}

// fullReset performs a full terminal reset as in [ansi.RIS].
func (e *Emulator) fullReset() {
	e.scrs[0].Reset()
	if e.scrs[1].buf != nil {
		e.scrs[1].Reset()
	}
	e.resetTabStops()

	// XXX: Do we reset all modes here? Investigate.
	e.resetModes()

	e.gl, e.gr = 0, 1
	e.gsingle = 0
	e.charsets = [4]CharSet{}
	e.atPhantom = false
	e.grapheme = e.grapheme[:0]
	e.lastChar = 0
}

// ResetAfterFault returns the emulator to its power-on state after a write
// failed half way: the parser, any pending sequence or cluster, both screens,
// modes and the cursor are reset, keeping the size, scrollback and the
// registered handlers. Callers use it when a Write panicked so that later
// output starts from a consistent state.
func (e *Emulator) ResetAfterFault() {
	e.parser.Reset()
	e.setParserHandler()
	e.partial = e.partial[:0]
	e.fullReset()
	e.scr = &e.scrs[0]
}
