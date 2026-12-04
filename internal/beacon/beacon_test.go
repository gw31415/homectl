package beacon

import (
	"bytes"
	"testing"
)

func TestPayload(t *testing.T) {
	s := Settings{UUID: "E2C56DB5-DFFB-48D2-B060-D0F5A71096E0", Major: 1, Minor: 258, Power: -59}
	want := []byte{0x02, 0x15,
		0xE2, 0xC5, 0x6D, 0xB5, 0xDF, 0xFB, 0x48, 0xD2, 0xB0, 0x60, 0xD0, 0xF5, 0xA7, 0x10, 0x96, 0xE0,
		0x00, 0x01, 0x01, 0x02, 0xC5}
	if got := Payload(s); !bytes.Equal(got, want) {
		t.Fatalf("got % X\nwant % X", got, want)
	}
}

func TestNewUUID(t *testing.T) {
	u := newUUID()
	if _, err := ParseUUID(u); err != nil {
		t.Fatal(err)
	}
	if u[14] != '4' {
		t.Fatalf("version 4 でない: %s", u)
	}
	if _, err := ParseUUID("E2C56DB5DFFB48D2B060D0F5A71096E0"); err == nil {
		t.Fatal("ハイフンなしを受け付けた")
	}
}
