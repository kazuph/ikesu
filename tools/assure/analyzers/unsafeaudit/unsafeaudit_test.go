package unsafeaudit

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestUnsafeAudit(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer, "example")
}
