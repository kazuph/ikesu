package cli

import (
	"bufio"
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/api"
)

func TestHelpIncludesTargetingGuidance(t *testing.T) {
	var out, errOut bytes.Buffer
	code := Run([]string{"help"}, Options{Stdout: &out, Stderr: &errOut})
	if code != 0 {
		t.Fatalf("help exit %d: %s", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{
		"## Targeting",
		"IKESU_PANE_ID",
		"target_required",
		"ikesu browser open http://localhost:5173",
		"ikesu pane split --direction right",
		"## Desktop App (Ikesu.app)",
		"Ikesu.app",
		"yunomi",
		"Open Files in Default App",
		"Cmd+Shift+Click",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("top-level help missing %q", want)
		}
	}

	for _, cmd := range [][]string{{"browser", "help"}, {"pane", "help"}, {"plugin", "help"}} {
		out.Reset()
		errOut.Reset()
		if code := Run(cmd, Options{Stdout: &out, Stderr: &errOut}); code != 0 {
			t.Fatalf("%v exit %d: %s", cmd, code, errOut.String())
		}
		if !strings.Contains(out.String(), "never the active space") {
			t.Fatalf("%v help missing targeting note:\n%s", cmd, out.String())
		}
	}
}

func TestCLISendsCallerPaneIDFromEnv(t *testing.T) {
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "api.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	gotReq := make(chan api.Request, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, err := api.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		gotReq <- *req
		_ = api.WriteResponse(conn, api.Success(req.ID, api.BrowserStatusResult{
			Type: "browser_status",
			Browser: api.BrowserState{
				Open:        true,
				Side:        "right",
				WorkspaceID: "s1",
			},
		}))
	}()

	var out, errOut bytes.Buffer
	code := Run([]string{"browser", "status"}, Options{
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string {
			switch k {
			case "IKESU_SOCKET_PATH":
				return sockPath
			case "IKESU_PANE_ID":
				return "p7"
			default:
				return ""
			}
		},
	})
	if code != 0 {
		t.Fatalf("browser status exit %d: stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	req := <-gotReq
	if req.CallerPaneID != "p7" {
		t.Fatalf("expected CallerPaneID p7, got %q", req.CallerPaneID)
	}
}

func TestCLIDoesNotSendCallerPaneIDAcrossExplicitSession(t *testing.T) {
	stateDir, err := os.MkdirTemp("/tmp", "ikesu-cs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	otherDir := filepath.Join(stateDir, "other")
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath := api.APISocketPath(otherDir)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	gotReq := make(chan api.Request, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, err := api.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		gotReq <- *req
		_ = api.WriteResponse(conn, api.Success(req.ID, api.BrowserStatusResult{
			Type: "browser_status",
			Browser: api.BrowserState{
				Open:        true,
				Side:        "right",
				WorkspaceID: "s1",
			},
		}))
	}()

	var out, errOut bytes.Buffer
	code := Run([]string{"browser", "status"}, Options{
		Session:  "other",
		Explicit: true,
		Stdout:   &out,
		Stderr:   &errOut,
		Getenv: func(k string) string {
			switch k {
			case "IKESU_STATE_DIR":
				return stateDir
			case "IKESU_SOCKET_PATH":
				return filepath.Join(stateDir, "default", "ikesu.sock")
			case "IKESU_PANE_ID":
				return "p7"
			default:
				return ""
			}
		},
	})
	if code != 0 {
		t.Fatalf("browser status exit %d: stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	req := <-gotReq
	if req.CallerPaneID != "" {
		t.Fatalf("expected empty CallerPaneID across explicit --session, got %q", req.CallerPaneID)
	}
}
