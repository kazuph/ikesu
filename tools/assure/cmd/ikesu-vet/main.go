// Command ikesu-vet checks lock annotations, nil flows, unsafe operations,
// explicit panics, and error results assigned to the blank identifier.
package main

import (
	"log"

	"github.com/kazuph/ikesu/tools/assure/analyzers/coverageaudit"
	"github.com/kazuph/ikesu/tools/assure/analyzers/discardaudit"
	"github.com/kazuph/ikesu/tools/assure/analyzers/panicaudit"
	"github.com/kazuph/ikesu/tools/assure/analyzers/unsafeaudit"
	"go.uber.org/nilaway"
	"go.uber.org/nilaway/config"
	"golang.org/x/tools/go/analysis/unitchecker"
	"gvisor.dev/gvisor/tools/checklocks"
)

func main() {
	if err := config.Analyzer.Flags.Set(config.IncludePkgsFlag, "github.com/kazuph/ikesu"); err != nil {
		log.Fatal(err)
	}
	if err := config.Analyzer.Flags.Set(config.ExcludePkgsFlag, "github.com/kazuph/ikesu/third_party"); err != nil {
		log.Fatal(err)
	}
	unitchecker.Main(checklocks.Analyzer, nilaway.Analyzer, unsafeaudit.Analyzer, panicaudit.Analyzer, discardaudit.Analyzer, coverageaudit.Analyzer)
}
