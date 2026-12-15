package client

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/vt"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/tui"
)

// A paint that composes a frame but fails before encoding it must not leave
// the next paint diffing against a frame the host never received.
func TestMachinePaintRepaintsAfterAFailedPaint(t *testing.T) {
	const cols, rows = 250, 25
	state := model.New(t.TempDir(), cols, rows)
	in := render.Input{State: state}
	path := t.TempDir() + "/terminal"
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	m := &machineClient{active: "local", order: []string{"local"}, out: out, size: tui.Winsize{Cols: cols, Rows: rows}, endpoints: map[string]*managedEndpoint{"local": {snapshot: &in}}}
	host := vt.NewEmulator(cols, rows)
	defer host.Close()
	go io.Copy(io.Discard, host)
	offset := 0
	paint := func(notice string, wantErr bool) {
		t.Helper()
		m.notify(notice)
		err := m.paint()
		if (err != nil) != wantErr {
			t.Fatalf("paint %q: err=%v", notice, err)
		}
		data, _ := os.ReadFile(path)
		_, _ = host.Write(data[offset:])
		offset = len(data)
	}
	paint("first-notice", false)
	in.Panes = map[int]*render.PaneSnap{999: nil} // ObserveNativeImages fails
	paint("second-notice", true)
	in.Panes = nil
	paint("third-notice", false)
	if !strings.Contains(host.String(), "third-notice") {
		t.Fatalf("host screen kept a stale frame:\n%s", host.String())
	}
}
