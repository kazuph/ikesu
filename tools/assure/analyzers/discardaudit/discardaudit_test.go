package discardaudit

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestDiscardAuditValueSpec(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer, "example")
}
