package runtime

import "testing"

// pi's OSC 7501 status report is kept on the pane; its support query is not.
func TestOSCProgramStatusIsKept(t *testing.T) {
	sup := NewSupervisor()
	t.Cleanup(sup.KillAll)
	p, err := sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "sleep 30"})
	if err != nil {
		t.Fatal(err)
	}
	p.flushPTYBatch([]byte("\x1b]7501;?\x1b\\"))
	if got := p.Snapshot().ProgramStatus; got != "" {
		t.Fatalf("query kept as status: %q", got)
	}
	p.flushPTYBatch([]byte("\x1b]7501;state=working:app=pi\x1b\\"))
	if got := p.Snapshot().ProgramStatus; got != "state=working:app=pi" {
		t.Fatalf("status = %q", got)
	}
	p.ClearOSC()
	if got := p.Snapshot().ProgramStatus; got != "" {
		t.Fatalf("not cleared: %q", got)
	}
}
