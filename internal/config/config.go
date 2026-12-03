// Package config は ~/.config/homectl/homectl.json を読み書きする。
//
// 知らないキーもそのまま残して書き戻す (Python 版と同じファイルを共有するため)。
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Path は設定ファイルの場所。HOMECTL_CONF で変えられる。
func Path() string {
	if p := os.Getenv("HOMECTL_CONF"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "homectl", "homectl.json")
}

// Dir は設定ファイルのあるディレクトリ (hue.lock もここに置く)。
func Dir() string { return filepath.Dir(Path()) }

// Conf はトップレベルのキーごとの生の JSON。
type Conf map[string]json.RawMessage

func Load() (Conf, error) {
	b, err := os.ReadFile(Path())
	if os.IsNotExist(err) {
		return Conf{}, nil
	}
	if err != nil {
		return nil, err
	}
	c := Conf{}
	if len(bytes.TrimSpace(b)) == 0 {
		return c, nil
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("設定 %s を読めない (%v)", Path(), err)
	}
	return c, nil
}

// Get は key の値を v に読む。無ければ false。
func (c Conf) Get(key string, v any) bool {
	raw, ok := c[key]
	if !ok || string(raw) == "null" {
		return false
	}
	return json.Unmarshal(raw, v) == nil
}

func (c Conf) Set(key string, v any) {
	b, _ := json.Marshal(v)
	c[key] = b
}

// Save は本人だけが読める権限で書く (照明の local_key も入るので)。
func (c Conf) Save() error {
	p := Path()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// OrderedKeys は JSON オブジェクトのキーを書かれた順に返す (Hue 電球の並び順を保つため)。
func OrderedKeys(raw json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return keys
		}
		k, _ := t.(string)
		keys = append(keys, k)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return keys
		}
	}
	return keys
}

// HueLight は設定の hue.lights の 1 つ。
type HueLight struct{ Name, Address string }

// HueLights は hue.lights を書かれた順に返す。
func (c Conf) HueLights() []HueLight {
	var hue struct {
		Lights json.RawMessage `json:"lights"`
	}
	if !c.Get("hue", &hue) || len(hue.Lights) == 0 {
		return nil
	}
	var m map[string]string
	if json.Unmarshal(hue.Lights, &m) != nil {
		return nil
	}
	var out []HueLight
	for _, k := range OrderedKeys(hue.Lights) {
		out = append(out, HueLight{k, m[k]})
	}
	return out
}
