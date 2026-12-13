package android

import (
	"errors"
	"os"
	"testing"
)

func TestStartMobileRequiresRelayConfiguration(t *testing.T) {
	mobile, err := StartMobile(HubOptions{ConfigDir: t.TempDir()}, "", false, 0)
	if mobile != nil || !errors.Is(err, ErrRelayNotConfigured) {
		t.Fatalf("runtime = %v, error = %v", mobile, err)
	}
}

func TestRemotePairSessionPreservesUnavailableCause(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ikesu-pair-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	session, err := RemotePairSession(dir)
	if session != nil || !errors.Is(err, ErrPairControlUnavailable) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session = %v, error = %v", session, err)
	}
}
