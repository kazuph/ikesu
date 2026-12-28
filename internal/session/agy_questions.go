package session

import (
	"bufio"
	"bytes"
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
	CreatedAt time.Time
}

type agyQuestionState struct {
	offset    int64
	questions []AgyQuestion
	pending   bool
}

// AgyQuestionCache caches the parsed ask_question state of one agy transcript.
// Unchanged files hit the O(1) stat fast path; any size, mtime, or inode change
// rescans cleanly from offset 0 into a temporary copy so in-place rewrites with
// subsequent appends can never leave stale cached state behind (重大8).
type AgyQuestionCache struct {
	path          string
	info          os.FileInfo
	size          int64
	modTime       time.Time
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
	qs, pending, _, _, ok := c.ReadLatestSnapshot(home, sessionID)
	return qs, pending, ok
}

// ReadLatestMeta behaves like ReadLatest and also returns the transcript file's
// modification time on success.
func (c *AgyQuestionCache) ReadLatestMeta(home, sessionID string) ([]AgyQuestion, bool, time.Time, bool) {
	qs, pending, info, _, ok := c.ReadLatestSnapshot(home, sessionID)
	if !ok || info == nil {
		return nil, false, time.Time{}, false
	}
	return qs, pending, info.ModTime(), true
}

// ReadLatestSnapshot returns the parsed questions, pending flag, verified
// FileInfo (inode/size/mtime), and resolved transcript path. On any unstable
// or corrupt read it fails closed without returning stale cache data.
func (c *AgyQuestionCache) ReadLatestSnapshot(home, sessionID string) ([]AgyQuestion, bool, os.FileInfo, string, bool) {
	for range 2 {
		// Re-resolve preferred path inside the retry loop so a newly created
		// transcript_full.jsonl supersedes compact transcript.jsonl immediately.
		path, ok := AgyTranscriptPath(home, sessionID)
		if !ok {
			return nil, false, nil, "", false
		}
		qs, pending, info, retry, readOK := c.readLatestOnce(home, sessionID, path)
		if readOK {
			return qs, pending, info, path, true
		}
		if !retry {
			return nil, false, nil, "", false
		}
	}
	return nil, false, nil, "", false
}

func (c *AgyQuestionCache) readLatestOnce(home, sessionID, path string) ([]AgyQuestion, bool, os.FileInfo, bool, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, nil, false, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, nil, false, false
	}
	beforePathInfo, err := os.Stat(path)
	if err != nil || !os.SameFile(info, beforePathInfo) {
		return nil, false, nil, true, false
	}
	sameFile := c.path == path && c.info != nil && os.SameFile(c.info, info)
	if sameFile && c.size == info.Size() && c.modTime.Equal(info.ModTime()) {
		return cloneAgyQuestions(c.state.questions), c.state.pending, c.info, false, true
	}

	// Always rescan from offset 0 into a temporary copy on any change so
	// same-inode rewrites combined with appends never reuse stale state.
	var next agyQuestionState
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false, nil, false, false
	}
	if err := next.readFrom(f); err != nil {
		return nil, false, nil, false, false
	}
	if c.afterReadHook != nil {
		c.afterReadHook()
	}
	// Re-stat both the open FD and the preferred path after reading. Any size
	// change, mtime change, path replacement, or newly appearing full transcript
	// must retry rather than caching a partial/stale view.
	afterBestPath, bestOK := AgyTranscriptPath(home, sessionID)
	if !bestOK || afterBestPath != path {
		return nil, false, nil, true, false
	}
	afterInfo, err := f.Stat()
	if err != nil || !afterInfo.Mode().IsRegular() || !os.SameFile(info, afterInfo) {
		return nil, false, nil, true, false
	}
	afterPathInfo, err := os.Stat(path)
	if err != nil || !os.SameFile(info, afterPathInfo) {
		return nil, false, nil, true, false
	}
	if afterInfo.Size() != next.offset || !afterInfo.ModTime().Equal(info.ModTime()) {
		return nil, false, nil, true, false
	}
	c.path = path
	c.info = afterInfo
	c.size = next.offset
	c.modTime = afterInfo.ModTime()
	c.state = next
	return cloneAgyQuestions(c.state.questions), c.state.pending, c.info, false, true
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
		CreatedAt string `json:"created_at"`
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
		createdAt := parseAgyTimestamp(head.CreatedAt)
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
					CreatedAt: createdAt,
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

func parseAgyTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	return time.Time{}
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
