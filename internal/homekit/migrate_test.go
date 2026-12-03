package homekit

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/brutella/hap"
)

func TestMigrateLegacy(t *testing.T) {
	dir := t.TempDir()
	seed := make([]byte, 32)
	seed[0] = 7
	priv := ed25519.NewKeyFromSeed(seed)
	client := "5a1b2c3d-0000-4000-8000-000000000001"
	legacy := map[string]any{
		"mac":                  "AA:BB:CC:DD:EE:FF",
		"config_version":       3,
		"paired_clients":       map[string]string{client: hex.EncodeToString(make([]byte, 32))},
		"client_properties":    map[string]map[string]int{client: {"permissions": 1}},
		"client_uuid_to_bytes": map[string]string{client: hex.EncodeToString([]byte("5A1B2C3D-0000-4000-8000-000000000001"))},
		"private_key":          hex.EncodeToString(seed),
		"public_key":           hex.EncodeToString(priv.Public().(ed25519.PublicKey)),
	}
	b, _ := json.Marshal(legacy)
	path := filepath.Join(dir, "homekit.state")
	os.WriteFile(path, b, 0o600)
	st := hap.NewFsStore(filepath.Join(dir, "store"))

	ok, err := MigrateLegacy(path, st)
	if err != nil || !ok {
		t.Fatalf("migrate: %v %v", ok, err)
	}
	if u, _ := st.Get("uuid"); string(u) != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("uuid = %s", u)
	}
	var kp hap.KeyPair
	kb, _ := st.Get("keypair")
	json.Unmarshal(kb, &kp)
	if !ed25519.PrivateKey(kp.Private).Equal(priv) {
		t.Error("鍵が違う")
	}
	pb, err := st.Get(hex.EncodeToString([]byte("5A1B2C3D-0000-4000-8000-000000000001")) + ".pairing")
	if err != nil {
		t.Fatal("ペアリングがない")
	}
	var p hap.Pairing
	json.Unmarshal(pb, &p)
	if p.Permission != 1 || len(p.PublicKey) != 32 {
		t.Errorf("pairing = %+v", p)
	}
	if ok, _ := MigrateLegacy(path, st); ok {
		t.Error("2 回目も移した")
	}
}
