// Package homekit は homectl の家電を Apple の「ホーム」(HomeKit) に出すブリッジ。
//
// 以前の HAP-python 版と同じ aid / iid・同じ鍵で動くので、ペアリングし直さなくてよい
// (初回起動時に HAP-python の homekit.state を読んで、このブリッジの保存先に移す)。
package homekit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"

	"github.com/gw31415/homectl/internal/config"
	"github.com/gw31415/homectl/internal/echonet"
	"github.com/gw31415/homectl/internal/hue"
	"github.com/gw31415/homectl/internal/tuya"
)

type Options struct {
	Name string         `json:"name"`
	Port int            `json:"port"`
	Poll map[string]int `json:"poll"`
}

func dataDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "homectl")
}

// StorePath はペアリング情報の置き場所 (ディレクトリ)。
func StorePath() string {
	if p := os.Getenv("HOMECTL_HOMEKIT_STORE"); p != "" {
		return p
	}
	return filepath.Join(dataDir(), "homekit")
}

// LegacyStatePath は HAP-python 版のペアリング情報。
func LegacyStatePath() string {
	if p := os.Getenv("HOMECTL_HOMEKIT_STATE"); p != "" {
		return p
	}
	return filepath.Join(dataDir(), "homekit.state")
}

// retry は失敗したら 2 秒おいて 1 回だけやり直す。
func retry[T any](fn func() (T, error)) (T, error) {
	v, err := fn()
	if err != nil {
		log.Printf("再試行: %v", err)
		time.Sleep(2 * time.Second)
		v, err = fn()
	}
	return v, err
}

// worker は 1 台ぶんの土台。ホームからの変更は待ち行列に積んで、専用の goroutine で順に送る。
//
// ホームアプリは数秒で応答を求めるので、受けたらすぐ返す。スライダーで続けて来た値は
// まとめて最後の値だけ送る。合間に定期的に状態を読んで、ホーム以外 (VPS、アプリ) の変更も映す。
type worker struct {
	name    string
	poll    time.Duration
	q       chan map[string]any
	refresh func() error
	apply   func(map[string]any) error
}

func newWorker(name string, poll int) *worker {
	return &worker{name: name, poll: time.Duration(poll) * time.Second, q: make(chan map[string]any, 64)}
}

func (w *worker) set(k string, v any) { w.q <- map[string]any{k: v} }

func (w *worker) safe(fn func() error) bool {
	if err := fn(); err != nil {
		log.Printf("WARNING %s: %v", w.name, err)
		return false
	}
	return true
}

func (w *worker) run() {
	w.safe(w.refresh)
	t := time.NewTimer(w.poll)
	for {
		select {
		case want := <-w.q:
			time.Sleep(400 * time.Millisecond) // 続けて来た値をまとめる
		drain:
			for {
				select {
				case more := <-w.q:
					for k, v := range more {
						want[k] = v
					}
				default:
					break drain
				}
			}
			if !w.safe(func() error { return w.apply(want) }) {
				w.safe(w.refresh) // 失敗したら本当の状態に戻す
			}
		case <-t.C:
			w.safe(w.refresh)
		}
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		t.Reset(w.poll)
	}
}

func putInt(c *characteristic.Int, v int) {
	if c.Value() != v {
		c.SetValue(v)
	}
}

func putFloat(c *characteristic.Float, v float64) {
	if c.Value() != v {
		c.SetValue(v)
	}
}

func putBool(c *characteristic.Bool, v bool) {
	if c.Value() != v {
		c.SetValue(v)
	}
}

func info(name, model string) accessory.Info {
	return accessory.Info{Name: name, Manufacturer: "homectl", Model: model, SerialNumber: "default"}
}

// --- エアコン (ECHONET Lite) → サーモスタット ---------------------------------
// ホームの状態: 0 オフ / 1 暖房 / 2 冷房 / 3 自動。除湿は冷房、送風は自動として見せる。
var (
	toHK   = map[string]int{"heat": 1, "cool": 2, "dry": 2, "auto": 3, "fan": 3}
	fromHK = map[int]string{1: "heat", 2: "cool", 3: "auto"}
)

func newAircon(poll int) (*accessory.A, *worker) {
	a := accessory.New(info("エアコン", "Aircon"), accessory.TypeThermostat)
	s := service.NewThermostat()
	s.TargetTemperature.SetMinValue(16)
	s.TargetTemperature.SetMaxValue(30)
	s.TargetTemperature.SetStepValue(1)
	s.TemperatureDisplayUnits.SetValue(0)
	a.AddS(s.S)
	w := newWorker("エアコン", poll)

	show := func(st *echonet.Status) {
		on := st.Power == "on"
		hk := 0
		if on {
			hk = 3
			if v, ok := toHK[st.Mode]; ok {
				hk = v
			}
		}
		putInt(s.TargetHeatingCoolingState.Int, hk)
		cur := hk
		if hk == 3 { // 自動: 室温と設定温度から、いま暖めているか冷やしているかを推す
			cur = 2
			if st.RoomTemp != nil && st.TargetTemp != nil && *st.RoomTemp < *st.TargetTemp {
				cur = 1
			}
		}
		putInt(s.CurrentHeatingCoolingState.Int, cur)
		if st.RoomTemp != nil {
			putFloat(s.CurrentTemperature.Float, float64(*st.RoomTemp))
		}
		if st.TargetTemp != nil {
			putFloat(s.TargetTemperature.Float, float64(*st.TargetTemp))
		}
	}
	w.refresh = func() error {
		st, err := retry(func() (*echonet.Status, error) {
			return echonet.WithAircon(func(el *echonet.EL, ip string) (*echonet.Status, error) { return el.AirconStatus(ip) })
		})
		if err == nil {
			show(st)
		}
		return err
	}
	w.apply = func(want map[string]any) error {
		var set echonet.Settings
		if v, ok := want["TargetHeatingCoolingState"].(int); ok {
			on := v != 0
			set.Power = &on
			if on {
				set.Mode = fromHK[v]
			}
		}
		if v, ok := want["TargetTemperature"].(float64); ok {
			t := max(16, min(30, int(math.RoundToEven(v))))
			set.Temp = &t
		}
		log.Printf("エアコン: power=%v mode=%q temp=%v", deref(set.Power), set.Mode, deref(set.Temp))
		st, err := retry(func() (*echonet.Status, error) {
			return echonet.WithAircon(func(el *echonet.EL, ip string) (*echonet.Status, error) {
				if err := el.AirconSet(ip, set); err != nil {
					return nil, err
				}
				time.Sleep(time.Second)
				return el.AirconStatus(ip)
			})
		})
		if err == nil {
			show(st)
		}
		return err
	}
	s.TargetHeatingCoolingState.OnValueRemoteUpdate(func(v int) { w.set("TargetHeatingCoolingState", v) })
	s.TargetTemperature.OnValueRemoteUpdate(func(v float64) { w.set("TargetTemperature", v) })
	return a, w
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// --- 照明 (Tuya) → 電球 ---------------------------------------------------------
// homectl の色温度 0 (電球色) - 100 (昼光色) を、ホームの mired 370 (約 2700K) - 153 (約 6500K) に対応させる。
const ctWarm, ctCool = 370, 153

func pctToMired(p int) int {
	return int(math.RoundToEven(ctWarm - float64(ctWarm-ctCool)*float64(p)/100))
}

func miredToPct(m int) int {
	m = max(ctCool, min(ctWarm, m))
	return int(math.RoundToEven(float64(ctWarm-m) * 100 / float64(ctWarm-ctCool)))
}

func newTuyaLight(name string, poll int) (*accessory.A, *worker) {
	a := accessory.New(info(name, "Tuya Light"), accessory.TypeLightbulb)
	s := service.NewLightbulb()
	bri := characteristic.NewBrightness()
	ct := characteristic.NewColorTemperature()
	ct.SetMinValue(ctCool)
	ct.SetMaxValue(ctWarm)
	s.AddC(bri.C)
	s.AddC(ct.C)
	a.AddS(s.S)
	w := newWorker(name, poll)

	show := func(st *tuya.LightStatus) {
		putBool(s.On.Bool, st.Power == "on")
		if st.Brightness != nil {
			putInt(bri.Int, max(1, min(100, *st.Brightness)))
		}
		if st.ColorTemp != nil {
			putInt(ct.Int, pctToMired(*st.ColorTemp))
		}
	}
	do := func(power *bool, b, c *int) error {
		st, err := retry(func() (*tuya.LightStatus, error) {
			lc, err := tuya.Load()
			if err != nil {
				return nil, err
			}
			return lc.Apply(power, b, c)
		})
		if err == nil {
			show(st)
		}
		return err
	}
	w.refresh = func() error { return do(nil, nil, nil) }
	w.apply = func(want map[string]any) error {
		var power *bool
		var b, c *int
		if v, ok := want["On"].(bool); ok {
			power = &v
		}
		if v, ok := want["Brightness"].(int); ok {
			if v == 0 { // ホームはスライダーを 0 にすると明るさ 0 を送る。消すのと同じに扱う
				f := false
				power = &f
			} else {
				b = &v
			}
		}
		if v, ok := want["ColorTemperature"].(int); ok {
			p := miredToPct(v)
			c = &p
		}
		log.Printf("照明: power=%v brightness=%v color_temp=%v", deref(power), deref(b), deref(c))
		return do(power, b, c)
	}
	s.On.OnValueRemoteUpdate(func(v bool) { w.set("On", v) })
	bri.OnValueRemoteUpdate(func(v int) { w.set("Brightness", v) })
	ct.OnValueRemoteUpdate(func(v int) { w.set("ColorTemperature", v) })
	return a, w
}

// --- Hue (Bluetooth) → 電球 -----------------------------------------------------
func newHueLight(name, addr string, poll int) (*accessory.A, *worker) {
	a := accessory.New(info(name, "Hue"), accessory.TypeLightbulb)
	s := service.NewLightbulb()
	bri := characteristic.NewBrightness()
	s.AddC(bri.C)
	a.AddS(s.S)
	w := newWorker(name, poll)

	control := func(action string, b *int) error {
		st, err := retry(func() (*hue.State, error) {
			unlock, err := hue.Lock() // CLI の lamp と同じ鍵で 1 本ずつ
			if err != nil {
				return nil, err
			}
			defer unlock()
			return hue.Control(name, addr, action, b, nil)
		})
		if err != nil {
			return err
		}
		if st.Power != nil {
			putBool(s.On.Bool, *st.Power == "on")
		}
		if st.Brightness != nil {
			putInt(bri.Int, *st.Brightness)
		}
		return nil
	}
	w.refresh = func() error { return control("status", nil) }
	w.apply = func(want map[string]any) error {
		on, hasOn := want["On"].(bool)
		var b *int
		if v, ok := want["Brightness"].(int); ok {
			if v == 0 {
				on, hasOn = false, true
			} else {
				b = &v
			}
		}
		action := "set"
		if hasOn {
			action = map[bool]string{true: "on", false: "off"}[on]
		}
		if action == "off" {
			b = nil
		}
		log.Printf("Hue %s: %s brightness=%v", name, action, deref(b))
		return control(action, b)
	}
	s.On.OnValueRemoteUpdate(func(v bool) { w.set("On", v) })
	bri.OnValueRemoteUpdate(func(v int) { w.set("Brightness", v) })
	return a, w
}

// --- Mac の画面 (wakepi) → スイッチ ------------------------------------------------
// wakepi (Mac に USB キーボードとして挿した Pi) の wakepi status が書く mac.json を読んで出す。
// 「オン」= Mac が起きていて画面がついている、「オフ」= スリープか画面が消えている、
// 「応答なし」= Pi の疎通が無いか Mac に挿さっていない (mac.json が古い・読めないときも)。
// 切り替えると、要求ファイル (HOMECTL_WAKEPI_REQUEST) に「on」「off」を書き、wakepi status がそれを Mac に送る
// (オフ = wakepi-screenlock darken と同じ消し方、オン = 戻す。スリープ中なら起こす)。
// HOMECTL_WAKEPI_STATE に mac.json の場所があるときだけ出す。要求ファイルが無ければ切り替えは断る。

// MacState は wakepi の mac.json。
type MacState struct {
	Mac string `json:"mac"` // offline / sleep / screen-off / screen-on / awake
}

// wakepi status は 30 秒ごとに書き直すので、それより十分古ければ wakepi status が止まっている。
const macStateStale = 90 * time.Second

// macFollowWait は切り替えたあと、mac.json がそれに追いつくのを待つ長さ (スリープから起こすときも含む)。
var macFollowWait = 15 * time.Second

// readMacState は mac.json を読む。読めない・古いときは offline。
func readMacState(path string, now time.Time) MacState {
	fi, err := os.Stat(path)
	if err != nil || now.Sub(fi.ModTime()) > macStateStale {
		return MacState{Mac: "offline"}
	}
	b, err := os.ReadFile(path)
	var st MacState
	if err != nil || json.Unmarshal(b, &st) != nil || st.Mac == "" {
		return MacState{Mac: "offline"}
	}
	return st
}

// macScreenOn はスイッチをオンにするか。画面の状態が届いていない (awake) ときは、起きているのでついているとみなす。
func macScreenOn(st MacState) bool { return st.Mac == "screen-on" || st.Mac == "awake" }

// writeMacRequest は wakepi status への要求「on <時刻>」「off <時刻>」を書く (書き換えは rename)。
// 時刻 (UnixNano) で新しい要求と分かり、古い要求は wakepi status が捨てる。
func writeMacRequest(path string, on bool, now time.Time) error {
	cmd := "off"
	if on {
		cmd = "on"
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%s %d\n", cmd, now.UnixNano())), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func newMacScreen(statePath, requestPath string, poll int) (*accessory.A, *worker) {
	a := accessory.New(info("Mac の画面", "wakepi"), accessory.TypeSwitch)
	s := service.NewSwitch()
	a.AddS(s.S)
	w := newWorker("Mac の画面", poll)
	var last string
	s.On.ValueRequestFunc = func(*http.Request) (any, int) {
		st := readMacState(statePath, time.Now())
		if st.Mac == "offline" {
			return nil, hap.JsonStatusServiceCommunicationFailure // ホームでは「応答なし」
		}
		return macScreenOn(st), 0
	}
	s.On.OnSetRemoteValue(func(v bool) error {
		if requestPath == "" {
			return fmt.Errorf("切り替えの要求ファイル (HOMECTL_WAKEPI_REQUEST) が無い")
		}
		if st := readMacState(statePath, time.Now()); st.Mac == "offline" {
			return fmt.Errorf("Mac につながっていない")
		}
		w.set("On", v)
		return nil
	})
	w.refresh = func() error {
		st := readMacState(statePath, time.Now())
		if st.Mac != last {
			log.Printf("Mac の画面: %s", st.Mac)
			last = st.Mac
		}
		if st.Mac != "offline" {
			putBool(s.On.Bool, macScreenOn(st))
		}
		return nil
	}
	w.apply = func(want map[string]any) error {
		on, ok := want["On"].(bool)
		if !ok {
			return nil
		}
		if err := writeMacRequest(requestPath, on, time.Now()); err != nil {
			return err
		}
		log.Printf("Mac の画面: %s にする", map[bool]string{true: "オン", false: "オフ"}[on])
		// mac.json が追いつくまで待つ。追いつかなければ失敗として本当の状態に戻す
		for deadline := time.Now().Add(macFollowWait); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
			if st := readMacState(statePath, time.Now()); st.Mac != "offline" && macScreenOn(st) == on {
				return w.refresh()
			}
		}
		return fmt.Errorf("%s 待っても Mac の画面が %v にならない", macFollowWait, on)
	}
	return a, w
}

// --- aid / iid ------------------------------------------------------------------

// macScreenAID は「Mac の画面」の aid。種類を変えたら番号も変える (ホームアプリは aid ごとに種類を覚えている)
const macScreenAID = 100

// HAP-python 版と同じ番号にする (変わるとホームの部屋や名前の割り当てが崩れることがある)。
// 情報サービスは 1、その特性は Identify, Manufacturer, Model, Name, SerialNumber, FirmwareRevision の順で 2-7、
// 本体のサービスは 8、その特性は HAP-python で足した順に 9 から。
var infoIIDs = map[string]uint64{"14": 2, "20": 3, "21": 4, "23": 5, "30": 6, "52": 7}

func assignIDs(a *accessory.A, aid uint64, order []string) {
	a.Id = aid
	next := uint64(100)
	for i, s := range a.Ss {
		if s.Type == service.TypeAccessoryInformation {
			s.Id = 1
			for _, c := range s.Cs {
				if id, ok := infoIIDs[c.Type]; ok {
					c.Id = id
				} else {
					c.Id, next = next, next+1
				}
			}
			continue
		}
		if i == 1 {
			s.Id = 8
		} else {
			s.Id, next = next, next+1
		}
		for _, c := range s.Cs {
			c.Id = 0
			for k, t := range order {
				if i == 1 && c.Type == t {
					c.Id = uint64(9 + k)
				}
			}
			if c.Id == 0 {
				c.Id, next = next, next+1
			}
		}
	}
}

func pincode(st hap.Store) string {
	if b, err := st.Get("pin"); err == nil && len(b) == 8 {
		return string(b)
	}
	var s string
	for len(s) < 8 {
		n, _ := rand.Int(rand.Reader, big.NewInt(10))
		s += n.String()
	}
	st.Set("pin", []byte(s))
	return s
}

func paired(st hap.Store) bool {
	ks, err := st.KeysWithSuffix(".pairing")
	return err == nil && len(ks) > 0
}

// Serve は常駐する (systemd の homectl-homekit@.service から)。
func Serve() error {
	log.SetFlags(0)
	conf, err := config.Load()
	if err != nil {
		return err
	}
	opt := Options{Name: "homectl", Port: 51826}
	conf.Get("homekit", &opt)
	poll := map[string]int{"aircon": 60, "light": 60, "hue": 600, "mac": 5}
	for k, v := range opt.Poll {
		poll[k] = v
	}

	syscall.Umask(0o077) // 保存先にペアリングの鍵が入る
	dir := StorePath()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	store := hap.NewFsStore(dir)
	if migrated, err := MigrateLegacy(LegacyStatePath(), store); err != nil {
		return fmt.Errorf("HAP-python のペアリング情報を移せない: %v", err)
	} else if migrated {
		log.Printf("HAP-python 版のペアリング情報 (%s) を %s に移した", LegacyStatePath(), dir)
	}

	bridge := accessory.NewBridge(info(opt.Name, "Bridge"))
	proto := service.NewProtocolInformation()
	proto.Version.SetValue("01.01.00")
	bridge.AddS(proto.S)
	assignIDs(bridge.A, 1, []string{characteristic.TypeVersion})

	var accs []*accessory.A
	var workers []*worker
	aid := uint64(2)
	add := func(a *accessory.A, w *worker, order []string) {
		assignIDs(a, aid, order)
		aid++
		if aid == 7 { // HAP-python は 7 を使わない
			aid++
		}
		accs = append(accs, a)
		workers = append(workers, w)
	}

	var ip string
	haveAircon := conf.Get("aircon", &ip) && ip != ""
	if !haveAircon {
		_, err := echonet.WithAircon(func(*echonet.EL, string) (struct{}, error) { return struct{}{}, nil })
		haveAircon = err == nil
		if err != nil {
			log.Printf("WARNING エアコンは出さない: %v", err)
		}
	}
	if haveAircon {
		a, w := newAircon(poll["aircon"])
		add(a, w, []string{characteristic.TypeCurrentHeatingCoolingState, characteristic.TypeTargetHeatingCoolingState,
			characteristic.TypeCurrentTemperature, characteristic.TypeTargetTemperature, characteristic.TypeTemperatureDisplayUnits})
	}
	var lc struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if conf.Get("light", &lc) && lc.ID != "" {
		name := lc.Name
		if name == "" {
			name = "照明"
		}
		a, w := newTuyaLight(name, poll["light"])
		add(a, w, []string{characteristic.TypeOn, characteristic.TypeBrightness, characteristic.TypeColorTemperature})
	}
	for _, l := range conf.HueLights() {
		a, w := newHueLight(l.Name, l.Address, poll["hue"])
		add(a, w, []string{characteristic.TypeOn, characteristic.TypeBrightness})
	}
	// 番号 (aid) は足した順に振るので、後から足したものは最後に置く
	if path := os.Getenv("HOMECTL_WAKEPI_STATE"); path != "" {
		a, w := newMacScreen(path, os.Getenv("HOMECTL_WAKEPI_REQUEST"), poll["mac"])
		// 在室センサーからスイッチに変えたとき、同じ aid のままではホームアプリが古いセンサーを覚えたままだった。
		// 別の番号にして、新しいアクセサリとして読み直させる
		aid = macScreenAID
		add(a, w, []string{characteristic.TypeOn})
	}
	if len(accs) == 0 {
		return fmt.Errorf("出せる家電がない")
	}

	srv, err := hap.NewServer(store, bridge.A, accs...)
	if err != nil {
		return err
	}
	srv.Pin = pincode(store)
	srv.Addr = fmt.Sprintf(":%d", opt.Port)
	if !paired(store) {
		p := srv.Pin
		log.Printf("WARNING 未ペアリング。ホームアプリで「アクセサリを追加」→ コード %s-%s-%s", p[:3], p[3:5], p[5:])
	}
	for _, w := range workers {
		go w.run()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("%d 台を HomeKit に出す (port %d)", len(accs), opt.Port)
	if err := srv.ListenAndServe(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil // SIGTERM での停止は正常終了 (systemd が失敗扱いしないように)
}
