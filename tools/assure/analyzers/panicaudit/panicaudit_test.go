package panicaudit

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestPanicAudit(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer, "example")
}
