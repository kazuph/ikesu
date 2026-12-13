package server

import "testing"

func TestEventKeepsValidFieldsAroundInvalidKey(t *testing.T) {
	event := ev("test", "first", 1, 2, "invalid key", "last", true)
	if len(event) != 3 || event["type"] != "test" || event["first"] != 1 || event["last"] != true {
		t.Fatalf("event = %v", event)
	}
}
