package tuya

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"time"

	"github.com/gw31415/homectl/internal/config"
)

// LightConf は設定の "light"。
type LightConf struct {
	IP      string            `json:"ip,omitempty"`
	ID      string            `json:"id"`
	Key     string            `json:"key"`
	Version string            `json:"version,omitempty"`
	DPS     map[string]string `json:"dps,omitempty"`
	Range   map[string][2]int `json:"range,omitempty"`
	Name    string            `json:"name,omitempty"`
}

// Tuya の照明 (カテゴリ dj) の標準的な DP。機種で違うときは設定の "dps" / "range" で上書きする。
var (
	lightDPS   = map[string]string{"power": "20", "mode": "21", "brightness": "22", "color_temp": "23"}
	lightRange = map[string][2]int{"brightness": {10, 1000}, "color_temp": {0, 1000}}
)

func (c *LightConf) dp(name string) string {
	if v, ok := c.DPS[name]; ok {
		return v
	}
	return lightDPS[name]
}

func (c *LightConf) rng(name string) [2]int {
	if v, ok := c.Range[name]; ok {
		return v
	}
	return lightRange[name]
}

// ErrNotFound は、設定の id の照明が LAN で見つからないとき。
var ErrNotFound = errors.New("照明が LAN 上に見つからない (電源と Wi-Fi を確認)")

// findTimeout は照明を探すときに待つ長さ。照明はおよそ 5 秒おきにブロードキャストを出す。
const findTimeout = 12 * time.Second

// discoverFn は照明を探す関数。テストで差し替える。
var discoverFn = discover

// Load は設定の照明を読む。IP が無ければ LAN で探して覚える。
func Load() (*LightConf, error) {
	conf, err := config.Load()
	if err != nil {
		return nil, err
	}
	var c LightConf
	if !conf.Get("light", &c) || c.ID == "" || c.Key == "" {
		return nil, errors.New("照明の設定がない (mainlight configure で id と local_key を入れる)")
	}
	if c.IP == "" {
		if err := c.locate(); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// locate は設定の id の照明を LAN で探し、見つけた IP (と版が無ければ版) を c と設定ファイルに覚える。
// DHCP で IP が変わったときもこれで追いかける。
func (c *LightConf) locate() error {
	found, err := discoverFn(findTimeout, func(_ string, info map[string]any) bool { return info["gwId"] == c.ID })
	if err != nil {
		return err
	}
	ip := ""
	for cand, info := range found {
		if info["gwId"] == c.ID {
			ip = cand
			if c.Version == "" {
				if v, ok := info["version"].(string); ok && v != "" {
					c.Version = v
				} else {
					c.Version = "3.3"
				}
			}
			break
		}
	}
	if ip == "" {
		return ErrNotFound
	}
	c.IP = ip
	conf, err := config.Load()
	if err != nil {
		return nil // 覚えられなくても、今回は見つけた IP で続ける
	}
	// 元の JSON の知らないキーを残すため、生の値に ip / version を足す
	var raw map[string]any
	if !conf.Get("light", &raw) || raw == nil {
		return nil
	}
	raw["ip"] = c.IP
	raw["version"] = c.Version
	conf.Set("light", raw)
	conf.Save() // 書けなくても続ける (次回また探す)
	return nil
}

// unreachable は、覚えた IP に TCP でつなげなかった (拒否・経路なし・時間切れ) か。
// IP が変わったかもしれないので探し直す合図にする。
func unreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// dial は覚えた IP の照明につなぐ。つなげなければ LAN で同じ id の照明を探し直し、IP を覚え直して 1 回だけやり直す。
func (c *LightConf) dial() (*Device, error) {
	dev, err := Dial(c.IP, c.ID, c.Key, c.Version, 5*time.Second)
	if err == nil || !unreachable(err) {
		return dev, err
	}
	old := c.IP
	if lerr := c.locate(); lerr != nil {
		if errors.Is(lerr, ErrNotFound) {
			return nil, fmt.Errorf("照明 %s につながらず (%v)、LAN でも見つからない (電源と Wi-Fi を確認): %w", old, err, ErrNotFound)
		}
		return nil, fmt.Errorf("照明 %s につながらず (%v)、探し直せない (%v)", old, err, lerr)
	}
	return Dial(c.IP, c.ID, c.Key, c.Version, 5*time.Second)
}

// Configure は標準入力の JSON {"id", "key", "version"?, "ip"?, "dps"?, "range"?, "name"?} を設定ファイルに書く。鍵は表示しない。
func Configure(r io.Reader) (map[string]any, error) {
	var in map[string]any
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return nil, errors.New("標準入力が JSON ではない")
	}
	id, _ := in["id"].(string)
	key, _ := in["key"].(string)
	if id == "" || len(key) != 16 {
		return nil, errors.New("id と 16 文字の key が要る")
	}
	allowed := map[string]any{}
	for _, k := range []string{"id", "key", "version", "ip", "dps", "range", "name"} {
		if v, ok := in[k]; ok {
			allowed[k] = v
		}
	}
	conf, err := config.Load()
	if err != nil {
		return nil, err
	}
	conf.Set("light", allowed)
	if err := conf.Save(); err != nil {
		return nil, fmt.Errorf("設定を書けない (%v)", err)
	}
	return map[string]any{"configured": id, "name": allowed["name"]}, nil
}

// LightStatus は mainlight status の JSON と同じ形。
type LightStatus struct {
	Power      string         `json:"power"`
	Mode       any            `json:"mode"`
	Brightness *int           `json:"brightness"`
	ColorTemp  *int           `json:"color_temp"`
	Raw        map[string]any `json:"raw"`
}

func (c *LightConf) status(dps map[string]any) *LightStatus {
	pct := func(name string) *int {
		f, ok := dps[c.dp(name)].(float64)
		if !ok || f != math.Trunc(f) {
			return nil
		}
		r := c.rng(name)
		v := int(math.RoundToEven((f - float64(r[0])) * 100 / float64(r[1]-r[0])))
		return &v
	}
	s := &LightStatus{Power: "unknown", Mode: dps[c.dp("mode")], Brightness: pct("brightness"), ColorTemp: pct("color_temp"), Raw: dps}
	if p, ok := dps[c.dp("power")].(bool); ok {
		s.Power = map[bool]string{true: "on", false: "off"}[p]
	}
	return s
}

// Apply は照明を設定して状態を返す。nil のものは変えない。HomeKit ブリッジからも呼ぶ。
func (c *LightConf) Apply(power *bool, brightness, colorTemp *int) (*LightStatus, error) {
	dev, err := c.dial()
	if err != nil {
		return nil, err
	}
	defer dev.Close()
	dps := map[string]any{}
	if power != nil {
		dps[c.dp("power")] = *power
	}
	for _, x := range []struct {
		name string
		v    *int
	}{{"brightness", brightness}, {"color_temp", colorTemp}} {
		if x.v != nil {
			r := c.rng(x.name)
			dps[c.dp("mode")] = "white"
			dps[c.dp(x.name)] = r[0] + int(math.RoundToEven(float64(r[1]-r[0])*float64(*x.v)/100))
		}
	}
	if len(dps) > 0 {
		if _, err := dev.Set(dps); err != nil {
			return nil, err
		}
		time.Sleep(500 * time.Millisecond)
	}
	st, err := dev.Status()
	if err != nil {
		return nil, err
	}
	return c.status(st), nil
}
