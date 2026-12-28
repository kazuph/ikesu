package runtime

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// ptyInputLimit bounds input queued for an application that stopped reading.
// Writes beyond it are refused whole instead of growing without limit.
const ptyInputLimit = 8 << 20

// ptyWriteChunk bounds one non-blocking write; the writer checks for a
// handoff pause between chunks.
const ptyWriteChunk = 64 << 10

// handoffWriterWait bounds how long a handoff waits for a pane's writer to
// stop between chunks before refusing the handoff.
const handoffWriterWait = 2 * time.Second

// ErrPTYInputFull reports that the application has not read its queued input.
var ErrPTYInputFull = errors.New("pane input not accepted: the application is not reading its input")

// ErrPTYInputStale reports queued input dropped before any of it was written
// because the condition it was accepted under no longer held.
var ErrPTYInputStale = errors.New("pane input dropped: it was no longer valid when the PTY could take it")

// ErrPTYInputTransferred reports input handed to the next server by a live
// handoff; that server writes it first.
var ErrPTYInputTransferred = errors.New("pane input transferred to the next server")

var errPaneClosed = errors.New("pane closed: input not accepted")
var errHandedOff = errors.New("pane handed off: input not accepted by this server")

// ptySegment is one accepted write. done, when set, receives nil once every
// byte is written, or the reason it was not. startCh, when set, receives nil
// once the first byte is written (after valid passes) or an error if dropped
// before any byte is written.
type ptySegment struct {
	data    []byte
	done    chan error
	startCh chan error
	valid   func() bool
	started bool
}

func (s *ptySegment) notifyStart(err error) {
	if s.startCh != nil {
		s.startCh <- err
		s.startCh = nil
	}
}

// ptyWriter is the only writer of a pane's PTY. Every input path (keys,
// pastes, mouse and terminal responses from the emulator, mail, screen
// answers) appends whole writes to one ordered queue and returns at once, so
// an application that stops reading cannot stall the app loop or a lock
// holder (2026-11-09: a full PTY froze the server for eight hours). Accepted
// bytes are carried across a live handoff.
type ptyWriter struct {
	mu        sync.Mutex
	segments  []ptySegment
	queued    int
	reserved  int
	stopped   error
	paused    bool
	ready     chan struct{}
	idle      chan struct{} // closed when the running writer returns
	dropped   int
	writeFunc func(*os.File, []byte) (int, error)
}

// mouseBacklogLimit は、ホイールとマウス移動を捨て始める未書き込みの量。アプリが入力を読んでいれば
// ここまで溜まらない（ホイール1回は十数バイト）。キー・貼り付け・送信は捨てない（Issue #67 の3）。
const mouseBacklogLimit = 4 << 10

// backlog は、まだ PTY へ書けていない入力のバイト数。
func (w *ptyWriter) backlog() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.queued
}

// InputBacklog returns the number of queued bytes waiting to be written to the PTY.
func (p *Pane) InputBacklog() int {
	return p.writer.backlog()
}

func (w *ptyWriter) signal() {
	select {
	case w.ready <- struct{}{}:
	default:
	}
}

// enqueue accepts all of data or none of it, without waiting. valid, when
// set, is checked before the first byte is written; a stale write is dropped.
func (w *ptyWriter) enqueue(data []byte, done chan error, valid func() bool) error {
	return w.enqueueReservedWithStart(data, done, nil, valid, nil)
}

func (w *ptyWriter) enqueueWithStart(data []byte, done, startCh chan error, valid func() bool) error {
	return w.enqueueReservedWithStart(data, done, startCh, valid, nil)
}

func (w *ptyWriter) enqueueReserved(data []byte, done chan error, valid func() bool, op *InputOperation) error {
	return w.enqueueReservedWithStart(data, done, nil, valid, op)
}

func (w *ptyWriter) enqueueReservedWithStart(data []byte, done, startCh chan error, valid func() bool, op *InputOperation) error {
	if len(data) == 0 {
		if startCh != nil {
			startCh <- nil
		}
		if done != nil {
			done <- nil
		}
		return nil
	}
	w.mu.Lock()
	credit := 0
	if op != nil {
		credit = min(op.reserved, len(data))
	}
	switch {
	case w.stopped != nil:
		err := w.stopped
		w.mu.Unlock()
		return err
	case w.queued+w.reserved-credit+len(data) > ptyInputLimit:
		w.dropped += len(data)
		w.mu.Unlock()
		return ErrPTYInputFull
	}
	if op != nil {
		w.reserved -= credit
		op.reserved -= credit
	}
	w.segments = append(w.segments, ptySegment{data: append([]byte(nil), data...), done: done, startCh: startCh, valid: valid})
	w.queued += len(data)
	w.mu.Unlock()
	w.signal()
	return nil
}

// prepend puts input carried from a previous server ahead of everything.
// done, when set, receives nil once the carried bytes are written, or why not.
func (w *ptyWriter) prepend(data []byte, done chan error) {
	if len(data) == 0 {
		if done != nil {
			done <- nil
		}
		return
	}
	w.mu.Lock()
	if w.stopped != nil {
		err := w.stopped
		w.mu.Unlock()
		if done != nil {
			done <- err
		}
		return
	}
	w.segments = append([]ptySegment{{data: append([]byte(nil), data...), done: done, started: true}}, w.segments...)
	w.queued += len(data)
	w.mu.Unlock()
	w.signal()
}

// pendingForHandoff returns:
//   - the raw bytes eligible for handoff transfer (unguarded segments and any
//     already-started short-write remainder so partial writes finish atomically),
//   - the exact set of completion channels carried with those bytes, and
//   - the exact set of completion channels excluded from transfer because they
//     belong to unstarted guarded segments (0 bytes written; re-verified from
//     the durable ledger after handoff).
func (w *ptyWriter) pendingForHandoff() ([]byte, map[<-chan error]bool, map[<-chan error]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var bytes []byte
	carried := map[<-chan error]bool{}
	excluded := map[<-chan error]bool{}
	for _, s := range w.segments {
		if !s.started && s.valid != nil {
			if s.done != nil {
				excluded[s.done] = true
			}
			continue
		}
		bytes = append(bytes, s.data...)
		if s.done != nil {
			carried[s.done] = true
		}
	}
	return bytes, carried, excluded
}

// finish removes every segment and reports err to their waiters. When handing
// off (ErrPTYInputTransferred), it uses the exact same classification as
// pendingForHandoff: unstarted guarded segments (0 bytes written) are omitted
// from raw transfer and resolved with ErrPTYInputStale so durable mail stays
// queued for safe post-handoff re-verification, while already-started bytes and
// unguarded input transfer cleanly.
func (w *ptyWriter) finish(err error) []byte {
	w.mu.Lock()
	segments := w.segments
	w.segments, w.queued = nil, 0
	w.mu.Unlock()
	var bytes []byte
	for i := range segments {
		s := &segments[i]
		if !s.started && s.valid != nil && errors.Is(err, ErrPTYInputTransferred) {
			s.notifyStart(ErrPTYInputStale)
			if s.done != nil {
				s.done <- ErrPTYInputStale
			}
			continue
		}
		bytes = append(bytes, s.data...)
		s.notifyStart(err)
		if s.done != nil {
			s.done <- err
		}
	}
	return bytes
}

func (w *ptyWriter) stop(err error) {
	w.mu.Lock()
	if w.stopped == nil {
		w.stopped = err
	}
	w.mu.Unlock()
	w.finish(err)
}

// responseWriter hands emulator output (responses and encoded input) to the
// pane writer in call order. It never blocks; a refused write is counted.
type responseWriter struct{ p *Pane }

func (r responseWriter) Write(b []byte) (int, error) {
	_ = r.p.writer.enqueue(b, nil, nil)
	return len(b), nil
}

// startPTYWriter runs the writer until the PTY fails, the pane ends, or a
// handoff pauses it. Input accepted before it starts is written at once.
func (p *Pane) startPTYWriter() {
	w := &p.writer
	w.mu.Lock()
	w.paused = false
	idle := make(chan struct{})
	w.idle = idle
	w.mu.Unlock()
	w.signal()
	go func() {
		defer close(idle)
		for {
			select {
			case <-w.ready:
			case <-p.done:
				w.stop(errPaneClosed)
				return
			}
			for {
				if p.pausing.Load() {
					w.mu.Lock()
					w.paused = true
					w.mu.Unlock()
					return
				}
				w.mu.Lock()
				if len(w.segments) == 0 {
					w.mu.Unlock()
					break
				}
				w.mu.Unlock()
				// Wait for POLLOUT before running the pre-write guard so an ask
				// that appears while blocked on a full PTY buffer is still caught
				// before any byte of the write is emitted.
				if !p.waitWritable() {
					if p.pausing.Load() {
						continue
					}
					w.stop(errPaneClosed)
					return
				}
				w.mu.Lock()
				if len(w.segments) == 0 {
					w.mu.Unlock()
					break
				}
				head := &w.segments[0]
				// Strict pre-start (0-byte) guard only: once written > 0, the
				// single segment completes atomically so bracketed paste or
				// body+CR is never severed mid-write. Zero-progress (0, nil)
				// leaves started=false so valid() re-runs on the next loop.
				if !head.started && head.valid != nil {
					valid := head.valid
					done := head.done
					// Run valid outside w.mu so checks that inspect pane screen
					// state (p.mu) cannot invert the p.mu -> w.mu lock order.
					w.mu.Unlock()
					ok := valid()
					w.mu.Lock()
					if len(w.segments) == 0 {
						w.mu.Unlock()
						break
					}
					head = &w.segments[0]
					if head.done != done || head.started {
						w.mu.Unlock()
						continue
					}
					if !ok {
						dropped := *head
						w.segments = w.segments[1:]
						w.queued -= len(dropped.data)
						w.mu.Unlock()
						dropped.notifyStart(ErrPTYInputStale)
						if dropped.done != nil {
							dropped.done <- ErrPTYInputStale
						}
						continue
					}
				}
				chunk := append([]byte(nil), head.data[:min(len(head.data), ptyWriteChunk)]...)
				writeFn := w.writeFunc
				w.mu.Unlock()
				if writeFn == nil {
					writeFn = writeSomePTY
				}
				written, err := writeFn(p.currentPTY(), chunk)
				var finished *ptySegment
				var startedCh chan error
				w.mu.Lock()
				if len(w.segments) > 0 {
					head = &w.segments[0]
					if written > 0 {
						if !head.started {
							head.started = true
							startedCh = head.startCh
							head.startCh = nil
						}
						head.data = head.data[written:]
						w.queued -= written
					}
					if len(head.data) == 0 {
						done := *head
						finished = &done
						w.segments = w.segments[1:]
					}
				}
				w.mu.Unlock()
				if startedCh != nil {
					startedCh <- nil
				}
				if finished != nil && finished.done != nil {
					finished.done <- nil
				}
				if err != nil {
					w.stop(err)
					p.reportDroppedInput()
					return
				}
			}
		}
	}()
}

// waitWritable waits until the PTY accepts input. It returns false when a
// handoff pause starts or the PTY is gone.
func (p *Pane) waitWritable() bool {
	if p.wakeRead == nil {
		return true
	}
	for {
		fds := []unix.PollFd{{Fd: int32(p.ptyFD), Events: unix.POLLOUT}, {Fd: int32(p.wakeFD), Events: unix.POLLIN}}
		_, err := unix.Poll(fds, 1000)
		if err == unix.EINTR {
			continue
		}
		if err != nil || p.pausing.Load() {
			return false
		}
		if fds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
			return false
		}
		if fds[0].Revents&unix.POLLOUT != 0 {
			return true
		}
		select {
		case <-p.done:
			return false
		default:
		}
	}
}

// pauseWriterForHandoff stops the writer between chunks. Input stays queued
// (and is still accepted) until takePendingInput hands it over. The caller
// has set p.pausing and woken the PTY wait.
func (p *Pane) pauseWriterForHandoff() error {
	w := &p.writer
	w.signal()
	w.mu.Lock()
	idle := w.idle
	w.mu.Unlock()
	if idle != nil {
		select {
		case <-idle:
		case <-time.After(handoffWriterWait):
			return fmt.Errorf("pane %d: the PTY writer did not stop; handoff refused so no input is lost", p.ID)
		}
	}
	return nil
}

// takePendingInput ends this server's input for a handed-off pane and
// returns every accepted byte not yet written, in order. Later input is
// refused, so nothing is accepted that the next server would not receive.
func (p *Pane) takePendingInput() []byte {
	w := &p.writer
	w.mu.Lock()
	if w.stopped == nil {
		w.stopped = errHandedOff
	}
	w.mu.Unlock()
	return w.finish(ErrPTYInputTransferred)
}

// resumeWriterAfterHandoff restarts a writer that a refused handoff paused.
func (p *Pane) resumeWriterAfterHandoff() {
	w := &p.writer
	w.mu.Lock()
	paused := w.paused
	w.mu.Unlock()
	if paused {
		p.startPTYWriter()
	}
}

func (p *Pane) reportDroppedInput() {
	p.writer.mu.Lock()
	dropped := p.writer.dropped
	p.writer.mu.Unlock()
	if dropped > 0 {
		fmt.Fprintf(os.Stderr, "ikesu pane %d: refused %d bytes of input the application did not read\n", p.ID, dropped)
	}
}
