// Package hue は Philips Hue の Bluetooth 電球を BlueZ (D-Bus) 経由で直接操作する。ブリッジは使わない。
//
// GATT の UUID と値の形は HueBLE (https://github.com/flip-dots/HueBLE) に合わせてある。
package hue

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"github.com/gw31415/homectl/internal/config"
)

const (
	uuidModel       = "00002a24-0000-1000-8000-00805f9b34fb"
	uuidPower       = "932c32bd-0002-47a2-835a-a8d455b859dd"
	uuidBrightness  = "932c32bd-0003-47a2-835a-a8d455b859dd"
	uuidTemperature = "932c32bd-0004-47a2-835a-a8d455b859dd"
	uuidIdentifier  = "0000fe0f-0000-1000-8000-00805f9b34fb" // 広告に出る Hue の印

	findTimeout = 15 * time.Second
	bluez       = "org.bluez"
)

// LockPath は CLI と HomeKit ブリッジが BLE を 1 本ずつ使うための鍵。
func LockPath() string { return filepath.Join(config.Dir(), "hue.lock") }

// Lock は鍵を取って、外す関数を返す。
func Lock() (func(), error) {
	os.MkdirAll(config.Dir(), 0o700)
	f, err := os.OpenFile(LockPath(), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// State は homectl-hue status の 1 行と同じ形。
type State struct {
	Name       string  `json:"name"`
	Address    string  `json:"address"`
	Model      *string `json:"model"`
	Power      *string `json:"power"`
	Brightness *int    `json:"brightness"`
	CT         *int    `json:"ct"`
}

type objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant

type client struct {
	bus     *dbus.Conn
	adapter dbus.ObjectPath
}

func connect() (*client, error) {
	bus, err := dbus.SystemBus()
	if err != nil {
		return nil, fmt.Errorf("D-Bus につながらない (%v)", err)
	}
	c := &client{bus: bus}
	objs, err := c.objects()
	if err != nil {
		return nil, fmt.Errorf("BlueZ が動いていない? (%v)", err)
	}
	for p, ifs := range objs {
		if _, ok := ifs["org.bluez.Adapter1"]; ok {
			if c.adapter == "" || p < c.adapter {
				c.adapter = p
			}
		}
	}
	if c.adapter == "" {
		return nil, errors.New("Bluetooth のアダプタがない (rfkill でブロックされていないか)")
	}
	a := bus.Object(bluez, c.adapter)
	if v, err := a.GetProperty("org.bluez.Adapter1.Powered"); err == nil && v.Value() == false {
		if err := a.SetProperty("org.bluez.Adapter1.Powered", dbus.MakeVariant(true)); err != nil {
			return nil, fmt.Errorf("Bluetooth を入れられない (%v)", err)
		}
	}
	return c, nil
}

func (c *client) objects() (objects, error) {
	var objs objects
	err := c.bus.Object(bluez, "/").Call("org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objs)
	return objs, err
}

func (c *client) devicePath(addr string) dbus.ObjectPath {
	return dbus.ObjectPath(string(c.adapter) + "/dev_" + strings.ReplaceAll(strings.ToUpper(addr), ":", "_"))
}

// scan は fn が true を返すまで (か timeout まで) LE の探索をする。
func (c *client) scan(timeout time.Duration, fn func(objects) bool) error {
	a := c.bus.Object(bluez, c.adapter)
	a.Call("org.bluez.Adapter1.SetDiscoveryFilter", 0, map[string]dbus.Variant{"Transport": dbus.MakeVariant("le")})
	if err := a.Call("org.bluez.Adapter1.StartDiscovery", 0).Err; err != nil {
		return fmt.Errorf("Bluetooth の探索を始められない (%v)", err)
	}
	defer a.Call("org.bluez.Adapter1.StopDiscovery", 0)
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		if objs, err := c.objects(); err == nil && fn(objs) {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil
}

func hasRSSI(ifs map[string]map[string]dbus.Variant) bool {
	_, ok := ifs["org.bluez.Device1"]["RSSI"]
	return ok
}

func (c *client) prop(path dbus.ObjectPath, name string) (dbus.Variant, error) {
	return c.bus.Object(bluez, path).GetProperty("org.bluez.Device1." + name)
}

func (c *client) waitProp(path dbus.ObjectPath, name string, timeout time.Duration) bool {
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		if v, err := c.prop(path, name); err == nil && v.Value() == true {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// conn は接続中の電球 1 つ。
type conn struct {
	c     *client
	path  dbus.ObjectPath
	chars map[string]dbus.ObjectPath
}

func (c *client) open(name, addr string) (*conn, error) {
	path := c.devicePath(addr)
	objs, _ := c.objects()
	// 近くにいるか (広告が見えているか) を確かめる。BlueZ が覚えているだけでは繋がらないことがある
	if ifs, ok := objs[path]; !ok || !hasRSSI(ifs) {
		c.scan(findTimeout, func(o objects) bool {
			ifs, ok := o[path]
			return ok && hasRSSI(ifs)
		})
		objs, _ = c.objects()
		if _, ok := objs[path]; !ok {
			return nil, fmt.Errorf("Hue 電球 %s (%s) が見つからない (電源が切れているか、遠い)", name, addr)
		}
	}
	dev := c.bus.Object(bluez, path)
	var err error
	for i := 0; i < 3; i++ {
		call := dev.Call("org.bluez.Device1.Connect", 0)
		if err = call.Err; err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return nil, fmt.Errorf("Hue 電球 %s につながらない (%v)", name, err)
	}
	k := &conn{c: c, path: path}
	if !c.waitProp(path, "ServicesResolved", 15*time.Second) {
		k.close()
		return nil, fmt.Errorf("Hue 電球 %s の GATT が読めない", name)
	}
	if v, err := c.prop(path, "Paired"); err == nil && v.Value() == false {
		if err := c.pair(path); err != nil {
			k.close()
			return nil, fmt.Errorf("Hue 電球 %s とペアリングできない (工場出荷状態か、Hue アプリで検出可能にする) (%v)", name, err)
		}
	}
	objs, err = c.objects()
	if err != nil {
		k.close()
		return nil, err
	}
	k.chars = map[string]dbus.ObjectPath{}
	prefix := string(path) + "/"
	for p, ifs := range objs {
		ch, ok := ifs["org.bluez.GattCharacteristic1"]
		if !ok || !strings.HasPrefix(string(p), prefix) {
			continue
		}
		if u, ok := ch["UUID"].Value().(string); ok {
			k.chars[strings.ToLower(u)] = p
		}
	}
	if _, ok := k.chars[uuidPower]; !ok {
		k.close()
		return nil, fmt.Errorf("%s は Hue 電球ではないらしい (電源の特性がない)", name)
	}
	return k, nil
}

func (k *conn) close() {
	k.c.bus.Object(bluez, k.path).Call("org.bluez.Device1.Disconnect", 0)
}

func (k *conn) read(uuid string) ([]byte, error) {
	p, ok := k.chars[uuid]
	if !ok {
		return nil, fmt.Errorf("特性 %s がない", uuid)
	}
	var v []byte
	var err error
	for i := 0; i < 3; i++ {
		if err = k.c.bus.Object(bluez, p).Call("org.bluez.GattCharacteristic1.ReadValue", 0, map[string]dbus.Variant{}).Store(&v); err == nil {
			return v, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil, fmt.Errorf("読めない (%v)", err)
}

func (k *conn) write(uuid string, data []byte) error {
	p, ok := k.chars[uuid]
	if !ok {
		return fmt.Errorf("特性 %s がない", uuid)
	}
	var err error
	for i := 0; i < 3; i++ {
		opts := map[string]dbus.Variant{"type": dbus.MakeVariant("request")}
		if err = k.c.bus.Object(bluez, p).Call("org.bluez.GattCharacteristic1.WriteValue", 0, data, opts).Err; err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("書けない (%v)", err)
}

// pair は BlueZ のペアリング。確認を自動で受ける agent を一時的に登録する (HueBLE と同じやり方)。
func (c *client) pair(path dbus.ObjectPath) error {
	agentPath := dbus.ObjectPath(fmt.Sprintf("/homectl/agent%d", os.Getpid()))
	ag := agent{}
	c.bus.Export(ag, agentPath, "org.bluez.Agent1")
	c.bus.Export(introspect.Introspectable(agentIntrospect), agentPath, "org.freedesktop.DBus.Introspectable")
	defer c.bus.Export(nil, agentPath, "org.bluez.Agent1")
	mgr := c.bus.Object(bluez, "/org/bluez")
	if err := mgr.Call("org.bluez.AgentManager1.RegisterAgent", 0, agentPath, "KeyboardDisplay").Err; err != nil {
		return err
	}
	defer mgr.Call("org.bluez.AgentManager1.UnregisterAgent", 0, agentPath)
	time.Sleep(time.Second)
	ch := make(chan *dbus.Call, 1)
	c.bus.Object(bluez, path).Go("org.bluez.Device1.Pair", 0, ch)
	select {
	case call := <-ch:
		if call.Err != nil && !strings.Contains(call.Err.Error(), "AlreadyExists") {
			return call.Err
		}
		return nil
	case <-time.After(15 * time.Second):
		c.bus.Object(bluez, path).Call("org.bluez.Device1.CancelPairing", 0)
		return errors.New("時間切れ")
	}
}

type agent struct{}

func (agent) Release() *dbus.Error                                    { return nil }
func (agent) RequestConfirmation(dbus.ObjectPath, uint32) *dbus.Error { return nil }
func (agent) RequestAuthorization(dbus.ObjectPath) *dbus.Error        { return nil }
func (agent) AuthorizeService(dbus.ObjectPath, string) *dbus.Error    { return nil }
func (agent) DisplayPasskey(dbus.ObjectPath, uint32, uint16) *dbus.Error {
	return nil
}
func (agent) DisplayPinCode(dbus.ObjectPath, string) *dbus.Error { return nil }
func (agent) RequestPasskey(dbus.ObjectPath) (uint32, *dbus.Error) {
	return 0, nil
}
func (agent) RequestPinCode(dbus.ObjectPath) (string, *dbus.Error) { return "0000", nil }
func (agent) Cancel() *dbus.Error                                  { return nil }

const agentIntrospect = `<node><interface name="org.bluez.Agent1">
<method name="Release"/>
<method name="RequestConfirmation"><arg type="o" direction="in"/><arg type="u" direction="in"/></method>
<method name="RequestAuthorization"><arg type="o" direction="in"/></method>
<method name="AuthorizeService"><arg type="o" direction="in"/><arg type="s" direction="in"/></method>
<method name="DisplayPasskey"><arg type="o" direction="in"/><arg type="u" direction="in"/><arg type="q" direction="in"/></method>
<method name="DisplayPinCode"><arg type="o" direction="in"/><arg type="s" direction="in"/></method>
<method name="RequestPasskey"><arg type="o" direction="in"/><arg type="u" direction="out"/></method>
<method name="RequestPinCode"><arg type="o" direction="in"/><arg type="s" direction="out"/></method>
<method name="Cancel"/>
</interface>` + introspect.IntrospectDataString + `</node>`

func pct(v byte) int { return int(math.Max(1, math.RoundToEven(float64(v)*100/254))) }

func (k *conn) state(name, addr string) (*State, error) {
	s := &State{Name: name, Address: strings.ToUpper(addr)}
	if b, err := k.read(uuidModel); err == nil {
		m := strings.TrimRight(string(b), "\x00")
		s.Model = &m
	}
	b, err := k.read(uuidPower)
	if err != nil {
		return nil, err
	}
	if len(b) > 0 {
		p := map[bool]string{true: "on", false: "off"}[b[0] != 0]
		s.Power = &p
	}
	if b, err := k.read(uuidBrightness); err == nil && len(b) > 0 {
		v := pct(b[0])
		s.Brightness = &v
	}
	if _, ok := k.chars[uuidTemperature]; ok {
		if b, err := k.read(uuidTemperature); err == nil && len(b) >= 2 {
			v := int(b[0]) | int(b[1])<<8
			s.CT = &v
		}
	}
	return s, nil
}

// Control は 1 つの電球につないで操作し、状態を返す。action は status / on / off / set。
// brightness は 1-100、ct は mired (153-500)。nil は変えない。呼ぶ側で Lock を取ること。
func Control(name, addr, action string, brightness, ct *int) (*State, error) {
	c, err := connect()
	if err != nil {
		return nil, err
	}
	k, err := c.open(name, addr)
	if err != nil {
		return nil, err
	}
	defer k.close()
	// 状態は書く前に読む。書いた直後は電球がフェード中で、途中の明るさが返るため。書いた値は後で上書きする
	st, err := k.state(name, addr)
	if err != nil || action == "status" {
		return st, err
	}
	if action == "on" {
		if err := k.write(uuidPower, []byte{1}); err != nil {
			return nil, err
		}
	}
	if brightness != nil {
		v := int(math.RoundToEven(float64(*brightness) * 254 / 100))
		v = max(1, min(254, v))
		if err := k.write(uuidBrightness, []byte{byte(v)}); err != nil {
			return nil, err
		}
	}
	if ct != nil {
		if _, ok := k.chars[uuidTemperature]; !ok {
			return nil, fmt.Errorf("%s は色温度を変えられない", name)
		}
		v := max(153, min(500, *ct))
		if err := k.write(uuidTemperature, []byte{byte(v), byte(v >> 8)}); err != nil {
			return nil, err
		}
	}
	if action == "off" {
		if err := k.write(uuidPower, []byte{0}); err != nil {
			return nil, err
		}
	}
	if brightness != nil {
		v := max(1, min(100, *brightness))
		st.Brightness = &v
	}
	if ct != nil && st.CT != nil {
		v := max(153, min(500, *ct))
		st.CT = &v
	}
	if action == "on" || action == "off" {
		p := action
		st.Power = &p
	}
	return st, nil
}

// Found は探索で見つかった電球。
type Found struct {
	Address string `json:"address"`
	Name    string `json:"name"`
}

// Discover は広告に Hue の印 (UUID fe0f) がある機器を探す。
func Discover(timeout time.Duration) ([]Found, error) {
	c, err := connect()
	if err != nil {
		return nil, err
	}
	seen := map[dbus.ObjectPath]Found{}
	c.scan(timeout, func(o objects) bool {
		for p, ifs := range o {
			d, ok := ifs["org.bluez.Device1"]
			if !ok || !hasRSSI(ifs) {
				continue
			}
			uu, _ := d["UUIDs"].Value().([]string)
			for _, u := range uu {
				if strings.EqualFold(u, uuidIdentifier) {
					addr, _ := d["Address"].Value().(string)
					n, _ := d["Name"].Value().(string)
					seen[p] = Found{addr, n}
				}
			}
		}
		return false
	})
	out := []Found{}
	for _, f := range seen {
		out = append(out, f)
	}
	return out, nil
}
