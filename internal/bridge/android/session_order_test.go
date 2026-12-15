package android

import (
	"testing"
	"time"
)

// orderHub builds a hub whose devices.json holds one phone, and returns the
// phone's key so a test can run Noise handshakes on several connections.
func orderHub(t *testing.T) (*MobileHub, *memTransport, StaticKeyPair, StaticKeyPair, []byte, []byte) {
	t.Helper()
	pc, err := GenerateStaticKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	phone, err := GenerateStaticKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	room := make([]byte, 32)
	room[0] = 7
	devID := make([]byte, 16)
	devID[0] = 9
	dev := DeviceRecord{Device: EncodeB64u(devID), NoisePub: EncodeB64u(phone.PublicKey), Name: "phone"}
	tr := newMemTransport()
	h, err := NewMobileHub(HubOptions{
		NoiseKey:         pc,
		Relay:            RelayConfig{Room: EncodeB64u(room)},
		Transport:        tr,
		HandshakeTimeout: time.Minute,
		LoadDevices:      func(string) ([]DeviceRecord, error) { return []DeviceRecord{dev}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Stop)
	tr.hub = h
	h.ReloadDevices()
	return h, tr, pc, phone, room, devID
}

// firstMessage opens key on the hub and returns the phone's first Noise
// message for it without delivering it yet.
func firstMessage(t *testing.T, h *MobileHub, tr *memTransport, pc, phone StaticKeyPair, room, devID []byte, key string) []byte {
	t.Helper()
	init := NewNoiseInitiator(phone, pc.PublicKey, room)
	tr.mu.Lock()
	tr.init[key] = init
	tr.mu.Unlock()
	h.OnOpen(key, "app", devID)
	msg, err := init.WriteFirst(pc.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func sessionState(h *MobileHub, key string) (present, ready, closed bool) {
	h.mu.Lock()
	s := h.sessions[key]
	h.mu.Unlock()
	if s == nil {
		return false, false, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return true, s.ready, s.closed
}

// BUG-B07 (docs/formal/mobile-session hs-order-current.cfg / hs-order-fixed.cfg):
// the phone's first socket went half-open while its first Noise message was
// still on the way. The phone opened a second socket that became ready. When
// the late message finishes the old handshake, it must not evict the live
// newer socket; the old one closes itself instead.
func TestLateOldHandshakeDoesNotEvictNewerReadySession(t *testing.T) {
	h, tr, pc, phone, room, devID := orderHub(t)
	oldMsg := firstMessage(t, h, tr, pc, phone, room, devID, "old")
	newMsg := firstMessage(t, h, tr, pc, phone, room, devID, "new")

	h.OnData("new", newMsg)
	if _, ready, closed := sessionState(h, "new"); !ready || closed {
		t.Fatalf("new session must be ready: ready=%v closed=%v", ready, closed)
	}
	h.OnData("old", oldMsg)

	if present, ready, closed := sessionState(h, "new"); !present || !ready || closed {
		t.Fatalf("newer ready session was evicted by the older late handshake: present=%v ready=%v closed=%v", present, ready, closed)
	}
	if present, _, _ := sessionState(h, "old"); present {
		t.Fatal("older session whose handshake finished late must close itself")
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.closed["new"] {
		t.Fatal("relay was asked to close the live newer socket")
	}
	if !tr.closed["old"] {
		t.Fatal("relay must be asked to close the stale older socket")
	}
}

// The other order keeps working: a newer socket whose handshake finishes
// after the older one evicts the older ready session (half-open cleanup).
func TestNewerHandshakeEvictsOlderReadySession(t *testing.T) {
	h, tr, pc, phone, room, devID := orderHub(t)
	oldMsg := firstMessage(t, h, tr, pc, phone, room, devID, "old")
	h.OnData("old", oldMsg)
	if _, ready, _ := sessionState(h, "old"); !ready {
		t.Fatal("old session must be ready")
	}
	newMsg := firstMessage(t, h, tr, pc, phone, room, devID, "new")
	h.OnData("new", newMsg)

	if present, ready, closed := sessionState(h, "new"); !present || !ready || closed {
		t.Fatalf("newer session must stay ready: present=%v ready=%v closed=%v", present, ready, closed)
	}
	if present, _, _ := sessionState(h, "old"); present {
		t.Fatal("older session must be evicted by the newer handshake")
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.closed["old"] || tr.closed["new"] {
		t.Fatalf("relay closes: old=%v new=%v, want old only", tr.closed["old"], tr.closed["new"])
	}
}
