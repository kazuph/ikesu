package session

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var agyUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// maxAgyTranscriptLineBytes caps a single JSONL line to prevent unbounded
// allocation while easily accommodating observed 80+ KiB normal lines.
const maxAgyTranscriptLineBytes = 16 << 20
const agyTailSampleBytes = 256

var (
	errAgyTranscriptIncomplete = errors.New("incomplete agy transcript line")
	errAgyTranscriptCorrupt    = errors.New("unparseable agy transcript line")
	errAgyTranscriptLineTooBig = errors.New("agy transcript line exceeds limit")
)

// AgyQuestion is one question from an Antigravity CLI ask_question tool call
// recorded in transcript_full.jsonl.
type AgyQuestion struct {
	StepIndex int
	Index     int
	Total     int
	Question  string
	Options   []string
	Multi     bool
}

type agyQuestionState struct {
	offset    int64
	questions []AgyQuestion
	pending   bool
}

// AgyQuestionCache incrementally scans one agy conversation transcript and
// retains the latest ask_question tool call so long clipped prompts recover
// their complete text without rescanning large histories on every poll.
type AgyQuestionCache struct {
	path          string
	info          os.FileInfo
	size          int64
	modTime       time.Time
	tailOffset    int64
	tailLen       int
	tailHash      [32]byte
	state         agyQuestionState
	afterReadHook func() // test hook run between readFrom EOF and post-read Stat
}

// AgyTranscriptPath returns transcript_full.jsonl (preferred, untruncated) or
// transcript.jsonl under ~/.gemini/antigravity-cli/brain/<sessionID>/.
// Any non-NotExist stat error on transcript_full.jsonl fails closed rather than
// falling back to a potentially stale compact transcript.
func AgyTranscriptPath(home, sessionID string) (string, bool) {
	if !filepath.IsAbs(home) || !agyUUIDPattern.MatchString(sessionID) {
		return "", false
	}
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessionID, ".system_generated", "logs")
	full := filepath.Join(dir, "transcript_full.jsonl")
	info, err := os.Stat(full)
	if err == nil {
		if info.Mode().IsRegular() {
			return full, true
		}
		return "", false
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	compact := filepath.Join(dir, "transcript.jsonl")
	if info, err := os.Stat(compact); err == nil && info.Mode().IsRegular() {
		return compact, true
	}
	return "", false
}

// ReadLatest returns the questions from the most recent PLANNER_RESPONSE
// ask_question tool call if it is still the active turn (pending == true).
func (c *AgyQuestionCache) ReadLatest(home, sessionID string) ([]AgyQuestion, bool, bool) {
	qs, pending, _, ok := c.ReadLatestMeta(home, sessionID)
	return qs, pending, ok
}

// ReadLatestMeta behaves like ReadLatest and also returns the transcript file's
// modification time on success.
func (c *AgyQuestionCache) ReadLatestMeta(home, sessionID string) ([]AgyQuestion, bool, time.Time, bool) {
	path, ok := AgyTranscriptPath(home, sessionID)
	if !ok {
		return nil, false, time.Time{}, false
	}
	for range 2 {
		qs, pending, modTime, retry, readOK := c.readLatestOnce(path)
		if readOK {
			return qs, pending, modTime, true
		}
		if !retry {
			return nil, false, time.Time{}, false
		}
	}
	return nil, false, time.Time{}, false
}

func (c *AgyQuestionCache) readLatestOnce(path string) ([]AgyQuestion, bool, time.Time, bool, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, time.Time{}, false, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, time.Time{}, false, false
	}
	beforePathInfo, err := os.Stat(path)
	if err != nil || !os.SameFile(info, beforePathInfo) {
		return nil, false, time.Time{}, true, false
	}
	sameFile := c.path == path && c.info != nil && os.SameFile(c.info, info)
	if sameFile && c.size == info.Size() && c.modTime.Equal(info.ModTime()) {
		return cloneAgyQuestions(c.state.questions), c.state.pending, c.modTime, false, true
	}

	// Build into a temporary copy so partial/unparseable/I/O failures never
	// corrupt the committed cache state. Resume incrementally only when the
	// file strictly grew on the same inode with an intact tail sample; any
	// same-length or shorter rewrite with changed mtime rescans from offset 0.
	var next agyQuestionState
	canResume := sameFile && info.Size() > c.state.offset && c.state.offset > 0 && verifyTailSample(f, c.tailOffset, c.tailLen, c.tailHash)
	if canResume {
		next = agyQuestionState{
			offset:    c.state.offset,
			questions: cloneAgyQuestions(c.state.questions),
			pending:   c.state.pending,
		}
		if _, err := f.Seek(next.offset, io.SeekStart); err != nil {
			return nil, false, time.Time{}, false, false
		}
	} else if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false, time.Time{}, false, false
	}

	if err := next.readFrom(f); err != nil {
		return nil, false, time.Time{}, false, false
	}
	if c.afterReadHook != nil {
		c.afterReadHook()
	}
	// Re-stat both the open FD and the path after reading. Any size growth
	// between EOF and Stat (afterInfo.Size() != next.offset), mtime change, or
	// path replacement must never be cached as consumed.
	afterInfo, err := f.Stat()
	if err != nil || !afterInfo.Mode().IsRegular() || !os.SameFile(info, afterInfo) {
		return nil, false, time.Time{}, true, false
	}
	afterPathInfo, err := os.Stat(path)
	if err != nil || !os.SameFile(info, afterPathInfo) {
		return nil, false, time.Time{}, true, false
	}
	if afterInfo.Size() != next.offset || !afterInfo.ModTime().Equal(info.ModTime()) {
		return nil, false, time.Time{}, true, false
	}
	tailOffset, tailLen, tailHash, err := computeTailSample(f, next.offset)
	if err != nil {
		return nil, false, time.Time{}, false, false
	}
	c.path = path
	c.info = afterInfo
	c.size = next.offset
	c.modTime = afterInfo.ModTime()
	c.tailOffset = tailOffset
	c.tailLen = tailLen
	c.tailHash = tailHash
	c.state = next
	return cloneAgyQuestions(c.state.questions), c.state.pending, c.modTime, false, true
}

func verifyTailSample(f *os.File, tailOffset int64, tailLen int, want [32]byte) bool {
	if tailLen <= 0 {
		return tailOffset == 0
	}
	buf := make([]byte, tailLen)
	n, err := f.ReadAt(buf, tailOffset)
	if err != nil || n != tailLen {
		return false
	}
	return sha256.Sum256(buf) == want
}

func computeTailSample(f *os.File, endOffset int64) (int64, int, [32]byte, error) {
	if endOffset <= 0 {
		return 0, 0, [32]byte{}, nil
	}
	sampleLen := int(min(endOffset, int64(agyTailSampleBytes)))
	start := endOffset - int64(sampleLen)
	buf := make([]byte, sampleLen)
	n, err := f.ReadAt(buf, start)
	if err != nil {
		return 0, 0, [32]byte{}, err
	}
	if n != sampleLen {
		return 0, 0, [32]byte{}, io.ErrUnexpectedEOF
	}
	return start, sampleLen, sha256.Sum256(buf), nil
}

func (s *agyQuestionState) readFrom(src io.Reader) error {
	r := bufio.NewReaderSize(src, 64*1024)
	for {
		line, readErr := readBoundedLine(r, maxAgyTranscriptLineBytes)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				if len(bytes.TrimSpace(line)) > 0 {
					return errAgyTranscriptIncomplete
				}
				return nil
			}
			s.offset += int64(len(line))
			if err := s.consumeLine(bytes.TrimSpace(line)); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
	}
}

func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(out)+len(frag) > limit {
			return nil, errAgyTranscriptLineTooBig
		}
		out = append(out, frag...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, err
	}
}

func (s *agyQuestionState) consumeLine(line []byte) error {
	if len(line) == 0 {
		return nil
	}
	if line[0] != '{' {
		return errAgyTranscriptCorrupt
	}
	var head struct {
		StepIndex int    `json:"step_index"`
		Type      string `json:"type"`
		Content   string `json:"content"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return errAgyTranscriptCorrupt
	}
	switch head.Type {
	case "PLANNER_RESPONSE":
		s.questions = nil
		s.pending = false
		if !bytes.Contains(line, []byte(`"ask_question"`)) {
			return nil
		}
		var resp struct {
			ToolCalls []struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return errAgyTranscriptCorrupt
		}
		for _, tc := range resp.ToolCalls {
			if tc.Name != "ask_question" {
				continue
			}
			var args struct {
				Questions []struct {
					Question      string   `json:"question"`
					Options       []string `json:"options"`
					IsMultiSelect bool     `json:"is_multi_select"`
				} `json:"questions"`
			}
			if err := json.Unmarshal(tc.Args, &args); err != nil || len(args.Questions) == 0 {
				return errAgyTranscriptCorrupt
			}
			total := len(args.Questions)
			qs := make([]AgyQuestion, 0, total)
			for i, q := range args.Questions {
				opts := make([]string, len(q.Options))
				copy(opts, q.Options)
				qs = append(qs, AgyQuestion{
					StepIndex: head.StepIndex,
					Index:     i + 1,
					Total:     total,
					Question:  q.Question,
					Options:   opts,
					Multi:     q.IsMultiSelect,
				})
			}
			s.questions = qs
			s.pending = true
		}
	case "USER_INPUT":
		s.pending = false
	case "GENERIC":
		// ask_question tool responses end with "\nA1: ..."; parallel tool calls
		// (e.g. update_steps -> "OK") do not, so pending stays true until answered.
		if s.pending && strings.Contains(head.Content, "\nA1: ") {
			s.pending = false
		}
	}
	return nil
}

func cloneAgyQuestions(src []AgyQuestion) []AgyQuestion {
	if len(src) == 0 {
		return nil
	}
	out := make([]AgyQuestion, len(src))
	for i, q := range src {
		q.Options = append([]string(nil), q.Options...)
		out[i] = q
	}
	return out
}
