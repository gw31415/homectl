package homekit

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/brutella/hap"
)

// legacyState は HAP-python の homekit.state (pyhap/encoder.py の AccessoryEncoder)。
type legacyState struct {
	MAC               string                    `json:"mac"`
	ConfigVersion     int                       `json:"config_version"`
	PairedClients     map[string]string         `json:"paired_clients"`
	ClientProperties  map[string]map[string]int `json:"client_properties"`
	ClientUUIDToBytes map[string]string         `json:"client_uuid_to_bytes"`
	PrivateKey        string                    `json:"private_key"`
	PublicKey         string                    `json:"public_key"`
}

// MigrateLegacy は HAP-python のペアリング情報を hap (brutella) の保存先に書く。
// 保存先にもう鍵があるとき、または古いファイルがないときは何もしない。古いファイルは消さない (戻せるように)。
func MigrateLegacy(path string, st hap.Store) (bool, error) {
	if _, err := st.Get("keypair"); err == nil {
		return false, nil
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var ls legacyState
	if err := json.Unmarshal(b, &ls); err != nil {
		return false, err
	}
	seed, err := hex.DecodeString(ls.PrivateKey)
	if err != nil || len(seed) != ed25519.SeedSize {
		return false, fmt.Errorf("private_key が変")
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	if ls.PublicKey != "" && ls.PublicKey != hex.EncodeToString(pub) {
		return false, fmt.Errorf("public_key が private_key と合わない")
	}
	if ls.MAC == "" {
		return false, fmt.Errorf("mac がない")
	}

	// 先にペアリング、最後に鍵 (途中で失敗しても、次回やり直せるように)
	for id, pk := range ls.PairedClients {
		key, err := hex.DecodeString(pk)
		if err != nil {
			return false, fmt.Errorf("paired_clients の鍵が変 (%s)", id)
		}
		// 名前は iPhone が送ってきた username そのもの (HAP-python は大文字小文字を UUID 化する前の形で持つ)
		name := strings.ToUpper(id)
		if raw, ok := ls.ClientUUIDToBytes[id]; ok {
			if nb, err := hex.DecodeString(raw); err == nil {
				name = string(nb)
			}
		}
		perm := byte(1) // client_properties が無い古い形式は全員 admin
		if p, ok := ls.ClientProperties[id]; ok {
			perm = byte(p["permissions"])
		}
		pb, _ := json.Marshal(hap.Pairing{Name: name, PublicKey: key, Permission: perm})
		if err := st.Set(hex.EncodeToString([]byte(name))+".pairing", pb); err != nil {
			return false, err
		}
	}
	if err := st.Set("uuid", []byte(ls.MAC)); err != nil {
		return false, err
	}
	// configHash は書かないので、起動時に version+1 になり、iPhone がアクセサリの一覧を読み直す
	if err := st.Set("version", []byte(strconv.Itoa(max(1, ls.ConfigVersion)))); err != nil {
		return false, err
	}
	if err := st.Set("schema", []byte("1")); err != nil {
		return false, err
	}
	kb, _ := json.Marshal(hap.KeyPair{Public: pub, Private: priv})
	if err := st.Set("keypair", kb); err != nil {
		return false, err
	}
	return true, nil
}
