package proto

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"
)

func TestFxWirePreservesPositionAndLegacyDiscovery(t *testing.T) {
	// Field 1 (key) and field 2 (position) must stay readable by older clients.
	legacy := []byte{0x0a, 8, 'e', 'x', 'p', '_', 'g', 'a', 'i', 'n', 0x12, 4, 8, 10, 16, 20}
	var fx S2C_Fx
	if err := proto.Unmarshal(legacy, &fx); err != nil {
		t.Fatal(err)
	}
	if fx.FxKey != "exp_gain" || fx.GetPosition().GetX() != 10 || fx.GetPosition().GetY() != 20 || fx.StreamEpoch != 0 {
		t.Fatalf("invalid legacy FX: %v", &fx)
	}
	fx.StreamEpoch = 7
	encoded, err := proto.Marshal(&fx)
	if err != nil || !bytes.Equal(encoded, append(legacy, 0x18, 7)) {
		t.Fatalf("expected only stream_epoch in field 3, got %x (%v)", encoded, err)
	}
}
