package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStopOutputCopiesToStartupStdoutOnlyWhenStderrDiscardedAndStopped(t *testing.T) {
	t.Parallel()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	dir := t.TempDir()
	create := func(name string) *os.File {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	read := func(f *os.File) string {
		data, _ := os.ReadFile(f.Name())
		return string(data)
	}
	startup := create("startup-stdout")
	id := FDIdentity(startup)
	if id == NoStdoutIdentity {
		t.Fatal("no identity for a regular file")
	}

	s := NewStopOutput(null, startup, id)
	_, _ = s.Write([]byte("❌ ブロック: rm -rf x\n"))
	s.Finish(true)
	if got := read(startup); !strings.Contains(got, "標準エラーが捨てられている") || !strings.Contains(got, "ブロック") {
		t.Fatalf("stopped: %q", got)
	}

	// 通したときは標準出力を汚さない。
	allowed := create("allowed-stdout")
	s = NewStopOutput(null, allowed, FDIdentity(allowed))
	_, _ = s.Write([]byte("承認時のコメント: ok\n"))
	s.Finish(false)
	if got := read(allowed); got != "" {
		t.Fatalf("allowed command's stdout was written: %q", got)
	}

	// 標準出力が起動時と別の行き先（次のコマンドへのパイプや $(…)）なら写さない。
	other := create("pipe-to-next")
	s = NewStopOutput(null, other, id)
	_, _ = s.Write([]byte("❌ ブロック\n"))
	s.Finish(true)
	if got := read(other); got != "" {
		t.Fatalf("copied to another destination: %q", got)
	}

	// 起動時の標準出力が分からなければ写さない。
	s = NewStopOutput(null, other, NoStdoutIdentity)
	_, _ = s.Write([]byte("❌ ブロック\n"))
	s.Finish(true)
	if got := read(other); got != "" {
		t.Fatalf("copied without startup identity: %q", got)
	}

	// 標準エラーがふつうのファイルなら、そのまま書いて写さない。
	stderr := create("stderr")
	s = NewStopOutput(stderr, startup, id)
	before := read(startup)
	_, _ = s.Write([]byte("❌ ブロック2\n"))
	s.Finish(true)
	if read(startup) != before || !strings.Contains(read(stderr), "ブロック2") {
		t.Fatalf("stdout=%q stderr=%q", read(startup), read(stderr))
	}

	// 標準出力も /dev/null なら、同じ行き先でも写さない（写し先が無い）。
	s = NewStopOutput(null, null, FDIdentity(null))
	if s.stdout != nil {
		t.Fatal("stdout /dev/null should not be a copy destination")
	}
}
