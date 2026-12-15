package model

import (
	"fmt"
	"strconv"
	"strings"
)

// ParsePaneRef parses the pane id spellings every pane target accepts
// ("p3", "%3", "p_3", "3"; surrounding space ignored) and returns the id.
func ParsePaneRef(s string) (int, bool) {
	v := strings.TrimSpace(s)
	v = strings.TrimPrefix(v, "%")
	v = strings.TrimPrefix(v, "p_")
	v = strings.TrimPrefix(v, "p")
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// ValidatePaneLabel rejects a label that a target would read as a pane id:
// ids win for that syntax, so such a label could never be addressed by name
// and would silently stand for another pane.
func ValidatePaneLabel(label string) error {
	if _, ok := ParsePaneRef(label); ok {
		return fmt.Errorf("pane label %q is spelled like a pane id; choose a name that is not a pane id", label)
	}
	return nil
}
