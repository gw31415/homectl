// Package beacon は Pi を iBeacon にする。BlueZ の D-Bus (LEAdvertisingManager1) に広告を登録するだけで、
// root も hciconfig も要らない。iPhone 側 (OwnTracks などのビーコン領域) が近づいた / 離れたを判定する。
package beacon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/gw31415/homectl/internal/config"
)

const (
	bluez     = "org.bluez"
	advPath   = dbus.ObjectPath("/io/github/gw31415/homectl/beacon0")
	advIface  = "org.bluez.LEAdvertisement1"
	appleID   = 0x004C // iBeacon は Apple の会社 ID の製造者データ
	DefPower  = -59    // 1 m での RSSI (iBeacon の Measured Power)。距離の目安にだけ使われる
	DefMajor  = 1
	DefMinor  = 1
	configKey = "beacon"
)

// Settings は設定の "beacon" と、beacon show が出すもの。
type Settings struct {
	UUID  string `json:"uuid"`
	Major int    `json:"major"`
	Minor int    `json:"minor"`
	Power int    `json:"power"`
}

// Load は設定の "beacon" を読む。UUID が無ければ作って設定に書く (iPhone に一度登録したら変えない)。
func Load() (Settings, error) {
	c, err := config.Load()
	if err != nil {
		return Settings{}, err
	}
	s := Settings{Major: DefMajor, Minor: DefMinor, Power: DefPower}
	c.Get(configKey, &s)
	if s.UUID == "" {
		s.UUID = newUUID()
		c.Set(configKey, s)
		if err := c.Save(); err != nil {
			return Settings{}, fmt.Errorf("設定に UUID を書けない (%v)", err)
		}
	}
	if _, err := ParseUUID(s.UUID); err != nil {
		return Settings{}, err
	}
	if s.Major < 1 || s.Major > 65535 || s.Minor < 1 || s.Minor > 65535 {
		// 0 は iOS 側で「どれでも」の意味になるので使わない
		return Settings{}, fmt.Errorf("設定の beacon.major・minor は 1-65535")
	}
	if s.Power < -127 || s.Power > 0 {
		return Settings{}, fmt.Errorf("設定の beacon.power は -127〜0 (dBm)")
	}
	return s, nil
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := strings.ToUpper(hex.EncodeToString(b[:]))
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// ParseUUID は XXXXXXXX-XXXX-XXXX-XXXX-XXXXXXXXXXXX を 16 バイトにする。
func ParseUUID(s string) ([]byte, error) {
	h := strings.ReplaceAll(s, "-", "")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 16 || len(s) != 36 {
		return nil, fmt.Errorf("UUID の形が違う: %q (XXXXXXXX-XXXX-XXXX-XXXX-XXXXXXXXXXXX)", s)
	}
	return b, nil
}

// Payload は Apple の製造者データ (会社 ID の後ろ): 02 15 UUID(16) major(2) minor(2) power(1)。
func Payload(s Settings) []byte {
	u, _ := ParseUUID(s.UUID)
	p := []byte{0x02, 0x15}
	p = append(p, u...)
	p = append(p, byte(s.Major>>8), byte(s.Major), byte(s.Minor>>8), byte(s.Minor), byte(int8(s.Power)))
	return p
}

type adv struct{ released chan struct{} }

// Release は BlueZ が広告を外したとき (アダプタが消えた・bluetoothd が止まったなど) に呼ぶ。
func (a *adv) Release() *dbus.Error {
	select {
	case <-a.released:
	default:
		close(a.released)
	}
	return nil
}

// Advertise は広告を出し続ける。ctx が終われば外して nil、BlueZ に外されたらエラーを返す
// (systemd に起動し直してもらう)。started は登録できたときに 1 回呼ぶ。
func Advertise(ctx context.Context, s Settings, started func()) error {
	bus, err := dbus.SystemBus()
	if err != nil {
		return fmt.Errorf("D-Bus につながらない (%v)", err)
	}
	adapter, err := findAdapter(bus)
	if err != nil {
		return err
	}
	a := &adv{released: make(chan struct{})}
	if err := bus.Export(a, advPath, advIface); err != nil {
		return err
	}
	props, err := prop.Export(bus, advPath, prop.Map{advIface: {
		// broadcast にすると BlueZ は Flags (AD 0x01) を付けず、iOS が iBeacon と認めない (2026-12-04 実機で確認)。
		// peripheral + Discoverable なら Flags 0x06 が付く。GATT のサービスは出さないので、つながれても何もできない
		"Type":                {Value: "peripheral"},
		"Discoverable":        {Value: true},
		"DiscoverableTimeout": {Value: uint16(0)},
		// 既定 (1.28 秒ほど) より短くして、iPhone が早く気づけるように
		"MinInterval":      {Value: uint32(100)},
		"MaxInterval":      {Value: uint32(200)},
		"ManufacturerData": {Value: map[uint16]dbus.Variant{appleID: dbus.MakeVariant(Payload(s))}},
		"Includes":         {Value: []string{}},
	}})
	if err != nil {
		return err
	}
	node := &introspect.Node{
		Name: string(advPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData, prop.IntrospectData,
			{Name: advIface, Methods: []introspect.Method{{Name: "Release"}}, Properties: props.Introspection(advIface)},
		},
	}
	bus.Export(introspect.NewIntrospectable(node), advPath, "org.freedesktop.DBus.Introspectable")

	// bluetoothd が止まった・起動し直したのを知るため
	bus.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, bluez))
	sig := make(chan *dbus.Signal, 8)
	bus.Signal(sig)

	mgr := bus.Object(bluez, adapter)
	if err := mgr.CallWithContext(ctx, "org.bluez.LEAdvertisingManager1.RegisterAdvertisement", 0,
		advPath, map[string]dbus.Variant{}).Err; err != nil {
		return fmt.Errorf("広告を登録できない (%v)", err)
	}
	if started != nil {
		started()
	}
	for {
		select {
		case <-ctx.Done():
			mgr.Call("org.bluez.LEAdvertisingManager1.UnregisterAdvertisement", 0, advPath)
			return nil
		case <-a.released:
			return errors.New("BlueZ が広告を外した")
		case v := <-sig:
			if v != nil && v.Name == "org.freedesktop.DBus.NameOwnerChanged" {
				return errors.New("bluetoothd が止まった・起動し直した")
			}
		}
	}
}

func findAdapter(bus *dbus.Conn) (dbus.ObjectPath, error) {
	var objs map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := bus.Object(bluez, "/").Call("org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objs); err != nil {
		return "", fmt.Errorf("BlueZ が動いていない? (%v)", err)
	}
	var adapter dbus.ObjectPath
	for p, ifs := range objs {
		if _, ok := ifs["org.bluez.LEAdvertisingManager1"]; ok {
			if adapter == "" || p < adapter {
				adapter = p
			}
		}
	}
	if adapter == "" {
		return "", errors.New("広告を出せる Bluetooth のアダプタがない (rfkill でブロックされていないか)")
	}
	a := bus.Object(bluez, adapter)
	if v, err := a.GetProperty("org.bluez.Adapter1.Powered"); err == nil && v.Value() == false {
		if err := a.SetProperty("org.bluez.Adapter1.Powered", dbus.MakeVariant(true)); err != nil {
			return "", fmt.Errorf("Bluetooth を入れられない (%v)", err)
		}
	}
	return adapter, nil
}
