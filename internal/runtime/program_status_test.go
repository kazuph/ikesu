package runtime

import "testing"

// pi's OSC 7501 status report is kept on the pane per app; its support query
// is not, and a report right after Japanese text is not lost.
func TestOSCProgramStatusIsKept(t *testing.T) {
	sup := NewSupervisor()
	t.Cleanup(sup.KillAll)
	p, err := sup.SpawnWith(1, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "sleep 30"})
	if err != nil {
		t.Fatal(err)
	}
	status := func() string { return p.Snapshot().ProgramStatus["pi"] }
	p.flushPTYBatch([]byte("\x1b]7501;?\x1b\\"))
	if got := p.Snapshot().ProgramStatus; len(got) != 0 {
		t.Fatalf("query kept as status: %q", got)
	}
	p.flushPTYBatch([]byte("\x1b]7501;state=working:app=pi\x1b\\"))
	if got := status(); got != "state=working:app=pi" {
		t.Fatalf("status = %q", got)
	}
	// "伝" ends with the byte 0x9d, which is also the 8-bit OSC introducer.
	p.flushPTYBatch([]byte("伝えます\x1b]7501;state=blocked:app=pi:kind=question\x1b\\"))
	if got := status(); got != "state=blocked:app=pi:kind=question" {
		t.Fatalf("report after Japanese text = %q", got)
	}
	// Another program's report does not stand for pi's.
	p.flushPTYBatch([]byte("\x1b]7501;state=idle:app=other\x1b\\"))
	if got := status(); got != "state=blocked:app=pi:kind=question" {
		t.Fatalf("other app replaced pi's status: %q", got)
	}
	p.ClearOSC()
	if got := p.Snapshot().ProgramStatus; len(got) != 0 {
		t.Fatalf("not cleared: %q", got)
	}
}
