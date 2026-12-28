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

// AgyQuestionCache incrementally scans one agy conversation transcript and
// retains the latest ask_question tool call so long clipped prompts recover
// their complete text without rescanning large histories on every poll.
type AgyQuestionCache struct {
	path      string
	size      int64
	modTime   time.Time
	offset    int64
	questions []AgyQuestion
	pending   bool
}

// AgyTranscriptPath returns transcript_full.jsonl (preferred, untruncated) or
// transcript.jsonl under ~/.gemini/antigravity-cli/brain/<sessionID>/.
func AgyTranscriptPath(home, sessionID string) (string, bool) {
	if !filepath.IsAbs(home) || !agyUUIDPattern.MatchString(sessionID) {
		return "", false
	}
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessionID, ".system_generated", "logs")
	full := filepath.Join(dir, "transcript_full.jsonl")
	if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() {
		return full, true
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
	path, ok := AgyTranscriptPath(home, sessionID)
	if !ok {
		return nil, false, false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, false
	}
	if c.path == path && c.size == info.Size() && c.modTime.Equal(info.ModTime()) {
		return cloneAgyQuestions(c.questions), c.pending, true
	}
	if c.path != path || info.Size() < c.offset {
		c.path = path
		c.offset = 0
		c.questions = nil
		c.pending = false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, false
	}
	defer f.Close()
	if c.offset > 0 {
		if _, err := f.Seek(c.offset, io.SeekStart); err != nil {
			return nil, false, false
		}
	}
	if err := c.readFrom(f); err != nil {
		return nil, false, false
	}
	c.size = info.Size()
	c.modTime = info.ModTime()
	return cloneAgyQuestions(c.questions), c.pending, true
}

func (c *AgyQuestionCache) readFrom(src io.Reader) error {
	r := bufio.NewReaderSize(src, 64*1024)
	for {
		line, readErr := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			c.offset += int64(len(line))
			c.consumeLine(bytes.TrimSpace(line))
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return readErr
			}
			return nil
		}
	}
}

func (c *AgyQuestionCache) consumeLine(line []byte) {
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var head struct {
		StepIndex int    `json:"step_index"`
		Type      string `json:"type"`
		Content   string `json:"content"`
	}
	if json.Unmarshal(line, &head) != nil {
		return
	}
	switch head.Type {
	case "PLANNER_RESPONSE":
		c.questions = nil
		c.pending = false
		if !bytes.Contains(line, []byte(`"ask_question"`)) {
			return
		}
		var resp struct {
			ToolCalls []struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &resp) != nil {
			return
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
			if json.Unmarshal(tc.Args, &args) != nil || len(args.Questions) == 0 {
				continue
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
			c.questions = qs
			c.pending = true
		}
	case "USER_INPUT":
		c.pending = false
	case "GENERIC":
		// ask_question tool responses end with "\nA1: ..."; parallel tool calls
		// (e.g. update_steps -> "OK") do not, so pending stays true until answered.
		if c.pending && strings.Contains(head.Content, "\nA1: ") {
			c.pending = false
		}
	}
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
